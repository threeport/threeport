package root

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"

	cli "github.com/threeport/threeport/pkg/cli/v0"
	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	sdkutil "github.com/threeport/threeport/pkg/sdk/v0/util"
)

//go:embed sdk_check_workflow.yml
var sdkCheckWorkflowContent string

// GenSdkCheckWorkflow writes the GitHub Actions workflow that checks a module
// for drift from the SDK on every pull request. It is boilerplate: it is
// overwritten on every run unless the module lists it in ExcludeFiles.
func GenSdkCheckWorkflow(generator *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	target := filepath.Join(".github", "workflows", "threeport-sdk-check.yml")

	if sdkutil.IsExcluded(sdkConfig.ExcludeFiles, target) {
		cli.Info(fmt.Sprintf("source code generation skipped for %s", target))
		return nil
	}

	// a check compares the workflow and writes nothing
	if sdkutil.CheckEnabled() {
		return sdkutil.CheckFile(target, []byte(sdkCheckWorkflowContent), true)
	}

	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return fmt.Errorf("failed to ensure directory for %s exists: %w", target, err)
	}
	if err := os.WriteFile(target, []byte(sdkCheckWorkflowContent), 0644); err != nil {
		return fmt.Errorf("failed to write SDK check workflow to %s: %w", target, err)
	}
	cli.Info(fmt.Sprintf("SDK check workflow written to %s", target))

	return nil
}
