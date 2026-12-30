package root

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	sdkutil "github.com/threeport/threeport/pkg/sdk/v0/util"
)

const sdkCheckWorkflowPath = ".github/workflows/threeport-sdk-check.yml"

// sdkCheckWorkflowContent is the workflow for a config at the usual path.
var sdkCheckWorkflowContent = renderSdkCheckWorkflow("sdk-config.yaml")

// workflowCommands returns the commands a workflow runs, in order.
func workflowCommands(t *testing.T, content string) []string {
	t.Helper()
	var workflow struct {
		On   map[string]any `yaml:"on"`
		Jobs map[string]struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(content), &workflow))
	assert.Contains(t, workflow.On, "pull_request")

	var commands []string
	for _, step := range workflow.Jobs["sdk-check"].Steps {
		if step.Run != "" {
			commands = append(commands, strings.TrimSpace(step.Run))
		}
	}
	require.Len(t, commands, 4)

	return commands
}

// TestOnlyAModuleGetsTheSdkCheckWorkflow covers that GenRoot writes the
// workflow for a module and not for core Threeport, which pins no SDK.
func TestOnlyAModuleGetsTheSdkCheckWorkflow(t *testing.T) {
	for _, module := range []bool{true, false} {
		t.Chdir(t.TempDir())
		require.NoError(t, GenRoot(
			&gen.Generator{Module: module, ModulePath: "example.com/widget-module"},
			&sdk.SdkConfig{ModuleName: "Widget", ApiNamespace: "widget.example.com"},
			"sdk-config.yaml",
		))

		if module {
			assert.FileExists(t, sdkCheckWorkflowPath)
		} else {
			assert.NoFileExists(t, sdkCheckWorkflowPath)
		}
	}
}

// TestTheSdkCheckWorkflowIsBoilerplate covers that the workflow carries the
// boilerplate header and that an edit to it is overwritten.
func TestTheSdkCheckWorkflowIsBoilerplate(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(sdkCheckWorkflowPath), 0755))
	require.NoError(t, os.WriteFile(sdkCheckWorkflowPath, []byte("edited"), 0644))

	require.NoError(t, GenSdkCheckWorkflow(&gen.Generator{Module: true}, &sdk.SdkConfig{}, "sdk-config.yaml"))

	generated, err := os.ReadFile(sdkCheckWorkflowPath)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(generated), "# "+sdk.HeaderCommentGenNoEdit+"\n"))
	assert.NotContains(t, string(generated), "edited")
}

// TestAModuleCanExcludeTheSdkCheckWorkflow covers that an excluded workflow is
// neither overwritten nor created.
func TestAModuleCanExcludeTheSdkCheckWorkflow(t *testing.T) {
	t.Chdir(t.TempDir())
	config := &sdk.SdkConfig{ExcludeFiles: []string{sdkCheckWorkflowPath}}

	require.NoError(t, GenSdkCheckWorkflow(&gen.Generator{Module: true}, config, "sdk-config.yaml"))
	assert.NoFileExists(t, sdkCheckWorkflowPath)

	require.NoError(t, os.MkdirAll(filepath.Dir(sdkCheckWorkflowPath), 0755))
	require.NoError(t, os.WriteFile(sdkCheckWorkflowPath, []byte("my own"), 0644))
	require.NoError(t, GenSdkCheckWorkflow(&gen.Generator{Module: true}, config, "sdk-config.yaml"))
	kept, err := os.ReadFile(sdkCheckWorkflowPath)
	require.NoError(t, err)
	assert.Equal(t, "my own", string(kept))
}

// TestTheDriftCheckCoversTheSdkCheckWorkflow covers 'gen --check': it passes on
// the generated workflow, fails on an edited or missing one and on an excluded
// one that still says "do not edit", and never writes the file.
func TestTheDriftCheckCoversTheSdkCheckWorkflow(t *testing.T) {
	owned := "# maintained by the module\nname: Mine\n"
	for name, test := range map[string]struct {
		onDisk   string
		excluded bool
		fails    bool
	}{
		"generated":                {onDisk: sdkCheckWorkflowContent},
		"edited":                   {onDisk: sdkCheckWorkflowContent + "# edited\n", fails: true},
		"missing":                  {fails: true},
		"excluded and owned":       {onDisk: owned, excluded: true},
		"excluded with the header": {onDisk: sdkCheckWorkflowContent, excluded: true, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if test.onDisk != "" {
				require.NoError(t, os.MkdirAll(filepath.Dir(sdkCheckWorkflowPath), 0755))
				require.NoError(t, os.WriteFile(sdkCheckWorkflowPath, []byte(test.onDisk), 0644))
			}
			config := &sdk.SdkConfig{}
			if test.excluded {
				config.ExcludeFiles = []string{sdkCheckWorkflowPath}
			}

			sdkutil.EnableCheck(config.ExcludeFiles)
			t.Cleanup(sdkutil.DisableCheck)
			require.NoError(t, GenSdkCheckWorkflow(&gen.Generator{Module: true}, config, "sdk-config.yaml"))
			report, err := sdkutil.FinishCheck()
			require.NoError(t, err)

			assert.Equal(t, test.fails, report.Failed(), "%+v", report.Failures)
			if test.onDisk == "" {
				assert.NoFileExists(t, sdkCheckWorkflowPath)
				return
			}
			after, err := os.ReadFile(sdkCheckWorkflowPath)
			require.NoError(t, err)
			assert.Equal(t, test.onDisk, string(after), "a check must not touch the file")
		})
	}
}

// TestTheSdkCheckWorkflowRunsTheChecksInOrder covers that the workflow is valid
// YAML, runs on pull requests, and installs the matching SDK before it uses it.
func TestTheSdkCheckWorkflowRunsTheChecksInOrder(t *testing.T) {
	commands := workflowCommands(t, sdkCheckWorkflowContent)
	assert.Contains(t, commands[0], "mage install:threeportSdk")
	assert.Contains(t, commands[1], "threeport-sdk gen --check")
	assert.Contains(t, commands[2], "go build")
	assert.Contains(t, commands[3], "go test ./...")
}

// TestTheSdkCheckWorkflowPinsThreeportsActions covers that the workflow pins
// the same actions as Threeport's own test workflow. Every module gets these
// pins, so they have to follow Threeport's rather than be bumped by hand.
func TestTheSdkCheckWorkflowPinsThreeportsActions(t *testing.T) {
	threeports, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", ".github", "workflows", "test.yml"))
	require.NoError(t, err)

	pins := regexp.MustCompile(`uses: \S+@[0-9a-f]{40} # \S+`).FindAllString(sdkCheckWorkflowContent, -1)
	require.Len(t, pins, strings.Count(sdkCheckWorkflowContent, "uses: "), "every action has to be pinned to a commit")
	for _, pin := range pins {
		assert.Contains(t, string(threeports), pin, "the pin has to follow .github/workflows/test.yml")
	}
}

// TestTheSdkCheckWorkflowUsesTheConfigGenWasGiven covers a config that is not
// sdk-config.yaml at the project root, and that every way of writing one path
// gives the same workflow. Otherwise the check would report drift when a
// developer and the workflow write the path differently.
func TestTheSdkCheckWorkflowUsesTheConfigGenWasGiven(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	const check = "threeport-sdk gen --check --config "

	for given, command := range map[string]string{
		"sdk-config.yaml":                      check + "sdk-config.yaml",
		"./sdk-config.yaml":                    check + "sdk-config.yaml",
		filepath.Join(root, "config/sdk.yaml"): check + "config/sdk.yaml",
		"config/../config/sdk.yaml":            check + "config/sdk.yaml",
		"my config: #1/it's.yaml":              check + `'my config: #1/it'\''s.yaml'`,
	} {
		t.Run(given, func(t *testing.T) {
			require.NoError(t, GenSdkCheckWorkflow(&gen.Generator{Module: true}, &sdk.SdkConfig{}, given))
			generated, err := os.ReadFile(sdkCheckWorkflowPath)
			require.NoError(t, err)

			assert.Equal(t, command, workflowCommands(t, string(generated))[1])
			assert.NotContains(t, string(generated), sdkConfigPathPlaceholder)
		})
	}
}

// TestNoSdkCheckWorkflowForAConfigOutsideTheProject covers a config that a
// workflow could not read: generation succeeds and writes no workflow.
func TestNoSdkCheckWorkflowForAConfigOutsideTheProject(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, GenSdkCheckWorkflow(&gen.Generator{Module: true}, &sdk.SdkConfig{}, "../sdk-config.yaml"))
	assert.NoFileExists(t, sdkCheckWorkflowPath)
}
