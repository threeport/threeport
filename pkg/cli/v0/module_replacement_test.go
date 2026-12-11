package v0

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/threeport/threeport/pkg/api/v0"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// installedModules returns the modules a control plane records: the module a
// blue-green replaces, and another module, each in the namespace its endpoint
// records.
func installedModules(oldEndpoint string) []api.ModuleApi {
	return []api.ModuleApi{
		{
			Name:           util.Ptr("acme.corp/acme-module-api"),
			ImageNamespace: util.Ptr("registry.example/acme"),
			ImageTag:       util.Ptr("v1.4.2"),
			Endpoint:       util.Ptr(oldEndpoint),
		},
		{
			Name:     util.Ptr("widget.example/widget-module-api"),
			Endpoint: util.Ptr("threeport-widget-api-server.threeport-widget.svc.cluster.local"),
		},
	}
}

// TestAModuleBlueGreenInstallsTheNewModuleBesideTheOldOne covers the install
// request of a module blue-green: the new module and its image, the namespace
// it installs into, and the namespace of the module it replaces, read from that
// module's endpoint.  The new module takes neither the name nor the namespace
// of an installed module.
func TestAModuleBlueGreenInstallsTheNewModuleBesideTheOldOne(t *testing.T) {
	modules := installedModules("threeport-acme-api-server.threeport-acme.svc.cluster.local")
	replacement := ModuleReplacement{
		OldModuleName: "acme.corp/acme-module-api",
		NewModuleName: "acme.corp/acme-02-module-api",
		ImageTag:      "v1.5.0",
	}

	// assert an empty namespace derives from the new name, and the image namespace from the old record
	request, err := replacement.request(modules)
	require.NoError(t, err)
	assert.Equal(t, "acme.corp/acme-02-module-api registry.example/acme v1.5.0 replaces=threeport-acme", request)
	assert.Equal(t, "threeport-acme", installer.ReplacedModuleNamespace(request))
	assert.Equal(t, "v1.4.2", util.DerefString(modules[0].ImageTag), "the old module's recorded tag stays as it was")

	// assert a passed namespace and image namespace win
	passed := replacement
	passed.NewModuleNamespace = "threeport-acme-blue"
	passed.ImageNamespace = "registry.example/acme-next"
	request, err = passed.request(modules)
	require.NoError(t, err)
	assert.Equal(t, "acme.corp/acme-02-module-api registry.example/acme-next v1.5.0 threeport-acme-blue replaces=threeport-acme", request)

	// assert an old module installed with --module-namespace is replaced in that namespace
	request, err = replacement.request(installedModules("threeport-acme-api-server.acme-custom.svc.cluster.local"))
	require.NoError(t, err)
	assert.Equal(t, "acme-custom", installer.ReplacedModuleNamespace(request))

	// assert the new module cannot install where the old module or another module runs
	for namespace, runs := range map[string]string{
		"threeport-acme":   "acme.corp/acme-module-api",
		"threeport-widget": "widget.example/widget-module-api",
	} {
		taken := replacement
		taken.NewModuleNamespace = namespace
		_, err = taken.request(modules)
		require.Error(t, err, "namespace %s", namespace)
		assert.Contains(t, err.Error(), "where module "+runs+" runs")
	}

	// assert the new name is not an installed module's
	installed := replacement
	installed.NewModuleName = "widget.example/widget-module-api"
	_, err = installed.request(modules)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is already installed")

	// assert a new name without the -module-api suffix names no image and is refused
	bare := replacement
	bare.NewModuleName = "acme.corp/acme-02"
	_, err = bare.request(modules)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "names no image")

	// assert the two names must differ, both are needed, and the old module must be installed
	_, err = ModuleReplacement{OldModuleName: "acme.corp/acme-module-api", NewModuleName: "acme.corp/acme-module-api", ImageTag: "v1"}.request(modules)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is the name of the module it replaces")
	_, err = ModuleReplacement{NewModuleName: "acme.corp/acme-02-module-api", ImageTag: "v1"}.request(modules)
	require.Error(t, err)
	missing := replacement
	missing.OldModuleName = "gone.example/gone-module-api"
	_, err = missing.request(modules)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not installed")

	// assert an image namespace is needed from the flag or the old record
	unrecorded := installedModules("threeport-acme-api-server.threeport-acme.svc.cluster.local")
	unrecorded[0].ImageNamespace = nil
	_, err = replacement.request(unrecorded)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--module-image-namespace")
}
