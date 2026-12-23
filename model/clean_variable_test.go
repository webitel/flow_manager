package model

import "testing"

func TestCleanVariable(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{"empty", "", ""},
		{"plain", "+380 (44) 'office' ~1", "+380 (44) 'office' ~1"},
		{"price", "100$", "100$"},
		{"JSON", `{"sum":"5$","tags":[]}`, `{"sum":"5$","tags":[]}`},
		{"dollar and brace apart", "$ {a}", "$ {a}"},
		{"reference", "a${b}c", "a%{b}c"},
		{"global reference", "$${b}", "$%{b}"},
		{"several references", "${a}${b}", "%{a}%{b}"},
		{"nested reference", "${a${b}}", "%{a%{b}}"},
		{"backslash between", `$\{b}`, `%\{b}`},
		{"quote between", "$'{b}", "%'{b}"},
		{"mix between", `$\\'\'{b}`, `%\\'\'{b}`},
		{"escaped reference", `\${b}`, `\%{b}`},
		{"cyrillic", "сума ${b}", "сума %{b}"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CleanVariable(tt.value); got != tt.want {
				t.Errorf("CleanVariable(%q) = %q; want %q", tt.value, got, tt.want)
			}
		})
	}
}
