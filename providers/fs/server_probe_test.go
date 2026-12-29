package fs

import (
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/webitel/flow_manager/providers/fs/eventsocket"
	"github.com/webitel/webitel-go-kit/infra/health"
)

func TestIsProbe(t *testing.T) {
	t.Parallel()

	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}

	tests := []struct {
		name     string
		peerData string
		err      error
		want     bool
	}{
		{name: "eof before data", err: io.EOF, want: true},
		{name: "reset before data", err: reset, want: true},
		{name: "timeout before data", err: errors.New("Timeout"), want: false},
		{name: "eof after data", peerData: "Content-Type: command/reply\n", err: io.EOF, want: false},
		{name: "reset after data", peerData: "Content-Type: command/reply\n", err: reset, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := connection(t, tt.peerData)
			if got := isProbe(c, tt.err); got != tt.want {
				t.Errorf("isProbe(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestIsProbe_ListenerCheck(t *testing.T) {
	t.Parallel()

	lis, results := listen(t)
	if err := health.ListenerCheck(lis)(t.Context()); err != nil {
		t.Fatalf("ListenerCheck: %v", err)
	}

	got := receive(t, results)
	if !isProbe(got.conn, got.err) {
		t.Errorf("isProbe(%v) = false, want true", got.err)
	}
}

type connectResult struct {
	conn *eventsocket.Connection
	err  error
}

// connection returns a server side connection whose peer has sent peerData
// in reply to connect and closed.
func connection(t *testing.T, peerData string) *eventsocket.Connection {
	t.Helper()

	lis, results := listen(t)

	conn, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if peerData != "" {
		if _, err := io.ReadFull(conn, make([]byte, len("connect\r\n\r\n"))); err != nil {
			t.Fatalf("read connect: %v", err)
		}
		if _, err := io.WriteString(conn, peerData); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	conn.Close()

	return receive(t, results).conn
}

func listen(t *testing.T) (net.Listener, <-chan connectResult) {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { lis.Close() })

	results := make(chan connectResult, 1)
	go eventsocket.Listen(lis, func(c *eventsocket.Connection) {
		_, err := c.Send("connect")
		results <- connectResult{conn: c, err: err}
	})

	return lis, results
}

func receive(t *testing.T, results <-chan connectResult) connectResult {
	t.Helper()

	select {
	case got := <-results:
		t.Cleanup(got.conn.Close)
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("Send did not return")
		return connectResult{}
	}
}
