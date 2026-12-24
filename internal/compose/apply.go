package compose

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Where an applied file came from, as compose_stacks records it (plan 0044).
const (
	SourceFile     = "file"
	SourceTemplate = "template"
	SourceAdopted  = "adopted"
)

// Origin says where a stack's file came from. Template and Version are set for SourceTemplate
// only.
type Origin struct{ Source, Template, Version string }

// Apply applies a file to a project from inside ServerDock (templates and adoption), as the
// caller: the same service actions as compose.deploy, each with its own checks. The origin is
// checked here and recorded once the comparison of plan 0044 (step B2) is built.
func Apply(ctx context.Context, reg *actions.Registry, c actions.Call, in StackIn, from Origin) (DeployOut, error) {
	switch {
	case from.Source == SourceTemplate && from.Template != "" && from.Version != "",
		(from.Source == SourceFile || from.Source == SourceAdopted) && from.Template == "" && from.Version == "":
	default:
		return DeployOut{}, actions.InvalidInput("the file's origin is not known")
	}
	if err := in.Validate(); err != nil {
		return DeployOut{}, actions.InvalidInput("%v", err)
	}
	return apply(ctx, reg, c, in)
}
