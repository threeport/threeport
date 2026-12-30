package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
)

// TestCommandsDeclareControlPlaneNameOnlyInCore covers where
// -i/--control-plane-name is declared. A module plugin's root command declares
// it for all commands, so a module's commands must not declare their own. Core
// tptctl's root does not, so each of its commands must.
func TestCommandsDeclareControlPlaneNameOnlyInCore(t *testing.T) {
	tests := []struct {
		name   string
		module bool
		dir    string
		// get, create and delete of the defined instance, and get, create,
		// replace and delete of the definition
		want int
	}{
		{name: "module", module: true, dir: "testmodule", want: 0},
		{name: "core", module: false, dir: "tptctl", want: 7},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			generator := &gen.Generator{
				Module:     test.module,
				ModulePath: "example.com/testmodule",
				ApiObjectGroups: []gen.ApiObjectGroup{{
					ModelFilename:         "widget.go",
					ControllerDomain:      "Widget",
					ControllerDomainLower: "widget",
					UnversionedApiObjects: []*gen.UnversionedApiObject{{
						Versions:                  []string{"v0"},
						TypeName:                  "WidgetDefinition",
						TptctlCommands:            true,
						DefinedInstanceDefinition: true,
					}},
				}},
			}
			require.NoError(t, GenCliCommands(generator, &sdk.SdkConfig{ModuleName: "testmodule"}))

			src, err := os.ReadFile(filepath.Join("cmd", test.dir, "cmd", "widget.go"))
			require.NoError(t, err)
			assert.Equal(t, test.want, strings.Count(string(src), `"control-plane-name"`))
		})
	}
}
