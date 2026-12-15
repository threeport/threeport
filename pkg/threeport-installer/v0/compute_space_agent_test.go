package v0

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

// TestAManagedClustersAgentRunsInItsControlPlanesNamespace covers where a
// control plane's components go on a managed cluster: its agent's namespace
// is named for it, and with no agent to install, or no control plane name to
// name one for, they stay in threeport-runtime.
func TestAManagedClustersAgentRunsInItsControlPlanesNamespace(t *testing.T) {
	assert.Equal(t, "green", ComputeSpaceAgentNamespace("green", false))
	assert.Equal(t, RuntimeNamespace, ComputeSpaceAgentNamespace("green", true))
	assert.Equal(t, RuntimeNamespace, ComputeSpaceAgentNamespace("", false))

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

// TestAControlPlanesAgentLeavesTheRuntimeNamespace covers a managed cluster
// whose agent ran in threeport-runtime before it had a namespace of its own:
// once the control plane's agent runs in its own namespace, the one in
// threeport-runtime is removed with its bindings, and the namespace and the
// support services operator in it stay.  Another control plane's agent there
// is left.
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
	seed := func(owner string) *dynamicfake.FakeDynamicClient {
		return clusterObjectsClient(
			labeledNamespace(RuntimeNamespace, ""),
			runtimeNamespaceAgent(owner),
			serviceAccount.DeepCopy(),
			legacyBinding.DeepCopy(),
			deployment(RuntimeNamespace, SupportServicesOperatorDeployName, SupportServicesOperatorImage),
		)
	}
	mapper := testComponentMapper()
	deployments := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	cpi := controlPlaneTestInstaller("green")

	// assert this control plane's agent and its bindings are removed
	kubeClient := seed("green")
	require.NoError(t, cpi.RemoveRuntimeNamespaceAgent(kubeClient, &mapper))
	_, err := kubeClient.Resource(deployments).Namespace(RuntimeNamespace).Get(context.Background(), ThreeportAgentDeployName, metav1.GetOptions{})
	assert.True(t, k8serrors.IsNotFound(err), "the agent in threeport-runtime stayed: %v", err)
	_, err = kubeClient.Resource(schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}).Namespace(RuntimeNamespace).Get(context.Background(), ThreeportAgentName, metav1.GetOptions{})
	assert.True(t, k8serrors.IsNotFound(err))
	_, err = kubeClient.Resource(clusterRoleBindingGVR).Get(context.Background(), agentManagerBindingNameFor(RuntimeNamespace), metav1.GetOptions{})
	assert.True(t, k8serrors.IsNotFound(err))
	_, err = kubeClient.Resource(deployments).Namespace(RuntimeNamespace).Get(context.Background(), SupportServicesOperatorDeployName, metav1.GetOptions{})
	assert.NoError(t, err, "the support services operator was removed")
	_, err = kubeClient.Resource(namespaceGVR).Get(context.Background(), RuntimeNamespace, metav1.GetOptions{})
	assert.NoError(t, err, "threeport-runtime was removed")
	require.NoError(t, cpi.RemoveRuntimeNamespaceAgent(kubeClient, &mapper), "a retry is safe")

	// assert another control plane's agent is left
	kubeClient = seed("blue")
	require.NoError(t, cpi.RemoveRuntimeNamespaceAgent(kubeClient, &mapper))
	_, err = kubeClient.Resource(deployments).Namespace(RuntimeNamespace).Get(context.Background(), ThreeportAgentDeployName, metav1.GetOptions{})
	assert.NoError(t, err)

	// assert an installer whose agent still goes in threeport-runtime removes nothing
	kubeClient = seed("green")
	inRuntime := controlPlaneTestInstaller("green")
	inRuntime.Opts.Namespace = RuntimeNamespace
	require.NoError(t, inRuntime.RemoveRuntimeNamespaceAgent(kubeClient, &mapper))
	_, err = kubeClient.Resource(deployments).Namespace(RuntimeNamespace).Get(context.Background(), ThreeportAgentDeployName, metav1.GetOptions{})
	assert.NoError(t, err)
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
