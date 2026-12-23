package call

import (
	"context"
	"maps"
	"testing"

	"github.com/webitel/flow_manager/flow"
	"github.com/webitel/flow_manager/model"
)

// argumentCall keeps the arguments that a schema application passes to the call.
type argumentCall struct {
	model.Call

	text string
	vars model.Variables
}

func (c *argumentCall) ParseText(text string, ops ...model.ParseOption) string {
	return model.ParseText(c, text, ops...)
}

func (c *argumentCall) Get(name string) (string, bool) {
	return "100", name == "destination_number"
}

func (c *argumentCall) SetAll(_ context.Context, vars model.Variables) (model.Response, *model.AppError) {
	c.vars = vars

	return model.CallResponseOK, nil
}

func (c *argumentCall) SetNoLocal(_ context.Context, vars model.Variables) (model.Response, *model.AppError) {
	c.vars = vars

	return model.CallResponseOK, nil
}

func (c *argumentCall) Say(_ context.Context, text string) (model.Response, *model.AppError) {
	c.text = text

	return model.CallResponseOK, nil
}

func (c *argumentCall) Park(_ context.Context, name string, _ bool, _, _ string) (model.Response, *model.AppError) {
	c.text = name

	return model.CallResponseOK, nil
}

func TestVariablesInArguments(t *testing.T) {
	r := &Router{}
	vars := map[string]any{"number": "+${destination_number}", "count": 2}
	wantVars := model.Variables{"number": "+100", "count": 2}

	tests := []struct {
		name     string
		run      callHandler
		args     any
		wantText string
		wantVars model.Variables
	}{
		{"setAll", r.setAll, vars, "", wantVars},
		{"setNoLocal", r.setNoLocal, vars, "", wantVars},
		{"say", r.say, "en number ${destination_number}", "en number 100", nil},
		{"park", r.park, map[string]any{"name": "p${destination_number}", "lot": "1-2"}, "p100", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			call := &argumentCall{}

			if _, err := tt.run(t.Context(), &flow.Flow{Connection: call}, call, tt.args); err != nil {
				t.Fatal(err)
			}

			if call.text != tt.wantText || !maps.Equal(call.vars, tt.wantVars) {
				t.Errorf("arguments = %q, %v; want %q, %v", call.text, call.vars, tt.wantText, tt.wantVars)
			}
		})
	}
}

func TestRouter_bridgeVariables(t *testing.T) {
	call := &argumentCall{}

	got, err := (&Router{}).bridgeVariables(&flow.Flow{Connection: call}, call, map[string]any{
		"sendOnAnswer": "'${destination_number}'",
		"parameters":   map[string]any{"number": "+${destination_number}", "timeout": 30},
	})
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		model.CallVariableSchemaIds: "0",
		"execute_on_answer":         "send_dtmf 100",
		"number":                    "+100",
		"timeout":                   "30",
	}
	if !maps.Equal(got, want) {
		t.Errorf("variables = %v; want %v", got, want)
	}
}
