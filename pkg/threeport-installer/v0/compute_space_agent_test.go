package v0

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// TestAManagedClustersAgentRunsInItsControlPlanesNamespace covers where a
// control plane's components go on a managed cluster: its agent's namespace
// is named for it, and with no agent to install, or no control plane name to
// name one for, they stay in threeport-runtime.
func TestAManagedClustersAgentRunsInItsControlPlanesNamespace(t *testing.T) {
	assert.Equal(t, "green", ComputeSpaceAgentNamespace("green", false))
	assert.Equal(t, RuntimeNamespace, ComputeSpaceAgentNamespace("green", true))
	assert.Equal(t, RuntimeNamespace, ComputeSpaceAgentNamespace("", false))

	// assert a control plane name that is not a namespace name gets one of its own
	for _, name := range []string{"Team_A", "team.a", "-", strings.Repeat("a", 70), "Équipe A"} {
		namespace := ComputeSpaceAgentNamespace(name, false)
		assert.Empty(t, validation.IsDNS1123Label(namespace), "namespace %q for control plane %q", namespace, name)
		assert.Equal(t, namespace, ComputeSpaceAgentNamespace(name, false), "the namespace for %q changes", name)
	}
	assert.NotEqual(t, ComputeSpaceAgentNamespace("Team_A", false), ComputeSpaceAgentNamespace("team-a", false))
	assert.NotEqual(t, ComputeSpaceAgentNamespace("Team_A", false), ComputeSpaceAgentNamespace("team_a", false))

	// assert the components install into the labeled namespace of that name
	kubeClient := clusterObjectsClient()
	mapper := testComponentMapper()
	cpi := controlPlaneTestInstaller("green")
	cpi.Opts.Namespace = ComputeSpaceAgentNamespace("green", false)
	cpi.Opts.AgentApiServer = "https://threeport.example.com"
	require.NoError(t, cpi.InstallComputeSpaceControlPlaneComponents(kubeClient, &mapper, "workload-01", nil))
	namespace, err := kubeClient.Resource(namespaceGVR).Get(context.Background(), "green", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "green", namespace.GetLabels()[LabelControlPlane])
	_, err = kubeClient.Resource(schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}).
		Namespace("green").Get(context.Background(), ThreeportAgentDeployName, metav1.GetOptions{})
	require.NoError(t, err)
	binding, err := kubeClient.Resource(clusterRoleBindingGVR).Get(context.Background(), agentManagerBindingNameFor("green"), metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "green", binding.GetLabels()[LabelControlPlane])
}

// runtimeNamespaceAgent returns an agent deployment in threeport-runtime that
// belongs to the control plane name.
func runtimeNamespaceAgent(controlPlaneName string) *unstructured.Unstructured {
	agent := deployment(RuntimeNamespace, ThreeportAgentDeployName, "ghcr.io/threeport/threeport-agent:v0.7.0")
	agent.SetLabels(map[string]string{"app.kubernetes.io/instance": "threeport-agent-" + controlPlaneName})

	return agent
}

// availableAgent returns the agent deployment in namespace, with its one
// replica available when available is true.
func availableAgent(namespace string, available bool) *unstructured.Unstructured {
	agent := deployment(namespace, ThreeportAgentDeployName, "ghcr.io/threeport/threeport-agent:v0.8.0")
	ready := int64(0)
	if available {
		ready = 1
	}
	agent.Object["metadata"].(map[string]interface{})["generation"] = int64(1)
	agent.Object["spec"].(map[string]interface{})["replicas"] = int64(1)
	agent.Object["status"] = map[string]interface{}{
		"observedGeneration": int64(1),
		"updatedReplicas":    ready,
		"availableReplicas":  ready,
	}

	return agent
}

// TestAControlPlanesAgentLeavesTheRuntimeNamespace covers a managed cluster
// whose agent ran in threeport-runtime before it had a namespace of its own.
// The old agent stays while the agent in the control plane's own namespace is
// not available.  Once it is, the old one is removed with its bindings, and the
// namespace and the support services operator in it stay.  A removal that
// fails part way finishes on the next pass, and another control plane's agent
// there is left.
func TestAControlPlanesAgentLeavesTheRuntimeNamespace(t *testing.T) {
	serviceAccount := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ServiceAccount",
		"metadata":   map[string]interface{}{"name": ThreeportAgentName, "namespace": RuntimeNamespace},
	}}
	legacyBinding := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "ClusterRoleBinding",
		"metadata":   map[string]interface{}{"name": agentManagerBindingNameFor(RuntimeNamespace)},
	}}
	seed := func(owner string, newAgentAvailable bool) *dynamicfake.FakeDynamicClient {
		return clusterObjectsClient(
			labeledNamespace(RuntimeNamespace, ""),
			runtimeNamespaceAgent(owner),
			serviceAccount.DeepCopy(),
			legacyBinding.DeepCopy(),
			deployment(RuntimeNamespace, SupportServicesOperatorDeployName, SupportServicesOperatorImage),
			availableAgent("green", newAgentAvailable),
		)
	}
	mapper := testComponentMapper()
	agentPresent := func(kubeClient *dynamicfake.FakeDynamicClient) bool {
		_, err := kubeClient.Resource(deploymentGVR).Namespace(RuntimeNamespace).Get(context.Background(), ThreeportAgentDeployName, metav1.GetOptions{})
		return err == nil
	}
	cpi := controlPlaneTestInstaller("green")

	// assert the old agent stays while the new one is not available
	kubeClient := seed("green", false)
	moved, err := cpi.RemoveRuntimeNamespaceAgent(kubeClient, &mapper)
	require.NoError(t, err)
	assert.False(t, moved)
	assert.True(t, agentPresent(kubeClient))

	// assert a removal that fails part way keeps the agent and finishes on retry
	kubeClient = seed("green", true)
	failed := false
	kubeClient.PrependReactor("delete", "serviceaccounts", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failed {
			return false, nil, nil
		}
		failed = true
		return true, nil, fmt.Errorf("the API server is unavailable")
	})
	_, err = cpi.RemoveRuntimeNamespaceAgent(kubeClient, &mapper)
	require.Error(t, err)
	assert.True(t, agentPresent(kubeClient), "the agent that marks the removal was deleted before the rest")
	moved, err = cpi.RemoveRuntimeNamespaceAgent(kubeClient, &mapper)
	require.NoError(t, err)
	assert.True(t, moved)

	// assert the agent and its bindings are gone, and the operator and namespace stay
	assert.False(t, agentPresent(kubeClient))
	_, err = kubeClient.Resource(schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}).Namespace(RuntimeNamespace).Get(context.Background(), ThreeportAgentName, metav1.GetOptions{})
	assert.True(t, k8serrors.IsNotFound(err))
	_, err = kubeClient.Resource(clusterRoleBindingGVR).Get(context.Background(), agentManagerBindingNameFor(RuntimeNamespace), metav1.GetOptions{})
	assert.True(t, k8serrors.IsNotFound(err))
	_, err = kubeClient.Resource(deploymentGVR).Namespace(RuntimeNamespace).Get(context.Background(), SupportServicesOperatorDeployName, metav1.GetOptions{})
	assert.NoError(t, err, "the support services operator was removed")
	_, err = kubeClient.Resource(namespaceGVR).Get(context.Background(), RuntimeNamespace, metav1.GetOptions{})
	assert.NoError(t, err, "threeport-runtime was removed")

	// assert another control plane's agent is left
	kubeClient = seed("blue", true)
	moved, err = cpi.RemoveRuntimeNamespaceAgent(kubeClient, &mapper)
	require.NoError(t, err)
	assert.True(t, moved)
	assert.True(t, agentPresent(kubeClient))

	// assert an installer whose agent still goes in threeport-runtime removes nothing
	kubeClient = seed("green", true)
	inRuntime := controlPlaneTestInstaller("green")
	inRuntime.Opts.Namespace = RuntimeNamespace
	_, err = inRuntime.RemoveRuntimeNamespaceAgent(kubeClient, &mapper)
	require.NoError(t, err)
	assert.True(t, agentPresent(kubeClient))
}

// TestEachControlPlaneHasItsOwnWorkloadControllerBinding covers the
// cluster-admin binding a control plane's workload controller gets on a
// managed GKE cluster: it is named and labeled for the control plane, so a
// blue-green's new controllers get bindings beside the old ones.  An installer
// with no control plane name keeps the shared name.
func TestEachControlPlaneHasItsOwnWorkloadControllerBinding(t *testing.T) {
	cpi := controlPlaneTestInstaller("green")
	binding := cpi.computeSpaceWorkloadControllerBinding("helm-workload-controller", "a-project", "", "green")
	assert.Equal(t, "green-helm-workload-controller-cluster-admin", binding.GetName())
	assert.Equal(t, "green", binding.GetLabels()[LabelControlPlane])

	unnamed := NewInstaller()
	binding = unnamed.computeSpaceWorkloadControllerBinding("helm-workload-controller", "a-project", "", "green")
	assert.Equal(t, "helm-workload-controller-cluster-admin", binding.GetName())
	assert.Empty(t, binding.GetLabels()[LabelControlPlane])

}
