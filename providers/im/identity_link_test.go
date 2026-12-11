package im

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/webitel/engine/pkg/wbt"

	p "github.com/webitel/flow_manager/gen/im/api/gateway/v1"
	"github.com/webitel/flow_manager/model"
)

const (
	guestSub    = "cust-1"
	guestMember = "m-cust"
	jwtSub      = "jwt-1"
	jwtIss      = "https://idp.example.com"
	jwtMember   = "m-jwt"
	jwtContact  = "c-jwt"
	jwtName     = "Jane Doe"
)

// linkedThreads serves the thread as it looks after the guest logged in: the authenticated
// contact is its human owner.
type linkedThreads struct {
	p.ThreadManagementClient
}

func (linkedThreads) Search(context.Context, *p.ThreadSearchRequest, ...grpc.CallOption) (*p.SearchThreadResponse, error) {
	return &p.SearchThreadResponse{Items: []*p.Thread{{
		Id: testThreadID,
		Members: []*p.ThreadMember{
			{Id: jwtMember, Role: p.ThreadRole_ROLE_OWNER, Contact: &p.Contact{Sub: jwtSub, Iss: jwtIss, Name: jwtName}},
			{Id: "m-bot-1", Role: p.ThreadRole_ROLE_OWNER, Contact: &p.Contact{Sub: "1", Iss: IMUserTypeBot, IsBot: true}},
		},
	}}}, nil
}

// recordingMessages records the recipient of every message the dialog sends.
type recordingMessages struct {
	p.MessageClient

	mu sync.Mutex
	to map[string]*p.Peer
}

func (r *recordingMessages) record(method string, to *p.Peer) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.to[method] = to
}

func (r *recordingMessages) SendText(_ context.Context, in *p.SendTextRequest, _ ...grpc.CallOption) (*p.SendTextResponse, error) {
	r.record("SendText", in.GetTo())

	return &p.SendTextResponse{}, nil
}

func (r *recordingMessages) SendDocument(_ context.Context, in *p.SendDocumentRequest, _ ...grpc.CallOption) (*p.SendDocumentResponse, error) {
	r.record("SendDocument", in.GetTo())

	return &p.SendDocumentResponse{}, nil
}

func (r *recordingMessages) SendSystemMessage(_ context.Context, in *p.SendSystemMessageRequest, _ ...grpc.CallOption) (*p.SendMessageResponse, error) {
	r.record("SendSystemMessage", in.GetTo())

	return &p.SendMessageResponse{}, nil
}

func (r *recordingMessages) SendInteractive(_ context.Context, in *p.SendInteractiveMessageRequest, _ ...grpc.CallOption) (*p.SendMessageResponse, error) {
	r.record("SendInteractive", in.GetTo())

	return &p.SendMessageResponse{}, nil
}

func guestDialog(tb testing.TB) *Connection {
	tb.Helper()

	s := newTestServer(tb)
	s.client.threadService = &wbt.Client[p.ThreadManagementClient]{Api: linkedThreads{}}

	start := model.MessageWrapper[model.Message]{
		DomainID: 1,
		Type:     model.IMEventTypeMessage,
		Message: model.Message{
			ThreadID: testThreadID,
			DomainID: 1,
			Text:     "hello",
			From:     model.ImEndpoint{Sub: guestSub, Issuer: "im", MemberID: guestMember, Role: model.IMEventRoleOwner},
			To:       []model.ImEndpoint{{Sub: "1", Issuer: IMUserTypeBot, MemberID: "m-bot-1"}},
		},
	}

	return newConnection(s, ownerSessionID, model.ImEndpoint{Sub: "1", Issuer: IMUserTypeBot, MemberID: "m-bot-1"}, start, false)
}

func messageBy(from model.ImEndpoint, text string) model.IMEventWrapper {
	return model.MessageWrapper[model.Message]{
		DomainID: 1,
		Type:     model.IMEventTypeMessage,
		Message: model.Message{
			ID:        "msg-" + text,
			ThreadID:  testThreadID,
			DomainID:  1,
			Text:      text,
			CreatedAt: time.Now().UnixMilli(),
			From:      from,
			To:        []model.ImEndpoint{{Sub: "1", Issuer: IMUserTypeBot, MemberID: "m-bot-1"}},
		},
	}
}

func jwtClient() model.ImEndpoint {
	return model.ImEndpoint{Sub: jwtSub, Issuer: jwtIss, Name: jwtName, MemberID: jwtMember, Role: model.IMEventRoleOwner}
}

func identityLinked(sourceMemberID string) model.IMEventWrapper {
	return model.MessageWrapper[model.Message]{
		DomainID: 1,
		Type:     model.IMEventTypeMessage,
		Message: model.Message{
			ID:       "msg-linked",
			ThreadID: testThreadID,
			DomainID: 1,
			Text:     "Anonymous user logged in as " + jwtName,
			Type:     model.IMMessageTypeSystem,
			From:     model.ImEndpoint{Sub: jwtSub, Issuer: jwtIss, MemberID: jwtMember, Role: model.IMEventRoleOwner},
			To:       []model.ImEndpoint{{Sub: "1", Issuer: IMUserTypeBot, MemberID: "m-bot-1"}},
			System: &model.SystemIMMessage{
				Type: model.IMSystemTypeIdentityLinked,
				Metadata: map[string]any{
					"source_member_id":    sourceMemberID,
					"source_contact_id":   "c-guest",
					"source_sub":          guestSub,
					"source_iss":          "im",
					"target_member_id":    jwtMember,
					"target_contact_id":   jwtContact,
					"target_sub":          jwtSub,
					"target_iss":          jwtIss,
					"target_name":         jwtName,
					"absorbed_thread_ids": []any{},
					"app_id":              "app-1",
				},
			},
		},
	}
}

func TestFromOperator_ByRole(t *testing.T) {
	tests := []struct {
		name   string
		sender model.ImEndpoint
		want   bool
	}{
		{name: "known client", sender: model.ImEndpoint{Sub: guestSub, Issuer: "im"}, want: false},
		{name: "human owner, not yet linked", sender: jwtClient(), want: false},
		{name: "operator", sender: model.ImEndpoint{Sub: "op-1", Issuer: "webitel", Role: 1}, want: true},
		{name: "supervisor", sender: model.ImEndpoint{Sub: "op-2", Issuer: "webitel", Role: 3}, want: true},
		{name: "owner bot", sender: model.ImEndpoint{Sub: "77", Issuer: IMUserTypeBot, Role: model.IMEventRoleOwner, IsBot: true}, want: true},
		{name: "owner flagged as bot", sender: model.ImEndpoint{Sub: "77", Issuer: "webitel", Role: model.IMEventRoleOwner, IsBot: true}, want: true},
		{name: "no role", sender: model.ImEndpoint{Sub: "op-3", Issuer: "webitel"}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := guestDialog(t)

			if got := c.fromOperator(messageBy(tt.sender, "hi")); got != tt.want {
				t.Errorf("fromOperator = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIdentityLinked_UpdatesFrom(t *testing.T) {
	c := guestDialog(t)
	c.setupVariables()

	c.OnMessage(identityLinked(guestMember))

	want := model.ImEndpoint{ID: jwtContact, Sub: jwtSub, Issuer: jwtIss, Name: jwtName, MemberID: jwtMember, Role: model.IMEventRoleOwner}
	if got := c.From(); got != want {
		t.Fatalf("From() = %+v, want %+v", got, want)
	}

	c.RLock()
	msgFrom := c.msg.From
	c.RUnlock()

	if msgFrom != want {
		t.Errorf("start message from = %+v, want %+v", msgFrom, want)
	}

	vars := c.Variables()

	var start model.Message
	if err := json.Unmarshal([]byte(vars[model.ConversationStartMessageVariable]), &start); err != nil {
		t.Fatalf("start message variable: %v", err)
	}

	if start.From.Sub != jwtSub {
		t.Errorf("start message variable from.sub = %q, want %q", start.From.Sub, jwtSub)
	}

	c.RLock()
	fed := len(c.messages)
	c.RUnlock()

	if fed != 0 {
		t.Errorf("identity_linked fed to the schema: %d messages", fed)
	}
}

func TestIdentityLinked_OtherMemberIgnored(t *testing.T) {
	c := guestDialog(t)

	linked := identityLinked("m-someone-else").(model.MessageWrapper[model.Message])
	linked.Message.System.Metadata["source_sub"] = "someone-else"

	c.OnMessage(linked)

	if got := c.From().Sub; got != guestSub {
		t.Errorf("From().Sub = %q, want the guest %q kept", got, guestSub)
	}
}

func TestSends_AddressedByThread(t *testing.T) {
	c := guestDialog(t)
	rec := &recordingMessages{to: map[string]*p.Peer{}}
	c.srv.client.messageService = &wbt.Client[p.MessageClient]{Api: rec}

	ctx := context.Background()
	file := &model.File{Name: "a.pdf", Url: "https://example.com/a.pdf", MimeType: "application/pdf"}

	sends := map[string]func() *model.AppError{
		"SendMessage": func() *model.AppError {
			_, err := c.SendMessage(ctx, model.ChatMessageOutbound{Text: "t", File: file})

			return err
		},
		"SendTextMessage": func() *model.AppError {
			_, err := c.SendTextMessage(ctx, "t")

			return err
		},
		"SendSystemMessage": func() *model.AppError {
			_, err := c.SendSystemMessage(ctx, model.SystemMessageOutbound{Type: "custom", Text: "t"})

			return err
		},
		"SendDocumentMessage": func() *model.AppError {
			_, err := c.SendDocumentMessage(ctx, model.ChatMessageOutbound{Text: "t", File: file})

			return err
		},
		"SendFile": func() *model.AppError {
			_, err := c.SendFile(ctx, "t", file, "file")

			return err
		},
		"SendMenu": func() *model.AppError {
			_, err := c.SendMenu(ctx, &model.ChatMenuArgs{Text: "t", Buttons: [][]model.ChatButton{{{Text: "a"}}}})

			return err
		},
		"SendInteractive": func() *model.AppError {
			_, err := c.SendInteractive(ctx, model.SendInteractiveRequest{Body: "t"})

			return err
		},
	}

	// Each send call maps to one gateway RPC; several calls share an RPC, so check each
	// call against a freshly reset recorder.
	rpc := map[string]string{
		"SendMessage":         "SendDocument",
		"SendTextMessage":     "SendText",
		"SendSystemMessage":   "SendSystemMessage",
		"SendDocumentMessage": "SendDocument",
		"SendFile":            "SendDocument",
		"SendMenu":            "SendInteractive",
		"SendInteractive":     "SendInteractive",
	}

	want := &p.Peer{Kind: &p.Peer_ThreadId{ThreadId: testThreadID}}

	for name, send := range sends {
		t.Run(name, func(t *testing.T) {
			rec.mu.Lock()
			rec.to = map[string]*p.Peer{}
			rec.mu.Unlock()

			if err := send(); err != nil {
				t.Fatalf("%s: %v", name, err)
			}

			rec.mu.Lock()
			got, ok := rec.to[rpc[name]]
			rec.mu.Unlock()

			if !ok {
				t.Fatalf("%s did not call %s", name, rpc[name])
			}

			if !proto.Equal(got, want) {
				t.Errorf("%s addressed to %v, want thread %s", name, got, testThreadID)
			}
		})
	}
}

// waitReceiving blocks until the schema is waiting in receive, so a pushed message is not
// dropped for lack of a reader.
func waitReceiving(tb testing.TB, c *Connection) {
	tb.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.RLock()
		waiting := c.waitMsgChan != nil
		c.RUnlock()

		if waiting {
			return
		}

		time.Sleep(time.Millisecond)
	}

	tb.Fatal("dialog never started waiting for a message")
}

func receiveOne(tb testing.TB, c *Connection, deliver func()) []string {
	tb.Helper()

	type result struct {
		texts []string
		err   *model.AppError
	}

	done := make(chan result, 1)

	go func() {
		texts, err := c.ReceiveMessage(context.Background(), "", 2, 0)
		done <- result{texts, err}
	}()

	waitReceiving(tb, c)
	deliver()

	r := <-done
	if r.err != nil {
		tb.Fatalf("receive: %v", r.err)
	}

	return r.texts
}

func TestReceive_LinkedClientBeforeAndAfterIdentityLinked(t *testing.T) {
	c := guestDialog(t)

	// The new client's first message overtakes the identity_linked notice.
	before := messageBy(jwtClient(), "before").(model.MessageWrapper[model.Message])
	before.SetJWTPayload(`{"sub":"jwt-1"}`)

	if got := receiveOne(t, c, func() { c.OnMessage(before) }); len(got) != 1 || got[0] != "before" {
		t.Fatalf("received %v before identity_linked, want [before]", got)
	}

	if got, _ := c.Get(WebitelJwtPayloadVariableKey); got != `{"sub":"jwt-1"}` {
		t.Errorf("jwt variable = %q, want the linked client's payload", got)
	}

	c.OnMessage(identityLinked(guestMember))

	if got := c.From().Sub; got != jwtSub {
		t.Fatalf("From().Sub = %q after identity_linked, want %q", got, jwtSub)
	}

	after := messageBy(model.ImEndpoint{Sub: jwtSub, Issuer: jwtIss, MemberID: jwtMember, Role: model.IMEventRoleOwner}, "after")

	if got := receiveOne(t, c, func() { c.OnMessage(after) }); len(got) != 1 || got[0] != "after" {
		t.Fatalf("received %v after identity_linked, want [after]", got)
	}

	// An operator is still kept away from the schema.
	operator := messageBy(model.ImEndpoint{Sub: "op-1", Issuer: "webitel", Role: 1}, "operator")
	if !c.fromOperator(operator) {
		t.Error("operator message treated as the client's")
	}
}

// gatedThreads holds every thread lookup until release is closed, reporting on called whether
// the lookup was bounded by a deadline. The thread it serves has the linked contact as owner
// and a stored variable order_id.
type gatedThreads struct {
	p.ThreadManagementClient

	called  chan bool
	release chan struct{}
}

func (g gatedThreads) Search(ctx context.Context, in *p.ThreadSearchRequest, opts ...grpc.CallOption) (*p.SearchThreadResponse, error) {
	_, bounded := ctx.Deadline()
	g.called <- bounded

	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	res, _ := linkedThreads{}.Search(ctx, in, opts...)
	res.Items[0].Variables = &p.ThreadVariables{Variables: map[string]*p.VariableEntry{
		"order_id": {Value: structpb.NewStringValue("stored")},
		"crm_id":   {Value: structpb.NewStringValue("42")},
	}}

	return res, nil
}

func threadVariableOwner(tb testing.TB, c *Connection) string {
	tb.Helper()

	raw, ok := c.Get(model.ConversationThreadVariable)
	if !ok || raw == "stale" {
		return ""
	}

	var info model.ThreadInfo
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		tb.Fatalf("thread variable: %v", err)
	}

	if len(info.Members) == 0 {
		return ""
	}

	return info.Members[0].Sub
}

// TestIdentityLinked_RefreshDoesNotBlockListener: the thread lookup after identity_linked runs
// off the listener goroutine, bounded by a timeout, and refreshes only the thread variable.
func TestIdentityLinked_RefreshDoesNotBlockListener(t *testing.T) {
	c := guestDialog(t)
	threads := gatedThreads{called: make(chan bool, 1), release: make(chan struct{})}
	c.srv.client.threadService = &wbt.Client[p.ThreadManagementClient]{Api: threads}

	// The running schema changed order_id in memory; the thread stores another value.
	c.Lock()
	c.variables[model.ConversationThreadVariable] = "stale"
	c.variables["order_id"] = "flow"
	c.Unlock()

	handled := make(chan struct{})

	go func() {
		c.OnMessage(identityLinked(guestMember))
		close(handled)
	}()

	select {
	case <-handled:
	case <-time.After(time.Second):
		close(threads.release)
		t.Fatal("identity_linked held the listener while the thread lookup was pending")
	}

	if got := c.From().Sub; got != jwtSub {
		t.Errorf("From().Sub = %q right after identity_linked, want %q", got, jwtSub)
	}

	select {
	case bounded := <-threads.called:
		if !bounded {
			t.Error("thread lookup after identity_linked has no deadline")
		}
	case <-time.After(time.Second):
		t.Fatal("thread was not looked up after identity_linked")
	}

	close(threads.release)

	deadline := time.Now().Add(2 * time.Second)
	for threadVariableOwner(t, c) != jwtSub {
		if time.Now().After(deadline) {
			t.Fatal("thread variable never refreshed for the linked contact")
		}

		time.Sleep(time.Millisecond)
	}

	if got, _ := c.Get("order_id"); got != "flow" {
		t.Errorf("order_id = %q, want the schema's in-memory value kept", got)
	}

	if _, ok := c.Get("crm_id"); ok {
		t.Error("stored thread variable crm_id copied into the dialog on relink")
	}

	if got := c.TreadInfo(); len(got.Members) == 0 || got.Members[0].Sub != jwtSub {
		t.Errorf("TreadInfo members = %+v, want the linked contact first", got.Members)
	}
}

// TestIdentityLinked_StaleRefreshDropped: a lookup overtaken by a newer identity switch does
// not overwrite the thread variable.
func TestIdentityLinked_StaleRefreshDropped(t *testing.T) {
	c := guestDialog(t)
	threads := gatedThreads{called: make(chan bool, 1), release: make(chan struct{})}
	c.srv.client.threadService = &wbt.Client[p.ThreadManagementClient]{Api: threads}

	c.Lock()
	c.variables[model.ConversationThreadVariable] = "stale"
	c.relinkGen = 1
	c.Unlock()

	done := make(chan struct{})

	go func() {
		c.refreshThreadVariable(0)
		close(done)
	}()

	<-threads.called
	close(threads.release)
	<-done

	if got, _ := c.Get(model.ConversationThreadVariable); got != "stale" {
		t.Errorf("thread variable = %q, want an overtaken refresh dropped", got)
	}
}
