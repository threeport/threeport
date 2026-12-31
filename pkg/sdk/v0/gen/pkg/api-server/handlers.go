package apiserver

import (
	"fmt"
	"path/filepath"
	"strings"

	. "github.com/dave/jennifer/jen"
	"github.com/gertd/go-pluralize"
	"github.com/iancoleman/strcase"

	cli "github.com/threeport/threeport/pkg/cli/v0"
	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	"github.com/threeport/threeport/pkg/sdk/v0/util"
)

// GenHandlers generates all the API object handlers.
func GenHandlers(gen *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	pluralize := pluralize.NewClient()

	// a module's creates check whether the module is being uninstalled
	moduleApiName := ""
	if gen.Module {
		moduleApiName = moduleRegistrationName(sdkConfig)
	}
	for _, objCollection := range gen.VersionedApiObjectCollections {
		for _, objGroup := range objCollection.VersionedApiObjectGroups {
			f := NewFile("handlers")
			f.HeaderComment(sdk.HeaderCommentGenNoEdit)

			f.ImportAlias("github.com/labstack/echo/v4", "echo")
			f.ImportAlias("github.com/threeport/threeport/pkg/notifications/v0", "notifications")

			objectImportAlias := fmt.Sprintf("api_%s", objCollection.Version)
			f.ImportAlias(
				fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version),
				objectImportAlias,
			)

			tpApiServerLibAlias := "apiserver_lib"
			extApiServerLibAlias := "tpapiserver_lib"
			var apiServerLibAlias string
			if gen.Module {
				apiServerLibAlias = extApiServerLibAlias
			} else {
				apiServerLibAlias = tpApiServerLibAlias
			}
			f.ImportAlias(util.SetImportAlias(
				"github.com/threeport/threeport/pkg/api-server/lib/v0",
				tpApiServerLibAlias,
				extApiServerLibAlias,
				gen.Module,
			))
			f.ImportAlias(util.SetImportAlias(
				"github.com/threeport/threeport/pkg/api-server/v0/handlers",
				"handlers_v0",
				"tphandlers_v0",
				gen.Module,
			))
			f.ImportAlias(util.SetImportAlias(
				"github.com/threeport/threeport/pkg/api/v0",
				"api_v0",
				"tpapi_v0",
				gen.Module,
			))
			f.ImportAlias(util.SetImportAlias(
				"github.com/threeport/threeport/pkg/api/lib/v0",
				"api_v0_lib",
				"tpapi_v0_lib",
				gen.Module,
			))
			f.ImportAlias(util.SetImportAlias(
				"github.com/threeport/threeport/pkg/util/v0",
				"util_v0",
				"tputil_v0",
				gen.Module,
			))

			for _, apiObject := range objGroup.ApiObjects {
				// createNotify and updateNotify run inside the write's transaction
				// and return the notification the write owes. They stay empty for
				// objects without a reconciler.
				var createNotify, updateNotify *Statement
				notifyControllersUpdateHandler := &Statement{}
				deleteObjectExecution := &Statement{}

				dbLoadAssociationStatement := Null()

				if apiObject.DbLoadAssociations {
					dbLoadAssociationStatement = Dot("Preload").Call(Qual("gorm.io/gorm/clause", "Associations"))
				}

				if apiObject.Reconciler {
					// configure controller notifications
					// create notifications
					// The notification is recorded in the same transaction as the
					// write it announces, so a committed write always has one on
					// record, and Handler.WriteNotify publishes it after the commit.
					// The handler does not publish and so cannot lose it to a failed
					// publish.
					objVar := strcase.ToLowerCamel(apiObject.TypeName)
					createNotify = Comment("notify controller if reconciliation is required")
					createNotify.Line()
					createNotify.If(Op("*").Id(objVar).Dot("Reconciled")).Block(
						Return(Nil(), Nil()),
					)
					createNotify.Line()
					createNotify.Return(newNotification(gen.ModulePath, objGroup.Name, objVar, "NotificationOperationCreated", apiObject.CreateSubject))

					// The object's Reconciled field is deliberately not part of this
					// condition. Nothing sets it back to false when a spec field is
					// edited, so gating on it swallowed the notification for every
					// object already marked reconciled - leaving no way to make a
					// controller revisit one that is marked reconciled but is not.
					// Reconcilers are expected to be safe to invoke on an object
					// that needs nothing, and to do nothing when that is the case.
					updateNotify = Comment("notify controller if the update is notifiable")
					updateNotify.Line()
					updateNotify.Var().Id("notify").Bool()
					updateNotify.Line()
					updateNotify.List(Id("notify"), Id("changed")).Op("=").Qual(
						"github.com/threeport/threeport/pkg/api/lib/v0",
						"ObjectUpdateNotifiable",
					).Call(
						Id("prev"+apiObject.TypeName),
						Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
					)
					updateNotify.Line()
					updateNotify.If(Op("!").Id("notify")).Block(
						Return(Nil(), Nil()),
					)
					updateNotify.Line()
					updateNotify.Return(newNotification(
						gen.ModulePath,
						objGroup.Name,
						fmt.Sprintf("existing%s", apiObject.TypeName),
						"NotificationOperationUpdated",
						apiObject.UpdateSubject,
					))

					notifyControllersUpdateHandler = Comment("log other fields changed when reconciled becomes true")
					notifyControllersUpdateHandler.Line()
					notifyControllersUpdateHandler.If(Len(Id("changed")).Op(">").Lit(0)).Block(
						Do(func(s *Statement) {
							if gen.Module {
								s.Id("h").Dot("Handler")
							} else {
								s.Id("h")
							}
						}).Dot("Logger").Dot("Warn").Call(
							Lit("reconciled became true with other fields changed"),
							Qual("go.uber.org/zap", "Strings").Call(Lit("fields"), Id("changed")),
						),
					)

					// schedule for deletion
					deleteObjectExecution = &Statement{}
					emitPreCheckBlockingRefs(deleteObjectExecution, strcase.ToLowerCamel(apiObject.TypeName), gen.Module)
					deleteObjectExecution.Comment("schedule for deletion if not already scheduled")
					deleteObjectExecution.Line()
					deleteObjectExecution.Comment("if scheduled and reconciled, delete object from DB")
					deleteObjectExecution.Line()
					deleteObjectExecution.Comment("if scheduled but not reconciled, return 409 (controller is working on it)")
					deleteObjectExecution.Line()
					deleteObjectExecution.If(Id(strcase.ToLowerCamel(apiObject.TypeName)).Dot("DeletionScheduled").Op("==").Nil()).Block(
						refuseDeleteCheck(strcase.ToLowerCamel(apiObject.TypeName), gen.Module),
						Comment("schedule for deletion"),
						Id("reconciled").Op(":=").Lit(false),
						Id("timestamp").Op(":=").Qual("time", "Now").Call().Dot("UTC").Call(),
						Id(fmt.Sprintf("scheduled%s", apiObject.TypeName)).Op(":=").Qual(
							fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version),
							apiObject.TypeName,
						).Values(
							Dict{
								Line().Id("Reconciliation"): Qual(
									"github.com/threeport/threeport/pkg/api/v0",
									"Reconciliation",
								).Values(
									Dict{
										Id("Reconciled"):        Op("&").Id("reconciled"),
										Id("DeletionScheduled"): Op("&").Id("timestamp"),
									},
								),
							},
						),
						If(
							Id("result").Op(":=").Add(wrapNotifyingWrite(
								gen.Module,
								If(
									Err().Op(":=").Id("db").Dot("Model").Call(
										Op("&").Id(strcase.ToLowerCamel(apiObject.TypeName)),
									).Dot("Updates").Call(
										Op("&").Id(fmt.Sprintf("scheduled%s", apiObject.TypeName)),
									).Dot("Error"),
									Err().Op("!=").Nil(),
								).Block(
									Return(Nil(), Err()),
								),
								Comment("notify controller"),
								Return(newNotification(
									gen.ModulePath,
									objGroup.Name,
									strcase.ToLowerCamel(apiObject.TypeName),
									"NotificationOperationDeleted",
									fmt.Sprintf("%sDeleteSubject", apiObject.TypeName),
								)),
							)),
							Id("result").Dot("Error").Op("!=").Nil(),
						).BlockFunc(func(h *Group) {
							emitBlockedDeleteCheck(h, gen.Module, blockedDeleteCheckSchedule)
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating scheduled deletion"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating scheduled deletion"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c"), Nil(), Id("result").Dot("Error"), Id("fullyQualifiedType")))
						}),
					).Else().Block(
						If(Id(strcase.ToLowerCamel(apiObject.TypeName)).Dot("DeletionConfirmed").Op("==").Nil()).Block(
							Comment("if deletion scheduled but not reconciled, return 409 - deletion"),
							Comment("already underway"),
							Return(
								Qual(
									"github.com/threeport/threeport/pkg/api-server/lib/v0",
									"ResponseStatus409",
								).Call(
									Id("c"),
									Nil(),
									Qual("errors", "New").Call(Qual("fmt", "Sprintf").Call(
										Line().Lit("object with ID %d %s"),
										Line().Op("*").Id(strcase.ToLowerCamel(apiObject.TypeName)).Dot("ID"),
										Line().Qual(
											"github.com/threeport/threeport/pkg/api/v0",
											"ErrMsgAlreadyBeingDeleted",
										),
										Line(),
									)),
									Id("fullyQualifiedType"),
								),
							),
						).Else().Block(
							Comment("object scheduled for deletion and confirmed - it can be deleted"),
							Comment("from DB"),
							If(
								Id("result").Op(":=").Add(wrapSerializationRetry(gen.Module, Id("db").Dot("Delete").Call(Op("&").Id(strcase.ToLowerCamel(apiObject.TypeName))))),
								Id("result").Dot("Error").Op("!=").Nil(),
							).BlockFunc(func(h *Group) {
								if gen.Module {
									h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error deleting object"),
										Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
									)
								} else {
									h.Id("h").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error deleting object"),
										Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
									)
								}
								emitBlockedDeleteCheck(h, gen.Module, blockedDeleteCheckBackstop)
								h.Comment("check if this is a custom HTTP error with specific status code")
								h.Var().Id("httpErr").Op("*").Qual(
									"github.com/threeport/threeport/pkg/util/v0",
									"HttpError",
								)
								h.If(Qual("errors", "As").Call(Id("result").Dot("Error"), Op("&").Id("httpErr"))).Block(
									Return(Qual(
										"github.com/threeport/threeport/pkg/api-server/lib/v0",
										"ResponseStatusErr",
									).Call(
										Line().Id("httpErr").Dot("GetStatusCode").Call(),
										Id("c"),
										Nil(),
										Id("result").Dot("Error"),
										Id("fullyQualifiedType").Op(",").Line(),
									)),
								)
								h.Return(Qual(
									"github.com/threeport/threeport/pkg/api-server/lib/v0",
									"ResponseStatus500",
								).Call(Id("c"), Nil(), Id("result").Dot("Error"), Id("fullyQualifiedType")))
							}),
						),
					)
				} else {
					// delete object that doesn't require scheduling (no reconciler)
					deleteObjectExecution = Comment("delete object")
					deleteObjectExecution.Line()
					deleteObjectExecution.If(
						Id("result").Op(":=").Add(wrapSerializationRetry(gen.Module, Id("db").Dot("Delete").Call(Op("&").Id(strcase.ToLowerCamel(apiObject.TypeName))))),
						Id("result").Dot("Error").Op("!=").Nil(),
					).BlockFunc(func(h *Group) {
						if gen.Module {
							h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error deleting object"),
								Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
							)
						} else {
							h.Id("h").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error deleting object"),
								Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
							)
						}
						emitBlockedDeleteCheck(h, gen.Module, blockedDeleteCheckSole)
						h.Comment("check if this is a custom HTTP error with specific status code")
						h.Var().Id("httpErr").Op("*").Qual(
							"github.com/threeport/threeport/pkg/util/v0",
							"HttpError",
						)
						h.If(Qual("errors", "As").Call(Id("result").Dot("Error"), Op("&").Id("httpErr"))).Block(
							Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatusErr",
							).Call(
								Line().Id("httpErr").Dot("GetStatusCode").Call(),
								Id("c"),
								Nil(),
								Id("result").Dot("Error"),
								Id("fullyQualifiedType").Op(",").Line(),
							)),
						)
						h.Return(Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"ResponseStatus500",
						).Call(Id("c"), Nil(), Id("result").Dot("Error"), Id("fullyQualifiedType")))
					})
				}

				instanceCheck := false
				if apiObject.DefinedInstanceDefinition {
					instanceCheck = true
				}
				deleteObjectChecks := &Statement{}
				if instanceCheck {
					instancesName := strings.TrimSuffix(apiObject.TypeName, "Definition") + "Instances"
					deleteObjectChecks = If(
						Id("result").Op(":=").Do(func(s *Statement) {
							if gen.Module {
								s.Id("h").Dot("Handler")
							} else {
								s.Id("h")
							}
						}).Dot("RequestDB").Call(Id("c")).Dot("Preload").Call(
							Lit(instancesName),
						).Dot("First").Call(Op("&").Id(
							strcase.ToLowerCamel(apiObject.TypeName),
						).Op(",").Id(fmt.Sprintf(
							"%sID", strcase.ToLowerCamel(apiObject.TypeName),
						))).Op(";").Id("result").Dot("Error").Op("!=").Nil().BlockFunc(func(h *Group) {
							h.If(
								Id("errors").Dot("Is").Call(Id("result").Dot("Error").Op(",").Qual(
									"gorm.io/gorm",
									"ErrRecordNotFound",
								)).Block(
									Return(Qual(
										"github.com/threeport/threeport/pkg/api-server/lib/v0",
										"ResponseStatus404",
									).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")),
									),
								),
							)
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")))
						}),
					).Line()
					deleteObjectChecks.Line()
					deleteObjectChecks.Comment("check to make sure no dependent instances exist for this definition")
					deleteObjectChecks.Line()
					deleteObjectChecks.If(
						Len(Id(strcase.ToLowerCamel(apiObject.TypeName)).Dot(instancesName)).Op("!=").Lit(0).Block(
							Id("err").Op(":=").Qual("errors", "New").Call(
								Lit(fmt.Sprintf(
									"%s has related %s - ",
									strcase.ToDelimited(apiObject.TypeName, ' '),
									strcase.ToDelimited(instancesName, ' '),
								)).Op("+").Qual(
									"github.com/threeport/threeport/pkg/api/v0",
									"ErrMsgDeleteBlocked",
								),
							),
							Return().Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus409",
							).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType")),
						),
					)
					deleteObjectChecks.Line()
				} else {
					deleteObjectChecks = If(
						Id("result").Op(":=").Do(func(s *Statement) {
							if gen.Module {
								s.Id("h").Dot("Handler")
							} else {
								s.Id("h")
							}
						}).Dot("RequestDB").Call(Id("c")).
							Dot("First").Call(Op("&").Id(
							strcase.ToLowerCamel(apiObject.TypeName),
						).Op(",").Id(fmt.Sprintf(
							"%sID", strcase.ToLowerCamel(apiObject.TypeName),
						))).Op(";").Id("result").Dot("Error").Op("!=").Nil().BlockFunc(func(h *Group) {
							h.If(
								Id("errors").Dot("Is").Call(Id("result").Dot("Error").Op(",").Qual(
									"gorm.io/gorm",
									"ErrRecordNotFound",
								)).Block(
									Return(Qual(
										"github.com/threeport/threeport/pkg/api-server/lib/v0",
										"ResponseStatus404",
									).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")),
									),
								),
							)
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")))
						}),
					).Line()
				}

				f.Comment("///////////////////////////////////////////////////////////////////////////////")
				f.Comment(apiObject.TypeName)
				f.Comment("///////////////////////////////////////////////////////////////////////////////")
				f.Line()
				// get object versions
				f.Comment(fmt.Sprintf(
					"@Summary %s gets the supported versions for the %s API.",
					apiObject.GetVersionHandlerName,
					strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@Description Get the supported API versions for %s.",
					pluralize.Pluralize(strcase.ToDelimited(apiObject.TypeName, ' '), 2, false),
				))
				f.Comment(fmt.Sprintf(
					"@ID %s-get-versions", strcase.ToLowerCamel(apiObject.TypeName),
				))
				f.Comment("@Produce json")
				f.Comment(fmt.Sprintf(
					"@Success 200 {object} %s.ApiObjectVersions \"OK\"",
					apiServerLibAlias,
				))
				if gen.Module {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/versions [GET]",
						util.RestPath(sdkConfig.ApiNamespace),
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				} else {
					f.Comment(fmt.Sprintf(
						"@Router /%s/versions [GET]", pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				}
				f.Func().Params(
					Id("h").Id("Handler"),
				).Id(apiObject.GetVersionHandlerName).Params(
					Id("c").Qual(
						"github.com/labstack/echo/v4",
						"Context",
					),
				).Parens(List(
					Error(),
				)).Block(
					Return(
						Id("c").Dot("JSON").Call(
							Qual("net/http", "StatusOK"),
							Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ObjectVersions",
							).Index(String().Call(Qual(
								fmt.Sprintf(
									"%s/pkg/api/%s",
									gen.ModulePath,
									objCollection.Version,
								),
								fmt.Sprintf(
									"ObjectType%s", apiObject.TypeName,
								),
							))),
						),
					),
				)
				// add object handler
				f.Comment(fmt.Sprintf(
					"@Summary adds a new %s.", strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@Description Add a new %s to the Threeport database.",
					strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@ID add-%s-%s", objCollection.Version, strcase.ToLowerCamel(apiObject.TypeName),
				))
				f.Comment("@Accept json")
				f.Comment("@Produce json")
				f.Comment(fmt.Sprintf(
					"@Param %[1]s body %[2]s.%[3]s true \"%[3]s object\"",
					strcase.ToLowerCamel(apiObject.TypeName),
					//objCollection.Version,
					objectImportAlias,
					apiObject.TypeName,
				))
				f.Comment("@Success 201 {object} v0.Response \"Created\"")
				f.Comment("@Failure 400 {object} v0.Response \"Bad Request\"")
				f.Comment("@Failure 409 {object} v0.Response \"Conflict\"")
				f.Comment("@Failure 500 {object} v0.Response \"Internal Server Error\"")
				if gen.Module {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/%s [POST]",
						util.RestPath(sdkConfig.ApiNamespace),
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				} else {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s [POST]",
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				}
				f.Func().Params(
					Id("h").Id("Handler"),
				).Id(apiObject.AddHandlerName).Params(
					Id("c").Qual(
						"github.com/labstack/echo/v4",
						"Context",
					),
				).Parens(List(
					Error(),
				)).BlockFunc(func(g *Group) {
					g.Id("objectType").Op(":=").Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						fmt.Sprintf("ObjectType%s", apiObject.TypeName))
					g.Id("fullyQualifiedType").Op(":=").Id("new").Call(Qual(fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version), apiObject.TypeName)).Dot("GetFullyQualifiedType").Call()
					g.Var().Id(strcase.ToLowerCamel(apiObject.TypeName)).Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						apiObject.TypeName,
					)
					g.Line()
					g.Comment("check for empty payload, unsupported fields, GORM Model fields, optional associations, etc.")
					if gen.Module {
						g.If(Id("id").Op(",").Id("err").Op(":=").Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"PayloadCheck",
						).Call(List(
							Id("c"),
							Lit(true),
							Lit(false),
							Id("objectType"),
							Id(strcase.ToLowerCamel(apiObject.TypeName)),
						)).Op(";").Id("err").Op("!=").Nil()).BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error performing payload check"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error performing payload check"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatusErr",
							).Call(Id("id").Op(",").Id("c").Op(",").Nil(), Qual(
								"errors",
								"New",
							).Call(Id("err").Dot("Error").Call()).Op(",").Id("fullyQualifiedType")))
						})
					} else {
						g.If(Id("id").Op(",").Id("err").Op(":=").Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"PayloadCheck",
						).Call(List(
							Id("c"),
							Lit(false),
							Lit(false),
							Id("objectType"),
							Id(strcase.ToLowerCamel(apiObject.TypeName)),
						)).Op(";").Id("err").Op("!=").Nil()).BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error performing payload check"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error performing payload check"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatusErr",
							).Call(Id("id").Op(",").Id("c").Op(",").Nil(), Qual(
								"errors",
								"New",
							).Call(Id("err").Dot("Error").Call()).Op(",").Id("fullyQualifiedType")))
						})
					}
					g.Line()
					g.If(Id("err").Op(":=").Id("c").Dot("Bind").Call(
						Op("&").Id(strcase.ToLowerCamel(apiObject.TypeName)),
					).Op(";").Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
						if gen.Module {
							h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error binding object"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						} else {
							h.Id("h").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error binding object"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						}
						h.Return(Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"ResponseStatusBindErr",
						).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
					}))
					g.Line()
					g.Comment("check for missing required fields")
					g.If(Id("id").Op(",").Id("err").Op(":=").Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"ValidateBoundData",
					).Call(Id("c").Op(",").Id(strcase.ToLowerCamel(apiObject.TypeName)).Op(",").Id("objectType")).Op(";").
						Id("err").Op("!=").Nil(),
					).BlockFunc(func(h *Group) {
						if gen.Module {
							h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error validating bound data"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						} else {
							h.Id("h").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error validating bound data"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						}
						h.Return(Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"ResponseStatusErr",
						).Call(Id("id").Op(",").Id("c").Op(",").Nil().Op(",").Qual(
							"errors",
							"New",
						).Call(Id("err").Dot("Error").Call()).Op(",").Id("fullyQualifiedType")))
					})
					g.Line()
					g.Comment("persist to DB")
					g.If(Id("result").Op(":=").Add(wrapCreateRetry(
						moduleApiName,
						strcase.ToLowerCamel(apiObject.TypeName),
						createNotify,
					)).Op(";").Id("result").Dot("Error").Op("!=").Nil()).BlockFunc(func(h *Group) {
						if gen.Module {
							h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error creating object"),
								Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
							)
						} else {
							h.Id("h").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error creating object"),
								Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
							)
						}
						h.Comment("check if this is a custom HTTP error with specific status code")
						h.Var().Id("httpErr").Op("*").Qual(
							"github.com/threeport/threeport/pkg/util/v0",
							"HttpError",
						)
						h.If(Qual("errors", "As").Call(Id("result").Dot("Error"), Op("&").Id("httpErr"))).Block(
							Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatusErr",
							).Call(
								Line().Id("httpErr").Dot("GetStatusCode").Call(),
								Id("c"),
								Nil(),
								Id("result").Dot("Error"),
								Id("fullyQualifiedType").Op(",").Line(),
							)),
						)
						emitWriteErrorResponse(
							h,
							gen.Module,
							fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version),
							apiObject.TypeName,
						)
					})
					g.Line()
					g.Comment("the write has committed; bring any process state that mirrors the")
					g.Comment("database in line before answering, so a caller that gets a 200 can")
					g.Comment("rely on it. A persist hook cannot do this: it runs inside the")
					g.Comment("transaction, so it would act on a write that may never commit.")
					g.Add(postCommitReconcile("Create", apiObject.TypeName, gen.Module))
					g.Line()
					g.Id("response").Op(",").Id("err").Op(":=").Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"CreateResponse",
					).Call(
						Line().Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"SingleObjectMeta",
						).Call(),
						Line().Id(strcase.ToLowerCamel(apiObject.TypeName)),
						Line().Id("fullyQualifiedType"),
						Line(),
					)
					g.If(Id("err").Op("!=").Nil()).BlockFunc(func(h *Group) {
						if gen.Module {
							h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error creating response"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						} else {
							h.Id("h").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error creating response"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						}
						h.Return(Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"ResponseStatus500",
						).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
					})
					g.Line()
					g.Return(Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"ResponseStatus201",
					).Call(Id("c").Op(",").Op("*").Id("response")))
				})
				// get all objects handler
				f.Comment(fmt.Sprintf(
					"@Summary gets all %s.",
					pluralize.Pluralize(strcase.ToDelimited(apiObject.TypeName, ' '), 2, false),
				))
				f.Comment(fmt.Sprintf(
					"@Description Get all %s from the Threeport database.",
					pluralize.Pluralize(strcase.ToDelimited(apiObject.TypeName, ' '), 2, false),
				))
				f.Comment(fmt.Sprintf(
					"@ID get-%s-%s",
					objCollection.Version,
					pluralize.Pluralize(strcase.ToLowerCamel(apiObject.TypeName), 2, false),
				))
				f.Comment("@Accept json")
				f.Comment("@Produce json")
				f.Comment(fmt.Sprintf(
					"@Param %s query string false \"filter by exact %s name (case sensitive)\"",
					"name", // TODO: get fields from model for query params
					strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment("@Success 200 {object} v0.Response \"OK\"")
				f.Comment("@Failure 400 {object} v0.Response \"Bad Request\"")
				f.Comment("@Failure 500 {object} v0.Response \"Internal Server Error\"")
				if gen.Module {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/%s [GET]",
						util.RestPath(sdkConfig.ApiNamespace),
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				} else {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s [GET]",
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				}
				f.Func().Params(
					Id("h").Id("Handler"),
				).Id(apiObject.GetAllHandlerName).Params(
					Id("c").Qual(
						"github.com/labstack/echo/v4",
						"Context",
					),
				).Parens(List(
					Error(),
				)).Block(
					Id("fullyQualifiedType").Op(":=").Id("new").Call(Qual(fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version), apiObject.TypeName)).Dot("GetFullyQualifiedType").Call(),
					Line(),
					Comment("get pagination parameters"),
					Id("pageParams").Op(",").Id("err").Op(":=").Id("c").Assert(Op("*").Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"CustomContext",
					)).Dot("GetPaginationParams").Call(),
					If(Id("err").Op("!=").Nil().Block(
						Return(Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"ResponseStatus400",
						).Call(Id("c").Op(",").Id("pageParams").Op(",").Id("err").Op(",").Id("fullyQualifiedType"))),
					)),
					Line(),
					Comment("bind filter"),
					Var().Id("filter").Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						apiObject.TypeName,
					),
					If(Id("err").Op(":=").Id("c").Dot("Bind").Call(Op("&").Id("filter")).Op(";").Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
						if gen.Module {
							h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error binding filter"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						} else {
							h.Id("h").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error binding filter"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						}
						// bind failures on the list endpoint reflect malformed or
						// unknown query params; return 400 so the caller sees a
						// client-input error, not an internal server error
						h.Return(Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"ResponseStatus400",
						).Call(Id("c").Op(",").Id("pageParams").Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
					})),
					Line(),
					Id("pagination").Op(":=").New(Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"Pagination",
					)),
					Id("pagination").Dot("Limit").Op("=").Id("pageParams").Dot("Limit"),
					Line(),
					Id("records").Op(":=").Op("&").Index().Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						apiObject.TypeName,
					).Values(),
					Var().Id("returnedCount").Int64(),
					Line(),
					Switch().Block(
						Case(Id("pageParams").Dot("QueryId").Op("==").Lit("")).Block(
							Comment("no query ID provided, so the client is not requesting a specific page of results"),
							Comment("count total number of objects"),
							Var().Id("totalCount").Int64(),
							If(Id("result").Op(":=").Do(func(s *Statement) {
								if gen.Module {
									s.Id("h").Dot("Handler")
								} else {
									s.Id("h")
								}
							}).Dot("RequestDB").Call(Id("c")).Dot("Model").Call(
								Op("&").Qual(
									fmt.Sprintf(
										"%s/pkg/api/%s",
										gen.ModulePath,
										objCollection.Version,
									),
									apiObject.TypeName,
								).Values(),
							).Dot("Where").Call(Op("&").Id("filter")).Dot("Count").Call(Op("&").Id("totalCount")),
								Id("result").Dot("Error").Op("!=").Nil().BlockFunc(func(h *Group) {
									if gen.Module {
										h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
											Lit("handler error: error counting objects"),
											Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
										)
									} else {
										h.Id("h").Dot("Logger").Dot("Error").Call(
											Lit("handler error: error counting objects"),
											Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
										)
									}
									h.Return(Qual(
										"github.com/threeport/threeport/pkg/api-server/lib/v0",
										"ResponseStatus500",
									).Call(Id("c").Op(",").Id("pageParams").Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")))
								}),
							),
							Line(),
							Comment("see if total count is greater than the limit"),
							Id("pagination").Dot("HasMore").Op("=").Id("totalCount").Op(">").Id("pagination").Dot("Limit"),
							Line(),
							Switch(Id("pagination").Dot("HasMore")).Block(
								Case(Lit(false)).Block(
									Comment("if we don't have to paginate, return all records"),
									If(Id("result").Op(":=").Do(func(s *Statement) {
										if gen.Module {
											s.Id("h").Dot("Handler")
										} else {
											s.Id("h")
										}
									}).Dot("RequestDB").Call(Id("c")).Dot("Order").Call(Lit("ID asc")).Dot("Where").Call(Op("&").Id("filter")).Dot("Find").Call(Id("records")),
										Id("result").Dot("Error").Op("!=").Nil(),
									).BlockFunc(func(h *Group) {
										if gen.Module {
											h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
												Lit("handler error: error finding objects"),
												Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
											)
										} else {
											h.Id("h").Dot("Logger").Dot("Error").Call(
												Lit("handler error: error finding objects"),
												Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
											)
										}
										h.Return(Qual(
											"github.com/threeport/threeport/pkg/api-server/lib/v0",
											"ResponseStatus500",
										).Call(Id("c").Op(",").Id("pageParams").Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")))
									}),
									Id("returnedCount").Op("=").Int64().Call(Len(Op("*").Id("records"))),
								),
								Case(Lit(true)).Block(
									Comment("dispatch to the configured pagination strategy to fetch the first page"),
									Id("queryTable").Op(":=").Id("filter").Dot("TableName").Call(),
									List(Id("queryId"), Id("count"), Id("err")).Op(":=").Do(func(s *Statement) {
										if gen.Module {
											s.Id("h").Dot("Handler")
										} else {
											s.Id("h")
										}
									}).Dot("DispatchGetPaginatedRecords").Call(
										// the page reads through the same request-scoped, filtered db the
										// count used, so both see one set of rows
										Do(func(s *Statement) {
											if gen.Module {
												s.Id("h").Dot("Handler")
											} else {
												s.Id("h")
											}
										}).Dot("RequestDB").Call(Id("c")).Dot("Model").Call(
											Op("&").Qual(
												fmt.Sprintf(
													"%s/pkg/api/%s",
													gen.ModulePath,
													objCollection.Version,
												),
												apiObject.TypeName,
											).Values(),
										).Dot("Where").Call(Op("&").Id("filter")),
										Id("records"),
										Id("queryTable"),
										Id("pageParams"),
									),
									If(Id("err").Op("!=").Nil()).BlockFunc(paginationErrorResponse(gen)),
									Id("pagination").Dot("QueryId").Op("=").Id("queryId"),
									Id("returnedCount").Op("=").Id("count"),
									Line(),
									Comment("set the cursor for the next page of results"),
									If(Len(Op("*").Id("records")).Op(">").Lit(0)).Block(
										Id("pagination").Dot("NextCursor").Op("=").Op("*").Parens(Op("*").Id("records")).Index(
											Len(Op("*").Id("records")).Op("-").Lit(1),
										).Dot("ID"),
									).Else().Block(
										Id("pagination").Dot("NextCursor").Op("=").Lit(0),
									),
								),
							),
						),
						Case(Id("pageParams").Dot("QueryId").Op("!=").Lit("").Op("&&").Id("pageParams").Dot("Cursor").Op("==").Lit(0)).Block(
							Comment("client provided a query ID but no cursor, so we cannot fetch the next page of results"),
							Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus400",
							).Call(Id("c").Op(",").Id("pageParams").Op(",").Qual("errors", "New").Call(
								Lit("cursor is required when query ID is provided"),
							).Op(",").Id("fullyQualifiedType"))),
						),
						Case(Id("pageParams").Dot("QueryId").Op("!=").Lit("").Op("&&").Id("pageParams").Dot("Cursor").Op("!=").Lit(0)).Block(
							Comment("continuation: dispatch to the configured pagination strategy to fetch the next page"),
							Id("queryTable").Op(":=").Id("filter").Dot("TableName").Call(),
							List(Id("queryId"), Id("count"), Id("err")).Op(":=").Do(func(s *Statement) {
								if gen.Module {
									s.Id("h").Dot("Handler")
								} else {
									s.Id("h")
								}
							}).Dot("DispatchGetPaginatedRecords").Call(
								// the page reads through the same request-scoped, filtered db the
								// count used, so both see one set of rows
								Do(func(s *Statement) {
									if gen.Module {
										s.Id("h").Dot("Handler")
									} else {
										s.Id("h")
									}
								}).Dot("RequestDB").Call(Id("c")).Dot("Model").Call(
									Op("&").Qual(
										fmt.Sprintf(
											"%s/pkg/api/%s",
											gen.ModulePath,
											objCollection.Version,
										),
										apiObject.TypeName,
									).Values(),
								).Dot("Where").Call(Op("&").Id("filter")),
								Id("records"),
								Id("queryTable"),
								Id("pageParams"),
							),
							If(Id("err").Op("!=").Nil()).BlockFunc(paginationErrorResponse(gen)),
							Id("pagination").Dot("QueryId").Op("=").Id("queryId"),
							Id("returnedCount").Op("=").Id("count"),
							Line(),
							Comment("set the cursor for the next page of results"),
							If(Len(Op("*").Id("records")).Op(">").Lit(0)).Block(
								Id("pagination").Dot("NextCursor").Op("=").Op("*").Parens(Op("*").Id("records")).Index(
									Len(Op("*").Id("records")).Op("-").Lit(1),
								).Dot("ID"),
							).Else().Block(
								Id("pagination").Dot("NextCursor").Op("=").Lit(0),
							),
							Line(),
							Comment("see if we fetched the last of the records"),
							Id("pagination").Dot("HasMore").Op("=").Id("returnedCount").Op(">=").Id("pagination").Dot("Limit"),
						),
					),
					Line(),
					Comment("construct response"),
					Id("response").Op(",").Id("err").Op(":=").Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"CreateResponse",
					).Call(
						Line().Op("&").Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"Meta",
						).Values(Dict{
							Id("ObjectCount"): Id("returnedCount"),
							Id("Pagination"):  Op("*").Id("pagination"),
						}),
						Line().Op("*").Id("records"),
						Line().Id("fullyQualifiedType"),
						Line(),
					),
					If(Id("err").Op("!=").Nil()).BlockFunc(func(h *Group) {
						if gen.Module {
							h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error creating response"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						} else {
							h.Id("h").Dot("Logger").Dot("Error").Call(
								Lit("handler error: error creating response"),
								Qual("go.uber.org/zap", "Error").Call(Id("err")),
							)
						}
						h.Return(Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"ResponseStatus500",
						).Call(Id("c").Op(",").Id("pageParams").Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
					}),
					Line(),
					Return(Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"ResponseStatus200",
					).Call(Id("c").Op(",").Op("*").Id("response"))),
				)
				// get object handler
				f.Comment(fmt.Sprintf(
					"@Summary gets a %s.", strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@Description Get a particular %s from the database.",
					strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@ID get-%s-%s", objCollection.Version, strcase.ToLowerCamel(apiObject.TypeName),
				))
				f.Comment("@Accept json")
				f.Comment("@Produce json")
				f.Comment("@Param id path int true \"ID\"")
				f.Comment("@Success 200 {object} v0.Response \"OK\"")
				f.Comment("@Failure 400 {object} v0.Response \"Bad Request\"")
				f.Comment("@Failure 404 {object} v0.Response \"Not Found\"")
				f.Comment("@Failure 500 {object} v0.Response \"Internal Server Error\"")
				if gen.Module {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/%s/{id} [GET]",
						util.RestPath(sdkConfig.ApiNamespace),
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				} else {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/{id} [GET]",
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				}
				f.Func().Params(
					Id("h").Id("Handler"),
				).Id(apiObject.GetOneHandlerName).Params(
					Id("c").Qual(
						"github.com/labstack/echo/v4",
						"Context",
					),
				).Parens(List(
					Error(),
				)).Block(
					Id("fullyQualifiedType").Op(":=").Id("new").Call(Qual(fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version), apiObject.TypeName)).Dot("GetFullyQualifiedType").Call(),
					parseObjectID(apiObject.TypeName),
					Var().Id(strcase.ToLowerCamel(apiObject.TypeName)).Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						apiObject.TypeName,
					),
					If(
						// TODO: thread selective preloads through apiserver_lib.QueryScopes
						// (e.g. ?expand=kubernetesWorkloadInstance) so clients can opt in
						// per request instead of the codegen-baked dbLoadAssociationStatement
						// default.
						Id("result").Op(":=").Do(func(s *Statement) {
							if gen.Module {
								s.Id("h").Dot("Handler")
							} else {
								s.Id("h")
							}
						}).Dot("RequestDB").Call(Id("c")).Add(dbLoadAssociationStatement).Op(".").Line().
							Id("First").Call(Op("&").Id(strcase.ToLowerCamel(apiObject.TypeName)).Op(",").Id(fmt.Sprintf(
							"%sID", strcase.ToLowerCamel(apiObject.TypeName),
						))).Op(";").Id("result").Dot("Error").Op("!=").Nil().BlockFunc(func(h *Group) {
							h.If(
								Id("errors").Dot("Is").Call(Id("result").Dot("Error").Op(",").Qual(
									"gorm.io/gorm",
									"ErrRecordNotFound",
								)).Block(
									Return(Qual(
										"github.com/threeport/threeport/pkg/api-server/lib/v0",
										"ResponseStatus404",
									).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")),
									)),
							)
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")))
						}),
						Line(),
						Line(),
						Id("response").Op(",").Id("err").Op(":=").Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"CreateResponse",
						).Call(
							Line().Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"SingleObjectMeta",
							).Call(),
							Line().Id(strcase.ToLowerCamel(apiObject.TypeName)),
							Line().Id("fullyQualifiedType"),
							Line(),
						),
						If(Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating response"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating response"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
						})),
						Line(),
						Line(),
						Return(Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"ResponseStatus200",
						).Call(Id("c").Op(",").Op("*").Id("response"))),
					),
				)
				// update object handler
				f.Comment(fmt.Sprintf(
					"@Summary updates specific fields for an existing %s.", strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@Description Update a %s in the database.  Provide one or more fields to update.",
					strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@Description Note: This API endpint is for updating %s objects only.",
					strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment("@Description Request bodies that include related objects will be accepted, however")
				f.Comment("@Description the related objects will not be changed.  Call the patch or put method for")
				f.Comment("@Description each particular existing object to change them.")
				f.Comment(fmt.Sprintf(
					"@ID update-%s-%s", objCollection.Version, strcase.ToLowerCamel(apiObject.TypeName),
				))
				f.Comment("@Accept json")
				f.Comment("@Produce json")
				f.Comment("@Param id path int true \"ID\"")
				f.Comment(fmt.Sprintf(
					"@Param %[1]s body %[2]s.%[3]s true \"%[3]s object\"",
					strcase.ToLowerCamel(apiObject.TypeName),
					//objCollection.Version,
					objectImportAlias,
					apiObject.TypeName,
				))
				f.Comment("@Success 200 {object} v0.Response \"OK\"")
				f.Comment("@Failure 400 {object} v0.Response \"Bad Request\"")
				f.Comment("@Failure 404 {object} v0.Response \"Not Found\"")
				f.Comment("@Failure 409 {object} v0.Response \"Conflict\"")
				f.Comment("@Failure 500 {object} v0.Response \"Internal Server Error\"")
				if gen.Module {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/%s/{id} [PATCH]",
						util.RestPath(sdkConfig.ApiNamespace),
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				} else {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/{id} [PATCH]",
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				}
				f.Func().Params(
					Id("h").Id("Handler"),
				).Id(apiObject.PatchHandlerName).Params(
					Id("c").Qual(
						"github.com/labstack/echo/v4",
						"Context",
					),
				).Parens(List(
					Error(),
				)).BlockFunc(func(g *Group) {
					g.Id("objectType").Op(":=").Qual(fmt.Sprintf(
						"%s/pkg/api/%s",
						gen.ModulePath,
						objCollection.Version,
					),
						fmt.Sprintf("ObjectType%s", apiObject.TypeName))
					g.Id("fullyQualifiedType").Op(":=").Id("new").Call(Qual(fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version), apiObject.TypeName)).Dot("GetFullyQualifiedType").Call()
					g.Add(parseObjectID(apiObject.TypeName))
					g.Var().Id(fmt.Sprintf("existing%s", apiObject.TypeName)).Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						apiObject.TypeName,
					)
					g.If(
						// TODO: figure out preload objects
						Id("result").Op(":=").Do(func(s *Statement) {
							if gen.Module {
								s.Id("h").Dot("Handler")
							} else {
								s.Id("h")
							}
						}).Dot("RequestDB").Call(Id("c")).
							Dot("First").Call(Op("&").Id(fmt.Sprintf("existing%s", apiObject.TypeName)).Op(",").Id(fmt.Sprintf(
							"%sID", strcase.ToLowerCamel(apiObject.TypeName),
						))).Op(";").Id("result").Dot("Error").Op("!=").Nil().BlockFunc(func(h *Group) {
							h.If(
								Id("errors").Dot("Is").Call(Id("result").Dot("Error").Op(",").Qual(
									"gorm.io/gorm",
									"ErrRecordNotFound",
								)).Block(
									Return(Qual(
										"github.com/threeport/threeport/pkg/api-server/lib/v0",
										"ResponseStatus404",
									).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")),
									)),
							)
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")))
						}),
					)
					g.Line()
					g.Comment("check for empty payload, invalid or unsupported fields, optional associations, etc.")
					if gen.Module {
						g.If(
							Id("id").Op(",").Id("err").Op(":=").Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"PayloadCheck",
							).Call(List(
								Id("c"),
								Lit(true),
								Lit(true),
								Id("objectType"),
								Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
							)).Op(";").Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
								if gen.Module {
									h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error performing payload check"),
										Qual("go.uber.org/zap", "Error").Call(Id("err")),
									)
								} else {
									h.Id("h").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error performing payload check"),
										Qual("go.uber.org/zap", "Error").Call(Id("err")),
									)
								}
								h.Return(Qual(
									"github.com/threeport/threeport/pkg/api-server/lib/v0",
									"ResponseStatusErr",
								).Call(Id("id").Op(",").Id("c").Op(",").Nil().Op(",").Qual(
									"errors",
									"New",
								).Call(Id("err").Dot("Error").Call()).Op(",").Id("fullyQualifiedType")))
							}),
						)
					} else {
						g.If(
							Id("id").Op(",").Id("err").Op(":=").Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"PayloadCheck",
							).Call(List(
								Id("c"),
								Lit(false),
								Lit(true),
								Id("objectType"),
								Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
							)).Op(";").Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
								if gen.Module {
									h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error performing payload check"),
										Qual("go.uber.org/zap", "Error").Call(Id("err")),
									)
								} else {
									h.Id("h").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error performing payload check"),
										Qual("go.uber.org/zap", "Error").Call(Id("err")),
									)
								}
								h.Return(Qual(
									"github.com/threeport/threeport/pkg/api-server/lib/v0",
									"ResponseStatusErr",
								).Call(Id("id").Op(",").Id("c").Op(",").Nil().Op(",").Qual(
									"errors",
									"New",
								).Call(Id("err").Dot("Error").Call()).Op(",").Id("fullyQualifiedType")))
							}),
						)
					}
					g.Line()
					g.Comment("bind payload")
					g.Var().Id(fmt.Sprintf("updated%s", apiObject.TypeName)).Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						apiObject.TypeName,
					)
					g.If(
						Id("err").Op(":=").Id("c").Dot("Bind").Call(
							Op("&").Id(fmt.Sprintf("updated%s", apiObject.TypeName)),
						).Op(";").Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error binding payload"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error binding payload"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatusBindErr",
							).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
						}),
					)
					if apiObject.Reconciler {
						g.Line()
						g.Comment("snapshot the loaded row before this update.")
						g.Id("prev"+apiObject.TypeName).Op(":=").Qual(
							"github.com/threeport/threeport/pkg/api/lib/v0",
							"NotifySnapshot",
						).Call(
							Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
						)
					}
					g.Line()
					if apiObject.Reconciler {
						g.Comment("the fields that changed, for the warning below")
						g.Var().Id("changed").Index().String()
					}
					g.Comment("update object in database")
					g.If(
						Id("result").Op(":=").Add(wrapUpdate(
							gen.Module,
							updateNotify,
							Id("db").Dot("Model").Call(
								Op("&").Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
							).Dot("Updates").Call(
								Op("&").Id(fmt.Sprintf("updated%s", apiObject.TypeName)),
							),
						)).Op(";").Id("result").Dot("Error").Op("!=").Nil().BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error updating object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error updating object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							}
							h.Comment("check if this is a custom HTTP error with specific status code")
							h.Var().Id("httpErr").Op("*").Qual(
								"github.com/threeport/threeport/pkg/util/v0",
								"HttpError",
							)
							h.If(Qual("errors", "As").Call(Id("result").Dot("Error"), Op("&").Id("httpErr"))).Block(
								Return(Qual(
									"github.com/threeport/threeport/pkg/api-server/lib/v0",
									"ResponseStatusErr",
								).Call(
									Line().Id("httpErr").Dot("GetStatusCode").Call(),
									Id("c"),
									Nil(),
									Id("result").Dot("Error"),
									Id("fullyQualifiedType").Op(",").Line(),
								)),
							)
							emitWriteErrorResponse(
								h,
								gen.Module,
								fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version),
								apiObject.TypeName,
							)
						}),
					)
					g.Line()
					g.Add(notifyControllersUpdateHandler)
					g.Line()
					g.Id("response").Op(",").Id("err").Op(":=").Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"CreateResponse",
					).Call(
						Line().Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"SingleObjectMeta",
						).Call(),
						Line().Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
						Line().Id("fullyQualifiedType"),
						Line(),
					)
					g.If(
						Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating response"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating response"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
						}),
					)
					g.Line()
					g.Return(Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"ResponseStatus200",
					).Call(Id("c").Op(",").Op("*").Id("response")))
				})
				// replace object handler
				f.Comment(fmt.Sprintf(
					"@Summary updates an existing %s by replacing the entire object.", strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@Description Replace a %s in the database.  All required fields must be provided.",
					strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment("@Description If any optional fields are not provided, they will be null post-update.")
				f.Comment(fmt.Sprintf(
					"@Description Note: This API endpint is for updating %s objects only.",
					strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment("@Description Request bodies that include related objects will be accepted, however")
				f.Comment("@Description the related objects will not be changed.  Call the patch or put method for")
				f.Comment("@Description each particular existing object to change them.")
				f.Comment(fmt.Sprintf(
					"@ID replace-%s-%s", objCollection.Version, strcase.ToLowerCamel(apiObject.TypeName),
				))
				f.Comment("@Accept json")
				f.Comment("@Produce json")
				f.Comment("@Param id path int true \"ID\"")
				f.Comment(fmt.Sprintf(
					"@Param %[1]s body %[2]s.%[3]s true \"%[3]s object\"",
					strcase.ToLowerCamel(apiObject.TypeName),
					objectImportAlias,
					apiObject.TypeName,
				))
				f.Comment("@Success 200 {object} v0.Response \"OK\"")
				f.Comment("@Failure 400 {object} v0.Response \"Bad Request\"")
				f.Comment("@Failure 404 {object} v0.Response \"Not Found\"")
				f.Comment("@Failure 409 {object} v0.Response \"Conflict\"")
				f.Comment("@Failure 500 {object} v0.Response \"Internal Server Error\"")
				if gen.Module {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/%s/{id} [PUT]",
						util.RestPath(sdkConfig.ApiNamespace),
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				} else {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/{id} [PUT]",
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				}
				f.Func().Params(
					Id("h").Id("Handler"),
				).Id(apiObject.PutHandlerName).Params(
					Id("c").Qual(
						"github.com/labstack/echo/v4",
						"Context",
					),
				).Parens(List(
					Error(),
				)).BlockFunc(func(g *Group) {
					g.Id("objectType").Op(":=").Qual(fmt.Sprintf(
						"%s/pkg/api/%s",
						gen.ModulePath,
						objCollection.Version,
					),
						fmt.Sprintf("ObjectType%s", apiObject.TypeName))
					g.Id("fullyQualifiedType").Op(":=").Id("new").Call(Qual(fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version), apiObject.TypeName)).Dot("GetFullyQualifiedType").Call()
					g.Add(parseObjectID(apiObject.TypeName))
					g.Var().Id(fmt.Sprintf("existing%s", apiObject.TypeName)).Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						apiObject.TypeName,
					)
					g.If(
						// TODO: figure out preload objects
						Id("result").Op(":=").Do(func(s *Statement) {
							if gen.Module {
								s.Id("h").Dot("Handler")
							} else {
								s.Id("h")
							}
						}).Dot("RequestDB").Call(Id("c")).
							Dot("First").Call(Op("&").Id(fmt.Sprintf("existing%s", apiObject.TypeName)).Op(",").Id(fmt.Sprintf(
							"%sID", strcase.ToLowerCamel(apiObject.TypeName),
						))).Op(";").Id("result").Dot("Error").Op("!=").Nil().BlockFunc(func(h *Group) {
							h.If(
								Id("errors").Dot("Is").Call(Id("result").Dot("Error").Op(",").Qual(
									"gorm.io/gorm",
									"ErrRecordNotFound",
								)).Block(
									Return(Qual(
										"github.com/threeport/threeport/pkg/api-server/lib/v0",
										"ResponseStatus404",
									).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")),
									)),
							)
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error finding object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")))
						}),
					)
					g.Line()
					g.Comment("check for empty payload, invalid or unsupported fields, optional associations, etc.")
					if gen.Module {
						g.If(
							Id("id").Op(",").Id("err").Op(":=").Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"PayloadCheck",
							).Call(List(
								Id("c"),
								Lit(true),
								Lit(true),
								Id("objectType"),
								Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
							)).Op(";").Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
								if gen.Module {
									h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error performing payload check"),
										Qual("go.uber.org/zap", "Error").Call(Id("err")),
									)
								} else {
									h.Id("h").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error performing payload check"),
										Qual("go.uber.org/zap", "Error").Call(Id("err")),
									)
								}
								h.Return(Qual(
									"github.com/threeport/threeport/pkg/api-server/lib/v0",
									"ResponseStatusErr",
								).Call(Id("id").Op(",").Id("c").Op(",").Nil().Op(",").Qual(
									"errors",
									"New",
								).Call(Id("err").Dot("Error").Call()).Op(",").Id("fullyQualifiedType")))
							}),
						)
					} else {
						g.If(
							Id("id").Op(",").Id("err").Op(":=").Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"PayloadCheck",
							).Call(List(
								Id("c"),
								Lit(false),
								Lit(true),
								Id("objectType"),
								Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
							)).Op(";").Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
								if gen.Module {
									h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error performing payload check"),
										Qual("go.uber.org/zap", "Error").Call(Id("err")),
									)
								} else {
									h.Id("h").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error performing payload check"),
										Qual("go.uber.org/zap", "Error").Call(Id("err")),
									)
								}
								h.Return(Qual(
									"github.com/threeport/threeport/pkg/api-server/lib/v0",
									"ResponseStatusErr",
								).Call(Id("id").Op(",").Id("c").Op(",").Nil().Op(",").Qual(
									"errors",
									"New",
								).Call(Id("err").Dot("Error").Call()).Op(",").Id("fullyQualifiedType")))
							}),
						)
					}
					g.Line()
					g.Comment("bind payload")
					g.Var().Id(fmt.Sprintf("updated%s", apiObject.TypeName)).Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						apiObject.TypeName,
					)
					g.If(
						Id("err").Op(":=").Id("c").Dot("Bind").Call(
							Op("&").Id(fmt.Sprintf("updated%s", apiObject.TypeName)),
						).Op(";").Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error binding payload"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error binding payload"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatusBindErr",
							).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
						}),
					)
					g.Line()
					g.Comment("check for missing required fields")
					g.If(
						Id("id").Op(",").Id("err").Op(":=").Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"ValidateBoundData",
						).Call(Id("c").Op(",").Id(fmt.Sprintf("updated%s", apiObject.TypeName)).Op(",").Id("objectType")).
							Op(";").Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error validating bound data"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error validating bound data"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatusErr",
							).Call(Id("id").Op(",").Id("c").Op(",").Nil().Op(",").Qual(
								"errors",
								"New",
							).Call(Id("err").Dot("Error").Call()).Op(",").Id("fullyQualifiedType")))
						}),
					)
					if apiObject.Reconciler {
						g.Line()
						g.Comment("snapshot the loaded row before this replace.")
						g.Id("prev"+apiObject.TypeName).Op(":=").Qual(
							"github.com/threeport/threeport/pkg/api/lib/v0",
							"NotifySnapshot",
						).Call(
							Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
						)
					}
					g.Line()
					if apiObject.Reconciler {
						g.Comment("the fields that changed, for the warning below")
						g.Var().Id("changed").Index().String()
					}
					g.Comment("persist provided data")
					g.Id(fmt.Sprintf("updated%s", apiObject.TypeName)).Dot("ID").Op("=").Id(fmt.Sprintf("existing%s", apiObject.TypeName)).Dot("ID")
					g.If(
						Id("result").Op(":=").Add(wrapReplace(
							gen.Module,
							apiObject.Reconciler,
							updateNotify,
							fmt.Sprintf("existing%s", apiObject.TypeName),
							fmt.Sprintf("%sID", strcase.ToLowerCamel(apiObject.TypeName)),
							Id("db").Dot("Session").Call(
								Op("&").Qual(
									"gorm.io/gorm",
									"Session",
								).Values(Dict{
									Id("FullSaveAssociations"): Lit(false),
								})).Dot("Omit").Call(
								Lit("CreatedAt").Op(",").Lit("DeletedAt"),
							).Dot("Save").Call(
								Op("&").Id(fmt.Sprintf("updated%s", apiObject.TypeName)),
							),
						)).Op(";").Id("result").Dot("Error").Op("!=").Nil().BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error persisting object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error persisting object"),
									Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
								)
							}
							h.Comment("check if this is a custom HTTP error with specific status code")
							h.Var().Id("httpErr").Op("*").Qual(
								"github.com/threeport/threeport/pkg/util/v0",
								"HttpError",
							)
							h.If(Qual("errors", "As").Call(Id("result").Dot("Error"), Op("&").Id("httpErr"))).Block(
								Return(Qual(
									"github.com/threeport/threeport/pkg/api-server/lib/v0",
									"ResponseStatusErr",
								).Call(
									Line().Id("httpErr").Dot("GetStatusCode").Call(),
									Id("c"),
									Nil(),
									Id("result").Dot("Error"),
									Id("fullyQualifiedType").Op(",").Line(),
								)),
							)
							emitWriteErrorResponse(
								h,
								gen.Module,
								fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version),
								apiObject.TypeName,
							)
						}),
					)
					if !apiObject.Reconciler {
						// with a controller, the reload is part of the write, so the
						// notification is built from the stored row
						g.Line()
						g.Comment("reload updated data from DB")
						g.If(
							// TODO: figure out preload objects
							Id("result").Op(":=").Do(func(s *Statement) {
								if gen.Module {
									s.Id("h").Dot("Handler")
								} else {
									s.Id("h")
								}
							}).Dot("RequestDB").Call(Id("c")).
								Dot("First").Call(Op("&").Id(fmt.Sprintf("existing%s", apiObject.TypeName)).Op(",").Id(fmt.Sprintf(
								"%sID", strcase.ToLowerCamel(apiObject.TypeName),
							))).Op(";").Id("result").Dot("Error").Op("!=").Nil().BlockFunc(func(h *Group) {
								h.If(
									Id("errors").Dot("Is").Call(Id("result").Dot("Error").Op(",").Qual(
										"gorm.io/gorm",
										"ErrRecordNotFound",
									)).Block(
										Return(Qual(
											"github.com/threeport/threeport/pkg/api-server/lib/v0",
											"ResponseStatus404",
										).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")),
										)),
								)
								if gen.Module {
									h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error finding object"),
										Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
									)
								} else {
									h.Id("h").Dot("Logger").Dot("Error").Call(
										Lit("handler error: error finding object"),
										Qual("go.uber.org/zap", "Error").Call(Id("result").Dot("Error")),
									)
								}
								h.Return(Qual(
									"github.com/threeport/threeport/pkg/api-server/lib/v0",
									"ResponseStatus500",
								).Call(Id("c").Op(",").Nil().Op(",").Id("result").Dot("Error").Op(",").Id("fullyQualifiedType")))
							}),
						)
					}
					g.Line()
					g.Add(notifyControllersUpdateHandler)
					g.Line()
					g.Id("response").Op(",").Id("err").Op(":=").Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"CreateResponse",
					).Call(
						Line().Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"SingleObjectMeta",
						).Call(),
						Line().Id(fmt.Sprintf("existing%s", apiObject.TypeName)),
						Line().Id("fullyQualifiedType"),
						Line(),
					)
					g.If(
						Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating response"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating response"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
						}),
					)
					g.Line()
					g.Return(Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"ResponseStatus200",
					).Call(Id("c").Op(",").Op("*").Id("response")))
				})
				// delete object handler
				f.Comment(fmt.Sprintf(
					"@Summary deletes a %s.", strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@Description Delete a %s by ID from the database.",
					strcase.ToDelimited(apiObject.TypeName, ' '),
				))
				f.Comment(fmt.Sprintf(
					"@ID delete-%s-%s", objCollection.Version, strcase.ToLowerCamel(apiObject.TypeName),
				))
				f.Comment("@Accept json")
				f.Comment("@Produce json")
				f.Comment("@Param id path int true \"ID\"")
				f.Comment("@Success 200 {object} v0.Response \"OK\"")
				f.Comment("@Failure 400 {object} v0.Response \"Bad Request\"")
				f.Comment("@Failure 404 {object} v0.Response \"Not Found\"")
				f.Comment("@Failure 409 {object} v0.Response \"Conflict\"")
				f.Comment("@Failure 500 {object} v0.Response \"Internal Server Error\"")
				if gen.Module {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/%s/{id} [DELETE]",
						util.RestPath(sdkConfig.ApiNamespace),
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				} else {
					f.Comment(fmt.Sprintf(
						"@Router /%s/%s/{id} [DELETE]",
						objCollection.Version,
						pluralize.Pluralize(strcase.ToKebab(apiObject.TypeName), 2, false),
					))
				}
				f.Func().Params(
					Id("h").Id("Handler"),
				).Id(apiObject.DeleteHandlerName).Params(
					Id("c").Qual(
						"github.com/labstack/echo/v4",
						"Context",
					),
				).Parens(List(
					Error(),
				)).Block(
					Id("fullyQualifiedType").Op(":=").Id("new").Call(Qual(fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version), apiObject.TypeName)).Dot("GetFullyQualifiedType").Call(),
					parseObjectID(apiObject.TypeName),
					Var().Id(strcase.ToLowerCamel(apiObject.TypeName)).Qual(
						fmt.Sprintf(
							"%s/pkg/api/%s",
							gen.ModulePath,
							objCollection.Version,
						),
						apiObject.TypeName,
					),
					// TODO: figure out all preload objects
					deleteObjectChecks,
					Line(),
					deleteObjectExecution,
					Line(),
					Comment("the delete has committed; drop any process state that mirrored the"),
					Comment("row before answering. A persist hook cannot do this: a rollback"),
					Comment("would have dropped state for a row that survived."),
					postCommitReconcile("Delete", apiObject.TypeName, gen.Module),
					Line(),
					Id("response").Op(",").Id("err").Op(":=").Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"CreateResponse",
					).Call(
						Line().Qual(
							"github.com/threeport/threeport/pkg/api-server/lib/v0",
							"SingleObjectMeta",
						).Call(),
						Line().Id(strcase.ToLowerCamel(apiObject.TypeName)),
						Line().Id("fullyQualifiedType"),
						Line(),
					),
					If(
						Id("err").Op("!=").Nil().BlockFunc(func(h *Group) {
							if gen.Module {
								h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating response"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							} else {
								h.Id("h").Dot("Logger").Dot("Error").Call(
									Lit("handler error: error creating response"),
									Qual("go.uber.org/zap", "Error").Call(Id("err")),
								)
							}
							h.Return(Qual(
								"github.com/threeport/threeport/pkg/api-server/lib/v0",
								"ResponseStatus500",
							).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType")))
						}),
					),
					Line(),
					Return(Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"ResponseStatus200",
					).Call(Id("c").Op(",").Op("*").Id("response"))),
				)
			}

			// write code to file if not excluded by SDK config
			genFilepath := filepath.Join(
				"pkg",
				"api-server",
				objCollection.Version,
				"handlers",
				fmt.Sprintf("%s_gen.go", strcase.ToSnake(objGroup.Name)),
			)
			if util.IsExcluded(sdkConfig.ExcludeFiles, genFilepath) {
				cli.Info(fmt.Sprintf("source code generation skipped for %s", genFilepath))
			} else {
				_, err := util.WriteCodeToFile(f, genFilepath, true)
				if err != nil {
					return fmt.Errorf("failed to write generated code to file %s: %w", genFilepath, err)
				}
				cli.Info(fmt.Sprintf("source code for API object handlers written to %s", genFilepath))
			}
		}
	}

	return nil
}

// parseObjectID emits the statements that read a by-ID route's object ID and
// answer 400 when it is not a number. The ID reaches GORM as the condition of
// First, which reads a string it does not parse as a number as SQL, so the raw
// path parameter must never get there.
func parseObjectID(typeName string) *Statement {
	return Id(fmt.Sprintf(
		"%sID", strcase.ToLowerCamel(typeName),
	)).Op(",").Id("err").Op(":=").Qual(
		"github.com/threeport/threeport/pkg/api-server/lib/v0",
		"ParseObjectID",
	).Call(Id("c")).Line().If(Id("err").Op("!=").Nil()).Block(
		Return(Qual(
			"github.com/threeport/threeport/pkg/api-server/lib/v0",
			"ResponseStatus400",
		).Call(Id("c").Op(",").Nil().Op(",").Id("err").Op(",").Id("fullyQualifiedType"))),
	)
}

// postCommitReconcile emits the call that brings an object's process state in
// line with the database once its transaction has committed.
//
// It is emitted for every object because the lib function is a no-op for one
// that has nothing to reconcile: the alternative is teaching the generator
// which types need it, which puts knowledge of a particular object into code
// whose job is not to have any. It runs before the response is written so a
// client that gets a 200 can rely on the state being in place.
func postCommitReconcile(operation string, typeName string, isModule bool) *Statement {
	db := Id("h").Dot("DB")
	logger := Id("h").Dot("Logger")
	if isModule {
		db = Id("h").Dot("Handler").Dot("DB")
		logger = Id("h").Dot("Handler").Dot("Logger")
	}

	return If(
		Id("err").Op(":=").Qual(
			"github.com/threeport/threeport/pkg/api-server/lib/v0",
			fmt.Sprintf("AfterCommit%s", operation),
		).Call(
			db,
			Op("&").Id(strcase.ToLowerCamel(typeName)),
		),
		Id("err").Op("!=").Nil(),
	).Block(
		logger.Clone().Dot("Error").Call(
			Lit("handler error: error reconciling process state after commit"),
			Qual("go.uber.org/zap", "Error").Call(Id("err")),
		),
		Return(Qual(
			"github.com/threeport/threeport/pkg/api-server/lib/v0",
			"ResponseStatus500",
		).Call(Id("c"), Nil(), Id("err"), Id("fullyQualifiedType"))),
	)
}

// blockedDeleteCheckRole distinguishes the two contexts in which the
// BlockedDeleteError catch is emitted: the sole blocking check for
// non-reconciled types, or, after the synchronous pre-check for reconciled
// types, the write that schedules the delete and the delete itself.
type blockedDeleteCheckRole int

const (
	blockedDeleteCheckSole blockedDeleteCheckRole = iota
	blockedDeleteCheckBackstop
	blockedDeleteCheckSchedule
)

// paginationErrorResponse returns the body of the error branch a paginated
// list handler runs when the dispatcher fails. A queryid the client can
// correct answers 400 without a log line, since it reports a bad request
// rather than a fault: either the id names no snapshot the server issued, or
// the snapshot it named has expired and the client has to start over with no
// queryid. Everything else is a server fault, so it is logged and answers 500.
func paginationErrorResponse(gen *gen.Generator) func(*Group) {
	const apiServerLib = "github.com/threeport/threeport/pkg/api-server/lib/v0"

	return func(h *Group) {
		h.If(
			Qual("errors", "Is").Call(
				Id("err"),
				Qual(apiServerLib, "ErrInvalidPaginationQueryId"),
			).Op("||").Qual("errors", "Is").Call(
				Id("err"),
				Qual(apiServerLib, "ErrPaginationSessionExpired"),
			),
		).Block(
			Return(Qual(apiServerLib, "ResponseStatus400").Call(
				Id("c").Op(",").Id("pageParams").Op(",").Id("err").Op(",").Id("fullyQualifiedType"),
			)),
		)
		if gen.Module {
			h.Id("h").Dot("Handler").Dot("Logger").Dot("Error").Call(
				Lit("handler error: error fetching paginated records"),
				Qual("go.uber.org/zap", "Error").Call(Id("err")),
			)
		} else {
			h.Id("h").Dot("Logger").Dot("Error").Call(
				Lit("handler error: error fetching paginated records"),
				Qual("go.uber.org/zap", "Error").Call(Id("err")),
			)
		}
		h.Return(Qual(apiServerLib, "ResponseStatus500").Call(
			Id("c").Op(",").Id("pageParams").Op(",").Id("err").Op(",").Id("fullyQualifiedType"),
		))
	}
}

// emitBlockedDeleteCheck appends the delete-blocked branch that turns a
// typed signal from the BeforeDelete hook into a 409 listing blockers.
func emitBlockedDeleteCheck(h *Group, module bool, role blockedDeleteCheckRole) {
	switch role {
	case blockedDeleteCheckSole:
		h.Comment("surface BlockedDeleteError from gorm hook - sole blocking check for non-reconciled types")
	case blockedDeleteCheckBackstop:
		h.Comment("surface BlockedDeleteError from gorm hook - backstop in case an attached object reference was created after the pre-check")
	case blockedDeleteCheckSchedule:
		h.Comment("surface BlockedDeleteError from gorm hook - an attached object reference was created after the pre-check")
	}
	h.Var().Id("blockedErr").Op("*").Qual(
		"github.com/threeport/threeport/pkg/api/v0",
		"BlockedDeleteError",
	)
	h.If(Qual("errors", "As").Call(Id("result").Dot("Error"), Op("&").Id("blockedErr"))).Block(
		Return(Do(func(s *Statement) {
			if module {
				s.Qual(
					"github.com/threeport/threeport/pkg/api-server/v0/handlers",
					"RespondBlockedDelete",
				)
			} else {
				s.Id("RespondBlockedDelete")
			}
		}).Call(
			Line().Id("c"),
			Line().Do(func(s *Statement) {
				if module {
					s.Id("h").Dot("Handler")
				} else {
					s.Id("h")
				}
			}).Dot("RequestDB").Call(Id("c")),
			Line().Id("blockedErr"),
			Line(),
		)),
	)
}

// emitWriteErrorResponse emits 409 for a unique-index conflict and 500 otherwise.
func emitWriteErrorResponse(h *Group, module bool, apiTypePath, typeName string) {
	logger := Id("h").Dot("Logger")
	if module {
		logger = Id("h").Dot("Handler").Dot("Logger")
	}

	h.Return(Qual(
		"github.com/threeport/threeport/pkg/api-server/lib/v0",
		"RespondWriteError",
	).Call(
		Line().Id("c"),
		Line().Add(logger),
		Line().Id("result").Dot("Error"),
		Line().Id("new").Call(Qual(apiTypePath, typeName)),
		Line().Id("fullyQualifiedType").Op(",").Line(),
	))
}

// emitPreCheckBlockingRefs emits a synchronous block check before
// reconciler-backed deletes are scheduled, so the caller sees the 409
// immediately rather than the controller looping on BeforeDelete.
func emitPreCheckBlockingRefs(s *Statement, objVar string, module bool) {
	requestDB := func(g *Statement) *Statement {
		return g.Do(func(s *Statement) {
			if module {
				s.Id("h").Dot("Handler")
			} else {
				s.Id("h")
			}
		}).Dot("RequestDB").Call(Id("c"))
	}
	respondBlocked := func() *Statement {
		return Do(func(s *Statement) {
			if module {
				s.Qual(
					"github.com/threeport/threeport/pkg/api-server/v0/handlers",
					"RespondBlockedDelete",
				)
			} else {
				s.Id("RespondBlockedDelete")
			}
		})
	}

	s.Comment("pre-check synchronously so the client sees the 409 - without this, reconciled types only surface the block to the reconciler")
	s.Line()
	s.If(
		Id("checkErr").Op(":=").Qual(
			"github.com/threeport/threeport/pkg/api/v0",
			"CheckBlockingAttachedObjectReferences",
		).Call(requestDB(&Statement{}), Op("&").Id(objVar)),
		Id("checkErr").Op("!=").Nil(),
	).Block(
		Var().Id("blockedErr").Op("*").Qual(
			"github.com/threeport/threeport/pkg/api/v0",
			"BlockedDeleteError",
		),
		If(Qual("errors", "As").Call(Id("checkErr"), Op("&").Id("blockedErr"))).Block(
			Return(respondBlocked().Call(
				Line().Id("c"),
				Line().Add(requestDB(&Statement{})),
				Line().Id("blockedErr"),
				Line(),
			)),
		),
		Return(Qual(
			"github.com/threeport/threeport/pkg/api-server/lib/v0",
			"ResponseStatus500",
		).Call(Id("c"), Nil(), Id("checkErr"), Id("fullyQualifiedType"))),
	)
	s.Line()
}

// refuseDeleteCheck emits the check of an object that implements
// DeleteRefuser, which can refuse its own delete before it is scheduled: a
// *DeleteRefusedError is answered with a 409 and any other error with a 500.
// It runs only for a delete not yet scheduled, so one the controller is
// carrying out is finished.
func refuseDeleteCheck(objVar string, module bool) *Statement {
	requestDB := Do(func(s *Statement) {
		if module {
			s.Id("h").Dot("Handler")
		} else {
			s.Id("h")
		}
	}).Dot("RequestDB").Call(Id("c"))

	return Comment("refuse a delete the object itself refuses, such as a protected one").Line().If(
		Id("refuseErr").Op(":=").Qual(
			"github.com/threeport/threeport/pkg/api/v0",
			"CheckDeleteRefused",
		).Call(requestDB, Op("&").Id(objVar)),
		Id("refuseErr").Op("!=").Nil(),
	).Block(
		Var().Id("refusedErr").Op("*").Qual(
			"github.com/threeport/threeport/pkg/api/v0",
			"DeleteRefusedError",
		),
		If(Qual("errors", "As").Call(Id("refuseErr"), Op("&").Id("refusedErr"))).Block(
			Return(Qual(
				"github.com/threeport/threeport/pkg/api-server/lib/v0",
				"ResponseStatus409",
			).Call(Id("c"), Nil(), Id("refusedErr"), Id("fullyQualifiedType"))),
		),
		Return(Qual(
			"github.com/threeport/threeport/pkg/api-server/lib/v0",
			"ResponseStatus500",
		).Call(Id("c"), Nil(), Id("refuseErr"), Id("fullyQualifiedType"))),
	)
}

// wrapSerializationRetry wraps writeChain in Handler.Write so 40001 is retried.
func wrapSerializationRetry(module bool, writeChain *Statement) *Statement {
	handler := Id("h")
	if module {
		handler = Id("h").Dot("Handler")
	}

	return handler.Dot("Write").Call(
		Id("c"),
		Func().Params(
			Id("db").Op("*").Qual("gorm.io/gorm", "DB"),
		).Op("*").Qual("gorm.io/gorm", "DB").Block(
			Return(writeChain),
		),
	)
}

// wrapNotifyingWrite wraps body in Handler.WriteNotify. body runs in a
// transaction with the notification the write owes, which it returns as
// (*apiserver_lib.Notification, error). The notification is recorded in that
// transaction and published once it commits, so a failed publish cannot lose it.
func wrapNotifyingWrite(module bool, body ...Code) *Statement {
	handler := Id("h")
	if module {
		handler = Id("h").Dot("Handler")
	}

	return handler.Dot("WriteNotify").Call(
		Id("c"),
		Func().Params(
			Id("db").Op("*").Qual("gorm.io/gorm", "DB"),
		).Parens(List(
			Op("*").Qual("github.com/threeport/threeport/pkg/api-server/lib/v0", "Notification"),
			Error(),
		)).Block(body...),
	)
}

// newNotification emits the call that builds the notification an operation on
// objVar owes the controller that subscribes to subject.
func newNotification(modulePath, groupName, objVar, operation, subject string) *Statement {
	return Qual(
		"github.com/threeport/threeport/pkg/api-server/lib/v0",
		"NewNotification",
	).Call(
		Line().Op("&").Id(objVar),
		Line().Qual("github.com/threeport/threeport/pkg/notifications/v0", operation),
		Line().Qual(fmt.Sprintf("%s/internal/%s/notif", modulePath, groupName), subject),
		Line(),
	)
}

// wrapUpdate wraps an update of an existing object. With a controller, notify
// is the notification the update owes and the update shares a transaction with
// it. Otherwise it is the plain retried write.
func wrapUpdate(module bool, notify *Statement, update *Statement) *Statement {
	if notify == nil {
		return wrapSerializationRetry(module, update)
	}

	return wrapNotifyingWrite(
		module,
		If(
			Err().Op(":=").Add(update).Dot("Error"),
			Err().Op("!=").Nil(),
		).Block(
			Return(Nil(), Err()),
		),
		Line(),
		notify,
	)
}

// wrapReplace is wrapUpdate for a replace. A replace saves the object, and
// with a controller it reloads the stored row in the same transaction so the
// notification carries what was stored, not what the client sent.
func wrapReplace(
	module, reconciler bool,
	notify *Statement,
	existingVar, idVar string,
	save *Statement,
) *Statement {
	if !reconciler {
		return wrapSerializationRetry(module, save)
	}

	return wrapNotifyingWrite(
		module,
		If(
			Err().Op(":=").Add(save).Dot("Error"),
			Err().Op("!=").Nil(),
		).Block(
			Return(Nil(), Err()),
		),
		Line(),
		Comment("reload updated data from DB"),
		If(
			Err().Op(":=").Id("db").Dot("First").Call(Op("&").Id(existingVar), Id(idVar)).Dot("Error"),
			Err().Op("!=").Nil(),
		).Block(
			Return(Nil(), Err()),
		),
		Line(),
		notify,
	)
}

// wrapCreateRetry is wrapSerializationRetry for Create.
// It emits:
//
//	obj.ID = nil
//	return db.Create(&obj)
//
// so a retried attempt does not insert the key a rolled-back attempt was given.
// When the object has a controller, notify is the notification the create owes.
// The create and the notification then share a transaction.
//
// moduleApiName is the name the module registers its API with, or empty for core
// Threeport. A module's create first checks, in the same transaction, that the
// module isn't being uninstalled.
func wrapCreateRetry(moduleApiName, objName string, notify *Statement) *Statement {
	module := moduleApiName != ""
	if module && notify == nil {
		// the check needs the transaction, though nothing is notified
		notify = Return(Nil(), Nil())
	}
	if notify != nil {
		body := []Code{
			Comment("clear id so a retried create does not reuse a rolled-back key"),
			Id(objName).Dot("ID").Op("=").Nil(),
		}
		if module {
			body = append(body,
				Line(),
				Comment("an uninstall drops the tables once it finds no objects, so the check"),
				Comment("shares the insert's transaction"),
				If(
					Err().Op(":=").Qual(
						"github.com/threeport/threeport/pkg/api-server/lib/v0",
						"RefuseCreateDuringUninstall",
					).Call(Id("db"), Lit(moduleApiName)),
					Err().Op("!=").Nil(),
				).Block(
					Return(Nil(), Err()),
				),
				Line(),
			)
		}
		body = append(body,
			If(
				Err().Op(":=").Id("db").Dot("Create").Call(Op("&").Id(objName)).Dot("Error"),
				Err().Op("!=").Nil(),
			).Block(
				Return(Nil(), Err()),
			),
			Line(),
			notify,
		)

		return wrapNotifyingWrite(module, body...)
	}

	return Id("h").Dot("Write").Call(
		Id("c"),
		Func().Params(
			Id("db").Op("*").Qual("gorm.io/gorm", "DB"),
		).Op("*").Qual("gorm.io/gorm", "DB").Block(
			Comment("clear id so a retried create does not reuse a rolled-back key"),
			Id(objName).Dot("ID").Op("=").Nil(),
			Return(Id("db").Dot("Create").Call(Op("&").Id(objName))),
		),
	)
}
