package grpc

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/status"

	"github.com/webitel/engine/pkg/discovery"
	"github.com/webitel/wlog"

	proto "github.com/webitel/flow_manager/gen/chat"
	"github.com/webitel/flow_manager/model"
)

// fakeChatNode is an in-process chat server node that records calls.
type fakeChatNode struct {
	proto.UnimplementedChatServiceServer

	id   string
	addr string
	srv  *grpc.Server

	mu        sync.Mutex
	failOnce  codes.Code
	sendDelay time.Duration
	waits     int
	sendCalls int
	varsCalls int
	sent      []string
	closed    []string
	vars      []map[string]string
}

func startFakeChatNode(t *testing.T, id string) *fakeChatNode {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	n := &fakeChatNode{id: id, addr: lis.Addr().String(), srv: grpc.NewServer()}
	proto.RegisterChatServiceServer(n.srv, n)

	go func() { _ = n.srv.Serve(lis) }()

	t.Cleanup(n.stop)

	return n
}

func (n *fakeChatNode) stop() {
	n.srv.Stop()
}

// stopAndWait stops the node and waits until cli observes the disconnect.
func (n *fakeChatNode) stopAndWait(t *testing.T, cli *ChatClientConnection) {
	t.Helper()

	n.stop()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	for cli.client.GetState() == connectivity.Ready {
		if !cli.client.WaitForStateChange(ctx, connectivity.Ready) {
			t.Fatalf("%s: disconnect not observed", n.id)
		}
	}
}

func (n *fakeChatNode) dial(t *testing.T) *ChatClientConnection {
	t.Helper()

	cli, err := NewChatClientConnection(n.id, n.addr)
	if err != nil {
		t.Fatalf("dial %s: %v", n.id, err)
	}

	t.Cleanup(func() { _ = cli.Close() })

	return cli
}

// takeFail returns the one-shot error configured by failOnce.
func (n *fakeChatNode) takeFail() error {
	if n.failOnce == codes.OK {
		return nil
	}

	code := n.failOnce
	n.failOnce = codes.OK

	return status.Error(code, "injected")
}

func (n *fakeChatNode) SendMessage(_ context.Context, in *proto.SendMessageRequest) (*proto.SendMessageResponse, error) {
	n.mu.Lock()
	delay := n.sendDelay
	n.mu.Unlock()

	time.Sleep(delay)

	n.mu.Lock()
	defer n.mu.Unlock()

	n.sendCalls++
	if err := n.takeFail(); err != nil {
		return nil, err
	}

	n.sent = append(n.sent, in.GetMessage().GetText())

	return &proto.SendMessageResponse{}, nil
}

func (n *fakeChatNode) WaitMessage(_ context.Context, _ *proto.WaitMessageRequest) (*proto.WaitMessageResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.waits++

	return &proto.WaitMessageResponse{Messages: []*proto.Message{{Type: "text", Text: "ping"}}}, nil
}

func (n *fakeChatNode) SetVariables(_ context.Context, in *proto.SetVariablesRequest) (*proto.ChatVariablesResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.varsCalls++
	if err := n.takeFail(); err != nil {
		return nil, err
	}

	n.vars = append(n.vars, in.GetVariables())

	return &proto.ChatVariablesResponse{}, nil
}

func (n *fakeChatNode) CloseConversation(_ context.Context, in *proto.CloseConversationRequest) (*proto.CloseConversationResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.closed = append(n.closed, in.GetConversationId())

	return &proto.CloseConversationResponse{}, nil
}

func (n *fakeChatNode) snapshot() (sent, closed []string, waits, sendCalls, varsCalls, vars int) {
	n.mu.Lock()
	defer n.mu.Unlock()

	return append([]string(nil), n.sent...), append([]string(nil), n.closed...), n.waits, n.sendCalls, n.varsCalls, len(n.vars)
}

// fakeDiscovery reports no chat nodes.
type fakeDiscovery struct{}

func (d *fakeDiscovery) RegisterService(string, string, int, time.Duration, time.Duration) error {
	return nil
}

func (d *fakeDiscovery) Shutdown() {}

func (d *fakeDiscovery) GetByName(string) (discovery.ListConnections, error) {
	return nil, nil
}

var initLogger sync.Once

// newTestChatManager logs through the global logger, which a test has to set.
func newTestChatManager(t *testing.T, clients ...*ChatClientConnection) *ChatManager {
	t.Helper()

	initLogger.Do(func() {
		wlog.InitGlobalLogger(wlog.NewLogger(&wlog.LoggerConfiguration{EnableConsole: false}))
	})

	cm := NewChatManager()
	for _, cli := range clients {
		cm.poolConnections.Append(cli)
	}

	return cm
}

func pendingCount(cm *ChatManager) int {
	cm.pendingMx.Lock()
	defer cm.pendingMx.Unlock()

	return len(cm.pending)
}

func newTestConversation(t *testing.T, cm *ChatManager, cli *ChatClientConnection) *conversation {
	t.Helper()

	conv := NewConversation(cli, "conv-1", 1, 10, 100, 0)
	conv.chat = &chatApi{server: &server{chatManager: cm}, conversations: model.NewLru(10)}
	conv.chat.conversations.Add(conv.id, conv)

	return conv
}

// shortWait sets the live node wait for the duration of the test.
func shortWait(t *testing.T, d time.Duration) {
	t.Helper()

	old := chatNodeWaitTimeout
	chatNodeWaitTimeout = d

	t.Cleanup(func() { chatNodeWaitTimeout = old })
}

func TestConversation_SkipsDeadNodeStillInPool(t *testing.T) {
	a, b := startFakeChatNode(t, "a"), startFakeChatNode(t, "b")
	cliA := a.dial(t)
	cm := newTestChatManager(t, cliA, b.dial(t))
	conv := newTestConversation(t, cm, cliA)

	a.stopAndWait(t, cliA)

	if _, err := conv.SendTextMessage(t.Context(), "hi"); err != nil {
		t.Fatalf("send: %v", err)
	}

	if sent, _, _, _, _, _ := b.snapshot(); len(sent) != 1 || sent[0] != "hi" {
		t.Fatalf("b sent = %v, want [hi]", sent)
	}

	if id := conv.NodeId(); id != "b" {
		t.Fatalf("node = %s, want b", id)
	}
}

// The node comes back after the general wait, recvMessage still waits for it within its own timeout.
func TestConversation_WaitsForNode(t *testing.T) {
	shortWait(t, 100*time.Millisecond)

	a := startFakeChatNode(t, "a")
	cliA := a.dial(t)
	cm := newTestChatManager(t, cliA)
	conv := newTestConversation(t, cm, cliA)

	a.stopAndWait(t, cliA)
	cm.poolConnections.Remove("a")

	b := startFakeChatNode(t, "b")
	cliB := b.dial(t)

	go func() {
		time.Sleep(300 * time.Millisecond)
		cm.poolConnections.Append(cliB)
	}()

	msgs, err := conv.ReceiveMessage(t.Context(), "m", 2, 0)
	if err != nil {
		t.Fatalf("receive: %v", err)
	}

	if len(msgs) != 1 || msgs[0] != "ping" {
		t.Fatalf("msgs = %v, want [ping]", msgs)
	}

	if _, _, waits, _, _, _ := b.snapshot(); waits != 1 {
		t.Fatalf("b waits = %d, want 1", waits)
	}
}

func TestConversation_RetryIdempotentOnly(t *testing.T) {
	t.Run("set variables retried", func(t *testing.T) {
		a := startFakeChatNode(t, "a")
		a.failOnce = codes.Unavailable
		cliA := a.dial(t)
		conv := newTestConversation(t, newTestChatManager(t, cliA), cliA)
		conv.variables.Store("k", "v")

		if _, err := conv.Export(t.Context(), []string{"k"}); err != nil {
			t.Fatalf("export: %v", err)
		}

		if _, _, _, _, varsCalls, vars := a.snapshot(); varsCalls != 2 || vars != 1 {
			t.Fatalf("varsCalls = %d vars = %d, want 2 and 1", varsCalls, vars)
		}
	})

	t.Run("send message not retried", func(t *testing.T) {
		a := startFakeChatNode(t, "a")
		a.failOnce = codes.Unavailable
		cliA := a.dial(t)
		conv := newTestConversation(t, newTestChatManager(t, cliA), cliA)

		if _, err := conv.SendTextMessage(t.Context(), "hi"); err == nil {
			t.Fatal("send: want error")
		}

		if sent, _, _, sendCalls, _, _ := a.snapshot(); sendCalls != 1 || len(sent) != 0 {
			t.Fatalf("sendCalls = %d sent = %v, want 1 and []", sendCalls, sent)
		}
	})
}

func TestConversation_StopSchedulesWhenNoNode(t *testing.T) {
	a := startFakeChatNode(t, "a")
	cliA := a.dial(t)
	cm := newTestChatManager(t, cliA)
	conv := newTestConversation(t, cm, cliA)

	a.stopAndWait(t, cliA)
	cm.poolConnections.Remove("a")

	start := time.Now()

	conv.Stop(nil, proto.CloseConversationCause_flow_end)

	if d := time.Since(start); d > time.Second {
		t.Fatalf("stop took %v", d)
	}

	if n := pendingCount(cm); n != 1 {
		t.Fatalf("pending = %d, want 1", n)
	}

	b := startFakeChatNode(t, "b")
	cm.poolConnections.Append(b.dial(t))
	cm.flushPendingCloses()

	if _, closed, _, _, _, _ := b.snapshot(); len(closed) != 1 || closed[0] != "conv-1" {
		t.Fatalf("b closed = %v, want [conv-1]", closed)
	}
}

func TestConversation_ConcurrentSwitch(t *testing.T) {
	a, b := startFakeChatNode(t, "a"), startFakeChatNode(t, "b")
	cliA, cliB := a.dial(t), b.dial(t)
	conv := newTestConversation(t, newTestChatManager(t, cliA, cliB), cliA)

	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			if i%2 == 0 {
				conv.actualizeClient(cliA)
			} else {
				conv.actualizeClient(cliB)
			}
		})
		wg.Go(func() {
			if _, err := conv.SendTextMessage(t.Context(), "hi"); err != nil {
				t.Errorf("send: %v", err)
			}

			_ = conv.NodeId()
		})
	}

	wg.Wait()

	sentA, _, _, _, _, _ := a.snapshot()
	sentB, _, _, _, _, _ := b.snapshot()

	if n := len(sentA) + len(sentB); n != 50 {
		t.Fatalf("sent = %d, want 50", n)
	}
}

func TestChatManager_WakeUpKeepsInFlightCall(t *testing.T) {
	a := startFakeChatNode(t, "a")
	a.sendDelay = 500 * time.Millisecond
	cliA := a.dial(t)
	cm := newTestChatManager(t, cliA)
	cm.serviceDiscovery = &fakeDiscovery{}
	conv := newTestConversation(t, cm, cliA)

	done := make(chan *model.AppError, 1)

	go func() {
		_, err := conv.SendTextMessage(t.Context(), "hi")
		done <- err
	}()

	time.Sleep(100 * time.Millisecond)
	cm.wakeUp()

	if err := <-done; err != nil {
		t.Fatalf("in-flight send: %v", err)
	}

	if _, err := cm.poolConnections.GetById("a"); err != discovery.ErrNotFoundConnection {
		t.Fatalf("a still in pool: %v", err)
	}

	cm.wakeUp()

	if s := cliA.client.GetState(); s != connectivity.Shutdown {
		t.Fatalf("a state = %v, want Shutdown", s)
	}
}
