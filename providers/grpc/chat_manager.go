package grpc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/status"

	"github.com/webitel/flow_manager/gen/chat/messages"

	proto "github.com/webitel/flow_manager/gen/chat"
	"github.com/webitel/flow_manager/model"

	"github.com/webitel/engine/pkg/discovery"
	"github.com/webitel/wlog"
)

var (
	// chatNodeWaitTimeout bounds how long a conversation call waits for a live chat node.
	chatNodeWaitTimeout = 30 * time.Second
	// chatNodePollInterval is the pool polling step while waiting for a live chat node.
	chatNodePollInterval = 500 * time.Millisecond
	// chatNodeProbeTimeout bounds the wait for an idle connection to become ready.
	chatNodeProbeTimeout = 2 * time.Second
	// chatCloseTimeout bounds a single CloseConversation call.
	chatCloseTimeout = 5 * time.Second
	// pendingCloseTTL is how long a failed conversation close keeps being retried.
	pendingCloseTTL = 24 * time.Hour
)

// pendingClose is a conversation close that chat has not accepted yet.
type pendingClose struct {
	cause proto.CloseConversationCause
	since time.Time
}

type ChatManager struct {
	serviceDiscovery discovery.ServiceDiscovery
	poolConnections  discovery.Pool

	watcher   *discovery.Watcher
	startOnce sync.Once
	stop      chan struct{}
	stopped   chan struct{}
	log       *wlog.Logger

	pendingMx sync.Mutex
	pending   map[string]pendingClose
	// retired are connections removed from the pool, closed on the next tick to let in-flight calls finish.
	retired []discovery.Connection
}

func NewChatManager() *ChatManager {
	return &ChatManager{
		stop:            make(chan struct{}),
		stopped:         make(chan struct{}),
		poolConnections: discovery.NewPoolConnections(),
		pending:         make(map[string]pendingClose),
		log: wlog.GlobalLogger().With(
			wlog.Namespace("context"),
			wlog.String("scope", "chat manager"),
		),
	}
}

func (cm *ChatManager) Start(sd discovery.ServiceDiscovery) error {
	cm.log.Debug("starting chat client")
	cm.serviceDiscovery = sd

	if services, err := cm.serviceDiscovery.GetByName(ChatClientService); err != nil {
		return err
	} else {
		for _, v := range services {
			cm.registerConnection(v)
		}
	}

	cm.startOnce.Do(func() {
		cm.watcher = discovery.MakeWatcher("chat client", WatcherInterval, cm.wakeUp)
		go cm.watcher.Start()
		go func() {
			defer func() {
				cm.log.Debug("stopped")
				close(cm.stopped)
			}()

			for {
				select {
				case <-cm.stop:
					cm.log.Debug("received stop signal")
					return
				}
			}
		}()
	})
	return nil
}

func (cm *ChatManager) Stop() {
	if cm.watcher != nil {
		cm.watcher.Stop()
	}

	cm.pendingMx.Lock()
	if n := len(cm.pending); n > 0 {
		cm.log.Warn(fmt.Sprintf("dropped %d not closed conversations", n))
	}
	cm.pendingMx.Unlock()

	cm.closeRetired()

	if cm.poolConnections != nil {
		cm.poolConnections.CloseAllConnections()
	}

	close(cm.stop)
	<-cm.stopped
}

func (cm *ChatManager) registerConnection(v *discovery.ServiceConnection) {
	addr := fmt.Sprintf("%s:%d", v.Host, v.Port)
	c, err := NewChatClientConnection(v.Id, addr)
	if err != nil {
		cm.log.Error(err.Error(),
			wlog.String("connection_id", v.Id),
			wlog.String("connection_addr", addr),
		)
		return
	}
	cm.poolConnections.Append(c)
	cm.log.Debug("register",
		wlog.String("connection_id", v.Id),
		wlog.String("connection_name", c.Name()),
		wlog.String("connection_addr", addr),
	)
}

func (cm *ChatManager) getClient(name string) (*ChatClientConnection, error) {
	conn, err := cm.poolConnections.GetById(name)
	if err != nil {
		return nil, err
	}
	return conn.(*ChatClientConnection), nil
}

func (cm *ChatManager) getRandCli() (*ChatClientConnection, error) {
	conn, err := cm.poolConnections.Get(discovery.StrategyRoundRobin)
	if err != nil {
		return nil, err
	}
	return conn.(*ChatClientConnection), nil
}

func (cm *ChatManager) wakeUp() {
	list, err := cm.serviceDiscovery.GetByName(ChatClientService)
	if err != nil {
		cm.log.Err(err)
		return
	}

	for _, v := range list {
		if _, err := cm.poolConnections.GetById(v.Id); err == discovery.ErrNotFoundConnection {
			cm.registerConnection(v)
		}
	}

	cm.closeRetired()

	ids := list.Ids()
	for _, conn := range slices.Clone(cm.poolConnections.All()) {
		if conn.Ready() && slices.Contains(ids, conn.Name()) {
			continue
		}

		cm.poolConnections.Remove(conn.Name())
		cm.log.Debug("unregister", wlog.String("connection_id", conn.Name()))

		if cli, ok := conn.(*ChatClientConnection); ok {
			switch cli.client.GetState() {
			case connectivity.Ready, connectivity.Connecting, connectivity.Idle:
				cm.retired = append(cm.retired, conn)

				continue
			case connectivity.TransientFailure, connectivity.Shutdown:
			}
		}

		cm.closeConnection(conn)
	}

	cm.flushPendingCloses()
}

func (cm *ChatManager) closeRetired() {
	for _, conn := range cm.retired {
		cm.closeConnection(conn)
	}

	cm.retired = nil
}

func (cm *ChatManager) closeConnection(conn discovery.Connection) {
	if err := conn.Close(); err != nil {
		cm.log.Warn(err.Error(), wlog.String("connection_id", conn.Name()))
	}
}

// cancelPendingClose drops a queued close, chat has started the conversation again.
func (cm *ChatManager) cancelPendingClose(id string) {
	cm.pendingMx.Lock()
	delete(cm.pending, id)
	cm.pendingMx.Unlock()
}

// chatNodeUnavailable reports whether err means the chat node was not reached.
func chatNodeUnavailable(ctx context.Context, err error) bool {
	code := status.Code(err)

	return code == codes.Unavailable || (code == codes.Canceled && ctx.Err() == nil)
}

// closeRetryable reports whether a failed close may be retried on another attempt.
func closeRetryable(ctx context.Context, err error) bool {
	return errors.Is(err, discovery.ErrNotOpenedConnection) ||
		chatNodeUnavailable(ctx, err) ||
		status.Code(err) == codes.DeadlineExceeded
}

// liveClient returns a reachable chat node, prefer first while it is still registered.
func (cm *ChatManager) liveClient(ctx context.Context, prefer *ChatClientConnection) (*ChatClientConnection, error) {
	if prefer != nil {
		if conn, err := cm.poolConnections.GetById(prefer.Name()); err == nil {
			if cli, ok := conn.(*ChatClientConnection); ok && cli.connected(ctx, chatNodeProbeTimeout) {
				return cli, nil
			}
		}
	}

	for range len(cm.poolConnections.All()) {
		cli, err := cm.getRandCli()
		if err != nil {
			break
		}

		if cli.connected(ctx, chatNodeProbeTimeout) {
			return cli, nil
		}
	}

	return nil, discovery.ErrNotOpenedConnection
}

func (cm *ChatManager) closeConversation(ctx context.Context, id string, cause proto.CloseConversationCause, prefer *ChatClientConnection) error {
	cli, err := cm.liveClient(ctx, prefer)
	if err != nil {
		return err
	}

	_, err = cli.api.CloseConversation(ctx, &proto.CloseConversationRequest{
		ConversationId: id,
		Cause:          cause,
	})

	return err
}

// closeOrSchedule closes the conversation in chat or queues the close until a chat node is reachable.
func (cm *ChatManager) closeOrSchedule(id string, cause proto.CloseConversationCause, prefer *ChatClientConnection) {
	ctx, cancel := context.WithTimeout(context.Background(), chatCloseTimeout)
	defer cancel()

	err := cm.closeConversation(ctx, id, cause, prefer)
	if err == nil {
		return
	}

	if !closeRetryable(ctx, err) {
		cm.log.Error(err.Error(), wlog.String("conversation_id", id))

		return
	}

	cm.log.Warn("close conversation postponed: "+err.Error(), wlog.String("conversation_id", id))

	cm.pendingMx.Lock()
	if _, ok := cm.pending[id]; !ok {
		cm.pending[id] = pendingClose{cause: cause, since: time.Now()}
	}
	cm.pendingMx.Unlock()
}

// flushPendingCloses retries queued closes, it stops at the first unreachable node.
func (cm *ChatManager) flushPendingCloses() {
	cm.pendingMx.Lock()

	pending := make(map[string]pendingClose, len(cm.pending))
	for id, p := range cm.pending {
		if time.Since(p.since) > pendingCloseTTL {
			delete(cm.pending, id)
			cm.log.Error("close conversation expired", wlog.String("conversation_id", id))

			continue
		}

		pending[id] = p
	}
	cm.pendingMx.Unlock()

	for id, p := range pending {
		cm.pendingMx.Lock()
		_, ok := cm.pending[id]
		cm.pendingMx.Unlock()

		if !ok {
			continue // chat has started the conversation again
		}

		ctx, cancel := context.WithTimeout(context.Background(), chatCloseTimeout)
		err := cm.closeConversation(ctx, id, p.cause, nil)
		retry := err != nil && closeRetryable(ctx, err)

		cancel()

		if retry {
			return
		}

		if err != nil {
			cm.log.Error(err.Error(), wlog.String("conversation_id", id))
		} else {
			cm.log.Info("postponed close conversation done", wlog.String("conversation_id", id))
		}

		cm.pendingMx.Lock()
		delete(cm.pending, id)
		cm.pendingMx.Unlock()
	}
}

func inputFile(f *model.File) *messages.InputFile {
	if f == nil {
		return nil
	}

	if len(f.Url) != 0 {
		return &messages.InputFile{
			FileSource: &messages.InputFile_Url{
				Url: f.Url,
			},
		}
	} else {
		return &messages.InputFile{
			FileSource: &messages.InputFile_Id{
				Id: fmt.Sprintf("%d", f.Id),
			},
		}
	}
}

func inputKeyboard(btns [][]model.ChatButton) *messages.InputKeyboard {
	l := len(btns)
	if l == 0 {
		return nil
	}

	keyboard := &messages.InputKeyboard{
		Rows: make([]*messages.InputButtonRow, 0, l),
	}

	for _, row := range btns {
		l = len(row)
		if l == 0 {
			continue
		}

		buttons := make([]*messages.InputButton, 0, l)

		for _, btn := range row {
			buttons = append(buttons, &messages.InputButton{
				Caption: btn.Caption,
				Text:    btn.Text,
				Type:    btn.Type,
				Url:     btn.Url,
				Code:    btn.Code,
			})
		}

		keyboard.Rows = append(keyboard.Rows, &messages.InputButtonRow{
			Buttons: buttons,
		})
	}

	return keyboard
}

func inputPeers(ps []model.BroadcastPeer) []*messages.InputPeer {
	peers := make([]*messages.InputPeer, 0, len(ps))

	for _, v := range ps {
		peers = append(peers, &messages.InputPeer{
			Id:   v.Id,
			Type: v.Type,
			Via:  v.Via,
		})
	}

	return peers
}

func (cc *ChatManager) BroadcastMessage(ctx context.Context, domainId int64, req model.BroadcastChat, peers []model.BroadcastPeer) (*model.BroadcastChatResponse, error) {
	c, e := cc.getRandCli()
	if e != nil {
		return nil, e
	}

	msg := &messages.InputMessage{
		Text:     req.Text,
		File:     inputFile(req.File),
		Keyboard: inputKeyboard(req.Buttons),
	}

	var newContext context.Context
	if req.Timeout != 0 {
		newContext, _ = context.WithTimeout(context.Background(), time.Duration(req.Timeout+5)*time.Millisecond)
	} else {
		newContext = ctx
	}

	broadcastResponse, e := c.messages.BroadcastMessageNA(newContext, &messages.BroadcastMessageRequest{
		Message:   msg,
		Peers:     inputPeers(peers),
		Timeout:   req.Timeout,
		Variables: req.Variables,
	})

	if e != nil {
		return nil, e
	}

	res := model.BroadcastChatResponse{
		Failed: make([]*model.FailedReceiver, 0),
	}

	for _, peer := range broadcastResponse.GetFailure() {
		res.Failed = append(res.Failed, &model.FailedReceiver{Id: peer.PeerId, Error: peer.Error.Message})
	}
	res.Variables = broadcastResponse.Variables
	return &res, nil
}

func (cc *ChatManager) LinkContact(ctx context.Context, contactId string, conversationId string) error {
	c, e := cc.getRandCli()
	if e != nil {
		return e
	}
	_, e = c.contacts.LinkContactToClientNA(ctx, &messages.LinkContactToClientNARequest{
		ConversationId: conversationId,
		ContactId:      contactId,
	})
	if e != nil {
		return e
	}
	return nil
}

func (cc *ChatManager) SendAction(ctx context.Context, channelId string, action model.ChatAction) error {
	c, e := cc.getRandCli()
	if e != nil {
		return e
	}

	var a proto.UserAction = proto.UserAction_Typing

	switch action {
	case model.ChatActionCancel:
		a = proto.UserAction_Cancel

	}

	msg := &proto.SendUserActionRequest{
		ChannelId: channelId,
		Action:    a,
	}

	if _, e = c.messages.SendUserAction(ctx, msg); e != nil {
		return e
	}

	return nil
}
