package call

import (
	"context"
	"maps"
	"testing"

	"github.com/webitel/flow_manager/model"
)

type sttCall struct {
	model.Call

	vars map[string]any
}

func (c *sttCall) GetVariable(name string) string {
	if name == "variable_google_transcript" && c.vars["google_refresh_vars"] != nil {
		return "hello"
	}

	return ""
}

func (c *sttCall) Set(_ context.Context, vars model.Variables) (model.Response, *model.AppError) {
	maps.Copy(c.vars, vars)

	return model.CallResponseOK, nil
}

func TestSetSttVar(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want map[string]any
	}{
		{"own variable", "answer", map[string]any{"google_refresh_vars": "true", "answer": "hello"}},
		{"no variable", "", map[string]any{"google_refresh_vars": "true"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			call := &sttCall{vars: make(map[string]any)}

			setSttVar(t.Context(), tt.in, call)

			if !maps.Equal(call.vars, tt.want) {
				t.Errorf("setSttVar(%q) set %v; want %v", tt.in, call.vars, tt.want)
			}
		})
	}
}
