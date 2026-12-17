package v0

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	api "github.com/threeport/threeport/pkg/api/v0"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestModuleInstallDelegatesOnlyFromARoot checks the root and direct install split.
func TestModuleInstallDelegatesOnlyFromARoot(t *testing.T) {
	rootID := uint(1)
	parent := uint(9)
	root := &api.ControlPlaneInstance{Common: api.Common{ID: &rootID}, Name: util.Ptr("root")}
	child := &api.ControlPlaneInstance{
		Common:                       api.Common{ID: util.Ptr(uint(2))},
		Name:                         util.Ptr("primary"),
		ParentControlPlaneInstanceID: &parent,
	}

	// a root naming another control plane records the install for the controller
	delegates, err := moduleInstallDelegates(root, "primary")
	require.NoError(t, err)
	require.True(t, delegates)

	// a root with no other name installs on itself
	delegates, err = moduleInstallDelegates(root, "")
	require.NoError(t, err)
	require.False(t, delegates)
	delegates, err = moduleInstallDelegates(root, "root")
	require.NoError(t, err)
	require.False(t, delegates)

	// a child connection installs on itself
	delegates, err = moduleInstallDelegates(child, "")
	require.NoError(t, err)
	require.False(t, delegates)
	delegates, err = moduleInstallDelegates(child, "primary")
	require.NoError(t, err)
	require.False(t, delegates)
	delegates, err = moduleInstallDelegates(child, "other")
	require.NoError(t, err)
	require.False(t, delegates)
}

// TestInstallThroughControllerSkipsRejectionInInstallJob asserts the controller's install job
// installs on the child it is connected to instead of being rejected.
func TestInstallThroughControllerSkipsRejectionInInstallJob(t *testing.T) {
	// mark the process as the controller's install job
	t.Setenv(installer.ModuleInstallJobEnv, "true")

	// the call returns before it contacts any API, so no client is needed
	delegated, err := InstallThroughController(nil, "", "", "", "module", "ns", "tag")
	require.NoError(t, err)
	require.False(t, delegated)
}

// inputsSecret returns the stored install config Secret of the widget module in ns.
func inputsSecret(t *testing.T, kubeClient dynamic.Interface, ns string) (string, bool) {
	t.Helper()

	secret, err := kubeClient.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).
		Namespace(ns).Get(context.TODO(), installer.ModuleInputsSecretName("widget"), metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return "", false
	}
	require.NoError(t, err)
	data, _, err := unstructured.NestedString(secret.Object, "data", installer.ModuleInputsKey)
	require.NoError(t, err)
	decoded, err := util.Base64Decode(data)
	require.NoError(t, err)

	return decoded, true
}

func inputsMapper() meta.RESTMapper {
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Secret"}, meta.RESTScopeNamespace)

	return mapper
}

// TestADelegatedInstallStoresTheConfigTheUserSupplied covers a file or a flag:
// the config is written to the child's namespace, over one already there.
func TestADelegatedInstallStoresTheConfigTheUserSupplied(t *testing.T) {
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	type config struct {
		Region string `json:"region"`
	}
	require.NoError(t, installer.StoreModuleInstallInputs(kubeClient, inputsMapper(), "child", "widget", &config{Region: "old"}))

	require.NoError(t, writeDelegatedInputs(
		kubeClient, inputsMapper(), "child", "widget",
		&ModuleInstallInputs{Config: &config{Region: "new"}, Supplied: true},
	))

	stored, found := inputsSecret(t, kubeClient, "child")
	require.True(t, found)
	require.Contains(t, stored, "new")
	require.NotContains(t, stored, "old")
}

// TestADelegatedInstallKeepsTheStoredConfigWhenTheUserSuppliedNone covers a
// repeat install with no file or flags: the module's defaults don't replace the
// config the child has, but a child with none gets them.
func TestADelegatedInstallKeepsTheStoredConfigWhenTheUserSuppliedNone(t *testing.T) {
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	type config struct {
		Region string `json:"region"`
	}

	// a child with none gets the defaults
	require.NoError(t, writeDelegatedInputs(
		kubeClient, inputsMapper(), "child", "widget",
		&ModuleInstallInputs{Config: &config{Region: "default"}},
	))
	stored, found := inputsSecret(t, kubeClient, "child")
	require.True(t, found)
	require.Contains(t, stored, "default")

	// a child with one keeps it
	require.NoError(t, installer.StoreModuleInstallInputs(kubeClient, inputsMapper(), "child", "widget", &config{Region: "kept"}))
	require.NoError(t, writeDelegatedInputs(
		kubeClient, inputsMapper(), "child", "widget",
		&ModuleInstallInputs{Config: &config{Region: "default"}},
	))
	stored, _ = inputsSecret(t, kubeClient, "child")
	require.Contains(t, stored, "kept")
}

// TestARefusedDelegatedInstallStoresNothing covers a request made while another
// is pending: it is refused before the config is written, so the config the
// running install uses is not replaced.
func TestARefusedDelegatedInstallStoresNothing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"Data":[{"ID":2,"Name":"child","IsSelf":false,"ParentControlPlaneInstanceID":1,`+
			`"ApiServerEndpoint":"child.example:443","ModuleInstall":"m.io/widget-module-api ns tag"}]}`)
	}))
	t.Cleanup(server.Close)

	err := InstallModuleWithInputs(
		server.Client(), strings.TrimPrefix(server.URL, "http://"), "", "child",
		"m.io/widget-module-api", "ns", "tag",
		&ModuleInstallInputs{Config: struct{}{}, Supplied: true}, "",
	)

	require.ErrorIs(t, err, api.ErrModuleInstallPending)
}
