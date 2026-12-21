package v0

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"

	util "github.com/threeport/threeport/pkg/util/v0"
)

// On a managed cluster the threeport agent runs in a namespace named for its
// control plane, so the control plane a blue-green stands up runs its own
// agent beside the old one.  threeport-runtime holds the support services
// operator, which every control plane on the cluster shares, and nothing else
// from a control plane.

// ComputeSpaceAgentNamespace returns the namespace the components a control
// plane installs on a managed cluster go in: the namespace named for the
// control plane when it installs an agent there, and threeport-runtime
// otherwise, as on the cluster that hosts the control plane, whose agent is
// installed with the control plane.
func ComputeSpaceAgentNamespace(controlPlaneName string, skipAgent bool) string {
	if skipAgent || controlPlaneName == "" {
		return RuntimeNamespace
	}
	return namespaceFor(controlPlaneName)
}

// namespaceFor returns a namespace name for name, which a control plane name
// need not be: lowercase letters, digits and hyphens, at most 63 characters.
// A name that is one already is used as it is.  Any other is changed to one,
// and a hash of the name is added so that two names changed to the same one,
// Team_A and team-a, still get namespaces of their own.
func namespaceFor(name string) string {
	if len(validation.IsDNS1123Label(name)) == 0 {
		return name
	}

	// replace each character a namespace cannot hold, and the runs of hyphens that leaves
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	sum := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(sum[:])[:8]
	base := strings.Trim(b.String(), "-")
	if limit := validation.DNS1123LabelMaxLength - len(suffix) - 1; len(base) > limit {
		base = strings.TrimRight(base[:limit], "-")
	}
	if base == "" {
		return "threeport-" + suffix
	}

	return base + "-" + suffix
}

// runtimeNamespaceAgentObjects lists the namespaced objects of an agent
// installed in threeport-runtime, by resource and name.  The deployment comes
// last: it marks the agent as this control plane's, so a removal that fails
// part way finds it and finishes on the next pass.
var runtimeNamespaceAgentObjects = []struct {
	gvr  schema.GroupVersionResource
	name string
}{
	{schema.GroupVersionResource{Version: "v1", Resource: "services"}, "threeport-agent-controller-manager-metrics-service"},
	{schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}, "threeport-agent-leader-election-rolebinding"},
	{schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"}, "threeport-agent-leader-election-role"},
	{schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}, ThreeportAgentName},
	{schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, agentCertSecretName},
	{schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, agentCaSecretName},
	{deploymentGVR, ThreeportAgentDeployName},
}

// RemoveRuntimeNamespaceAgent removes this control plane's agent from
// threeport-runtime, where it ran before it had a namespace of its own, once
// the agent in its own namespace is available, and reports whether nothing of
// it is left there.  An agent there that belongs to another control plane, or
// to none, is left as it is, as is the namespace and the support services
// operator in it.  While the new agent is not available yet, the old one keeps
// reporting and this returns false.
func (cpi *ControlPlaneInstaller) RemoveRuntimeNamespaceAgent(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
) (bool, error) {
	// nothing moved when the agent still goes in threeport-runtime
	if cpi.Opts.Namespace == RuntimeNamespace || cpi.Opts.ControlPlaneName == "" {
		return true, nil
	}

	// leave an agent that is not this control plane's
	agent, err := kubeClient.Resource(deploymentGVR).Namespace(RuntimeNamespace).Get(context.Background(), ThreeportAgentDeployName, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to get the threeport agent in %s: %w", RuntimeNamespace, err)
	}
	if agent.GetLabels()["app.kubernetes.io/instance"] != cpi.agentInstanceLabel() {
		return true, nil
	}

	// keep the old agent until the new one is available
	available, err := deploymentAvailable(kubeClient, cpi.Opts.Namespace, ThreeportAgentDeployName)
	if err != nil {
		return false, err
	}
	if !available {
		return false, nil
	}

	// delete the agent's bindings, then its objects in threeport-runtime
	for _, name := range []string{agentManagerBindingNameFor(RuntimeNamespace), agentProxyBindingNameFor(RuntimeNamespace)} {
		err := kubeClient.Resource(clusterRoleBindingGVR).Delete(context.Background(), name, metav1.DeleteOptions{})
		if err != nil && !k8serrors.IsNotFound(err) {
			return false, fmt.Errorf("failed to delete cluster role binding %s: %w", name, err)
		}
	}
	for _, object := range runtimeNamespaceAgentObjects {
		err := kubeClient.Resource(object.gvr).Namespace(RuntimeNamespace).Delete(context.Background(), object.name, metav1.DeleteOptions{})
		if err != nil && !k8serrors.IsNotFound(err) {
			return false, fmt.Errorf("failed to delete %s %s from %s: %w", object.gvr.Resource, object.name, RuntimeNamespace, err)
		}
	}
	fmt.Printf("Info: removed control plane %s's threeport agent from %s, which now runs in %s\n", cpi.Opts.ControlPlaneName, RuntimeNamespace, cpi.Opts.Namespace)

	return true, nil
}

// deploymentAvailable reports whether a deployment has observed its latest
// spec and has every replica it wants updated and available.  A missing
// deployment is not available.
func deploymentAvailable(kubeClient dynamic.Interface, namespace, name string) (bool, error) {
	deployment, err := kubeClient.Resource(deploymentGVR).Namespace(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to get deployment %s/%s: %w", namespace, name, err)
	}
	desired, found, _ := util.NestedInt64OrFloat64(deployment.Object, "spec", "replicas")
	if !found {
		desired = 1
	}
	generation, _, _ := util.NestedInt64OrFloat64(deployment.Object, "metadata", "generation")
	observed, _, _ := util.NestedInt64OrFloat64(deployment.Object, "status", "observedGeneration")
	updated, _, _ := util.NestedInt64OrFloat64(deployment.Object, "status", "updatedReplicas")
	available, _, _ := util.NestedInt64OrFloat64(deployment.Object, "status", "availableReplicas")

	return observed >= generation && desired > 0 && updated >= desired && available >= desired, nil
}
