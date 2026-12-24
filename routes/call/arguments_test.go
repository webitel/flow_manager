package call

import (
	"context"
	"maps"
	"slices"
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
	switch name {
	case "destination_number":
		return "100", true
	case "caller_id_name":
		return `"Sales" ${destination_number}`, true
	}

	return "", false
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
		{"say once", r.say, "en ${caller_id_name}", `en "Sales" ${destination_number}`, nil},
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

func TestReplaceBridgeRequest(t *testing.T) {
	endpoints, err := replaceBridgeRequest(&argumentCall{}, []any{map[string]any{
		"type":       "user",
		"extension":  "${destination_number}",
		"idle":       true,
		"parameters": map[string]any{"name": "${caller_id_name}", "timeout": 30},
	}})
	if err != nil {
		t.Fatal(err)
	}

	if got := endpoints[0]["extension"]; got != "100" {
		t.Errorf("extension = %v; want 100", got)
	}

	got := getVars(endpoints[0], nil)
	slices.Sort(got)

	want := []string{`name="Sales" ${destination_number}`, "timeout=30"}
	if !slices.Equal(got, want) {
		t.Errorf("variables = %q; want %q", got, want)
	}
}
