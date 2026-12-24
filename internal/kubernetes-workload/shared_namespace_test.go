package kubernetesworkload

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	kubeerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	kubetesting "k8s.io/client-go/testing"

	"github.com/threeport/threeport/internal/agent"
	workload_util "github.com/threeport/threeport/internal/kubernetes-workload/util"
	agentapi "github.com/threeport/threeport/pkg/agent/api/v1alpha1"
	api "github.com/threeport/threeport/pkg/api/v0"
	controller "github.com/threeport/threeport/pkg/controller/v0"
	tp_errors "github.com/threeport/threeport/pkg/errors/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const (
	sharedNamespaceName = "shared"

	// sharedNamespaceManifest is a namespace as a workload stores it
	sharedNamespaceManifest = `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"shared"}}`

	// sharedRuntimeID is the kubernetes runtime every fixture instance runs in
	sharedRuntimeID uint = 1
)

// sharedNamespaceFixture is a namespace owner, an instance that joined its
// namespace, and an instance with a namespace of its own.
type sharedNamespaceFixture struct {
	api                      *fakeThreeportAPI
	reconciler               *controller.Reconciler
	owner, joined, unrelated *api.KubernetesWorkloadInstance
}

// newSharedNamespaceFixture stores the three instances with no resources.
func newSharedNamespaceFixture(t *testing.T) *sharedNamespaceFixture {
	t.Helper()

	// serve the instances from a fake Threeport API
	threeportAPI := newFakeThreeportAPI()
	server := httptest.NewServer(threeportAPI)
	t.Cleanup(server.Close)
	addInstance := func(name string, ownerID *uint) *api.KubernetesWorkloadInstance {
		instance := &api.KubernetesWorkloadInstance{
			Common:                                api.Common{ID: threeportAPI.id()},
			Instance:                              api.Instance{Name: util.Ptr(name)},
			Reconciliation:                        api.Reconciliation{Reconciled: util.Ptr(false)},
			KubernetesRuntimeInstanceID:           util.Ptr(sharedRuntimeID),
			KubernetesWorkloadDefinitionID:        threeportAPI.id(),
			NamespaceKubernetesWorkloadInstanceID: ownerID,
		}
		threeportAPI.instances[*instance.ID] = instance
		return instance
	}
	owner := addInstance("owner", nil)

	return &sharedNamespaceFixture{
		api: threeportAPI,
		reconciler: &controller.Reconciler{
			APIClient: &http.Client{},
			APIServer: strings.TrimPrefix(server.URL, "http://"),
		},
		owner:     owner,
		joined:    addInstance("joined", owner.ID),
		unrelated: addInstance("unrelated", nil),
	}
}

// addResource stores a resource instance for a workload instance.
func (f *sharedNamespaceFixture) addResource(
	instance *api.KubernetesWorkloadInstance,
	manifest string,
) api.KubernetesWorkloadResourceInstance {
	resourceInstance := &api.KubernetesWorkloadResourceInstance{
		Common:                       api.Common{ID: f.api.id()},
		JSONDefinition:               util.Ptr(datatypes.JSON(manifest)),
		KubernetesWorkloadInstanceID: instance.ID,
	}
	f.api.wris[*resourceInstance.ID] = resourceInstance

	return *resourceInstance
}

// sharedConfigMap returns a config map in the shared namespace, labelled for
// a workload instance unless the ID is zero.
func sharedConfigMap(name string, instanceID uint) *unstructured.Unstructured {
	object := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]interface{}{"name": name, "namespace": sharedNamespaceName},
	}}
	if instanceID != 0 {
		object.SetLabels(map[string]string{agent.KubernetesWorkloadInstanceLabelKey: fmt.Sprint(instanceID)})
	}

	return object
}

// addHelmWorkloadInstance stores a helm workload instance released into the
// shared namespace.
func (f *sharedNamespaceFixture) addHelmWorkloadInstance(name string) *api.HelmWorkloadInstance {
	helmWorkloadInstance := &api.HelmWorkloadInstance{
		Common:                      api.Common{ID: f.api.id()},
		Instance:                    api.Instance{Name: util.Ptr(name)},
		KubernetesRuntimeInstanceID: util.Ptr(sharedRuntimeID),
		ReleaseNamespace:            util.Ptr(sharedNamespaceName),
	}
	f.api.helms[*helmWorkloadInstance.ID] = helmWorkloadInstance

	return helmWorkloadInstance
}

// fakeCluster returns a cluster that holds the objects and serves config maps
// and namespaces.
func fakeCluster(objects ...runtime.Object) (*fakedynamic.FakeDynamicClient, meta.RESTMapper) {
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: workload_util.NamespaceKind}, meta.RESTScopeRoot)

	// serve helm's release records too
	return fakedynamic.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{{Version: "v1", Resource: "secrets"}: "SecretList"},
		objects...,
	), mapper
}

// TestSharedNamespace covers where an instance finds the namespace it joins.
func TestSharedNamespace(t *testing.T) {
	t.Run("an instance that names no owner shares nothing", func(t *testing.T) {
		fixture := newSharedNamespaceFixture(t)
		namespace, err := workload_util.GetSharedNamespace(fixture.reconciler, fixture.owner.NamespaceKubernetesWorkloadInstanceID)
		require.NoError(t, err)
		require.Empty(t, namespace)
	})

	t.Run("an owner that has not deployed is waited for", func(t *testing.T) {
		fixture := newSharedNamespaceFixture(t)
		_, err := workload_util.GetSharedNamespace(fixture.reconciler, fixture.joined.NamespaceKubernetesWorkloadInstanceID)
		require.ErrorIs(t, err, workload_util.ErrNamespaceOwnerNotReady)
	})

	t.Run("the namespace the owner deployed is returned", func(t *testing.T) {
		fixture := newSharedNamespaceFixture(t)
		fixture.addResource(fixture.owner, sharedNamespaceManifest)
		namespace, err := workload_util.GetSharedNamespace(fixture.reconciler, fixture.joined.NamespaceKubernetesWorkloadInstanceID)
		require.NoError(t, err)
		require.Equal(t, sharedNamespaceName, namespace)
	})

	t.Run("a deployed owner with no namespace is an error the user sees", func(t *testing.T) {
		fixture := newSharedNamespaceFixture(t)
		fixture.owner.Reconciled = util.Ptr(true)
		_, err := workload_util.GetSharedNamespace(fixture.reconciler, fixture.joined.NamespaceKubernetesWorkloadInstanceID)
		var withEvent *tp_errors.ErrWithEvent
		require.ErrorAs(t, err, &withEvent)
		require.False(t, errors.Is(err, workload_util.ErrNamespaceOwnerNotReady))
	})
}

// TestCheckKubernetesWorkloadResourceInstanceCollision covers which live objects stop an instance's deploy.
func TestCheckKubernetesWorkloadResourceInstanceCollision(t *testing.T) {
	tests := []struct {
		name      string
		holder    func(f *sharedNamespaceFixture) uint
		absent    bool
		refusedBy string
	}{
		{name: "no live object", absent: true},
		{name: "an object with no workload label", holder: func(*sharedNamespaceFixture) uint { return 0 }, refusedBy: "something other than Threeport"},
		{name: "its own object", holder: func(f *sharedNamespaceFixture) uint { return *f.joined.ID }},
		{name: "an object of an instance that is gone", holder: func(*sharedNamespaceFixture) uint { return 999 }},
		{name: "an object of the namespace owner", holder: func(f *sharedNamespaceFixture) uint { return *f.owner.ID }, refusedBy: "kubernetes workload instance owner"},
		{name: "an object of an instance that uses the same namespace name", holder: func(f *sharedNamespaceFixture) uint { return *f.unrelated.ID }, refusedBy: "kubernetes workload instance unrelated"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// put the live object in the cluster
			fixture := newSharedNamespaceFixture(t)
			var objects []runtime.Object
			if !tt.absent {
				objects = append(objects, sharedConfigMap("app", tt.holder(fixture)))
			}
			kubeClient, mapper := fakeCluster(objects...)

			// the instance that joined deploys an object of the same name
			err := checkKubernetesWorkloadResourceInstanceCollision(
				fixture.reconciler,
				fixture.joined,
				sharedConfigMap("app", *fixture.joined.ID),
				kubeClient,
				mapper,
			)
			if tt.refusedBy == "" {
				require.NoError(t, err)
				return
			}

			// a refusal names the object and what deployed it
			require.ErrorContains(t, err, "ConfigMap/shared/app is already deployed by "+tt.refusedBy)
		})
	}
}

// TestCheckKubernetesWorkloadResourceInstanceCollision_AdoptsAnUnlabelledObject
// covers an instance with its own namespace, which can take over an object that
// threeport did not deploy.
func TestCheckKubernetesWorkloadResourceInstanceCollision_AdoptsAnUnlabelledObject(t *testing.T) {
	// put an object with no workload label in the cluster
	fixture := newSharedNamespaceFixture(t)
	kubeClient, mapper := fakeCluster(sharedConfigMap("app", 0))

	// the namespace owner deploys an object of the same name
	require.NoError(t, checkKubernetesWorkloadResourceInstanceCollision(
		fixture.reconciler,
		fixture.owner,
		sharedConfigMap("app", *fixture.owner.ID),
		kubeClient,
		mapper,
	))
}

// TestCheckKubernetesWorkloadResourceInstanceCollision_WithAClusterScopedObject
// covers an object outside any namespace that a kubernetes workload deployed.
func TestCheckKubernetesWorkloadResourceInstanceCollision_WithAClusterScopedObject(t *testing.T) {
	// label a live object for the namespace owner
	fixture := newSharedNamespaceFixture(t)
	live := &unstructured.Unstructured{}
	live.SetAPIVersion("rbac.authorization.k8s.io/v1")
	live.SetKind("ClusterRole")
	live.SetName("app")
	live.SetLabels(map[string]string{
		agent.KubernetesWorkloadInstanceLabelKey: fmt.Sprint(*fixture.owner.ID),
	})
	check := func(kubernetesWorkloadInstance *api.KubernetesWorkloadInstance) error {
		return checkKubernetesWorkloadResourceInstanceCollisionWithLiveObject(
			fixture.reconciler,
			kubernetesWorkloadInstance,
			live,
		)
	}

	// only an instance that joined the owner's namespace is refused
	require.ErrorContains(t, check(fixture.joined), "kubernetes workload instance owner")
	require.NoError(t, check(fixture.unrelated))
}

// TestCheckKubernetesWorkloadResourceInstanceCollision_WithAHelmWorkload covers
// live objects that a helm workload deployed.
func TestCheckKubernetesWorkloadResourceInstanceCollision_WithAHelmWorkload(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(f *sharedNamespaceFixture, helmWorkloadInstance *api.HelmWorkloadInstance)
		refused bool
	}{
		{
			name:    "a release in the same namespace",
			prepare: func(*sharedNamespaceFixture, *api.HelmWorkloadInstance) {},
			refused: true,
		},
		{
			name: "a release still being installed into the namespace it joined",
			prepare: func(f *sharedNamespaceFixture, helmWorkloadInstance *api.HelmWorkloadInstance) {
				f.addResource(f.owner, sharedNamespaceManifest)
				helmWorkloadInstance.ReleaseNamespace = nil
				helmWorkloadInstance.NamespaceKubernetesWorkloadInstanceID = f.owner.ID
			},
			refused: true,
		},
		{
			name: "a release that is gone",
			prepare: func(f *sharedNamespaceFixture, helmWorkloadInstance *api.HelmWorkloadInstance) {
				delete(f.api.helms, *helmWorkloadInstance.ID)
			},
		},
		{
			name: "a release in another namespace",
			prepare: func(_ *sharedNamespaceFixture, helmWorkloadInstance *api.HelmWorkloadInstance) {
				helmWorkloadInstance.ReleaseNamespace = util.Ptr("other")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// put the helm workload's object in the cluster
			fixture := newSharedNamespaceFixture(t)
			helmWorkloadInstance := fixture.addHelmWorkloadInstance("chart")
			tt.prepare(fixture, helmWorkloadInstance)
			live := sharedConfigMap("app", 0)
			live.SetLabels(map[string]string{
				agent.HelmWorkloadInstanceLabelKey: fmt.Sprint(*helmWorkloadInstance.ID),
			})
			kubeClient, mapper := fakeCluster(live)

			// a kubernetes workload deploys an object of the same name
			err := checkKubernetesWorkloadResourceInstanceCollision(
				fixture.reconciler,
				fixture.unrelated,
				sharedConfigMap("app", *fixture.unrelated.ID),
				kubeClient,
				mapper,
			)
			if !tt.refused {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "ConfigMap/shared/app is already deployed by helm workload instance chart")
		})
	}
}

// TestCheckKubernetesWorkloadResourceInstanceCollision_WithAClusterScopedHelmObject
// covers an object outside any namespace that a helm workload deployed.
func TestCheckKubernetesWorkloadResourceInstanceCollision_WithAClusterScopedHelmObject(t *testing.T) {
	// label a live object for a helm workload released into the namespace
	fixture := newSharedNamespaceFixture(t)
	helmWorkloadInstance := fixture.addHelmWorkloadInstance("chart")
	live := &unstructured.Unstructured{}
	live.SetAPIVersion("rbac.authorization.k8s.io/v1")
	live.SetKind("ClusterRole")
	live.SetName("app")
	live.SetLabels(map[string]string{
		agent.HelmWorkloadInstanceLabelKey: fmt.Sprint(*helmWorkloadInstance.ID),
	})
	check := func(kubernetesWorkloadInstance *api.KubernetesWorkloadInstance) error {
		return checkKubernetesWorkloadResourceInstanceCollisionWithLiveObject(
			fixture.reconciler,
			kubernetesWorkloadInstance,
			live,
		)
	}

	// a helm workload that joined no namespace has no peers
	require.NoError(t, check(fixture.owner))

	// workloads that share the owner's namespace keep each other's objects
	helmWorkloadInstance.NamespaceKubernetesWorkloadInstanceID = fixture.owner.ID
	require.ErrorContains(t, check(fixture.owner), "helm workload instance chart")
	require.ErrorContains(t, check(fixture.joined), "helm workload instance chart")
	require.NoError(t, check(fixture.unrelated))
}

// TestCheckKubernetesWorkloadResourceInstanceCollisionWithLiveObject_KeepsAnObjectCreatedDuringAnUpdate covers an object another kubernetes workload instance creates after an update found none.
func TestCheckKubernetesWorkloadResourceInstanceCollisionWithLiveObject_KeepsAnObjectCreatedDuringAnUpdate(t *testing.T) {
	// the owner's object appears right before the first create
	fixture := newSharedNamespaceFixture(t)
	kubeClient, mapper := fakeCluster()
	ownerObject := sharedConfigMap("app", *fixture.owner.ID)
	configMaps := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	kubeClient.PrependReactor("create", "configmaps", func(kubetesting.Action) (bool, runtime.Object, error) {
		return false, nil, kubeClient.Tracker().Create(configMaps, ownerObject, sharedNamespaceName)
	})

	// the instance that joined applies an object of the same name
	_, err := kube.CreateOrUpdateResourceIf(
		sharedConfigMap("app", *fixture.joined.ID),
		kubeClient,
		mapper,
		func(live *unstructured.Unstructured) error {
			return checkKubernetesWorkloadResourceInstanceCollisionWithLiveObject(fixture.reconciler, fixture.joined, live)
		},
	)
	require.ErrorContains(t, err, "is already deployed by kubernetes workload instance owner")

	// the object is still the owner's
	live, err := kubeClient.
		Resource(configMaps).
		Namespace(sharedNamespaceName).
		Get(context.Background(), "app", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, ownerObject.GetLabels(), live.GetLabels())
}

// TestDeleteResourceInstances_DeletesLastCreatedFirst covers the order of a
// workload's deletion, and that both records of each resource go.
func TestDeleteResourceInstances_DeletesLastCreatedFirst(t *testing.T) {
	// deploy three config maps in order
	fixture := newSharedNamespaceFixture(t)
	var objects []runtime.Object
	var resourceInstances []api.KubernetesWorkloadResourceInstance
	for _, name := range []string{"first", "second", "third"} {
		object := sharedConfigMap(name, *fixture.joined.ID)
		objects = append(objects, object)
		manifest, err := object.MarshalJSON()
		require.NoError(t, err)
		resourceInstances = append(resourceInstances, fixture.addResource(fixture.joined, string(manifest)))
	}
	kubeClient, mapper := fakeCluster(objects...)

	// delete them all
	log := logr.Discard()
	require.NoError(t, deleteResourceInstances(
		fixture.reconciler, fixture.joined, resourceInstances, kubeClient, mapper, &log,
	))

	// the cluster saw the deletes in reverse
	var deleted []string
	for _, action := range kubeClient.Actions() {
		if deletion, ok := action.(interface{ GetName() string }); ok && action.GetVerb() == "delete" {
			deleted = append(deleted, deletion.GetName())
		}
	}
	require.Equal(t, []string{"third", "second", "first"}, deleted)

	// the Threeport API holds none of them
	require.Empty(t, fixture.api.wris)
}

// TestDeleteResourceInstances_LeavesAPeersObject covers an instance that
// recorded a resource it was then refused.
func TestDeleteResourceInstances_LeavesAPeersObject(t *testing.T) {
	// the live object belongs to the namespace owner
	fixture := newSharedNamespaceFixture(t)
	manifest, err := sharedConfigMap("app", 0).MarshalJSON()
	require.NoError(t, err)
	resourceInstance := fixture.addResource(fixture.joined, string(manifest))
	kubeClient, mapper := fakeCluster(sharedConfigMap("app", *fixture.owner.ID))

	// delete the instance that joined
	log := logr.Discard()
	require.NoError(t, deleteResourceInstances(
		fixture.reconciler,
		fixture.joined,
		[]api.KubernetesWorkloadResourceInstance{resourceInstance},
		kubeClient,
		mapper,
		&log,
	))

	// the owner's object stays and the record of it goes
	_, err = kubeClient.
		Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).
		Namespace(sharedNamespaceName).
		Get(context.Background(), "app", metav1.GetOptions{})
	require.NoError(t, err)
	require.Empty(t, fixture.api.wris)
}

// TestDeleteResourceInstances_LeavesAnUnlabelledObject covers an instance that
// joined a namespace and recorded an object threeport did not deploy.
func TestDeleteResourceInstances_LeavesAnUnlabelledObject(t *testing.T) {
	// the live object has no workload label
	fixture := newSharedNamespaceFixture(t)
	manifest, err := sharedConfigMap("app", 0).MarshalJSON()
	require.NoError(t, err)
	resourceInstance := fixture.addResource(fixture.joined, string(manifest))
	kubeClient, mapper := fakeCluster(sharedConfigMap("app", 0))

	// delete the instance that joined
	log := logr.Discard()
	require.NoError(t, deleteResourceInstances(
		fixture.reconciler,
		fixture.joined,
		[]api.KubernetesWorkloadResourceInstance{resourceInstance},
		kubeClient,
		mapper,
		&log,
	))

	// the object stays
	_, err = kubeClient.
		Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).
		Namespace(sharedNamespaceName).
		Get(context.Background(), "app", metav1.GetOptions{})
	require.NoError(t, err)
}

// TestDeleteResourceInstances_KeepsANamespaceInUse covers which other workloads
// keep the namespace that a deleted workload's manifests declare.
func TestDeleteResourceInstances_KeepsANamespaceInUse(t *testing.T) {
	now := util.Ptr(time.Now())
	releaseRecord := func(helmWorkloadInstance *api.HelmWorkloadInstance) runtime.Object {
		object := &unstructured.Unstructured{}
		object.SetAPIVersion("v1")
		object.SetKind("Secret")
		object.SetNamespace(sharedNamespaceName)
		object.SetName("sh.helm.release.v1.chart-release.v1")
		object.SetLabels(map[string]string{
			"owner": "helm",
			"name":  workload_util.HelmReleaseName(helmWorkloadInstance),
		})
		return object
	}

	tests := []struct {
		name    string
		prepare func(f *sharedNamespaceFixture) []runtime.Object
		kept    bool
	}{
		{
			name:    "no other workload",
			prepare: func(*sharedNamespaceFixture) []runtime.Object { return nil },
		},
		{
			name: "a helm workload released into it",
			prepare: func(f *sharedNamespaceFixture) []runtime.Object {
				f.addHelmWorkloadInstance("chart")
				return nil
			},
			kept: true,
		},
		{
			name: "a helm workload released into another namespace",
			prepare: func(f *sharedNamespaceFixture) []runtime.Object {
				f.addHelmWorkloadInstance("chart").ReleaseNamespace = util.Ptr("other")
				return nil
			},
		},
		{
			name: "a helm workload in another runtime",
			prepare: func(f *sharedNamespaceFixture) []runtime.Object {
				f.addHelmWorkloadInstance("chart").KubernetesRuntimeInstanceID = util.Ptr(uint(2))
				return nil
			},
		},
		{
			name: "a helm workload deleted before its release is uninstalled",
			prepare: func(f *sharedNamespaceFixture) []runtime.Object {
				helmWorkloadInstance := f.addHelmWorkloadInstance("chart")
				helmWorkloadInstance.DeletionScheduled = now
				return []runtime.Object{releaseRecord(helmWorkloadInstance)}
			},
			kept: true,
		},
		{
			name: "a helm workload that is uninstalled",
			prepare: func(f *sharedNamespaceFixture) []runtime.Object {
				helmWorkloadInstance := f.addHelmWorkloadInstance("chart")
				helmWorkloadInstance.DeletionScheduled = now
				return nil
			},
		},
		{
			name: "a kubernetes workload that declares it",
			prepare: func(f *sharedNamespaceFixture) []runtime.Object {
				f.addResource(f.unrelated, sharedNamespaceManifest)
				return nil
			},
			kept: true,
		},
		{
			name: "a kubernetes workload that has not deployed what it declares",
			prepare: func(f *sharedNamespaceFixture) []runtime.Object {
				id := f.api.id()
				f.api.wrds[*id] = &api.KubernetesWorkloadResourceDefinition{
					Common:                         api.Common{ID: id},
					JSONDefinition:                 util.Ptr(datatypes.JSON(sharedNamespaceManifest)),
					KubernetesWorkloadDefinitionID: f.unrelated.KubernetesWorkloadDefinitionID,
				}
				return nil
			},
			kept: true,
		},
		{
			name: "a kubernetes workload that is being deleted too",
			prepare: func(f *sharedNamespaceFixture) []runtime.Object {
				f.addResource(f.unrelated, sharedNamespaceManifest)
				f.unrelated.DeletionScheduled = now
				return nil
			},
		},
		{
			name: "a kubernetes workload in another runtime",
			prepare: func(f *sharedNamespaceFixture) []runtime.Object {
				f.addResource(f.unrelated, sharedNamespaceManifest)
				f.unrelated.KubernetesRuntimeInstanceID = util.Ptr(uint(2))
				return nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// deploy the namespace, then add the other workload
			fixture := newSharedNamespaceFixture(t)
			resourceInstance := fixture.addResource(fixture.owner, sharedNamespaceManifest)
			namespace := &unstructured.Unstructured{}
			require.NoError(t, namespace.UnmarshalJSON([]byte(sharedNamespaceManifest)))
			kubeClient, mapper := fakeCluster(append(tt.prepare(fixture), namespace)...)

			// delete the workload that declares the namespace
			log := logr.Discard()
			require.NoError(t, deleteResourceInstances(
				fixture.reconciler,
				fixture.owner,
				[]api.KubernetesWorkloadResourceInstance{resourceInstance},
				kubeClient,
				mapper,
				&log,
			))

			// the namespace stays only while something else uses it
			_, err := kubeClient.
				Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).
				Get(context.Background(), sharedNamespaceName, metav1.GetOptions{})
			if tt.kept {
				require.NoError(t, err)
			} else {
				require.True(t, kubeerr.IsNotFound(err))
			}

			// the record of it goes either way
			require.NotContains(t, fixture.api.wris, *resourceInstance.ID)
		})
	}
}

// configMapResourceInstances returns unsaved resource instances for config maps
// a workload instance is about to create.
func configMapResourceInstances(
	t *testing.T,
	instance *api.KubernetesWorkloadInstance,
	names ...string,
) []api.KubernetesWorkloadResourceInstance {
	t.Helper()

	// build one resource instance per name
	var resourceInstances []api.KubernetesWorkloadResourceInstance
	for _, name := range names {
		manifest, err := sharedConfigMap(name, 0).MarshalJSON()
		require.NoError(t, err)
		resourceInstances = append(resourceInstances, api.KubernetesWorkloadResourceInstance{
			JSONDefinition:               util.Ptr(datatypes.JSON(manifest)),
			KubernetesWorkloadInstanceID: instance.ID,
		})
	}

	return resourceInstances
}

// TestCreateResourceInstances_ChecksTheNamespaceOwner covers a namespace owner
// that declares an object the instance that joined it created first: nothing is
// recorded, so a retry records nothing twice.
func TestCreateResourceInstances_ChecksTheNamespaceOwner(t *testing.T) {
	// the second object belongs to the instance that joined
	fixture := newSharedNamespaceFixture(t)
	kubeClient, mapper := fakeCluster(sharedConfigMap("second", *fixture.joined.ID))

	// the owner is refused before it creates the first
	log := logr.Discard()
	_, err := createResourceInstances(
		fixture.reconciler,
		fixture.owner,
		&api.KubernetesWorkloadDefinition{Definition: api.Definition{Name: util.Ptr("owner")}},
		configMapResourceInstances(t, fixture.owner, "first", "second"),
		kubeClient,
		mapper,
		&log,
	)
	require.ErrorContains(t, err, "is already deployed by kubernetes workload instance joined")
	require.Empty(t, fixture.api.wris)
}

// TestCreateResourceInstances_RetryRecordsEachResourceOnce covers a create that
// fails after it recorded a resource and is tried again.
func TestCreateResourceInstances_RetryRecordsEachResourceOnce(t *testing.T) {
	// fail the first create of the second object
	fixture := newSharedNamespaceFixture(t)
	kubeClient, mapper := fakeCluster()
	failed := false
	kubeClient.PrependReactor("create", "configmaps", func(action kubetesting.Action) (bool, runtime.Object, error) {
		object := action.(kubetesting.CreateAction).GetObject().(*unstructured.Unstructured)
		if object.GetName() == "second" && !failed {
			failed = true
			return true, nil, errors.New("create refused")
		}
		return false, nil, nil
	})

	// deploy, then retry
	log := logr.Discard()
	create := func() ([]agentapi.KubernetesWorkloadResourceInstance, error) {
		return createResourceInstances(
			fixture.reconciler,
			fixture.owner,
			&api.KubernetesWorkloadDefinition{Definition: api.Definition{Name: util.Ptr("owner")}},
			configMapResourceInstances(t, fixture.owner, "first", "second"),
			kubeClient,
			mapper,
			&log,
		)
	}
	_, err := create()
	require.ErrorContains(t, err, "create refused")
	require.Len(t, fixture.api.wris, 1)
	agentResourceInstances, err := create()
	require.NoError(t, err)

	// each resource has one record, and the agent watches both
	require.Len(t, fixture.api.wris, 2)
	require.Len(t, agentResourceInstances, 2)
	for _, agentResourceInstance := range agentResourceInstances {
		require.Contains(t, fixture.api.wris, agentResourceInstance.ThreeportID)
	}
}

// TestDefinitionUpdate_PlacesNewResourcesInTheSharedNamespace covers a
// resource added to the definition of an instance that shares a namespace.
func TestDefinitionUpdate_PlacesNewResourcesInTheSharedNamespace(t *testing.T) {
	// the plain instance joins a namespace another instance owns
	fixture := newDefinitionUpdateFixture(t, yamlDocument(webService))
	owner := &api.KubernetesWorkloadInstance{
		Common:                         api.Common{ID: fixture.api.id()},
		Instance:                       api.Instance{Name: util.Ptr("owner")},
		KubernetesWorkloadDefinitionID: util.Ptr(uint(99)),
	}
	fixture.api.instances[*owner.ID] = owner
	namespaceID := fixture.api.id()
	fixture.api.wris[*namespaceID] = &api.KubernetesWorkloadResourceInstance{
		Common:                       api.Common{ID: namespaceID},
		JSONDefinition:               util.Ptr(datatypes.JSON(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"shared"}}`)),
		KubernetesWorkloadInstanceID: owner.ID,
	}
	fixture.api.instances[fixture.plain].NamespaceKubernetesWorkloadInstanceID = owner.ID

	// store its resources the way a deploy into that namespace does
	for id, resourceInstance := range fixture.api.wris {
		if *resourceInstance.KubernetesWorkloadInstanceID == fixture.plain {
			delete(fixture.api.wris, id)
		}
	}
	serviceID := fixture.api.id()
	fixture.api.wris[*serviceID] = &api.KubernetesWorkloadResourceInstance{
		Common:                       api.Common{ID: serviceID},
		JSONDefinition:               util.Ptr(datatypes.JSON(`{"apiVersion":"v1","kind":"Service","metadata":{"name":"web","namespace":"shared"}}`)),
		KubernetesWorkloadInstanceID: util.Ptr(fixture.plain),
		Reconciled:                   util.Ptr(true),
	}

	// add a config map to the definition
	require.NoError(t, fixture.update(yamlDocument(webService, webConfigMap)))

	// it lands in the shared namespace, and no namespace is recorded
	var keys []string
	for key := range fixture.resources(t, fixture.plain) {
		keys = append(keys, key)
	}
	require.ElementsMatch(t, []string{"/Service/shared/web", "/ConfigMap/shared/web"}, keys)
}

// TestProposedWorkloadObjects_UsesTheSharedNamespace covers a diff for an
// instance that shares a namespace.
func TestProposedWorkloadObjects_UsesTheSharedNamespace(t *testing.T) {
	// compare a document for an instance that joined a namespace
	document := configMapDocument
	objects, err := proposedWorkloadObjects(
		&document,
		diffInstance(),
		diffDefinition(),
		nil,
		sharedNamespaceName,
		func(string) (bool, error) { return true, nil },
	)
	require.NoError(t, err)

	// the diff proposes no namespace
	require.Len(t, objects, 1)
	require.Equal(t, sharedNamespaceName, objects[0].GetNamespace())
}

// TestDefinitionUpdate_NamesTheInstanceItCannotPlace covers an update that an
// instance sharing a namespace can't take: the event is recorded on the
// definition, so its text has to say which instance failed.
func TestDefinitionUpdate_NamesTheInstanceItCannotPlace(t *testing.T) {
	// the plain instance joins an owner that has no namespace
	fixture := newDefinitionUpdateFixture(t, yamlDocument(webService))
	owner := &api.KubernetesWorkloadInstance{
		Common:                         api.Common{ID: fixture.api.id()},
		Instance:                       api.Instance{Name: util.Ptr("owner")},
		Reconciliation:                 api.Reconciliation{Reconciled: util.Ptr(true)},
		KubernetesWorkloadDefinitionID: util.Ptr(uint(99)),
	}
	fixture.api.instances[*owner.ID] = owner
	plain := fixture.api.instances[fixture.plain]
	plain.NamespaceKubernetesWorkloadInstanceID = owner.ID

	// both the error and its event name the instance
	err := fixture.update(yamlDocument(webService, webConfigMap))
	var withEvent *tp_errors.ErrWithEvent
	require.ErrorAs(t, err, &withEvent)
	require.Contains(t, withEvent.Message, *plain.Name)
	require.Contains(t, *withEvent.Event.Note, *plain.Name)
}
