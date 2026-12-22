package flow

import (
	"maps"
	"testing"
)

func TestLogArgs(t *testing.T) {
	tests := []struct {
		name string
		node string
		args map[string]any
		want map[string]any
	}{
		{"js", "js", map[string]any{"data": "return 'ї'", "setVar": "x"}, map[string]any{"data": "str(10)", "setVar": "x"}},
		{"js, name of the argument in another case", "js", map[string]any{"Data": "return 1"}, map[string]any{"Data": "str(8)"}},
		{"js without a script", "js", map[string]any{"data": nil, "setVar": "x"}, map[string]any{"data": nil, "setVar": "x"}},
		{"another node", "string", map[string]any{"data": "abc"}, map[string]any{"data": "abc"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := maps.Clone(tt.args)

			got := logArgs(&ApplicationRequest{Name: tt.node, args: tt.args})
			if !maps.Equal(got.(map[string]any), tt.want) {
				t.Errorf("logArgs() = %v; want %v", got, tt.want)
			}

			if !maps.Equal(tt.args, before) {
				t.Errorf("arguments of the node changed to %v; want %v", tt.args, before)
			}
		})
	}
}
