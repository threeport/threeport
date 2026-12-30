package root

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	cli "github.com/threeport/threeport/pkg/cli/v0"
	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	sdkutil "github.com/threeport/threeport/pkg/sdk/v0/util"
)

//go:embed sdk_check_workflow.yml
var sdkCheckWorkflowTemplate string

// sdkConfigPathPlaceholder stands for the SDK config's path in the template.
const sdkConfigPathPlaceholder = "SDK_CONFIG_PATH"

// shellSafePath matches a path that needs no quotes in a shell command.
var shellSafePath = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

// GenSdkCheckWorkflow writes the GitHub Actions workflow that checks a module
// for drift from the SDK on every pull request. It is boilerplate: it is
// overwritten on every run unless the module lists it in ExcludeFiles.
// configPath is the SDK config the workflow checks the module with. A config
// outside the project is not in the checkout a workflow runs on, so no workflow
// is written for it.
func GenSdkCheckWorkflow(generator *gen.Generator, sdkConfig *sdk.SdkConfig, configPath string) error {
	target := filepath.Join(".github", "workflows", "threeport-sdk-check.yml")

	if sdkutil.IsExcluded(sdkConfig.ExcludeFiles, target) {
		cli.Info(fmt.Sprintf("source code generation skipped for %s", target))
		return nil
	}

	projectConfigPath, inProject, err := projectPath(configPath)
	if err != nil {
		return fmt.Errorf("failed to find SDK config %s in the project: %w", configPath, err)
	}
	if !inProject {
		cli.Warning(fmt.Sprintf(
			"%s not generated: the SDK config %s is outside the project, so a workflow cannot read it",
			target, configPath,
		))
		return nil
	}
	content := []byte(renderSdkCheckWorkflow(projectConfigPath))

	// a check compares the workflow and writes nothing
	if sdkutil.CheckEnabled() {
		return sdkutil.CheckFile(target, content, true)
	}

	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return fmt.Errorf("failed to ensure directory for %s exists: %w", target, err)
	}
	if err := os.WriteFile(target, content, 0644); err != nil {
		return fmt.Errorf("failed to write SDK check workflow to %s: %w", target, err)
	}
	cli.Info(fmt.Sprintf("SDK check workflow written to %s", target))

	return nil
}

// projectPath returns path relative to the project root, which is the working
// directory, and whether it is inside the project. Every way of writing the same
// path gives the same result, so the generated workflow does not depend on
// whether gen was given sdk-config.yaml, ./sdk-config.yaml or an absolute path.
func projectPath(path string) (string, bool, error) {
	root, err := os.Getwd()
	if err != nil {
		return "", false, fmt.Errorf("failed to get the working directory: %w", err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", false, fmt.Errorf("failed to resolve %s: %w", path, err)
	}
	relative, err := filepath.Rel(root, absolute)
	if err != nil {
		return "", false, fmt.Errorf("failed to make %s relative to %s: %w", absolute, root, err)
	}

	return filepath.ToSlash(relative), filepath.IsLocal(relative), nil
}

// renderSdkCheckWorkflow returns the workflow for a module whose SDK config is
// at configPath, relative to the project root.
func renderSdkCheckWorkflow(configPath string) string {
	if !shellSafePath.MatchString(configPath) {
		configPath = "'" + strings.ReplaceAll(configPath, "'", `'\''`) + "'"
	}

	return strings.ReplaceAll(sdkCheckWorkflowTemplate, sdkConfigPathPlaceholder, configPath)
}
