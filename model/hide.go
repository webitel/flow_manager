package model

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/webitel/webitel-go-kit/pkg/logging/redact"
	"github.com/webitel/wlog"
)

// minHiddenText is the length from which a string in a JSON document is hidden under any name.
const minHiddenText = 8

// variableReference matches the start of ${name}.
var variableReference = regexp.MustCompile(`\$([\\']*\{)`)

// multisetSpecial matches ~ and ' with the backslashes before them, and the backslashes at the end.
var multisetSpecial = regexp.MustCompile(`\\*[~']|\\+$`)

// Hide masks a secret value in the logs of c. name goes to the record about a value too short to hide.
func Hide(c Connection, name, value string) {
	short := false

	for _, form := range hiddenForms(value) {
		if !c.Log().Hide(redact.ClassSecret, form) {
			short = true
		}
	}

	if short {
		c.Log().Debug("value is too short to hide in logs", wlog.String("variable", name))
	}
}

// hiddenForms returns value, or the strings to hide in it when it is a JSON object or array,
// as they are and in the forms that only this service writes: escaped for FreeSWITCH and by uri().
func hiddenForms(value string) []string {
	texts := []string{value}

	var doc any
	if json.Unmarshal([]byte(value), &doc) == nil {
		switch doc.(type) {
		case map[string]any, []any:
			texts = secretStrings(nil, doc, false)
		}
	}

	var forms []string

	for _, text := range texts {
		if text == "" {
			continue
		}

		forms = append(forms, text)

		clean := CleanVariable(text)
		if clean != text {
			forms = append(forms, clean)
		}

		if strings.ContainsAny(text, "'~") {
			forms = append(forms, EscapeMultiset(clean), UrlEncoded(text))
		}
	}

	return forms
}

func secretStrings(texts []string, v any, secret bool) []string {
	switch v := v.(type) {
	case map[string]any:
		for name, item := range v {
			texts = secretStrings(texts, item, secret || redact.IsSecretName(name))
		}
	case []any:
		for _, item := range v {
			texts = secretStrings(texts, item, secret)
		}
	case string:
		if secret || utf8.RuneCountInString(v) >= minHiddenText {
			texts = append(texts, v)
		}
	}

	return texts
}

// CleanVariable replaces $ with % in every ${name} of src, like switch_var_clean_string in FreeSWITCH.
func CleanVariable(src string) string {
	return variableReference.ReplaceAllString(src, "%$1")
}

// EscapeMultiset escapes a value for the multiset application of FreeSWITCH,
// which drops one half of the backslashes twice.
func EscapeMultiset(src string) string {
	return multisetSpecial.ReplaceAllStringFunc(src, func(run string) string {
		count := strings.Count(run, `\`)

		var add int

		switch run[len(run)-1] {
		case '~':
			add = [4]int{1, 0, 0, 2}[count%4]
		case '\'':
			add = [4]int{2, 1, 0, 3}[count%4]
		default:
			add = 3 * count
		}

		return strings.Repeat(`\`, add) + run
	})
}
