package v0

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/threeport/threeport/pkg/api/v0"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestAModuleBlueGreenInstallsTheNewModuleBesideTheOldOne covers the install
// request of a module blue-green: the new module and its image, the namespace
// it installs into, and the namespace of the module it replaces, read from that
// module's endpoint.  The two modules never share a name or a namespace.
func TestAModuleBlueGreenInstallsTheNewModuleBesideTheOldOne(t *testing.T) {
	old := &api.ModuleApi{
		Name:           util.Ptr("acme.corp/acme-module-api"),
		ImageNamespace: util.Ptr("registry.example/acme"),
		ImageTag:       util.Ptr("v1.4.2"),
		Endpoint:       util.Ptr("threeport-acme-api-server.threeport-acme.svc.cluster.local"),
	}
	replacement := ModuleReplacement{
		OldModuleName: "acme.corp/acme-module-api",
		NewModuleName: "acme.corp/acme-02-module-api",
		ImageTag:      "v1.5.0",
	}

	// assert an empty namespace derives from the new name, and the image namespace from the old record
	request, err := replacement.request(old)
	require.NoError(t, err)
	assert.Equal(t, "acme.corp/acme-02-module-api registry.example/acme v1.5.0 replaces=threeport-acme", request)
	assert.Equal(t, "threeport-acme", installer.ReplacedModuleNamespace(request))
	assert.Equal(t, "v1.4.2", util.DerefString(old.ImageTag), "the old module's recorded tag stays as it was")

	// assert a passed namespace and image namespace win
	replacement.NewModuleNamespace = "threeport-acme-blue"
	replacement.ImageNamespace = "registry.example/acme-next"
	request, err = replacement.request(old)
	require.NoError(t, err)
	assert.Equal(t, "acme.corp/acme-02-module-api registry.example/acme-next v1.5.0 threeport-acme-blue replaces=threeport-acme", request)

	// assert an old module installed with --module-namespace is replaced in that namespace
	custom := *old
	custom.Endpoint = util.Ptr("threeport-acme-api-server.acme-custom.svc.cluster.local")
	request, err = replacement.request(&custom)
	require.NoError(t, err)
	assert.Equal(t, "acme-custom", installer.ReplacedModuleNamespace(request))

	// assert the new module cannot install into the old module's namespace
	replacement.NewModuleNamespace = "threeport-acme"
	_, err = replacement.request(old)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "where module acme.corp/acme-module-api runs")

	// assert the two names must differ, and both are needed
	_, err = ModuleReplacement{OldModuleName: "a.example/a-module-api", NewModuleName: "a.example/a-module-api", ImageTag: "v1"}.request(old)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is the name of the module it replaces")
	_, err = ModuleReplacement{NewModuleName: "a.example/a-module-api", ImageTag: "v1"}.request(old)
	require.Error(t, err)

	// assert an image namespace is needed from the flag or the old record
	bare := *old
	bare.ImageNamespace = nil
	_, err = ModuleReplacement{OldModuleName: "acme.corp/acme-module-api", NewModuleName: "acme.corp/acme-02-module-api", ImageTag: "v1.5.0"}.request(&bare)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--module-image-namespace")
}
