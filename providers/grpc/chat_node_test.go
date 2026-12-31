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
	"github.com/webitel/flow_manager/gen/workflow"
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
	silent    bool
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
	if n.silent {
		return &proto.WaitMessageResponse{}, nil
	}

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

// nodeCalls is what a fake chat node has served.
type nodeCalls struct {
	sent      []string
	closed    []string
	waits     int
	sendCalls int
	varsCalls int
	vars      int
}

func (n *fakeChatNode) snapshot() nodeCalls {
	n.mu.Lock()
	defer n.mu.Unlock()

	return nodeCalls{
		sent:      append([]string(nil), n.sent...),
		closed:    append([]string(nil), n.closed...),
		waits:     n.waits,
		sendCalls: n.sendCalls,
		varsCalls: n.varsCalls,
		vars:      len(n.vars),
	}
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

func TestConversation_SkipsDeadNodeStillInPool(t *testing.T) {
	a, b := startFakeChatNode(t, "a"), startFakeChatNode(t, "b")
	cliA := a.dial(t)
	cm := newTestChatManager(t, cliA, b.dial(t))
	conv := newTestConversation(t, cm, cliA)

	a.stopAndWait(t, cliA)

	if _, err := conv.SendTextMessage(t.Context(), "hi"); err != nil {
		t.Fatalf("send: %v", err)
	}

	if sent := b.snapshot().sent; len(sent) != 1 || sent[0] != "hi" {
		t.Fatalf("b sent = %v, want [hi]", sent)
	}

	if id := conv.NodeId(); id != "b" {
		t.Fatalf("node = %s, want b", id)
	}
}

func TestConversation_WaitsForNode(t *testing.T) {
	start := func(t *testing.T) (*ChatManager, *conversation) {
		t.Helper()

		a := startFakeChatNode(t, "a")
		cliA := a.dial(t)
		cm := newTestChatManager(t, cliA)
		cm.nodeWait = 100 * time.Millisecond
		conv := newTestConversation(t, cm, cliA)

		a.stopAndWait(t, cliA)
		cm.poolConnections.Remove("a")

		return cm, conv
	}

	t.Run("node back within timeout", func(t *testing.T) {
		cm, conv := start(t)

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

		if waits := b.snapshot().waits; waits != 1 {
			t.Fatalf("b waits = %d, want 1", waits)
		}
	})

	t.Run("node wait counts in the timeout", func(t *testing.T) {
		cm, conv := start(t)

		b := startFakeChatNode(t, "b")
		b.silent = true
		cliB := b.dial(t)

		go func() {
			time.Sleep(300 * time.Millisecond)
			cm.poolConnections.Append(cliB)
		}()

		began := time.Now()

		if _, err := conv.ReceiveMessage(t.Context(), "m", 1, 0); err != ErrWaitMessageTimeout {
			t.Fatalf("receive err = %v, want %v", err, ErrWaitMessageTimeout)
		}

		if took := time.Since(began); took > 1300*time.Millisecond {
			t.Fatalf("receive took %v, want about the 1s timeout", took)
		}
	})

	t.Run("no node is not a timeout", func(t *testing.T) {
		cm, conv := start(t)
		cm.nodeWait = 5 * time.Second

		began := time.Now()

		if _, err := conv.ReceiveMessage(t.Context(), "m", 1, 0); err != model.ErrChatUnavailable {
			t.Fatalf("receive err = %v, want %v", err, model.ErrChatUnavailable)
		}

		if took := time.Since(began); took > 1300*time.Millisecond {
			t.Fatalf("receive took %v, want no longer than the 1s timeout", took)
		}
	})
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

		if got := a.snapshot(); got.varsCalls != 2 || got.vars != 1 {
			t.Fatalf("varsCalls = %d vars = %d, want 2 and 1", got.varsCalls, got.vars)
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

		if got := a.snapshot(); got.sendCalls != 1 || len(got.sent) != 0 {
			t.Fatalf("sendCalls = %d sent = %v, want 1 and []", got.sendCalls, got.sent)
		}
	})
}

func TestConversation_StopSchedulesWhenNoNode(t *testing.T) {
	stop := func(t *testing.T) (*ChatManager, *conversation) {
		t.Helper()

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

		return cm, conv
	}

	t.Run("closed once chat is back", func(t *testing.T) {
		cm, _ := stop(t)

		b := startFakeChatNode(t, "b")
		cm.poolConnections.Append(b.dial(t))
		cm.flushPendingCloses(t.Context())

		if closed := b.snapshot().closed; len(closed) != 1 || closed[0] != "conv-1" {
			t.Fatalf("b closed = %v, want [conv-1]", closed)
		}
	})

	// chat asks this node first and starts the conversation again, maybe on another node
	t.Run("dropped when chat restarts it", func(t *testing.T) {
		cm, conv := stop(t)

		if _, err := conv.chat.ConfirmationMessage(t.Context(), &workflow.ConfirmationMessageRequest{ConversationId: conv.id}); err == nil {
			t.Fatal("confirmation: want not found")
		}

		if n := pendingCount(cm); n != 0 {
			t.Fatalf("pending = %d, want 0", n)
		}
	})
}

func TestConversation_ConcurrentSwitch(t *testing.T) {
	a, b := startFakeChatNode(t, "a"), startFakeChatNode(t, "b")
	cliA, cliB := a.dial(t), b.dial(t)
	conv := newTestConversation(t, newTestChatManager(t, cliA, cliB), cliA)

	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			if i%2 == 0 {
				conv.switchClient(cliA)
			} else {
				conv.switchClient(cliB)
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

	if n := len(a.snapshot().sent) + len(b.snapshot().sent); n != 50 {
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
	time.Sleep(100 * time.Millisecond)
	cm.wakeUp()

	if err := <-done; err != nil {
		t.Fatalf("in-flight send: %v", err)
	}

	if _, err := cm.poolConnections.GetById("a"); err != discovery.ErrNotFoundConnection {
		t.Fatalf("a still in pool: %v", err)
	}

	if s := cliA.client.GetState(); s == connectivity.Shutdown {
		t.Fatal("a closed before chatRetireDelay")
	}

	cm.retired[0].since = time.Now().Add(-chatRetireDelay)
	cm.wakeUp()

	if s := cliA.client.GetState(); s != connectivity.Shutdown {
		t.Fatalf("a state = %v, want Shutdown", s)
	}
}

// Round robin may point at dead nodes still in the pool, the close goes through the live one.
func TestChatManager_CloseSkipsDeadNodes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		advance int
		failed  bool
	}{
		{name: "one dead node before the live one", advance: 0},
		{name: "live node first", advance: 1},
		{name: "two dead nodes before the live one", advance: 2},
		{name: "one failed node before the live one", advance: 0, failed: true},
		{name: "two failed nodes before the live one", advance: 2, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d1, d2, live := startFakeChatNode(t, "d1"), startFakeChatNode(t, "d2"), startFakeChatNode(t, "live")
			cli1, cli2 := d1.dial(t), d2.dial(t)
			cm := newTestChatManager(t, cli1, cli2, live.dial(t))

			d1.stopAndWait(t, cli1)
			d2.stopAndWait(t, cli2)

			if tc.failed {
				// a failed dial leaves the connection in TransientFailure, the pool skips it
				for _, cli := range []*ChatClientConnection{cli1, cli2} {
					if cli.connected(t.Context(), time.Second) || cli.client.GetState() != connectivity.TransientFailure {
						t.Fatalf("%s state = %v, want TransientFailure", cli.Name(), cli.client.GetState())
					}
				}
			}

			for range tc.advance {
				_, _ = cm.getRandCli()
			}

			cm.closeOrSchedule("conv-1", proto.CloseConversationCause_flow_end, nil)

			if closed := live.snapshot().closed; len(closed) != 1 || closed[0] != "conv-1" {
				t.Fatalf("live closed = %v, want [conv-1]", closed)
			}

			if n := pendingCount(cm); n != 0 {
				t.Fatalf("pending = %d, want 0", n)
			}
		})
	}
}
