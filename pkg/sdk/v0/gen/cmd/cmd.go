package cmd

import (
	"fmt"

	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	"github.com/threeport/threeport/pkg/sdk/v0/gen/cmd/cli"
	"github.com/threeport/threeport/pkg/sdk/v0/gen/cmd/controller"
	"github.com/threeport/threeport/pkg/sdk/v0/gen/cmd/dbmigrator"
	"github.com/threeport/threeport/pkg/sdk/v0/gen/cmd/restapi"
)

// GenCmd generates source code for cmd packages.
func GenCmd(generator *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	// generate REST API main package
	if err := restapi.GenRestApiMain(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate REST API main package: %w", err)
	}

	// generate JetStream init in REST API util package
	if err := restapi.GenUtilJetstream(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate NATS JetStream initialization code in REST API util package: %w", err)
	}

	// generate version route in REST API util package
	if err := restapi.GenUtilVersion(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate version route in REST API util package: %w", err)
	}

	// generate DB migrator main package
	if err := dbmigrator.GenDbMigratorMain(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate DB migrator main package: %w", err)
	}

	// generate DB migrator schema drift test
	if err := dbmigrator.GenDbMigratorSchemaDriftTest(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate DB migrator schema drift test: %w", err)
	}

	// generate DB migrator migrations utils
	if err := dbmigrator.GenDbMigratorUtils(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate DB migrator migration utils: %w", err)
	}

	// generate DB migrator initial DB migration
	if err := dbmigrator.GenDbMigratorMigration(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate DB migrator migration: %w", err)
	}

	// generate controller main packages
	if err := controller.GenControllerMain(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate controller main packages: %w", err)
	}

	// generate module tptctl plugin main package
	if generator.Module {
		if err := cli.GenPluginMain(generator, sdkConfig); err != nil {
			return fmt.Errorf("failed to generate module plugin main package: %w", err)
		}
	}

	// generate module tptctl plugin root command
	if generator.Module {
		if err := cli.GenPluginRootCmd(generator, sdkConfig); err != nil {
			return fmt.Errorf("failed to generate module plugin root command: %w", err)
		}
	}

	// generate module plugin version command
	if generator.Module {
		if err := cli.GenPluginVersionCmd(generator, sdkConfig); err != nil {
			return fmt.Errorf("failed to generate module plugin version command: %w", err)
		}
	}

	// generate module tptctl plugin install command
	if generator.Module {
		if err := cli.GenPluginInstallCmd(generator, sdkConfig); err != nil {
			return fmt.Errorf("failed to generate module plugin install command: %w", err)
		}
	}

	// generate module tptctl plugin uninstall command
	if generator.Module {
		if err := cli.GenPluginUninstallCmd(generator, sdkConfig); err != nil {
			return fmt.Errorf("failed to generate module plugin uninstall command: %w", err)
		}
	}

	// generate module tptctl plugin install contract test
	if generator.Module {
		if err := cli.GenPluginInstallContractTest(generator, sdkConfig); err != nil {
			return fmt.Errorf("failed to generate module plugin install contract test: %w", err)
		}
	}

	// generate module tptctl plugin CRUD commands
	if generator.Module {
		if err := cli.GenPluginCrudCmds(generator, sdkConfig); err != nil {
			return fmt.Errorf("failed to generate module plugin CRUD commands: %w", err)
		}
	}

	// generate standard commands for tptctl and module plugins
	if err := cli.GenCliCommands(generator, sdkConfig); err != nil {
		return fmt.Errorf("failed to generate tptctl commands: %w", err)
	}

	return nil
}
