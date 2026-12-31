package app

import "testing"

func Test_decodeDecryptedVariableValue(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"json_string", `"abc"`, `abc`},
		{"json_empty_string", `""`, ``},
		{"json_unicode_escape", `"abc\u003cdef\u0026"`, `abc<def&`},
		{"json_html_escaped_secret", `"[Tb6K1|-g1-!z,w\u0026ddBn$2*:35ykST:f/Q#/O|Tybl.pha\u003cyNx"`, `[Tb6K1|-g1-!z,w&ddBn$2*:35ykST:f/Q#/O|Tybl.pha<yNx`},
		{"json_quotes_and_backslash", `"a\"b\\c"`, `a"b\c`},
		{"json_newline_and_tab", `"a\nb\tc"`, "a\nb\tc"},
		{"json_cyrillic", `"привіт"`, `привіт`},
		{"json_number", `42.5`, `42.5`},
		{"json_bool", `true`, `true`},
		{"json_null", `null`, `null`},
		{"json_object", `{"a":"\u003c"}`, `{"a":"\u003c"}`},
		{"raw_text", `abc`, `abc`},
		{"raw_empty", ``, ``},
		{"raw_escape_stays", `abc\u003cdef`, `abc\u003cdef`},
		{"raw_single_quote_char", `"`, `"`},
		{"raw_leading_quote", `"abc`, `"abc`},
		{"raw_trailing_quote", `say "hi"`, `say "hi"`},
		{"raw_invalid_json_string", `"C:\path"`, `"C:\path"`},
		{"raw_two_quoted_words", `"a" and "b"`, `"a" and "b"`},
		{"raw_trailing_newline", "\"abc\"\n", "\"abc\"\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := decodeDecryptedVariableValue([]byte(tt.raw)); got != tt.want {
				t.Errorf("decodeDecryptedValue(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}
