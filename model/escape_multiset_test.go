package model

import "testing"

func TestEscapeMultiset(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{"empty", "", ""},
		{"plain", `C:\dir {"a":"b"}`, `C:\dir {"a":"b"}`},
		{"delimiter", "a~b", `a\~b`},
		{"delimiter first", "~a=b", `\~a=b`},
		{"delimiters together", "~~", `\~\~`},
		{"escaped delimiter", `a\~b`, `a\~b`},
		{"delimiter after three backslashes", `\\\~`, `\\\\\~`},
		{"delimiter after four backslashes", `\\\\~`, `\\\\\~`},
		{"quote", "it's", `it\\'s`},
		{"quote first", "'a'", `\\'a\\'`},
		{"escaped quote", `it\'s`, `it\\'s`},
		{"quote after four backslashes", `\\\\'`, `\\\\\\'`},
		{"backslash last", `a\`, `a\\\\`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EscapeMultiset(tt.value); got != tt.want {
				t.Errorf("EscapeMultiset(%q) = %q; want %q", tt.value, got, tt.want)
			}
		})
	}
}
