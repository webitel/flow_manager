package flow

import "testing"

func TestGeminiExtraJson(t *testing.T) {
	for _, tc := range []struct {
		in      any
		want    string
		wantErr bool
	}{
		{nil, "", false},
		{"  ", "", false},
		{`{"thinkingConfig":{"thinkingLevel":"LOW"}}`, `{"thinkingConfig":{"thinkingLevel":"LOW"}}`, false},
		{map[string]any{"labels": map[string]any{"env": "prod"}}, `{"labels":{"env":"prod"}}`, false},
		{`{bad`, "", true},
	} {
		got, err := geminiExtraJson(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%v: got %q err=%v", tc.in, got, err)
		}
	}
}
