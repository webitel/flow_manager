package flow

import (
	"testing"

	"github.com/webitel/flow_manager/gen/workflow"
	"github.com/webitel/flow_manager/model"
	"github.com/webitel/wlog"
)

type logConn struct{ model.Connection }

func (logConn) Log() *wlog.Logger {
	return wlog.NewLogger(&wlog.LoggerConfiguration{EnableConsole: false})
}

func (logConn) ParseText(text string, _ ...model.ParseOption) string { return text }

// TestBotReturnResultSecondDropped: a second returnResult for the same function
// call must not block or panic, and the first result is the one delivered.
func TestBotReturnResultSecondDropped(t *testing.T) {
	ch := make(chan workflow.BotExecuteResponse, 1)
	for _, content := range []string{"first", "second"} {
		args := []any{map[string]any{"content": content}, ch}
		if _, err := new(router).botReturnResult(t.Context(), &Flow{Connection: logConn{}}, logConn{}, args); err != nil {
			t.Fatalf("botReturnResult(%s): %v", content, err)
		}
	}

	select {
	case res := <-ch:
		if got := res.Response.AsMap()["output"]; got != "first" {
			t.Errorf("output = %v; want first", got)
		}
	default:
		t.Fatal("no result delivered")
	}
}
