package model

import (
	"slices"
	"testing"
)

func TestHiddenForms(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  []string
	}{
		{"empty", "", nil},
		{"plain", "Qwerty9f8e7d", []string{"Qwerty9f8e7d"}},
		{"escaped in applications and by uri()", "Qw'e~rty", []string{
			"Qw'e~rty", "Qw%27e~rty", EscapeMultisetValue("Qw'e~rty"), EscapeBridgeVariable("Qw'e~rty"), EscapeEndpointVariable("Qw'e~rty"),
		}},
		{"variable reference", "Qw${rty}", []string{"Qw${rty}", "Qw%{rty}"}},
		{"JSON object", `{"status":"ok","user":"operator-1"}`, []string{"operator-1"}},
		{"short string under a secret name", `{"password":"x1y2","port":5060}`, []string{"x1y2"}},
		{"secret name above the string", `{"credentials":{"key":["x1y2"]}}`, []string{"x1y2"}},
		{"JSON array", `["ok","Qwerty9f8e7d"]`, []string{"Qwerty9f8e7d"}},
		{"JSON string", `"ok"`, []string{`"ok"`}},
		{"JSON number", "12345678", []string{"12345678"}},
		{"not JSON", `{"password":"x1y2"`, []string{`{"password":"x1y2"`}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hiddenForms(tt.value); !slices.Equal(got, tt.want) {
				t.Errorf("hiddenForms(%q) = %q; want %q", tt.value, got, tt.want)
			}
		})
	}
}
