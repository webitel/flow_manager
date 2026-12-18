package flow

import (
	"encoding/base64"
	"strings"
	"testing"
)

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
