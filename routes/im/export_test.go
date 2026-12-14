package im

import (
	"slices"
	"testing"

	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/flow"
	"github.com/webitel/flow_manager/model"
)

type textConnection struct {
	model.Connection
}

func (textConnection) Id() string                                           { return "test" }
func (textConnection) Log() *wlog.Logger                                    { return wlog.NewLogger(&wlog.LoggerConfiguration{}) }
func (textConnection) ParseText(text string, _ ...model.ParseOption) string { return text }

func TestDecodeExport(t *testing.T) {
	tests := []struct {
		name      string
		args      any
		wantVars  []string
		wantScope model.IMVariableScope
		wantErr   bool
	}{
		{
			name:     "legacy list of names",
			args:     []any{"lang", "order"},
			wantVars: []string{"lang", "order"},
		},
		{
			name:      "object with thread scope",
			args:      map[string]any{"variables": []any{"lang"}, "scope": "thread"},
			wantVars:  []string{"lang"},
			wantScope: model.IMVariableScopeThread,
		},
		{
			name:      "object with conversation scope",
			args:      map[string]any{"variables": []any{"order"}, "scope": "conversation"},
			wantVars:  []string{"order"},
			wantScope: model.IMVariableScopeConversation,
		},
		{
			name:     "object without scope",
			args:     map[string]any{"variables": []any{"order"}},
			wantVars: []string{"order"},
		},
		{
			name:    "unknown scope",
			args:    map[string]any{"variables": []any{"order"}, "scope": "global"},
			wantErr: true,
		},
	}

	r := &Router{}
	scope := flow.New(nil, flow.Config{Conn: textConnection{}})

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := r.decodeExport(scope, tt.args)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("decodeExport = %+v, want error", got)
				}

				return
			}

			if err != nil {
				t.Fatalf("decodeExport: %v", err)
			}

			if !slices.Equal(got.Variables, tt.wantVars) {
				t.Errorf("variables = %v, want %v", got.Variables, tt.wantVars)
			}

			if got.Scope != tt.wantScope {
				t.Errorf("scope = %q, want %q", got.Scope, tt.wantScope)
			}
		})
	}
}
