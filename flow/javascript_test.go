package flow

import (
	"strings"
	"testing"

	"github.com/webitel/flow_manager/model"
)

func TestJsErrorOmitsSource(t *testing.T) {
	const token = "made-up-token-123"

	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "runtime error",
			body: "missing.call();",
			want: []string{"ReferenceError: 'missing' is not defined", "at <anonymous>:"},
		},
		{
			name: "error thrown by the script",
			body: "throw new Error('no such client');",
			want: []string{"Error: no such client", "at <anonymous>:"},
		},
		{
			name: "string thrown by the script",
			body: "throw 'no such client';",
			want: []string{"no such client"},
		},
		{
			name: "syntax error",
			body: "var x = ;",
			want: []string{"Line ", "Unexpected token ;"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := model.ApplicationObject{
				"data":   "var token = '" + token + "';\n" + tt.body,
				"setVar": "res",
			}

			_, err := new(router).Js(t.Context(), &Flow{}, nil, args)
			if err == nil {
				t.Fatal("Js() error = nil; want an error")
			}

			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Js() error = %q; want it to contain %q", err.Error(), want)
				}
			}

			if strings.Contains(err.Error(), token) {
				t.Errorf("Js() error = %q; want no script source", err.Error())
			}
		})
	}
}
