package v0

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	auth "github.com/threeport/threeport/pkg/auth/v0"
)

const caReuseTestNamespace = "threeport-control-plane"

// secretMapper maps the core v1 Secret kind.
func secretMapper() *meta.DefaultRESTMapper {
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Secret"}, meta.RESTScopeNamespace)

	return mapper
}

// apiCaSecret is the api-ca secret an earlier install leaves behind.
func apiCaSecret(authConfig *auth.AuthConfig) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name":      ThreeportApiCaSecret,
			"namespace": caReuseTestNamespace,
		},
		"data": map[string]interface{}{
			"tls.crt": base64.StdEncoding.EncodeToString([]byte(authConfig.CAPemEncoded)),
			"tls.key": base64.StdEncoding.EncodeToString([]byte(authConfig.CAPrivateKeyPemEncoded)),
		},
	}}
}

// caReuseInstaller is an installer for the test namespace with no CA options.
func caReuseInstaller() *ControlPlaneInstaller {
	return &ControlPlaneInstaller{Opts: Options{Namespace: caReuseTestNamespace}}
}

// An install into a namespace an earlier install left its CA in keeps that
// CA, so the client certificate it signs is one the running API accepts.
func TestAuthConfigForInstallReusesTheNamespaceCA(t *testing.T) {
	earlier, err := auth.GetAuthConfig()
	require.NoError(t, err)
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), apiCaSecret(earlier))
	cpi := caReuseInstaller()

	hasCA, err := cpi.NamespaceHasCA(kubeClient)
	require.NoError(t, err)
	assert.True(t, hasCA)

	var mapper meta.RESTMapper = secretMapper()
	authConfig, err := cpi.AuthConfigForInstall(kubeClient, &mapper)
	require.NoError(t, err)
	assert.Equal(t, earlier.CAPemEncoded, authConfig.CAPemEncoded)
	assert.True(t, earlier.CAPrivateKey.Equal(&authConfig.CAPrivateKey))
}

// An install into a namespace with no CA generates a new one.
func TestAuthConfigForInstallGeneratesACAForANewNamespace(t *testing.T) {
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	cpi := caReuseInstaller()

	hasCA, err := cpi.NamespaceHasCA(kubeClient)
	require.NoError(t, err)
	assert.False(t, hasCA)

	var mapper meta.RESTMapper = secretMapper()
	authConfig, err := cpi.AuthConfigForInstall(kubeClient, &mapper)
	require.NoError(t, err)
	assert.NotEmpty(t, authConfig.CAPemEncoded)
}

// A CA in another namespace is not this install's, so it is not reused.
func TestAuthConfigForInstallIgnoresAnotherNamespaceCA(t *testing.T) {
	other, err := auth.GetAuthConfig()
	require.NoError(t, err)
	secret := apiCaSecret(other)
	secret.SetNamespace("another-control-plane")
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), secret)
	cpi := caReuseInstaller()

	var mapper meta.RESTMapper = secretMapper()
	authConfig, err := cpi.AuthConfigForInstall(kubeClient, &mapper)
	require.NoError(t, err)
	assert.NotEqual(t, other.CAPemEncoded, authConfig.CAPemEncoded)
}
