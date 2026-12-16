package eventsocket

import (
	"bufio"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
)

type sendResult struct {
	err      error
	received bool
}

func TestConnection_SendConnect(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		peer         func(t *testing.T, conn net.Conn)
		wantErr      []error
		wantReceived bool
	}{
		{
			name:    "closed before data",
			peer:    func(t *testing.T, conn net.Conn) {},
			wantErr: []error{io.EOF, syscall.ECONNRESET},
		},
		{
			name: "closed mid reply",
			peer: func(t *testing.T, conn net.Conn) {
				readCommand(t, conn)
				writeString(t, conn, "Content-Type: command/reply\n")
			},
			wantErr:      []error{io.EOF},
			wantReceived: true,
		},
		{
			name: "reply",
			peer: func(t *testing.T, conn net.Conn) {
				readCommand(t, conn)
				writeString(t, conn, "Content-Type: command/reply\nReply-Text: +OK\n\n")
			},
			wantReceived: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			results := make(chan sendResult, 1)
			addr := serve(t, func(c *Connection) {
				defer c.Close()
				_, err := c.Send("connect")
				results <- sendResult{err: err, received: c.Received()}
			})

			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			tt.peer(t, conn)
			conn.Close()

			got := receive(t, results)
			if !isOneOf(got.err, tt.wantErr) {
				t.Fatalf("Send() error = %v, want one of %v", got.err, tt.wantErr)
			}
			if got.received != tt.wantReceived {
				t.Errorf("Received() = %v, want %v", got.received, tt.wantReceived)
			}
		})
	}
}

func TestConnection_SendAfterReadLoopClosed(t *testing.T) {
	t.Parallel()

	results := make(chan sendResult, 1)
	addr := serve(t, func(c *Connection) {
		for range c.evt {
		}
		_, err := c.Send("connect")
		results <- sendResult{err: err, received: c.Received()}
	})

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn.Close()

	got := receive(t, results)
	if !errors.Is(got.err, io.EOF) {
		t.Fatalf("Send() error = %v, want %v", got.err, io.EOF)
	}
	if got.received {
		t.Errorf("Received() = true, want false")
	}
}

func serve(t *testing.T, handle HandleFunc) string {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { lis.Close() })

	go Listen(lis, handle)
	return lis.Addr().String()
}

func receive(t *testing.T, results <-chan sendResult) sendResult {
	t.Helper()

	select {
	case got := <-results:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("Send did not return")
		return sendResult{}
	}
}

func isOneOf(err error, targets []error) bool {
	if len(targets) == 0 {
		return err == nil
	}
	for _, target := range targets {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func readCommand(t *testing.T, conn net.Conn) {
	t.Helper()

	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Errorf("read command: %v", err)
			return
		}
		if strings.TrimSpace(line) == "" {
			return
		}
	}
}

func writeString(t *testing.T, conn net.Conn, s string) {
	t.Helper()

	if _, err := io.WriteString(conn, s); err != nil {
		t.Errorf("write: %v", err)
	}
}
