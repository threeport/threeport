package v0

import (
	"context"
	"fmt"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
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
	return controlPlaneName
}

// runtimeNamespaceAgentObjects lists the namespaced objects of an agent
// installed in threeport-runtime, by resource and name.
var runtimeNamespaceAgentObjects = []struct {
	gvr  schema.GroupVersionResource
	name string
}{
	{schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, ThreeportAgentDeployName},
	{schema.GroupVersionResource{Version: "v1", Resource: "services"}, "threeport-agent-controller-manager-metrics-service"},
	{schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}, "threeport-agent-leader-election-rolebinding"},
	{schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"}, "threeport-agent-leader-election-role"},
	{schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}, ThreeportAgentName},
	{schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, agentCertSecretName},
	{schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, agentCaSecretName},
}

// RemoveRuntimeNamespaceAgent removes this control plane's agent from
// threeport-runtime, where it ran before it had a namespace of its own, once
// the agent runs in its own namespace.  An agent there that belongs to another
// control plane, or to none, is left as it is, as is the namespace and the
// support services operator in it.
func (cpi *ControlPlaneInstaller) RemoveRuntimeNamespaceAgent(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
) error {
	// nothing moved when the agent still goes in threeport-runtime
	if cpi.Opts.Namespace == RuntimeNamespace || cpi.Opts.ControlPlaneName == "" {
		return nil
	}

	// leave an agent that is not this control plane's
	deployments := runtimeNamespaceAgentObjects[0]
	agent, err := kubeClient.Resource(deployments.gvr).Namespace(RuntimeNamespace).Get(context.Background(), deployments.name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to get the threeport agent in %s: %w", RuntimeNamespace, err)
	}
	if agent.GetLabels()["app.kubernetes.io/instance"] != cpi.agentInstanceLabel() {
		return nil
	}

	// delete the agent's objects in threeport-runtime, then its bindings
	for _, object := range runtimeNamespaceAgentObjects {
		err := kubeClient.Resource(object.gvr).Namespace(RuntimeNamespace).Delete(context.Background(), object.name, metav1.DeleteOptions{})
		if err != nil && !k8serrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete %s %s from %s: %w", object.gvr.Resource, object.name, RuntimeNamespace, err)
		}
	}
	for _, name := range []string{agentManagerBindingNameFor(RuntimeNamespace), agentProxyBindingNameFor(RuntimeNamespace)} {
		err := kubeClient.Resource(clusterRoleBindingGVR).Delete(context.Background(), name, metav1.DeleteOptions{})
		if err != nil && !k8serrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete cluster role binding %s: %w", name, err)
		}
	}
	fmt.Printf("Info: removed control plane %s's threeport agent from %s, which now runs in %s\n", cpi.Opts.ControlPlaneName, RuntimeNamespace, cpi.Opts.Namespace)

	return nil
}
