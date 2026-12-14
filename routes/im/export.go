package im

import (
	"context"
	"fmt"

	"github.com/webitel/flow_manager/flow"
	"github.com/webitel/flow_manager/model"
)

type ExportArg struct {
	Variables []string              `json:"variables"`
	Scope     model.IMVariableScope `json:"scope"`
}

func (r *Router) export(ctx context.Context, scope *flow.Flow, conv Dialog, args any) (model.Response, *model.AppError) {
	argv, err := r.decodeExport(scope, args)
	if err != nil {
		return nil, err
	}

	return conv.Export(ctx, argv.Variables, argv.Scope)
}

func (r *Router) decodeExport(scope *flow.Flow, args any) (ExportArg, *model.AppError) {
	var argv ExportArg

	if _, ok := args.(map[string]any); !ok {
		if err := r.Decode(scope, args, &argv.Variables); err != nil {
			return ExportArg{}, err
		}

		return argv, nil
	}

	if err := r.Decode(scope, args, &argv); err != nil {
		return ExportArg{}, err
	}

	switch argv.Scope {
	case model.IMVariableScopeDefault, model.IMVariableScopeConversation, model.IMVariableScopeThread:
		return argv, nil
	default:
		return ExportArg{}, flow.Error("export", fmt.Errorf("unknown scope %q", argv.Scope))
	}
}
