package restapi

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

// GenUtilJetstream generates source code for the REST API's JetStream
// initialization.
func GenUtilJetstream(gen *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	f := NewFile("util")
	f.HeaderComment(sdk.HeaderCommentGenNoEdit)

	f.ImportAlias("github.com/nats-io/nats.go", "nats")
	f.ImportAlias("github.com/threeport/threeport/internal/aws/notif", "aws_notif")
	f.ImportAlias("github.com/threeport/threeport/internal/control-plane/notif", "controlplane_notif")
	f.ImportAlias("github.com/threeport/threeport/internal/gateway/notif", "gateway_notif")
	f.ImportAlias("github.com/threeport/threeport/internal/helm-workload/notif", "helmworkload_notif")
	f.ImportAlias("github.com/threeport/threeport/internal/kubernetes-runtime/notif", "kubernetesruntime_notif")
	f.ImportAlias("github.com/threeport/threeport/internal/observability/notif", "observability_notif")
	f.ImportAlias("github.com/threeport/threeport/internal/secret/notif", "secret_notif")
	f.ImportAlias("github.com/threeport/threeport/internal/terraform/notif", "terraform_notif")
	f.ImportAlias("github.com/threeport/threeport/internal/kubernetes-workload/notif", "kubernetesworkload_notif")

	f.Comment(`Initialize the NATS Jet stream context with controller streams, each`)
	f.Comment(`replicated across replicas of the message broker's servers`)
	f.Func().Id("InitJetStream").Params(
		Id("nc").Op("*").Qual("github.com/nats-io/nats.go", "Conn"),
		Id("replicas").Int(),
	).Params(
		Op("*").Qual("github.com/nats-io/nats.go", "JetStreamContext"),
		Error(),
	).BlockFunc(func(g *Group) {
		g.List(Id("js"), Err()).Op(":=").Id("nc").Dot("JetStream").Call(
			Qual("github.com/nats-io/nats.go", "PublishAsyncMaxPending").Call(Lit(256)),
		)
		g.If(Err().Op("!=").Nil()).Block(
			Return(Nil(),
				Qual("fmt", "Errorf").Call(Lit("failed to create jetstream context: %w"), Err())),
		)
		g.Line()
		g.Comment("add controller streams")
		for _, objGroup := range gen.ApiObjectGroups {
			if len(objGroup.ReconciledObjects) > 0 {
				g.Id("err").Op("=").Id("addOrUpdateStream").Call(
					Id("js"),
					Op("&").Qual("github.com/nats-io/nats.go", "StreamConfig").Values(
						Dict{
							Id("Name"): Qual(
								fmt.Sprintf("%s/internal/%s/notif", gen.ModulePath, objGroup.ControllerShortName),
								objGroup.StreamName,
							),
							Id("Subjects"): Qual(
								fmt.Sprintf("%s/internal/%s/notif", gen.ModulePath, objGroup.ControllerShortName),
								fmt.Sprintf("Get%sSubjects", strcase.ToCamel(objGroup.ControllerShortName)),
							).Call(),
							Id("Replicas"): Id("replicas"),
						},
					),
				)
				g.If(Id("err").Op("!=").Nil().Block(
					Return(
						Nil(),
						Qual("fmt", "Errorf").Call(
							Lit("could not add or update stream %s: %w"), Qual(
								fmt.Sprintf("%s/internal/%s/notif", gen.ModulePath, objGroup.ControllerShortName),
								objGroup.StreamName,
							),
							Err(),
						),
					),
				))
				g.Line()
			}
		}
		g.Return(Op("&").Id("js"), Nil())
	})
	f.Line()

	f.Comment(`addOrUpdateStream creates a controller stream.  A stream of the same name`)
	f.Comment(`stored with another configuration, as by an image whose subject list`)
	f.Comment(`differs, makes NATS refuse the create; that stream is updated to this`)
	f.Comment(`configuration instead, so it gains the subjects this image adds and loses`)
	f.Comment(`the ones it no longer lists.  A stored stream that matches is left as it is.`)
	f.Func().Id("addOrUpdateStream").Params(
		Id("js").Qual("github.com/nats-io/nats.go", "JetStreamContext"),
		Id("config").Op("*").Qual("github.com/nats-io/nats.go", "StreamConfig"),
	).Error().Block(
		List(Id("_"), Err()).Op(":=").Id("js").Dot("AddStream").Call(Id("config")),
		If(Qual("errors", "Is").Call(Err(), Qual("github.com/nats-io/nats.go", "ErrStreamNameAlreadyInUse"))).Block(
			If(List(Id("_"), Err()).Op(":=").Id("js").Dot("UpdateStream").Call(Id("config")), Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(
					Lit("stream exists with another configuration and could not be updated to this one: %w"),
					Err(),
				)),
			),
			Return(Nil()),
		),
		Return(Err()),
	)

	// write code to file if not excluded by SDK config
	genFilepath := filepath.Join("cmd", "rest-api", "util", "controller_stream_gen.go")
	if slices.Contains(sdkConfig.ExcludeFiles, genFilepath) {
		cli.Info(fmt.Sprintf("source code generation skipped for %s", genFilepath))
	} else {
		_, err := util.WriteCodeToFile(f, genFilepath, true)
		if err != nil {
			return fmt.Errorf("failed to write generated code to file %s: %w", genFilepath, err)
		}
		cli.Info(fmt.Sprintf("source code for NATS JetStream initialization written to %s", genFilepath))
	}

	return nil
}
