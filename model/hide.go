package model

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/webitel/webitel-go-kit/pkg/logging/redact"
	"github.com/webitel/wlog"
)

// minHiddenText is the length from which a string in a JSON document is hidden under any name.
const minHiddenText = 8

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

		if strings.ContainsAny(text, "'~") {
			forms = append(forms, EscapeMultiset(text), UrlEncoded(text))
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

// EscapeMultiset escapes a value for the multiset application of FreeSWITCH.
func EscapeMultiset(src string) string {
	res := ""
	s := []rune(src)
	l := len(s)

	for i := 0; i < l; i++ {
		if s[i] == '~' && i > 0 && s[i-1] != '\\' {
			res += `\` + string(s[i])
		} else if s[i] == '\'' && i > 0 && s[i-1] != '\\' {
			res += `\\` + string(s[i])
		} else {
			res += string(s[i])
		}
	}

	return res
}
