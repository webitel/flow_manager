package flow

import (
	"encoding/base64"
	"strings"
	"testing"
)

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

func TestBotResultContent(t *testing.T) {
	kb := "Your loan is due on ${speech_due_date}."
	enc := base64.StdEncoding.EncodeToString([]byte(kb))
	parse := func(s string) string { return strings.ReplaceAll(s, "${speech_due_date}", "20 December") }

	if got := botResultContent(enc, nil); got != kb {
		t.Errorf("no parse: got %q", got)
	}
	if got, want := botResultContent(enc, parse), "Your loan is due on 20 December."; got != want {
		t.Errorf("parse: got %q, want %q", got, want)
	}
	if got := botResultContent("plain ${speech_due_date}", parse); got != "plain 20 December" {
		t.Errorf("plain text: got %q", got)
	}
}
