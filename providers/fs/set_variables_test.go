package fs

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/webitel/storage/pkg/sysurl"
	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/providers/fs/eventsocket"
)

// executed is an application with its argument, as FreeSWITCH receives them.
type executed struct {
	app string
	arg string
}

// executeConnection returns a connection to a server that completes every application and reports it to the channel.
func executeConnection(t *testing.T) (*Connection, <-chan executed) {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { listener.Close() })

	c := &Connection{
		id:               "call-id",
		log:              wlog.NewLogger(&wlog.LoggerConfiguration{}),
		callbackMessages: make(map[string]chan *eventsocket.Event),
		variables:        model.NewThreadSafeStringMap(),
	}
	apps := make(chan executed, 8)

	go func() {
		peer, err := listener.Accept()
		if err != nil {
			return
		}
		defer peer.Close()

		reader := bufio.NewReader(peer)

		io.WriteString(peer, "Content-Type: auth/request\n\n")
		readHeaders(reader)
		io.WriteString(peer, "Content-Type: command/reply\nReply-Text: +OK accepted\n\n")

		for {
			headers := readHeaders(reader)
			if headers == nil {
				return
			}

			apps <- executed{app: headers["execute-app-name"], arg: headers["execute-app-arg"]}

			io.WriteString(peer, "Content-Type: command/reply\nReply-Text: +OK\n\n")
			c.setEvent(&eventsocket.Event{Header: map[string]any{
				HEADER_EVENT_NAME:          EVENT_EXECUTE_COMPLETE,
				HEADER_APPLICATION_ID_NAME: headers["Event-UUID"],
			}})
		}
	}()

	if c.connection, err = eventsocket.Dial(listener.Addr().String(), "password"); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { c.connection.Close() })

	return c, apps
}

func readHeaders(reader *bufio.Reader) map[string]string {
	headers := make(map[string]string)

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil
		}

		line = strings.TrimRight(line, "\r\n")
		if line == "" && len(headers) > 0 {
			return headers
		}

		name, value, _ := strings.Cut(line, ": ")
		if name != "" {
			headers[name] = value
		}
	}
}

func TestConnection_setVariables(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		set  func(ctx context.Context, c *Connection) (model.Response, *model.AppError)
		want executed
	}{
		{
			name: "set plain value",
			set: func(ctx context.Context, c *Connection) (model.Response, *model.AppError) {
				return c.Set(ctx, model.Variables{"sum": `it's {"price":"5$"} ~`})
			},
			want: executed{"multiset", `^^~'sum'=it\\'s {"price":"5$"} \~`},
		},
		{
			name: "set variable name in value",
			set: func(ctx context.Context, c *Connection) (model.Response, *model.AppError) {
				return c.Set(ctx, model.Variables{"text": "${uuid}"})
			},
			want: executed{"multiset", `^^~'text'=%{uuid}`},
		},
		{
			name: "set quote in variable name",
			set: func(ctx context.Context, c *Connection) (model.Response, *model.AppError) {
				return c.Set(ctx, model.Variables{"text": "$'{uuid}"})
			},
			want: executed{"multiset", `^^~'text'=%\\'{uuid}`},
		},
		{
			name: "set variable name in name",
			set: func(ctx context.Context, c *Connection) (model.Response, *model.AppError) {
				return c.Set(ctx, model.Variables{"${uuid}": 1})
			},
			want: executed{"multiset", `^^~'%{uuid}'=1`},
		},
		{
			name: "set all",
			set: func(ctx context.Context, c *Connection) (model.Response, *model.AppError) {
				return c.SetAll(ctx, model.Variables{"text": "${uuid}"})
			},
			want: executed{"export", `'text'='%{uuid}'`},
		},
		{
			name: "set no local",
			set: func(ctx context.Context, c *Connection) (model.Response, *model.AppError) {
				return c.SetNoLocal(ctx, model.Variables{"text": "${uuid}"})
			},
			want: executed{"export", `nolocal:'text'='%{uuid}'`},
		},
		{
			name: "push",
			set: func(ctx context.Context, c *Connection) (model.Response, *model.AppError) {
				return c.Push(ctx, "usr_ivr", "${uuid}")
			},
			want: executed{"push", "usr_ivr=%{uuid}"},
		},
		{
			name: "ringback file name",
			set: func(ctx context.Context, c *Connection) (model.Response, *model.AppError) {
				return c.Ringback(ctx, false, &model.PlaybackFile{
					Type: model.NewString("local"),
					Name: model.NewString("${uuid}"),
				}, nil, nil)
			},
			want: executed{"multiset", `^^~'ringback'=%{uuid}`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, apps := executeConnection(t)

			if _, err := tt.set(t.Context(), c); err != nil {
				t.Fatal(err)
			}

			if got := <-apps; got != tt.want {
				t.Errorf("executed %q; want %q", got, tt.want)
			}
		})
	}
}

func TestConnection_SetSounds(t *testing.T) {
	t.Parallel()

	c, apps := executeConnection(t)

	if _, err := c.SetSounds(t.Context(), "uk_UA", "${uuid}"); err != nil {
		t.Fatal(err)
	}

	want := `~'sound_prefix'=/$${sounds_dir}/uk/ua/%{uuid}`
	if got := <-apps; !strings.Contains(got.arg, want) {
		t.Errorf("executed %q; want %q in the argument", got, want)
	}
}

func TestConnection_Ringback(t *testing.T) {
	t.Parallel()

	c, apps := executeConnection(t)
	c.sysurl = newURLBuilder(t)

	if _, err := c.Ringback(t.Context(), false, &model.PlaybackFile{
		Type: model.NewString("audio/mp3"),
		Id:   model.NewInt(5),
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	want := "~'ringback'=shout://$${cdr_url}/sys/media/5/stream"
	if got := <-apps; !strings.Contains(got.arg, want) {
		t.Errorf("executed %q; want %q in the argument", got, want)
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

	got := variableValue(path)
	if !strings.HasPrefix(got, "http_cache://http://$${cdr_url}/sys/recordings?") {
		t.Errorf("path = %q; want the address from cdr_url", got)
	}

	if !strings.Contains(got, "name=rec_%{uuid}.mp3") {
		t.Errorf("path = %q; want name=rec_%%{uuid}.mp3 in it", got)
	}
}
