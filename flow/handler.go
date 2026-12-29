package flow

import (
	"context"
	"fmt"
	"maps"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/wlog"
)

type Handler interface {
	AddApplications(apps ApplicationHandlers) Handler
	Request(ctx context.Context, scope *Flow, req model.ApplicationRequest) <-chan model.Result
}

func Do(f func(result *model.Result)) model.ResultChannel {
	storeChannel := make(model.ResultChannel, 1) // FIXME CHANNEL

	go func() {
		result := model.Result{}
		defer func() {
			// One step that panics must fail that step only: unrecovered, it
			// took the whole process down and every call in it, and no
			// disconnected trigger ran for them.
			if caught := recover(); caught != nil {
				wlog.Error(fmt.Sprintf("flow: recovered panic in application: %v", caught),
					wlog.String("stack", string(debug.Stack())),
				)
				result.Res = nil
				result.Err = model.NewInternalError("flow.application.panic", fmt.Sprint(caught))
			}
			storeChannel <- result
			close(storeChannel)
		}()
		f(&result)
	}()
	return storeChannel
}

// logArgs returns the arguments of req to log: for js the length of the script replaces its text.
func logArgs(req *ApplicationRequest) any {
	args, ok := req.Args().(map[string]any)
	if !ok || req.Id() != "js" {
		return req.Args()
	}

	args = maps.Clone(args)
	for k, v := range args {
		if script, ok := v.(string); ok && strings.EqualFold(k, "data") {
			args[k] = fmt.Sprintf("str(%d)", utf8.RuneCountInString(script))
		}
	}

	return args
}

func Route(ctx context.Context, i *Flow, handler Handler) {
	var req *ApplicationRequest
	var s time.Time

	i.log.Debug("start flow " + i.name)
	defer i.log.Debug("stop flow " + i.name)

	i.setInterrupted(nil)

	for {
		req = i.NextRequest()
		if req == nil {
			return
		}

		if i.IsCancel() {
			i.log.Debug("break")
			return
		}

		if req.limiter != nil {
			if req.limiter.MaxCount() {
				i.log.Debug(fmt.Sprintf("max limit %d goto [%s]", req.limiter.max, req.limiter.failover))
				if !i.Goto(req.limiter.failover) {
					return
				}
				continue
			} else {
				req.limiter.AddIteration()
			}
		}

		s = time.Now()

		select {
		case <-ctx.Done():
			i.setInterrupted(req)
			i.SetCancel()
			return
		case res := <-handler.Request(ctx, i, req):
			if req.log != nil {
				i.PushSteepLog(req.log.Name, s.UnixNano()/1000)
			}
			if res.Err != nil {
				i.log.Warn("application "+req.Id()+", error: "+res.Err.Error(),
					wlog.String("method", req.Id()),
					wlog.Any("args", logArgs(req)),
					wlog.Duration("duration", time.Since(s)),
				)
			} else {
				i.log.Debug("application "+req.Id()+", success: "+res.Res.String(),
					wlog.String("method", req.Id()),
					wlog.Any("args", logArgs(req)),
					wlog.Duration("duration", time.Since(s)),
				)
			}

			if req.IsCancel() {
				i.SetCancel()
				i.log.Debug("set break from application"+req.Name,
					wlog.String("method", req.Name),
				)
			}

			if i.IsCancel() {
				i.log.Debug("set break from flow")
				return
			}
		}
	}
}
