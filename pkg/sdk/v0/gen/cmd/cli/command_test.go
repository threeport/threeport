package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
)

// TestGenCliCommands_DefinedInstanceDeleteAcceptsName checks that the
// scaffolded defined-instance delete command registers --name, validates it
// against --config, and builds the config from the name when no config file
// is given, as the defined-instance get command does.
func TestGenCliCommands_DefinedInstanceDeleteAcceptsName(t *testing.T) {
	tmpDir := t.TempDir()
	origWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmpDir))
	t.Cleanup(func() {
		require.NoError(t, os.Chdir(origWd))
	})

	testGen := &gen.Generator{
		ApiObjectGroups: []gen.ApiObjectGroup{
			{
				ModelFilename:         "widget.go",
				ControllerDomainLower: "widget",
				UnversionedApiObjects: []*gen.UnversionedApiObject{
					{
						TypeName:                  "WidgetDefinition",
						Versions:                  []string{"v0"},
						TptctlCommands:            true,
						DefinedInstanceDefinition: true,
					},
				},
			},
		},
	}
	require.NoError(t, GenCliCommands(testGen, &sdk.SdkConfig{}))

	src, err := os.ReadFile(filepath.Join(tmpDir, "cmd", "tptctl", "cmd", "widget.go"))
	require.NoError(t, err)
	text := string(src)

	start := strings.Index(text, "var DeleteWidgetCmd = ")
	require.GreaterOrEqual(t, start, 0, "DeleteWidgetCmd not generated")
	end := strings.Index(text[start:], "// GetWidgetDefinitionsCmd")
	if end < 0 {
		end = len(text) - start
	}
	deleteCmd := text[start : start+end]

	assert.NotContains(t, deleteCmd, "config file path is required")
	assert.Regexp(t, regexp.MustCompile(`(?s)cli\.ValidateConfigNameFlags\(\s*widgetConfigPath,\s*widgetName,\s*"widget",\s*\)`), deleteCmd)
	assert.Regexp(t, regexp.MustCompile(`(?s)if widgetConfigPath != "" \|\| widgetStdin \{.*cli\.ReadConfigContent\(widgetConfigPath, widgetStdin\).*\} else \{\s*widgetConfig = config_v0\.WidgetConfig\{\s*Widget: config_v0\.WidgetValues\{\s*Name: &widgetName,`), deleteCmd)
	assert.Regexp(t, regexp.MustCompile(`(?s)DeleteWidgetCmd\.Flags\(\)\.StringVarP\(\s*&widgetName,\s*"name", "n", "", "Name of widget\.",`), deleteCmd)
}
