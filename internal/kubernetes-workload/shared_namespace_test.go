package kubernetesworkload

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	kubetesting "k8s.io/client-go/testing"

	"github.com/threeport/threeport/internal/agent"
	api "github.com/threeport/threeport/pkg/api/v0"
	controller "github.com/threeport/threeport/pkg/controller/v0"
	tp_errors "github.com/threeport/threeport/pkg/errors/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const sharedNamespaceName = "shared"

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

// fakeCluster returns a cluster that holds the objects and serves config maps.
func fakeCluster(objects ...runtime.Object) (*fakedynamic.FakeDynamicClient, meta.RESTMapper) {
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)

	return fakedynamic.NewSimpleDynamicClient(runtime.NewScheme(), objects...), mapper
}

// TestSharedNamespace covers where an instance finds the namespace it joins.
func TestSharedNamespace(t *testing.T) {
	const namespaceManifest = `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"shared"}}`

	t.Run("an instance that names no owner shares nothing", func(t *testing.T) {
		fixture := newSharedNamespaceFixture(t)
		namespace, err := sharedNamespace(fixture.reconciler, fixture.owner)
		require.NoError(t, err)
		require.Empty(t, namespace)
	})

	t.Run("an owner that has not deployed is waited for", func(t *testing.T) {
		fixture := newSharedNamespaceFixture(t)
		_, err := sharedNamespace(fixture.reconciler, fixture.joined)
		require.ErrorIs(t, err, errNamespaceOwnerNotReady)
	})

	t.Run("the namespace the owner deployed is returned", func(t *testing.T) {
		fixture := newSharedNamespaceFixture(t)
		fixture.addResource(fixture.owner, namespaceManifest)
		namespace, err := sharedNamespace(fixture.reconciler, fixture.joined)
		require.NoError(t, err)
		require.Equal(t, sharedNamespaceName, namespace)
	})

	t.Run("a deployed owner with no namespace is an error the user sees", func(t *testing.T) {
		fixture := newSharedNamespaceFixture(t)
		fixture.owner.Reconciled = util.Ptr(true)
		_, err := sharedNamespace(fixture.reconciler, fixture.joined)
		var withEvent *tp_errors.ErrWithEvent
		require.ErrorAs(t, err, &withEvent)
		require.False(t, errors.Is(err, errNamespaceOwnerNotReady))
	})
}

// TestCheckKubernetesWorkloadResourceInstanceCollision covers which live objects stop an instance's deploy.
func TestCheckKubernetesWorkloadResourceInstanceCollision(t *testing.T) {
	tests := []struct {
		name    string
		holder  func(f *sharedNamespaceFixture) uint
		absent  bool
		refused bool
	}{
		{name: "no live object", absent: true},
		{name: "an object with no workload label", holder: func(*sharedNamespaceFixture) uint { return 0 }},
		{name: "its own object", holder: func(f *sharedNamespaceFixture) uint { return *f.joined.ID }},
		{name: "an object of an instance that is gone", holder: func(*sharedNamespaceFixture) uint { return 999 }},
		{name: "an object of an instance that shares no namespace", holder: func(f *sharedNamespaceFixture) uint { return *f.unrelated.ID }},
		{name: "an object of the namespace owner", holder: func(f *sharedNamespaceFixture) uint { return *f.owner.ID }, refused: true},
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
			if !tt.refused {
				require.NoError(t, err)
				return
			}

			// a refusal names the object and the instance that holds it
			require.ErrorContains(t, err, "ConfigMap/shared/app is already deployed by kubernetes workload instance owner")
		})
	}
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
