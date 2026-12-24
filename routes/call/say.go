package call

import (
	"context"
	"github.com/webitel/flow_manager/flow"
	"github.com/webitel/flow_manager/model"
)

func (r *Router) say(ctx context.Context, scope *flow.Flow, call model.Call, args interface{}) (model.Response, *model.AppError) {
	text, ok := args.(string)
	if !ok {
		return model.CallResponseError, ErrorRequiredParameter("say", "text")
	}

	return call.Say(ctx, call.ParseText(text))
}
