package controller

import (
	"fmt"
	"path/filepath"
	"slices"

	. "github.com/dave/jennifer/jen"
	"github.com/iancoleman/strcase"

	cli "github.com/threeport/threeport/pkg/cli/v0"
	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	"github.com/threeport/threeport/pkg/sdk/v0/util"
)

const controllerPackage = "github.com/threeport/threeport/pkg/controller/v0"

// GenReconcilerOperations generates the reconciler create, update and delete
// operation function scaffolding.
func GenReconcilerOperations(gen *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	for _, objGroup := range gen.ApiObjectGroups {
		for _, obj := range objGroup.ReconciledObjects {
			for _, version := range obj.Versions {
				f := NewFile(objGroup.ControllerPackageName)
				f.HeaderComment(sdk.HeaderCommentGenMod)

				for _, version := range obj.Versions {
					f.ImportAlias(
						fmt.Sprintf("github.com/threeport/threeport/pkg/controller/%s", version),
						"controller",
					)
				}

				createdFuncName := fmt.Sprintf("%s%sCreated", version, obj.Name)
				updatedFuncName := fmt.Sprintf("%s%sUpdated", version, obj.Name)
				deletedFuncName := fmt.Sprintf("%s%sDeleted", version, obj.Name)

				reconcilerParam := Line().Id("r").Op("*").Qual(
					controllerPackage,
					"Reconciler",
				)
				objectParam := Line().Id(strcase.ToLowerCamel(obj.Name)).Op("*").Qual(
					fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, version),
					obj.Name,
				)
				logParam := Line().Id("log").Op("*").Qual("github.com/go-logr/logr", "Logger")

				f.Comment(fmt.Sprintf(
					"%s performs reconciliation when a %s %s",
					createdFuncName,
					version,
					obj.Name,
				))
				f.Comment("has been created.")
				f.Add(reconcileOperation(
					createdFuncName,
					reconcilerParam,
					objectParam,
					logParam,
					Line(),
				))

				f.Comment(fmt.Sprintf(
					"%s performs reconciliation when a %s %s",
					updatedFuncName,
					version,
					obj.Name,
				))
				f.Comment("has been updated.")
				f.Comment("")
				f.Comment("This is called for any notifiable update, including one against an")
				f.Comment("object that is already reconciled and unchanged - the API does not")
				f.Comment("withhold those, so that a controller can be asked to revisit an object")
				f.Comment("that is marked reconciled but is not. It must therefore be safe to")
				f.Comment("invoke redundantly: check what actually needs doing and do nothing when")
				f.Comment("the answer is nothing, rather than acting on the notification itself.")
				f.Add(reconcileOperation(
					updatedFuncName,
					reconcilerParam,
					objectParam,
					logParam,
					Line(),
				))

				f.Comment(fmt.Sprintf(
					"%s performs reconciliation when a %s %s",
					deletedFuncName,
					version,
					obj.Name,
				))
				f.Comment("has been deleted.")
				f.Add(reconcileOperation(
					deletedFuncName,
					reconcilerParam,
					objectParam,
					logParam,
					Line(),
				))

				// write code to file if not excluded by SDK config
				genFilepath := filepath.Join(
					"internal",
					objGroup.ControllerShortName,
					fmt.Sprintf("%s_%s.go", version, strcase.ToSnake(obj.Name)),
				)
				if slices.Contains(sdkConfig.ExcludeFiles, genFilepath) {
					cli.Info(fmt.Sprintf("source code generation skipped for %s", genFilepath))
				} else {
					fileWritten, err := util.WriteCodeToFile(f, genFilepath, false)
					if err != nil {
						return fmt.Errorf("failed to write generated code to file %s: %w", genFilepath, err)
					}
					if fileWritten {
						cli.Info(fmt.Sprintf("source code for reconciler operation functions written to %s", genFilepath))
					} else {
						cli.Info(fmt.Sprintf("source code for reconciler operation functions already exists at %s - not overwritten", genFilepath))
					}
				}
			}
		}
	}

	return nil
}

// reconcileOperation returns one handler scaffold.
func reconcileOperation(name string, params ...Code) Code {
	// finish the pass
	return Func().Id(name).Params(params...).Params(
		List(Int64(), Error()),
	).Block(
		Return().Qual(
			controllerPackage,
			"Complete",
		).Call(),
	)
}
