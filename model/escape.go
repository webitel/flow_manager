package model

import "strings"

// FreeSWITCH reads the argument of an application several times and every time removes
// one level of escaping. The functions below escape a text for all of them.

// lineBreaks do not fit in an event socket message or in a SIP header.
var lineBreaks = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\x00", "")

// EscapeMultisetName escapes the name of a variable in the argument of multiset, ^^~name=value.
func EscapeMultisetName(src string) string {
	return doubleBackslashes(escapeSplit(src, "~"))
}

// EscapeMultisetValue escapes the value of a variable in the argument of multiset.
func EscapeMultisetValue(src string) string {
	return EscapeMultisetName(doubleBackslashes(src))
}

func doubleBackslashes(src string) string {
	return strings.ReplaceAll(src, `\`, `\\`)
}

// EscapeBridgeVariable escapes the name or the value of a variable in <...>, common to all endpoints.
func EscapeBridgeVariable(src string) string {
	return escapeBridge(escapeVariable(src, "<", ">"), ",")
}

// EscapeEndpointVariable escapes the name or the value of a variable in [^^~...] of one endpoint.
func EscapeEndpointVariable(src string) string {
	return escapeBridge(escapeVariable(src, "[", "]"), "~", ",", "|")
}

// EscapeBridgeDestination escapes the destination of an endpoint.
func EscapeBridgeDestination(src string) string {
	return escapeBridge(replaceUnpaired(cleanBridgeText(src), "[", "]"), ",", "|")
}

func cleanBridgeText(src string) string {
	return CleanVariable(lineBreaks.Replace(src))
}

// escapeVariable escapes src for the split of name=value.
func escapeVariable(src, opening, closing string) string {
	src = replaceUnpaired(cleanBridgeText(src), opening, closing)

	text := strings.Trim(src, " ")
	start := strings.Index(src, text)
	end := len(src) - start - len(text)

	text = escapeSplit(text, "=")
	if strings.HasPrefix(text, "^^") {
		text = "^''" + text[1:]
	}

	return strings.Repeat(`\s`, start) + text + strings.Repeat(`\s`, end)
}

// escapeBridge escapes src for the splits by delimiters, from the last to the first,
// and for the variables that FreeSWITCH fills in before them.
func escapeBridge(src string, delimiters ...string) string {
	for _, delimiter := range delimiters {
		src = escapeSplit(src, delimiter)
	}

	// :_: separates endpoints even in quotes, the empty quotes are dropped later.
	src = strings.ReplaceAll(src, ":_", ":''_")

	return strings.NewReplacer(`\`, `\\`, "$", `\$`).Replace(src)
}

// escapeSplit escapes src for one split by delimiter.
func escapeSplit(src, delimiter string) string {
	return strings.NewReplacer(`\`, `\\`, "'", `\'`, delimiter, `\`+delimiter).Replace(src)
}

// replaceUnpaired replaces the brackets of src with parentheses when they are not in pairs:
// FreeSWITCH counts them and has no escaping for them.
func replaceUnpaired(src, opening, closing string) string {
	depth := 0

	for _, r := range src {
		switch string(r) {
		case opening:
			depth++
		case closing:
			depth--
		}

		if depth < 0 {
			break
		}
	}

	if depth == 0 {
		return src
	}

	return strings.NewReplacer(opening, "(", closing, ")").Replace(src)
}
