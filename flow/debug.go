package flow

import (
	"context"

	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
)

func (r *router) dumpVarsHandler(ctx context.Context, scope *Flow, conn model.Connection, args interface{}) (model.Response, *model.AppError) {
	scope.log.Debug("dump variables", wlog.Any("variables", conn.Variables()))

	return model.CallResponseOK, nil
}
