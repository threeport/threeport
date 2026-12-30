package root

import (
	"fmt"

	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
)

// GenRoot generates source code at root of project. configPath is the path the
// SDK config was read from.
func GenRoot(generator *gen.Generator, sdkConfig *sdk.SdkConfig, configPath string) error {
	// generate magefile
	if err := GenMagefile(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate Magefile at project root: %w", err)
	}

	// write Dockerfile if not already present
	if err := GenDockerfile(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to write Dockerfile at project root: %w", err)
	}

	// write the workflow that checks a module for SDK drift. Core Threeport
	// pins no SDK version to check against
	if generator.Module {
		if err := GenSdkCheckWorkflow(generator, sdkConfig, configPath); err != nil {
			return fmt.Errorf("failed to generate SDK check workflow: %w", err)
		}
	}

	return nil
}
