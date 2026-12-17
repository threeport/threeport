package v0

import (
	"encoding/base64"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	api "github.com/threeport/threeport/pkg/api/v0"
	"github.com/threeport/threeport/pkg/encryption/v0"
	threeport "github.com/threeport/threeport/pkg/threeport-installer/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestModuleInstallRequestComesFromTheSavedRecord covers the request a child
// module upgrade carries: it takes the image from the module record, so a tag
// saved with a recorded namespace is enough, and a record missing either value
// is refused.
func TestModuleInstallRequestComesFromTheSavedRecord(t *testing.T) {
	// assert a record with a namespace and a tag builds a request
	request, err := moduleInstallRequestFromRecord(&api.ModuleApi{
		Name:           util.Ptr("example.com/acme-module-api"),
		ImageNamespace: util.Ptr("registry.example/repo"),
		ImageTag:       util.Ptr("v1"),
	})
	require.NoError(t, err)
	require.Equal(t, "example.com/acme-module-api registry.example/repo v1", request)

	// assert an endpoint namespace is stored after the tag
	endpoint := "example-api.custom-ns.svc.cluster.local"
	request, err = moduleInstallRequestFromRecord(&api.ModuleApi{
		Name:           util.Ptr("example.com/acme-module-api"),
		ImageNamespace: util.Ptr("registry.example/repo"),
		ImageTag:       util.Ptr("v1"),
		Endpoint:       &endpoint,
	})
	require.NoError(t, err)
	require.Equal(t, "example.com/acme-module-api registry.example/repo v1 custom-ns", request)

	// assert the default namespace is left off the request
	endpoint = "example-api.threeport-acme.svc.cluster.local"
	request, err = moduleInstallRequestFromRecord(&api.ModuleApi{
		Name:           util.Ptr("example.com/acme-module-api"),
		ImageNamespace: util.Ptr("registry.example/repo"),
		ImageTag:       util.Ptr("v1"),
		Endpoint:       &endpoint,
	})
	require.NoError(t, err)
	require.Equal(t, "example.com/acme-module-api registry.example/repo v1", request)

	// assert a record with no namespace is refused
	_, err = moduleInstallRequestFromRecord(&api.ModuleApi{
		Name:     util.Ptr("example.com/acme-module-api"),
		ImageTag: util.Ptr("v1"),
	})
	require.Error(t, err)
}

// TestFinishedChildConfigRecordsTheNewAddress covers the client entry a child upgrade writes.
// The source entry keeps its old name and address.
func TestFinishedChildConfigRecordsTheNewAddress(t *testing.T) {
	// copy the entry onto the finished name and address
	entry := &ControlPlane{
		Name:      "primary-12",
		APIServer: "10.0.0.1:443",
		Credentials: []Credential{
			{Name: "primary-12", ClientCert: "cert"},
		},
	}
	updated, err := finishedChildConfig(entry, &api.ControlPlaneInstance{
		Instance:          api.Instance{Name: util.Ptr("primary-13")},
		ApiServerEndpoint: util.Ptr("10.0.0.2:443"),
	})
	require.NoError(t, err)
	require.Equal(t, "primary-13", updated.Name)
	require.Equal(t, "10.0.0.2:443", updated.APIServer)
	require.Equal(t, "primary-13", updated.Credentials[0].Name)
	require.Equal(t, "primary-12", entry.Name)
	require.Equal(t, "10.0.0.1:443", entry.APIServer)

	// assert an instance with no address is refused
	_, err = finishedChildConfig(entry, &api.ControlPlaneInstance{
		Instance: api.Instance{Name: util.Ptr("primary-13")},
	})
	require.Error(t, err)
}

// TestLocalBlueGreenEntryAllowsAMissingName covers an unsaved source.
func TestLocalBlueGreenEntryAllowsAMissingName(t *testing.T) {
	// assert a saved name is copied
	config := &ThreeportConfig{
		ControlPlanes: []ControlPlane{{
			Name:      "primary-12",
			APIServer: "10.0.0.1:443",
		}},
	}
	entry, err := localBlueGreenEntry(config, "primary-12")
	require.NoError(t, err)
	require.Equal(t, "primary-12", entry.Name)
	require.Equal(t, "10.0.0.1:443", entry.APIServer)

	// assert the copy does not change the saved entry
	entry.Name = "changed"
	require.Equal(t, "primary-12", config.ControlPlanes[0].Name)

	// assert a missing name is not an error
	missing, err := localBlueGreenEntry(config, "primary-18")
	require.NoError(t, err)
	require.Nil(t, missing)
}

// TestChildPreviousEndpointUsesTheSavedAddress covers the compared host.
func TestChildPreviousEndpointUsesTheSavedAddress(t *testing.T) {
	// assert a saved address wins
	inst := &api.ControlPlaneInstance{ApiServerEndpoint: util.Ptr("10.0.0.2:443")}
	require.Equal(
		t,
		"10.0.0.1:443",
		childPreviousEndpoint(&ControlPlane{APIServer: "10.0.0.1:443"}, inst),
	)

	// assert the instance address is used when nothing is saved
	require.Equal(t, "10.0.0.2:443", childPreviousEndpoint(nil, inst))
	require.Equal(t, "10.0.0.2:443", childPreviousEndpoint(&ControlPlane{}, inst))
}

// TestChildAddressReadyWaitsForTheNewAddress covers the wait for a moved address.
func TestChildAddressReadyWaitsForTheNewAddress(t *testing.T) {
	// assert a pending name is not finished
	old := "10.0.0.1:443"
	pending := &api.ControlPlaneInstance{
		Instance:          api.Instance{Name: util.Ptr("primary-12")},
		Namespace:         util.Ptr("primary-13"),
		FromNamespace:     util.Ptr("primary-12"),
		ApiServerEndpoint: util.Ptr("10.0.0.2:443"),
	}
	require.False(t, childAddressReady(old, pending))

	// assert the previous host is not finished
	same := &api.ControlPlaneInstance{
		Instance:          api.Instance{Name: util.Ptr("primary-13")},
		Namespace:         util.Ptr("primary-13"),
		ApiServerEndpoint: util.Ptr(old),
	}
	require.False(t, childAddressReady(old, same))

	// assert a different host is finished
	moved := &api.ControlPlaneInstance{
		Instance:          api.Instance{Name: util.Ptr("primary-13")},
		Namespace:         util.Ptr("primary-13"),
		FromNamespace:     util.Ptr("primary-12"),
		ApiServerEndpoint: util.Ptr("10.0.0.2:443"),
	}
	require.True(t, childAddressReady(old, moved))
	require.True(t, childAddressReady("", moved))

	// assert a deployment with no address is not finished
	require.False(t, childAddressReady(old, nil))
	unnamed := &api.ControlPlaneInstance{
		Namespace:         util.Ptr("primary-13"),
		ApiServerEndpoint: util.Ptr("10.0.0.2:443"),
	}
	require.False(t, childAddressReady(old, unnamed))
	noAddress := &api.ControlPlaneInstance{
		Instance:  api.Instance{Name: util.Ptr("primary-13")},
		Namespace: util.Ptr("primary-13"),
	}
	require.False(t, childAddressReady(old, noAddress))
}

// TestChildBlueGreenUpdateStoresTheNewName covers the patch a child blue-green records.
func TestChildBlueGreenUpdateStoresTheNewName(t *testing.T) {
	// the new name is the deployment namespace, and the tag is this tptctl version
	id := uint(7)
	update := childBlueGreenUpdate(&id, "primary", "restored", "child-ns", "v0.7.2", "", "")

	require.Equal(t, &id, update.ID)
	require.Equal(t, "primary", *update.Name)
	require.Equal(t, "restored", *update.Namespace)
	require.Equal(t, "child-ns", *update.FromNamespace)
	require.Equal(t, "v0.7.2", *update.ImageTag)
	require.Nil(t, update.ImageNamespace)
	require.Nil(t, update.ModuleInstall)

	// a set namespace is the one the controller installs
	tagged := childBlueGreenUpdate(&id, "primary", "restored", "child-ns", "built", "private.example/threeport", "")
	require.Equal(t, "built", *tagged.ImageTag)
	require.Equal(t, "private.example/threeport", *tagged.ImageNamespace)

	// a module install request rides in the same patch
	withModule := childBlueGreenUpdate(&id, "primary", "restored", "child-ns", "built", "", "acme.example/acme-module-api registry/repo v1")
	require.Equal(t, "acme.example/acme-module-api registry/repo v1", *withModule.ModuleInstall)
}

// TestDecryptedProviderCredentialsReturnsTheStoredJSON covers the credential the bucket grant uses.
func TestDecryptedProviderCredentialsReturnsTheStoredJSON(t *testing.T) {
	// decrypt the JSON the API stores
	key, err := encryption.GenerateKey()
	require.NoError(t, err)
	stored, err := encryption.Encrypt(key, `{"type":"service_account"}`)
	require.NoError(t, err)
	got, err := decryptedProviderCredentials(key, &stored)
	require.NoError(t, err)
	require.Equal(t, `{"type":"service_account"}`, got)

	// an empty field leaves the caller on its process identity
	empty, err := decryptedProviderCredentials(key, nil)
	require.NoError(t, err)
	require.Equal(t, "", empty)
}

// TestBlueGreenControlPlaneCopiesTheClientEntry covers the client entry recorded
// once a restored control plane answers.
func TestBlueGreenControlPlaneCopiesTheClientEntry(t *testing.T) {
	// set up a source entry with two credentials and a cleanup record
	source := &ControlPlane{
		Name:          "source",
		AuthEnabled:   true,
		Genesis:       true,
		APIServer:     "10.0.0.1:443",
		CACert:        "ca-cert",
		EncryptionKey: "key",
		Provider:      "gke",
		GKEProviderConfig: GKEProviderConfig{
			GcpProjectId: "project",
			BackupBucket: "bucket",
		},
		KubeAPI: KubeAPI{APIEndpoint: "https://cluster"},
		Credentials: []Credential{
			{Name: "source", ClientCert: "cert", ClientKey: "private"},
			{Name: "other", ClientCert: "other-cert"},
		},
		PendingGcpCleanup: []PendingGcpCleanup{{Name: "account", ProjectID: "project"}},
	}

	// copy onto the new name and address
	copied := blueGreenControlPlane(source, "restored", "10.0.0.2:443")

	// the copy names the new control plane and keeps the source material
	require.Equal(t, "restored", copied.Name)
	require.Equal(t, "10.0.0.2:443", copied.APIServer)
	require.True(t, copied.Genesis)
	require.Equal(t, "ca-cert", copied.CACert)
	require.Equal(t, "key", copied.EncryptionKey)
	require.Equal(t, "gke", copied.Provider)
	require.Equal(t, "threeport-source", copied.GKEProviderConfig.ClusterName)
	require.Equal(t, "", source.GKEProviderConfig.ClusterName)
	require.Equal(t, source.GKEProviderConfig.GcpProjectId, copied.GKEProviderConfig.GcpProjectId)
	require.Equal(t, source.GKEProviderConfig.BackupBucket, copied.GKEProviderConfig.BackupBucket)
	require.Equal(t, source.KubeAPI, copied.KubeAPI)
	require.Equal(t, "restored", copied.Credentials[0].Name)
	require.Equal(t, "cert", copied.Credentials[0].ClientCert)
	require.Equal(t, "private", copied.Credentials[0].ClientKey)
	require.Equal(t, "other", copied.Credentials[1].Name)
	require.Equal(t, "other-cert", copied.Credentials[1].ClientCert)
	require.Equal(t, source.PendingGcpCleanup, copied.PendingGcpCleanup)

	// renaming the copy does not change the source
	require.Equal(t, "source", source.Name)
	require.Equal(t, "source", source.Credentials[0].Name)
	copied.PendingGcpCleanup[0].Name = "changed"
	require.Equal(t, "account", source.PendingGcpCleanup[0].Name)
	copied.Credentials[0].ClientCert = "replaced"
	require.Equal(t, "cert", source.Credentials[0].ClientCert)

	// an unknown address keeps the source address
	kept := blueGreenControlPlane(source, "restored", "")
	require.Equal(t, "10.0.0.1:443", kept.APIServer)
}

// TestAPIHostDropsTheSchemeAndPort covers the address compared with a load balancer.
func TestAPIHostDropsTheSchemeAndPort(t *testing.T) {
	require.Equal(t, "10.0.0.1", apiHost("https://10.0.0.1:443"))
	require.Equal(t, "10.0.0.1", apiHost("10.0.0.1:443"))
	require.Equal(t, "api.example.com", apiHost("api.example.com"))
	require.Equal(t, "", apiHost(""))
}

// TestEncryptionKeyFromClientDecodesTheSecret covers the key a client entry stores.
func TestEncryptionKeyFromClientDecodesTheSecret(t *testing.T) {
	// store the key the way a secret stores it
	secret := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name":      threeport.EncryptionKeySecret,
			"namespace": "child",
		},
		"data": map[string]interface{}{
			encryption.KeyEnvVar: base64.StdEncoding.EncodeToString([]byte("plain-key")),
		},
	}}
	kube := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), secret)

	// the entry keeps the key, not the secret's encoding
	got, err := encryptionKeyFromClient(kube, "child")
	require.NoError(t, err)
	require.Equal(t, "plain-key", got)
}

// TestNamespaceForAPIHostUsesTheLoadBalancer covers the namespace a backup must use.
func TestNamespaceForAPIHostUsesTheLoadBalancer(t *testing.T) {
	// two control planes publish different addresses
	services := []unstructured.Unstructured{
		serviceWithAddress("genesis-02", "10.0.0.1"),
		serviceWithAddress("genesis-03", "10.0.0.2"),
	}

	// the address selects its namespace
	found, err := namespaceForAPIHost(services, "10.0.0.2")
	require.NoError(t, err)
	require.Equal(t, "genesis-03", found)

	// an unknown address selects nothing
	found, err = namespaceForAPIHost(services, "10.0.0.9")
	require.NoError(t, err)
	require.Equal(t, "", found)

	// one address in two namespaces is refused
	_, err = namespaceForAPIHost([]unstructured.Unstructured{
		serviceWithAddress("a", "10.0.0.2"),
		serviceWithAddress("b", "10.0.0.2"),
	}, "10.0.0.2")
	require.Error(t, err)
}

// serviceWithAddress builds a service whose load balancer publishes ip.
func serviceWithAddress(namespace, ip string) unstructured.Unstructured {
	// publish the address from namespace
	return unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"namespace": namespace},
		"status": map[string]interface{}{
			"loadBalancer": map[string]interface{}{
				"ingress": []interface{}{
					map[string]interface{}{"ip": ip},
				},
			},
		},
	}}
}

// TestReplacementNameTakenTreatsAMissingRowAsFree accepts the client's missing-row error.
func TestReplacementNameTakenTreatsAMissingRowAsFree(t *testing.T) {
	// the client reports a missing name as plain text
	err := ReplacementNameTaken(1, "primary-12", nil, errors.New("no local control plane instance"))
	require.NoError(t, err)
}
