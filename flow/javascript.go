package flow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/webitel/wlog"

	"github.com/robertkrimen/otto"

	"github.com/webitel/flow_manager/model"
)

var errTimeout = errors.New("timeout")

type JsArgs struct {
	Data   string
	SetVar string
}

type jsResult struct {
	val otto.Value
	err error
}

func (r *router) Js(ctx context.Context, scope *Flow, conn model.Connection, args interface{}) (model.Response, *model.AppError) {
	var argv JsArgs
	if err := scope.DecodeSrc(args, &argv); err != nil {
		return nil, err
	}

	argv.Data = compileVarsGlobal.ReplaceAllStringFunc(argv.Data, func(varName string) string {
		l := compileVarsGlobal.FindStringSubmatch(varName)
		if len(l) > 1 {
			return fmt.Sprintf(`_getGlobalVar("%s")`, l[1])
		}
		return ""
	})

	argv.Data = compileVars.ReplaceAllStringFunc(argv.Data, func(varName string) string {
		l := compileVars.FindStringSubmatch(varName)
		return fmt.Sprintf(`_getChannelVar("%s")`, l[1])
	})

	vm := scope.GetVm()

	runtime := make(chan jsResult, 1)
	var result jsResult

	go func() {
		defer func() {
			if caught := recover(); caught != nil {
				if caught == errTimeout {
					wlog.Error(errTimeout.Error())
				} else {
					wlog.Error(fmt.Sprintf("js: recovered panic: %v", caught))
				}
			}
		}()
		result := jsResult{}
		result.val, result.err = vm.Run(`
		var LocalDate = function() {
			var t = _LocalDateParameters();
			return new Date(t[0], t[1] - 1, t[2], t[3], t[4], t[5])
		};
		(function(LocalDate) {` + argv.Data + `})(LocalDate)`)
		runtime <- result
	}()

	select {
	case <-time.After(1 * time.Second):
		// The script is still running on vm, and the next steps must not
		// share that VM: otto is not safe for concurrent use, and an interrupt
		// the script does not read (it ended just now, or it is blocked in a
		// Go callback) would fire in the next if/while/math/string on the
		// same VM, outside any recover, and kill the process ("panic: timeout
		// [recovered, repanicked]"). The scope gets a fresh VM; this one is
		// interrupted and left to the script's goroutine.
		scope.dropVm(vm)
		select {
		case vm.Interrupt <- func() {
			panic(errTimeout)
		}:
		default: // an interrupt is already queued
		}
		return nil, model.NewAppError("Flow.Js", "flow.js.runtime_err", nil, errTimeout.Error(), http.StatusBadRequest)
	case result = <-runtime:

	}

	if result.err != nil {
		reason := result.err.Error()

		var jsErr *otto.Error
		if errors.As(result.err, &jsErr) {
			// String is Error followed by the stack trace, one position per line.
			trace := strings.TrimPrefix(jsErr.String(), reason)
			reason += " " + strings.Join(strings.Fields(trace), " ")
		}

		return nil, model.NewAppError("Flow.Js", "flow.js.runtime_err", nil, reason, http.StatusBadRequest)
	}

	return conn.Set(ctx, model.Variables{
		argv.SetVar: result.val,
	})
}

func (r *router) panic(ctx context.Context, scope *Flow, conn model.Connection, args interface{}) (model.Response, *model.AppError) {
	var argv string
	if err := scope.DecodeSrc(args, &argv); err != nil {
		panic(err.Error())
	}

	panic(argv)
}
