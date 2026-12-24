package model

import "testing"

func TestEscape(t *testing.T) {
	tests := []struct {
		name   string
		escape func(string) string
		value  string
		want   string
	}{
		{"multiset value", EscapeMultisetValue, `{"a":"b"} 5$`, `{"a":"b"} 5$`},
		{"multiset value with a delimiter and a quote", EscapeMultisetValue, "it's ~", `it\\'s \\~`},
		{"multiset value with a backslash", EscapeMultisetValue, `C:\new`, `C:\\\\\\\\new`},
		{"multiset name with a quote and a backslash", EscapeMultisetName, `it's\`, `it\\'s\\\\`},

		{"bridge number", EscapeBridgeVariable, "+380441234567", "+380441234567"},
		{"bridge list", EscapeBridgeVariable, "PCMA,PCMU", `PCMA\\,PCMU`},
		{"bridge quote", EscapeBridgeVariable, "O'Brien", `O\\\\\\'Brien`},
		{"bridge name=value", EscapeBridgeVariable, "a=b", `a\\\\=b`},
		{"bridge spaces around", EscapeBridgeVariable, " a b ", `\\\\sa b\\\\s`},
		{"bridge spaces only", EscapeBridgeVariable, " ", `\\\\s`},
		{"bridge line break", EscapeBridgeVariable, "a\r\nb", "a b"},
		{"bridge dollar", EscapeBridgeVariable, "$$5", `\$\$5`},
		{"bridge variable name in text", EscapeBridgeVariable, "${uuid}", "%{uuid}"},
		{"bridge separator of endpoints", EscapeBridgeVariable, "a:_:b", "a:''_:b"},
		{"bridge custom delimiter first", EscapeBridgeVariable, "^^:a", `^\\'\\'^:a`},
		{"bridge paired brackets", EscapeBridgeVariable, "Sales <100>", "Sales <100>"},
		{"bridge unpaired bracket", EscapeBridgeVariable, "1<2", "1(2"},
		{"bridge closing bracket first", EscapeBridgeVariable, ">1<", ")1("},

		{"endpoint number", EscapeEndpointVariable, "+380441234567", "+380441234567"},
		{"endpoint comma", EscapeEndpointVariable, "Sales, Kyiv", `Sales\\\\, Kyiv`},
		{"endpoint paired brackets", EscapeEndpointVariable, "[1]", "[1]"},
		{"endpoint unpaired bracket", EscapeEndpointVariable, "1]", "1)"},
		{"endpoint delimiters", EscapeEndpointVariable, "a~b|c", `a\\\\\\\\~b\\|c`},

		{"destination", EscapeBridgeDestination, "+380441234567@sip.example.com:5060", "+380441234567@sip.example.com:5060"},
		{"destination with IPv6", EscapeBridgeDestination, "100@[::1]:5060", "100@[::1]:5060"},
		{"destination comma", EscapeBridgeDestination, "1,2", `1\\\\,2`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.escape(tt.value); got != tt.want {
				t.Errorf("escape(%q) = %q; want %q", tt.value, got, tt.want)
			}
		})
	}
}
