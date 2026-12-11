package processing

import (
	"encoding/json"
	"testing"
)

func TestFormComponentSelectDependency(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  map[string]any
	}{
		{
			name: "child select keeps dependency",
			input: `{"id":"Subtopic_support","view":{"component":"wt-select","label":"Subtopic",` +
				`"options":[{"name":"No internet","value":"sub1"}],"dependsOn":"Topic","parentValue":"support"}}`,
			want: map[string]any{"dependsOn": "Topic", "parentValue": "support"},
		},
		{
			name:  "select without dependency omits fields",
			input: `{"id":"Topic","view":{"component":"wt-select","options":[{"name":"Support","value":"support"}]}}`,
			want:  map[string]any{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var component FormComponent
			if err := json.Unmarshal([]byte(tc.input), &component); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}

			data, err := json.Marshal(component)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			var out struct {
				View map[string]any `json:"view"`
			}

			if err = json.Unmarshal(data, &out); err != nil {
				t.Fatalf("unmarshal output: %v", err)
			}

			for _, key := range []string{"dependsOn", "parentValue"} {
				got, ok := out.View[key]
				want, wantOk := tc.want[key]

				if ok != wantOk || got != want {
					t.Errorf("view[%q] = %v (present %t), want %v (present %t)", key, got, ok, want, wantOk)
				}
			}
		})
	}
}
