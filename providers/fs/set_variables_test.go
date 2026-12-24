package fs

import (
	"strings"
	"testing"

	"github.com/webitel/storage/pkg/sysurl"
	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
)

func TestVariableValue(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"number", 5, "5"},
		{"text", "it's 5$ ~", "it's 5$ ~"},
		{"variable name in text", "${uuid}", "%{uuid}"},
		{"template", template("http://$${cdr_url}/a"), "http://$${cdr_url}/a"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := variableValue(tt.value); got != tt.want {
				t.Errorf("variableValue(%q) = %q; want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestMultisetArg(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		vars model.Variables
		want template
	}{
		{"plain value", model.Variables{"sum": `it's {"price":"5$"} ~`}, `^^~'sum'=it\\'s {"price":"5$"} \\~`},
		{"variable name in value", model.Variables{"text": "${uuid}"}, `^^~'text'=%{uuid}`},
		{"variable name in name", model.Variables{"${uuid}": 1}, `^^~'%{uuid}'=1`},
		{"quote in name", model.Variables{"it's": 1}, `^^~'it\\'s'=1`},
		{"template", model.Variables{"ringback": template("shout://$${cdr_url}/a")}, `^^~'ringback'=shout://$${cdr_url}/a`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := multisetArg("", tt.vars); got != tt.want {
				t.Errorf("multisetArg(%q) = %q; want %q", tt.vars, got, tt.want)
			}
		})
	}
}

func TestEndpointDialString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		endpoint model.Endpoint
		want     string
	}{
		{
			"user",
			model.Endpoint{TypeName: "user", Id: model.NewInt(5), Name: model.NewString("Sales, Kyiv"), Destination: model.NewString("100")},
			`[^^~wbt_to_type=user~wbt_to_id=5~wbt_to_name=Sales\\\\, Kyiv~wbt_to_number=100]sofia/sip/100@example.com`,
		},
		{
			"variables",
			model.Endpoint{TypeName: "dest", Number: model.NewString("+380"), Variables: []string{"a=x=1", "b="}},
			`[^^~wbt_to_type=dest~a=x\\\\\\\\\\\\\\\\=1~b=~wbt_to_number=+380]sofia/sip/100@example.com`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := endpointDialString(&tt.endpoint, "100@example.com"); got != tt.want {
				t.Errorf("endpointDialString() = %q; want %q", got, tt.want)
			}
		})
	}
}

type stubSigner struct{}

func (stubSigner) Generate([]byte) (string, error) { return "signature", nil }

func (stubSigner) Valid(string, string) bool { return true }

func newURLBuilder(t *testing.T) *sysurl.Builder {
	t.Helper()

	urls, err := sysurl.NewBuilder(stubSigner{})
	if err != nil {
		t.Fatal(err)
	}

	return urls
}

func TestConnection_buildRecordSessionPath(t *testing.T) {
	t.Parallel()

	c := &Connection{id: "call-id", domainId: 1, sysurl: newURLBuilder(t)}

	path, appErr := c.buildRecordSessionPath(&model.RecordSessionArgs{Name: "rec_${uuid}", Format: "mp3"})
	if appErr != nil {
		t.Fatal(appErr)
	}

	got := string(path)
	if !strings.HasPrefix(got, "http_cache://http://$${cdr_url}/sys/recordings?") {
		t.Errorf("path = %q; want the address from cdr_url", got)
	}

	if !strings.Contains(got, "name=rec_%{uuid}.mp3") {
		t.Errorf("path = %q; want name=rec_%%{uuid}.mp3 in it", got)
	}
}

func TestConnection_getFileString(t *testing.T) {
	t.Parallel()

	c := &Connection{
		id:       "call-id",
		domainId: 1,
		log:      wlog.NewLogger(&wlog.LoggerConfiguration{}),
		sysurl:   newURLBuilder(t),
	}

	file, ok := c.getFileString([]*model.PlaybackFile{
		{Type: model.NewString("local"), Name: model.NewString("${uuid}")},
		{Type: model.NewString("audio/mp3"), Id: model.NewInt(5)},
	})
	if !ok {
		t.Fatal("no files")
	}

	want := "file_string://%{uuid}!shout://$${cdr_url}/sys/media/5/stream?"
	if got := string(file); !strings.HasPrefix(got, want) {
		t.Errorf("files = %q; want prefix %q", got, want)
	}
}
