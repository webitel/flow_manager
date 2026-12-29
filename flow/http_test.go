package flow

import (
	"encoding/json"
	"io"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/webitel/flow_manager/model"
)

type globalsStub struct {
	model.Router

	vars map[string]string
}

func (s globalsStub) GlobalVariable(_ model.Connection, name string) string {
	return s.vars[name]
}

type globalsConnStub struct {
	model.Connection
}

func (globalsConnStub) Get(string) (string, bool) { return "", false }

func (c globalsConnStub) ParseText(text string, ops ...model.ParseOption) string {
	return model.ParseText(c, text, ops...)
}

func newGlobalsScope(value string) *Flow {
	return &Flow{
		router:     globalsStub{vars: map[string]string{"P": value}},
		Connection: globalsConnStub{},
	}
}

var globalValues = []struct {
	name  string
	value string
}{
	{"plain", "secret"},
	{"empty", ""},
	{"quote", `pa"ss`},
	{"backslash", `C:\new\temp`},
	{"new_line_and_tab", "line1\nline2\tend"},
	{"html_chars", "a<b>c&d"},
	{"cyrillic", "пароль"},
	{"json_injection", `x","admin":true,"y":"`},
}

func TestBuildRequestGlobalVariableInJSONBody(t *testing.T) {
	t.Parallel()

	for _, tt := range globalValues {
		t.Run(tt.name, func(t *testing.T) {
			scope := newGlobalsScope(tt.value)

			req, appErr := (&router{}).buildRequest(scope.Connection, scope, map[string]any{
				"url": "http://localhost",
				"data": map[string]any{
					"password": "$${P}",
					"auth":     "Bearer $${P}",
				},
			})
			if appErr != nil {
				t.Fatalf("buildRequest() error: %v", appErr)
			}

			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}

			var got map[string]string
			if err = json.Unmarshal(body, &got); err != nil {
				t.Fatalf("invalid JSON %s: %v", body, err)
			}

			if len(got) != 2 {
				t.Errorf("unexpected fields in body %s", body)
			}

			if got["password"] != tt.value {
				t.Errorf("password = %q, want %q", got["password"], tt.value)
			}

			if want := "Bearer " + tt.value; got["auth"] != want {
				t.Errorf("auth = %q, want %q", got["auth"], want)
			}
		})
	}
}

func TestDecodeGlobalVariableInProtobuf(t *testing.T) {
	t.Parallel()

	for _, tt := range globalValues {
		t.Run(tt.name, func(t *testing.T) {
			var out struct {
				Body  *structpb.Struct `json:"body"`
				Value *structpb.Value  `json:"value"`
			}

			if appErr := newGlobalsScope(tt.value).Decode(map[string]any{
				"body":  map[string]any{"password": "$${P}"},
				"value": map[string]any{"password": "$${P}"},
			}, &out); appErr != nil {
				t.Fatalf("Decode() error: %v", appErr)
			}

			if got := out.Body.GetFields()["password"].GetStringValue(); got != tt.value {
				t.Errorf("Struct password = %q, want %q", got, tt.value)
			}

			if got := out.Value.GetStructValue().GetFields()["password"].GetStringValue(); got != tt.value {
				t.Errorf("Value password = %q, want %q", got, tt.value)
			}
		})
	}
}
