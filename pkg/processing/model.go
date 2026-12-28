package processing

import (
	"context"
	"encoding/json"
)

type FormAction struct {
	Name   string
	Fields map[string]any
}

type JsonView map[string]any

type FormTableActionFn func(context.Context, bool, map[string]any) error

type TableView struct {
	Source           []any  `json:"source"`
	IsSystemSource   bool   `json:"isSystemSource"`
	DefaultCollapsed bool   `json:"defaultCollapsed"`
	HeaderTitle      string `json:"headerTitle"`
	SystemSource     struct {
		Path string `json:"path"`
		Name string `json:"name"`
	} `json:"systemSource"`
	DisplayColumns []struct {
		Name  string `json:"name"`
		Field string `json:"field"`
		Type  string `json:"type"`
		Width string `json:"width"`
	} `json:"displayColumns"`
}

type FormTable struct {
	Id        string                       `json:"id"`
	OutputsFn map[string]FormTableActionFn `json:"-"`

	View *struct {
		Component string    `json:"component"`
		Table     TableView `json:"table"`

		Fields  []string `json:"fields"`
		Filters []string `json:"filters"`
		Actions []struct {
			Field      string `json:"field"`
			Action     string `json:"action"`
			ButtonName string `json:"buttonName"`
			Color      string `json:"color"`
		} `json:"actions"`
	} `json:"view"`
}

type SelectOption struct {
	Id      int    `json:"id"`
	Name    string `json:"name"`
	Value   string `json:"value"`
	Initial bool   `json:"initial"`
	Final   bool   `json:"final"`
}

//nolint:tagliatelle // schema argument names, shared with the flow editor
type FormView struct {
	Component string `json:"component"`

	Label        string `json:"label,omitempty"`
	Hint         string `json:"hint,omitempty"`
	InitialValue string `json:"initialValue,omitempty"`

	CurrentTime   bool           `json:"currentTime,omitempty"`   // wt-datetimepicker
	Options       []SelectOption `json:"options,omitempty"`       // wt-select
	Multiple      bool           `json:"multiple,omitempty"`      // wt-select
	DependsOn     string         `json:"dependsOn,omitempty"`     // wt-select, form-select-from-object
	ParentValue   string         `json:"parentValue,omitempty"`   // wt-select
	Color         string         `json:"color,omitempty"`         // form-text
	Collapsible   bool           `json:"collapsible,omitempty"`   // form-text
	EnableCopying bool           `json:"enableCopying,omitempty"` // form-text
	Output        string         `json:"output,omitempty"`        // "rich-text-editor"
	Height        any            `json:"height,omitempty"`        // form-i-frame
	Variable      string         `json:"variable,omitempty"`      // form-select-from-object
	FilterField   string         `json:"filterField,omitempty"`   // form-select-from-object
	Object        *struct {
		Fields []string `json:"fields"`
		Source struct {
			Path string `json:"path"`
			Name string `json:"name"`
		} `json:"source"`
		DisplayColumn string   `json:"displayColumn"`
		Filters       []string `json:"filters"`
	} `json:"object,omitempty"` // form-select-from-object
	Table *TableView `json:"table,omitempty"`

	Token     string `json:"token,omitempty"`
	ServiceId int64  `json:"serviceId,omitempty"`
}

type FormComponent struct {
	Id    string    `json:"id"`
	View  *FormView `json:"view"`
	Value any       `json:"value"`
}

type FormActionElem struct {
	Id   string    `json:"id"`
	View *JsonView `json:"view"`
}

type FormElem struct {
	Id      string            `json:"id"`
	Title   string            `json:"title"`
	Actions []*FormActionElem `json:"actions"`
	Body    []any             `json:"body"`
}

func (f *FormElem) ToJson() []byte {
	data, _ := json.Marshal(f)
	return data
}
