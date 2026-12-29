package im

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/webitel/wlog"

	p "github.com/webitel/flow_manager/gen/im/api/gateway/v1"
	t "github.com/webitel/flow_manager/gen/im/service/thread/v1"
	"github.com/webitel/flow_manager/model"
)

var ErrWaitMessageTimeout = model.NewAppError("Dialog.WaitMessage", "dialog.timeout.msg", nil, "Timeout", http.StatusRequestTimeout)

var _ model.IMDialog = (*Connection)(nil)

const (
	WebitelDeviceIDVariableKey      string = "wbt-device-id"
	WebitelClickedButtonVariableKey string = "clicked_button"
	WebitelJwtPayloadVariableKey    string = "jwt"
	WebitelViaVariableKey           string = "via"
)

type Connection struct {
	sync.RWMutex

	id       string
	threadId string
	// ctx/cancelCtx — lifetime контекст конекшна: живе весь час, поки жива
	// схема, і рветься лише термінально (Break/Stop).
	ctx       context.Context
	cancelCtx context.CancelFunc
	// runCtx/runCancel — контекст ПОТОЧНОГО прогону схеми: рветься на Suspend()
	// (розкручує joinQueue/receive), Resume() створює новий. Природний кінець
	// схеми його не чіпає.
	runCtx    context.Context
	runCancel context.CancelFunc
	// state: 0=running, 1=suspended, 2=terminating (atomic).
	state int32
	// resumeCh — буферизований (1) сигнал park-loop продовжити після Resume().
	resumeCh        chan struct{}
	domainId        int64
	schemaId        int
	srv             *server
	variables       map[string]string
	storeMessages   map[string][]byte
	msg             model.Message
	lastMsg         model.Message
	from            model.ImEndpoint
	to              model.ImEndpoint
	log             *wlog.Logger
	waitMsgChan     chan model.IMEventWrapper
	hdrs            metadata.MD
	queueKey        *model.InQueueKey
	exportVariables []string
	messages        []model.IMEventWrapper
	info            model.ThreadInfo
	completeId      string
	queueReturn     chan struct{}
	// nested — схема стартувала як push над іншою (grant з released_sub != 0).
	nested bool
	// endMu guards ended and observed. Stop ends the dialog and snapshots observed in one
	// step, so every event either reaches the dialog and is counted, or does neither.
	endMu sync.Mutex
	ended bool
	// observed is how far this dialog read its thread, counting every non-system event it
	// received whether or not the schema acted on it. On a natural end it becomes the
	// session's consumption record, see server.stopConnection.
	observed model.IMConsumedUpTo
	// completed marks a natural end of the schema (not an error, leave or stop).
	completed atomic.Bool
	// relinkGen counts client identity switches (identity_linked), so a slow thread
	// refresh never overwrites the result of a newer one.
	relinkGen uint64

	conversationID string
}

const (
	connStateRunning     int32 = 0
	connStateSuspended   int32 = 1
	connStateTerminating int32 = 2
)

func newConnection(s *server, id string, to model.ImEndpoint, msg model.IMEventWrapper, nested bool) *Connection {
	schemaId, _ := strconv.Atoi(to.Sub)

	ctx, cancel := context.WithCancel(context.Background())
	runCtx, runCancel := context.WithCancel(context.Background())

	conn := &Connection{
		id:       id,
		threadId: msg.GetPayload().GetThreadID(),
		srv:      s,
		from:     msg.GetPayload().Sender(),
		to:       to,
		lastMsg:  msg.GetPayload().Message(),
		hdrs: metadata.New(map[string]string{
			"x-webitel-type":   "schema",
			"x-webitel-schema": fmt.Sprintf("%d.%d", msg.GetDomainID(), schemaId),
		}),
		completeId:    to.MemberID,
		nested:        nested,
		msg:           msg.GetPayload().Message(),
		ctx:           ctx,
		cancelCtx:     cancel,
		runCtx:        runCtx,
		runCancel:     runCancel,
		resumeCh:      make(chan struct{}, 1),
		domainId:      msg.GetDomainID(),
		variables:     toVariables(nil), // todo
		storeMessages: make(map[string][]byte),
		schemaId:      schemaId,
		RWMutex:       sync.RWMutex{},
		log: wlog.GlobalLogger().With(
			wlog.Namespace("context"),
			wlog.String("scope", "im"),
			wlog.String("id", id),
			wlog.String("thread_id", msg.GetPayload().GetThreadID()),
			wlog.Int64("domain_id", msg.GetDomainID()),
			wlog.Int("schema_id", schemaId),
		),
	}

	if conn.variables == nil {
		conn.variables = make(map[string]string)
	}

	if msg.JWTPayload() != "" {
		conn.variables[WebitelJwtPayloadVariableKey] = msg.JWTPayload()
	}

	if msg.DeviceID() != "" {
		conn.variables[WebitelDeviceIDVariableKey] = msg.DeviceID()
	}

	if msg.Via() != "" {
		conn.variables[WebitelViaVariableKey] = msg.Via()
	}

	conn.observe(msg)

	return conn
}

func (c *Connection) Ended() bool {
	c.endMu.Lock()
	defer c.endMu.Unlock()

	return c.ended
}

// eventMark returns the kind of msg and its time (Unix ms, from the delivery payload), or
// ("", 0) when msg does not count towards the consumption record: a system notice (it never
// starts a dialog, and its time is not ordered against participant input) or an event that
// carries no time (a start synthesized from a bot control grant).
func eventMark(msg model.IMEventWrapper) (string, int64) {
	if callback, ok := msg.GetPayload().(model.InteractiveCallback); ok {
		if callback.ReactedAt.IsZero() {
			return "", 0
		}

		return model.IMEventTypeCallback, callback.ReactedAt.UnixMilli()
	}

	m := msg.GetPayload().Message()
	if isSystemMessage(m) || m.CreatedAt == 0 {
		return "", 0
	}

	return model.IMEventTypeMessage, m.CreatedAt
}

// isSystemMessage reports an administrative notice (member added/removed, transfer, close),
// as opposed to input from a thread participant.
func isSystemMessage(m model.Message) bool {
	return m.System != nil || m.Type == model.IMMessageTypeSystem
}

func (c *Connection) ConversationID() string {
	c.RLock()
	defer c.RUnlock()

	return c.conversationID
}

func (c *Connection) SetConversationID(id string) {
	c.Lock()
	defer c.Unlock()

	c.conversationID = id
}

func (c *Connection) StartMessageID() string {
	c.RLock()
	defer c.RUnlock()

	return c.msg.ID
}

// observe counts msg towards observed. The caller holds endMu, or owns c exclusively.
func (c *Connection) observe(msg model.IMEventWrapper) {
	switch kind, at := eventMark(msg); kind {
	case model.IMEventTypeMessage:
		c.observed.Messages = max(c.observed.Messages, at)
	case model.IMEventTypeCallback:
		c.observed.Callbacks = max(c.observed.Callbacks, at)
	}
}

// accept counts msg and reports whether the dialog may still take it: false once Stop has
// ended the dialog, when the event must neither be fed to it nor counted.
func (c *Connection) accept(msg model.IMEventWrapper) bool {
	c.endMu.Lock()
	defer c.endMu.Unlock()

	if c.ended {
		return false
	}

	c.observe(msg)

	return true
}

// MarkCompleted records that the schema reached its natural end, so stopping the dialog
// keeps a consumption record instead of only dropping the session claim.
func (c *Connection) MarkCompleted() {
	c.completed.Store(true)
}

func (c *Connection) IMOugoingContext(ctx context.Context) context.Context {
	return metadata.NewOutgoingContext(ctx, c.hdrs)
}

func (c *Connection) setDeviceID(device string) {
	if device == "" {
		return
	}

	c.Lock()
	c.variables[WebitelDeviceIDVariableKey] = device
	c.Unlock()
}

func (c *Connection) DeviceID() string {
	c.RLock()
	defer c.RUnlock()

	if id, exists := c.variables[WebitelDeviceIDVariableKey]; exists {
		return id
	}

	return ""
}

// setupVariables fills the conversation variables from the start message and the thread
// when the dialog starts.
func (c *Connection) setupVariables() {
	c.Lock()
	c.setStartMessageVariable()
	c.variables["uuid"] = c.id
	c.Unlock()

	info, err := c.treadInfo(c.srv.client.ctx)
	if err != nil {
		c.log.Error("failed to get thread info", wlog.Err(err))

		return
	}

	raw, mErr := json.Marshal(info)
	if mErr != nil {
		c.log.Error("failed to marshal thread info", wlog.Err(mErr))
	}

	c.Lock()
	defer c.Unlock()

	if mErr == nil {
		c.variables[model.ConversationThreadVariable] = string(raw)
	}

	maps.Copy(c.variables, info.Variables)
	c.info = info
}

// setStartMessageVariable stores the start message as a variable. The caller holds the lock.
func (c *Connection) setStartMessageVariable() {
	if raw, mErr := json.Marshal(c.msg); mErr != nil {
		c.log.Error("failed to marshal start message", wlog.Err(mErr))
	} else {
		c.variables[model.ConversationStartMessageVariable] = string(raw)
	}
}

// relinkRefreshTimeout bounds the thread lookup that follows a client identity switch.
const relinkRefreshTimeout = 10 * time.Second

// refreshThreadVariable reloads the thread after the client identity switched to generation
// gen and stores it as ConversationThreadVariable. Only that variable and the thread info are
// replaced: the thread's stored variables are not copied over, since the running schema may
// have changed them in memory. A lookup overtaken by a newer switch is dropped.
func (c *Connection) refreshThreadVariable(gen uint64) {
	ctx, cancel := context.WithTimeout(c.ctx, relinkRefreshTimeout)
	defer cancel()

	info, err := c.treadInfo(ctx)
	if err != nil {
		c.log.Error("failed to refresh thread info after identity link", wlog.Err(err))
		return
	}

	raw, mErr := json.Marshal(info)
	if mErr != nil {
		c.log.Error("failed to marshal thread info", wlog.Err(mErr))

		return
	}

	c.Lock()
	defer c.Unlock()

	if c.relinkGen != gen {
		return
	}

	c.variables[model.ConversationThreadVariable] = string(raw)
	c.info = info
}

func (c *Connection) processLastMessage(lastMessage model.IMEventWrapper) {
	if lastMessage.GetType() != model.IMEventTypeMessage {
		return
	}

	c.Lock()
	defer c.Unlock()

	c.messages = append(c.messages, lastMessage)
	c.lastMsg = lastMessage.GetPayload().Message()
}

func (c *Connection) processViaMetadata(via string) {
	if via == "" {
		return
	}

	c.Lock()
	c.variables[WebitelViaVariableKey] = via
	c.Unlock()
}

func (c *Connection) processLastInteractiveCallback(callback model.IMEventWrapper) {
	if callback.GetType() != model.IMEventTypeCallback {
		return
	}

	assertedCallback, ok := callback.GetPayload().(model.InteractiveCallback)
	if !ok {
		c.log.Warn("unsuccessfull assert from wrapper to callback")
		return
	}

	serializedCallback, err := json.Marshal(assertedCallback)
	if err != nil {
		c.log.Error("serializing interactive callback for variable setting", wlog.Err(err))
		return
	}

	c.Lock()
	c.variables[WebitelClickedButtonVariableKey] = string(serializedCallback)
	c.Unlock()
}

func (c *Connection) Via() string {
	c.RLock()
	defer c.RUnlock()

	if v, exists := c.variables[WebitelViaVariableKey]; exists {
		return v
	}

	return ""
}

func (c *Connection) pushMessageToWaitMessageChan(message model.IMEventWrapper) {
	if message.GetPayload().Message().Sender().Issuer == "bot" {
		return
	}

	c.RLock()
	ch := c.waitMsgChan
	c.RUnlock()

	if ch != nil {
		ch <- message
	}
}

func (c *Connection) updateJWTPayloadVariable(msg model.IMEventWrapper) {
	if msg.JWTPayload() == "" {
		return
	}

	c.Lock()
	c.variables[WebitelJwtPayloadVariableKey] = msg.JWTPayload()
	c.Unlock()
}

// processSystemMessage handles the system notices the connection itself reacts to. It reports
// whether msg was consumed here and must not be fed to the schema.
func (c *Connection) processSystemMessage(msg model.Message) bool {
	if msg.System == nil {
		return false
	}

	switch msg.System.Type {
	case "transferred":
		// transferred тепер обробляється подієво через bot.control.granted
		// (server.handleBotControlGranted → Suspend/Resume), а не через прапорець тут.
		c.log.Debug("transferred system message observed")

		return false

	case model.IMSystemTypeIdentityLinked:
		c.linkIdentity(msg.System)

		return true
	}

	return false
}

// linkIdentity switches the dialog's client to the authenticated contact a guest has just
// logged in as. The thread stays the same, only its client member changes, so the session goes
// on: later messages of the new client are fed to the schema and the conversation variables
// are rebuilt for it.
func (c *Connection) linkIdentity(system *model.SystemIMMessage) {
	sourceMemberID := system.MetadataString(model.IMIdentityLinkedSourceMemberID)
	sourceSub := system.MetadataString(model.IMIdentityLinkedSourceSub)

	target := model.ImEndpoint{
		ID:       system.MetadataString(model.IMIdentityLinkedTargetContactID),
		Sub:      system.MetadataString(model.IMIdentityLinkedTargetSub),
		Issuer:   system.MetadataString(model.IMIdentityLinkedTargetIss),
		Name:     system.MetadataString(model.IMIdentityLinkedTargetName),
		MemberID: system.MetadataString(model.IMIdentityLinkedTargetMemberID),
	}

	log := c.log.With(
		wlog.String("operation", "linkIdentity"),
		wlog.String("source_member_id", sourceMemberID),
		wlog.String("target_member_id", target.MemberID),
		wlog.String("target_contact_id", target.ID),
	)

	if target.Sub == "" {
		log.Warn("identity linked without a target sub, client unchanged")

		return
	}

	c.Lock()

	if !isLinkSource(c.from, sourceMemberID, sourceSub) {
		c.Unlock()
		log.Debug("identity linked for another member, client unchanged")

		return
	}

	target.Type = c.from.Type
	target.Role = c.from.Role
	c.from = target
	c.msg.From = target
	c.setStartMessageVariable()
	c.relinkGen++
	gen := c.relinkGen
	c.Unlock()

	// The listener goroutine serves every dialog of the node: the thread lookup must not
	// hold it up, so it runs on its own, bounded by relinkRefreshTimeout.
	go c.refreshThreadVariable(gen)

	log.Debug("client identity switched to the linked contact")
}

// isLinkSource reports whether from is the guest an identity_linked notice hands the thread
// over from. A dialog with no known client yet takes the notice as its own.
func isLinkSource(from model.ImEndpoint, sourceMemberID, sourceSub string) bool {
	if from.Sub == "" && from.MemberID == "" {
		return true
	}

	if sourceMemberID != "" && from.MemberID == sourceMemberID {
		return true
	}

	return sourceSub != "" && from.Sub == sourceSub
}

func (c *Connection) CompleteId() string {
	c.RLock()
	id := c.completeId
	c.RUnlock()
	return id
}

func (c *Connection) OnMessage(msg model.IMEventWrapper) {
	log := c.log.With(
		wlog.String("operation", "OnMessage"),
		wlog.String("from_sub", msg.GetPayload().Sender().Sub),
		wlog.String("to_sub", c.to.Sub),
		wlog.String("thread_id", msg.GetPayload().GetThreadID()),
		wlog.String("message_id", msg.GetPayload().MessageID()),
		wlog.Int64("domain_id", msg.GetDomainID()),
	)

	// Counted before the filters below: an event that reached a live dialog must never start
	// a new one later, even if this schema ignored it (see server.consumedByFinishedDialog).
	if !c.accept(msg) {
		log.Debug("dialog already stopped, event not fed")

		return
	}

	if msg.GetPayload().Sender().Sub == c.to.Sub {
		log.Debug("message from sub changed")
		return
	}

	if c.fromOperator(msg) {
		log.Debug("message from an operator, not fed to the schema")
		return
	}

	if isSystemMessage(msg.GetPayload().Message()) && c.processSystemMessage(msg.GetPayload().Message()) {
		log.Debug("system message handled by the dialog, not fed to the schema")

		return
	}

	c.processLastMessage(msg)
	c.processLastInteractiveCallback(msg)
	c.pushMessageToWaitMessageChan(msg)
	c.updateJWTPayloadVariable(msg)
	c.setDeviceID(msg.DeviceID())
	c.processViaMetadata(msg.Via())

	log.Debug("processed on message event")
}

// fromOperator reports whether msg comes from someone other than the thread's client. The
// client is the known client sub, or any human owner of the thread: once a guest logs in, the
// authenticated contact owns the thread and its messages may arrive before the identity_linked
// notice that switches c.from to it.
func (c *Connection) fromOperator(msg model.IMEventWrapper) bool {
	if isSystemMessage(msg.GetPayload().Message()) {
		return false
	}

	sender := msg.GetPayload().Sender()

	c.RLock()
	clientSub := c.from.Sub
	c.RUnlock()

	if clientSub == "" || sender.Sub == clientSub {
		return false
	}

	return !isClientOwner(sender)
}

// isClientOwner reports whether sender is a human owner of the thread, i.e. its client.
func isClientOwner(sender model.ImEndpoint) bool {
	return sender.Role == model.IMEventRoleOwner && !sender.IsBot && sender.Issuer != IMUserTypeBot
}

func (c *Connection) From() model.ImEndpoint {
	c.RLock()
	defer c.RUnlock()

	return c.from
}

func (c *Connection) TreadInfo() model.ThreadInfo {
	c.RLock()
	defer c.RUnlock()

	return c.info
}

// threadPeer addresses an outgoing message to the dialog's thread. The thread, not its client
// contact, is the stable address: a guest who logs in hands the thread over to another contact,
// and a contact may have several threads with the same bot.
func (c *Connection) threadPeer() *p.Peer {
	return &p.Peer{Kind: &p.Peer_ThreadId{ThreadId: c.threadId}}
}

func (c *Connection) To() model.ImEndpoint       { return c.to }
func (c *Connection) ThreadId() string           { return c.threadId }
func (c *Connection) LastMessage() model.Message { return c.lastMsg }

func (c *Connection) setStateWaitMessage(ch chan model.IMEventWrapper) error {
	c.Lock()
	defer c.Unlock()

	if c.waitMsgChan != nil && ch != nil {
		return errors.New("already set wait message chan")
	}

	c.waitMsgChan = ch
	return nil
}

func (c *Connection) SendMessage(ctx context.Context, msg model.ChatMessageOutbound) (model.Response, *model.AppError) {
	var docs []*p.DocumentInput

	if msg.File != nil {
		f := msg.File
		docs = append(docs, &p.DocumentInput{
			FileName:  f.Name,
			Url:       f.Url,
			MimeType:  f.MimeType,
			SizeBytes: &f.Size,
		})
	}

	_, err := c.srv.client.messageService.Api.SendDocument(metadata.NewOutgoingContext(ctx, c.hdrs), &p.SendDocumentRequest{
		To:        c.threadPeer(),
		Documents: docs,
		Body:      msg.Text,
	})
	if err != nil {
		return model.CallResponseError, model.NewAppError("SendMessage", "conv.msg", nil, err.Error(), model.ExtractHTPPStatusCodeFromGRPC(err))
	}

	return model.CallResponseOK, nil
}

func (c *Connection) HandleGateInfo(ctx context.Context, gateType model.IMGateType, id string) (*model.IMGate, *model.AppError) {
	return c.srv.gateFactory.Handle(metadata.NewOutgoingContext(ctx, c.hdrs), gateType, id)
}

func (c *Connection) GetAuthSession(ctx context.Context, query *model.AuthSessionQuery) (model.IMUserInfo, *model.AppError) {
	response, err := c.srv.client.accountService.Api.AccountGetAuthorizations(
		c.IMOugoingContext(ctx),
		&p.AccountGetAuthorizationsRequest{
			DeviceId: query.DeviceID,
			Size:     1,
			Contact: &p.InputContact{
				Input: &p.InputContact_Source{
					Source: &p.SourceId{
						Iss: query.AuthIputContact.Iss,
						Sub: query.AuthIputContact.Sub,
					},
				},
			},
		},
	)
	if err != nil {
		return model.IMUserInfo{}, model.NewAppError(
			"GetAuthSession",
			"providers.im.connection",
			nil,
			err.Error(),
			model.ExtractHTPPStatusCodeFromGRPC(err),
		)
	}

	if len(response.Items) == 0 {
		return model.IMUserInfo{}, model.ErrAuthSesionNotFound
	}

	responsedUserInfo := response.GetItems()[0]

	userInfo := model.IMUserInfo{
		Session: model.IMUserSession{
			Date:          responsedUserInfo.GetDate(),
			Name:          responsedUserInfo.GetName(),
			ApplicationID: responsedUserInfo.GetAppId(),
			Current:       responsedUserInfo.GetCurrent(),
			Device: model.IMUserDevice{
				IP:   responsedUserInfo.GetDevice().GetIp(),
				Push: responsedUserInfo.GetDevice().GetPush(),
				App: model.IMUserAgent{
					Name:    responsedUserInfo.GetDevice().GetApp().GetName(),
					Version: responsedUserInfo.GetDevice().GetApp().GetVersion(),
					OS:      responsedUserInfo.GetDevice().GetApp().GetOsVersion(),
					Device:  responsedUserInfo.GetDevice().GetApp().GetDevice(),
					Mobile:  responsedUserInfo.GetDevice().GetApp().GetMobile(),
					Tablet:  responsedUserInfo.GetDevice().GetApp().GetTablet(),
					Desktop: responsedUserInfo.GetDevice().GetApp().GetTablet(),
					Bot:     responsedUserInfo.GetDevice().GetApp().GetBot(),
					String:  responsedUserInfo.GetDevice().GetApp().GetString_(),
				},
			},
		},
	}

	return userInfo, nil
}

func (c *Connection) SendTextMessage(ctx context.Context, text string) (model.Response, *model.AppError) {
	_, err := c.srv.client.messageService.Api.SendText(metadata.NewOutgoingContext(ctx, c.hdrs), &p.SendTextRequest{
		To: c.threadPeer(),

		Body: text,
	})
	// println(res)
	if err != nil {
		return model.CallResponseError, model.NewAppError("SendTextMessage", "conv.msg", nil, err.Error(), http.StatusInternalServerError)
	}
	return model.CallResponseOK, nil
}

func (c *Connection) SendSystemMessage(ctx context.Context, msg model.SystemMessageOutbound) (model.Response, *model.AppError) {
	meta, err := structpb.NewStruct(msg.Metadata)
	if err != nil {
		return model.CallResponseError, model.NewAppError("SendSystemMessage", "conv.msg", nil, err.Error(), http.StatusBadRequest)
	}

	_, err = c.srv.client.messageService.Api.SendSystemMessage(metadata.NewOutgoingContext(ctx, c.hdrs), &p.SendSystemMessageRequest{
		To:       c.threadPeer(),
		Type:     msg.Type,
		Body:     msg.Text,
		Metadata: meta,
	})
	if err != nil {
		return model.CallResponseError, model.NewAppError("SendSystemMessage", "conv.msg", nil, err.Error(), http.StatusInternalServerError)
	}

	return model.CallResponseOK, nil
}

func (c *Connection) SendDocumentMessage(ctx context.Context, msg model.ChatMessageOutbound) (model.Response, *model.AppError) {
	var docs []*p.DocumentInput
	if msg.File != nil {
		f := msg.File
		docs = append(docs, &p.DocumentInput{
			FileName:  f.Name,
			Url:       f.Url,
			MimeType:  f.MimeType,
			SizeBytes: &f.Size,
		})
	}
	_, err := c.srv.client.messageService.Api.SendDocument(metadata.NewOutgoingContext(ctx, c.hdrs), &p.SendDocumentRequest{
		To:        c.threadPeer(),
		Documents: docs,
		Body:      msg.Text,
	})
	if err != nil {
		return model.CallResponseError, model.NewAppError("SendDocumentMessage", "conv.msg", nil, err.Error(), http.StatusInternalServerError)
	}
	return model.CallResponseOK, nil
}

func (c *Connection) SendFile(ctx context.Context, text string, f *model.File, kind string) (model.Response, *model.AppError) {
	var docs []*p.DocumentInput
	if f != nil {
		docs = append(docs, &p.DocumentInput{
			FileName:  f.Name,
			Url:       f.Url,
			MimeType:  f.MimeType,
			SizeBytes: &f.Size,
		})
	}
	_, err := c.srv.client.messageService.Api.SendDocument(metadata.NewOutgoingContext(ctx, c.hdrs), &p.SendDocumentRequest{
		To:        c.threadPeer(),
		Documents: docs,
		Body:      text,
	})
	if err != nil {
		return model.CallResponseError, model.NewAppError("SendFile", "conv.msg", nil, err.Error(), http.StatusInternalServerError)
	}
	return model.CallResponseOK, nil
}

func (c *Connection) SendMenu(ctx context.Context, menu *model.ChatMenuArgs) (model.Response, *model.AppError) {
	src, inline := menu.Buttons, false
	if len(src) == 0 && len(menu.Inline) > 0 {
		src, inline = menu.Inline, true
	}

	req := &p.SendInteractiveMessageRequest{
		To:   c.threadPeer(),
		Body: &menu.Text,
		Interactive: &p.Interactive{
			SingleUse: menu.NoInput, // force to block user keyboard
			Kind: &p.Interactive_Markup{
				Markup: &p.KeyboardMarkup{Rows: buildKeyboardRows(src, inline)},
			},
		},
	}

	_, err := c.srv.client.messageService.Api.SendInteractive(metadata.NewOutgoingContext(ctx, c.hdrs), req)
	if err != nil {
		return model.CallResponseError, model.NewAppError("Connection.SendMenu", "conv.send.menu.app_err", nil, err.Error(), http.StatusInternalServerError)
	}

	return model.CallResponseOK, nil
}

func buildKeyboardRows(src [][]model.ChatButton, inline bool) []*p.KeyboardRow {
	rows := make([]*p.KeyboardRow, 0, len(src))
	for _, row := range src {
		buttons := make([]*p.KeyboardButton, 0, len(row))
		for _, btn := range row {
			match := cmp.Or(btn.Text, btn.Code, btn.Caption)
			if inline {
				match = cmp.Or(btn.Code, btn.Text)
			}

			kb := &p.KeyboardButton{
				Id:    match,
				Label: cmp.Or(btn.Caption, btn.Text),
			}

			switch btn.Type {
			case "url":
				kb.Kind = &p.KeyboardButton_Url{Url: &p.KeyboardButtonURL{Url: btn.Url}}

			case "contact", "email", "location":
				kb.Kind = &p.KeyboardButton_Request{Request: &p.KeyboardButtonRequest{Action: btn.Type}}

			default:
				kb.Kind = &p.KeyboardButton_Callback{Callback: &p.KeyboardButtonCallback{Data: match}}
			}

			buttons = append(buttons, kb)
		}

		rows = append(rows, &p.KeyboardRow{Buttons: buttons})
	}

	return rows
}

func (c *Connection) convertInternalVariablesToIMCore(exportVariables map[string]any) []*p.VariableEntryRequest {
	coreVarables := make([]*p.VariableEntryRequest, 0, len(exportVariables))

	for k, v := range exportVariables {
		variableValue, err := structpb.NewValue(v)
		if err != nil {
			c.log.Error("converting internal variable to structpn value", wlog.Err(err))

			continue
		}

		coreVarables = append(coreVarables, &p.VariableEntryRequest{
			Key:   k,
			Value: variableValue,
		})
	}

	return coreVarables
}

func variableScopeToIMCore(scope model.IMVariableScope) p.VariableScope {
	switch scope {
	case model.IMVariableScopeConversation:
		return p.VariableScope_VARIABLE_SCOPE_CONVERSATION
	case model.IMVariableScopeThread:
		return p.VariableScope_VARIABLE_SCOPE_THREAD
	case model.IMVariableScopeDefault:
		return p.VariableScope_VARIABLE_SCOPE_UNSPECIFIED
	default:
		return p.VariableScope_VARIABLE_SCOPE_UNSPECIFIED
	}
}

func (c *Connection) exportToIMCore(ctx context.Context, exportVariables map[string]any, scope model.IMVariableScope) *model.AppError {
	variables := c.convertInternalVariablesToIMCore(exportVariables)

	_, err := c.srv.client.threadService.Api.SetVariables(
		c.IMOugoingContext(ctx),
		&p.SetVariablesRequest{
			ThreadId:  c.threadId,
			Variables: variables,
			Scope:     variableScopeToIMCore(scope),
		},
	)
	if err != nil {
		if s, ok := status.FromError(err); ok {
			if s.Code() == codes.PermissionDenied {
				c.log.Warn("trying to set variable setted by other user", wlog.Err(err), wlog.String("caller_iss", c.to.Issuer), wlog.String("caller_sub", c.to.Sub))
				return nil
			}
		}
		c.log.Error("executing set thread variable request to IM core", wlog.Err(err))

		return model.NewAppError("Connection.exportToIMCore", "im.connection.export_to_im_core.execute_request", nil, err.Error(), model.ExtractHTPPStatusCodeFromGRPC(err))
	}

	return nil
}

func (c *Connection) Export(ctx context.Context, vars []string, scope model.IMVariableScope) (model.Response, *model.AppError) {
	exp := make(map[string]any, len(vars))
	for _, v := range vars {
		tmp, _ := c.Get(v)
		tmp = strings.ToValidUTF8(tmp, "")
		exp[v] = tmp
	}

	c.Lock()
	c.exportVariables = append(c.exportVariables, vars...)
	c.Unlock()

	if len(exp) > 0 {
		if r, err := c.Set(ctx, exp); r != model.CallResponseOK || err != nil {
			return r, err
		}
	}

	if err := c.exportToIMCore(ctx, exp, scope); err != nil {
		return model.CallResponseError, err
	}

	return model.CallResponseOK, nil
}

func (c *Connection) UnSet(_ context.Context, varKeys []string) (model.Response, *model.AppError) {
	c.Lock()
	defer c.Unlock()
	for _, k := range varKeys {
		delete(c.variables, k)
	}
	return model.CallResponseOK, nil
}

func (c *Connection) GetQueueKey() *model.InQueueKey {
	c.log.Info("GetQueueKey")
	c.RLock()
	defer c.RUnlock()
	return c.queueKey
}

func (c *Connection) SetQueue(key *model.InQueueKey) bool {
	c.log.Info("SetQueue called")
	c.Lock()
	defer c.Unlock()

	if c.queueKey == key {
		return false
	}

	c.queueKey = key
	return true
}

func (c *Connection) DumpExportVariables() map[string]string {
	c.RLock()
	defer c.RUnlock()
	out := make(map[string]string, len(c.exportVariables))
	for _, k := range c.exportVariables {
		if v, ok := c.variables[k]; ok {
			out[k] = v
		}
	}
	return out
}

func (c *Connection) BeginConversation(ctx context.Context, threadID, memberID, startMessageID string, domainID int32) (string, *model.AppError) {
	response, err := c.srv.client.conversationService.Api.BeginConversation(ctx, &t.BeginConversationRequest{
		ThreadId:       threadID,
		MemberId:       memberID,
		DomainId:       domainID,
		StartMessageId: startMessageID,
	})

	if err != nil {
		return "", model.NewAppError(
			"IM",
			"im.connection.begin_conversation.api",
			nil,
			err.Error(),
			http.StatusInternalServerError,
		)
	}

	return response.ConversationId, nil
}

func (c *Connection) ReceiveMessage(ctx context.Context, name string, timeout, messageTimeout int) ([]string, *model.AppError) {
	msgs, err := c.receive(ctx, timeout)
	if err != nil {
		return nil, err
	}

	if messageTimeout > 0 {
		var m []model.IMEventWrapper
		for err == nil {
			m, err = c.receive(ctx, messageTimeout)
			msgs = append(msgs, m...)
		}
	}

	if len(msgs) > 0 && name != "" {
		if raw, mErr := json.Marshal(storeMessage(msgs).GetPayload().Message()); mErr == nil {
			c.Lock()
			c.storeMessages[name] = raw
			c.Unlock()
		}
	}

	return messageToText(msgs...), nil
}

func storeMessage(msgs []model.IMEventWrapper) model.IMEventWrapper {
	for _, m := range msgs {
		if len(m.GetPayload().Message().Documents) > 0 {
			return m
		}
	}
	return msgs[0]
}

func (c *Connection) ReportFlowLostBatch(ctx context.Context, batch []*model.ReportFlowLost) *model.AppError {
	if len(batch) == 0 {
		return nil
	}

	r := make([]*t.ReportFlowLostRequest, len(batch))

	for i, b := range batch {
		r[i] = &t.ReportFlowLostRequest{
			ThreadId:       b.ThreadID,
			MemberId:       b.MemberID,
			ConversationId: b.ConversationID,
		}
	}

	if _, err := c.srv.client.conversationService.Api.BatchReportFlowLost(ctx, &t.BatchReportFlowLostRequest{
		Requests: r,
	}); err != nil {
		return model.NewAppError(
			"IM",
			"im.connection.report_flow_lost_batch.api",
			nil,
			err.Error(),
			http.StatusInternalServerError,
		)
	}

	return nil
}

func (c *Connection) ReportFlowLost(ctx context.Context) *model.AppError {
	if _, err := c.srv.client.conversationService.Api.ReportFlowLost(ctx, &t.ReportFlowLostRequest{
		ThreadId:       c.ThreadId(),
		MemberId:       c.CompleteId(),
		ConversationId: c.ConversationID(),
	}); err != nil {
		return model.NewAppError(
			"IM",
			"im.connection.report_flow_lost.api",
			nil,
			err.Error(),
			http.StatusInternalServerError,
		)
	}

	return nil
}

func (c *Connection) UpdateConversationID(ctx context.Context) *model.AppError {
	return c.srv.sessionStore.UpdateConversationID(ctx, c.Id(), c.ConversationID(), c.srv.id)
}

func (connection *Connection) SendInteractive(ctx context.Context, interactive model.SendInteractiveRequest) (model.Response, *model.AppError) {
	protoInteractive := convertToProtoInteractive(&interactive.Interactive)
	if protoInteractive == nil {
		return model.CallResponseError, model.NewRequestError("im.connection.send_interactive", "received nil pointer interactive proto after converting")
	}

	outCtx := metadata.NewOutgoingContext(ctx, connection.hdrs)
	sendMD, _ := structpb.NewStruct(interactive.Metadata)
	request := &p.SendInteractiveMessageRequest{
		To:          connection.threadPeer(),
		Interactive: protoInteractive,
		Body:        &interactive.Body,
		Metadata:    sendMD,
	}

	if _, err := connection.srv.client.messageService.Api.SendInteractive(outCtx, request); err != nil {
		return model.CallResponseError, model.NewAppError("connection.send_interactive", "im.connection.send_interactive", nil, err.Error(), model.ExtractHTPPStatusCodeFromGRPC(err))
	}

	return model.CallResponseOK, nil
}

func convertToProtoInteractive(src *model.InteractiveGeneric[model.KeyboardButton]) *p.Interactive {
	if src == nil {
		return nil
	}

	dst := &p.Interactive{
		SingleUse: src.SingleUse,
	}

	if src.Documents != nil {
		dst.Attachments = &p.Interactive_Documents{
			Documents: convertToProtoDocuments(src.Documents),
		}
	} else if src.Images != nil {
		dst.Attachments = &p.Interactive_Images{
			Images: convertToProtoImages(src.Images),
		}
	}

	if src.Markup != nil {
		dst.Kind = &p.Interactive_Markup{
			Markup: convertToProtoMarkup(src.Markup),
		}
	} else if src.ListReply != nil {
		dst.Kind = &p.Interactive_ListReply{
			ListReply: convertoToProtoListReply(src.ListReply),
		}
	}

	return dst
}

func convertToProtoImages(src *model.Images) *p.Images {
	if src == nil {
		return nil
	}

	imgs := make([]*p.ImageInput, len(src.Images))
	for i, f := range src.Images {
		imgs[i] = &p.ImageInput{
			Id:       strconv.Itoa(f.Id),
			Name:     f.Name,
			MimeType: f.MimeType,
		}
	}
	return &p.Images{Images: imgs}
}

func convertToProtoDocuments(src *model.Documents) *p.Documents {
	if src == nil {
		return nil
	}
	docs := make([]*p.DocumentInput, len(src.Documents))
	for i, f := range src.Documents {
		docs[i] = &p.DocumentInput{
			Id:        strconv.Itoa(f.Id),
			MimeType:  f.MimeType,
			FileName:  f.Name,
			SizeBytes: &f.Size,
		}
	}
	return &p.Documents{Documents: docs}
}

func convertToProtoMarkup(src *model.KeyboardMarkup) *p.KeyboardMarkup {
	if src == nil {
		return nil
	}
	rows := make([]*p.KeyboardRow, len(src.Rows))
	for i, r := range src.Rows {
		rows[i] = &p.KeyboardRow{
			Buttons: convertToProtoButtons(r.Buttons),
		}
	}
	return &p.KeyboardMarkup{Rows: rows}
}

func convertoToProtoListReply(src *model.KeyboardListReply) *p.KeyboardListReply {
	if src == nil {
		return nil
	}
	sections := make([]*p.KeyboardRowWithSection, len(src.Sections))
	for i, s := range src.Sections {
		sections[i] = &p.KeyboardRowWithSection{
			Section: s.Section,
			Buttons: convertToProtoButtons(s.Buttons),
		}
	}
	return &p.KeyboardListReply{
		MainButtonTitle: src.MainButtonTitle,
		Sections:        sections,
	}
}

func convertToProtoButtons(src []model.KeyboardButton) []*p.KeyboardButton {
	res := make([]*p.KeyboardButton, len(src))
	for i, b := range src {
		btn := &p.KeyboardButton{
			Id:    b.ID,
			Label: b.Label,
		}

		if b.Metadata != nil {
			if m, err := structpb.NewStruct(b.Metadata); err == nil {
				btn.Metadata = m
			}
		}

		if b.URL != nil {
			btn.Kind = &p.KeyboardButton_Url{
				Url: &p.KeyboardButtonURL{Url: b.URL.URL},
			}
		} else if b.Callback != nil {
			btn.Kind = &p.KeyboardButton_Callback{
				Callback: &p.KeyboardButtonCallback{Data: b.Callback.Data},
			}
		} else if b.Request != nil {
			btn.Kind = &p.KeyboardButton_Request{
				Request: &p.KeyboardButtonRequest{Action: b.Request.Action},
			}
		}
		res[i] = btn
	}
	return res
}

func (c *Connection) Complete(id string, failed bool) {
	_, err := c.srv.client.th.Api.CompleteBotControl(
		metadata.NewOutgoingContext(context.Background(), c.hdrs),
		&t.CompleteBotControlRequest{
			ThreadId:       c.threadId,
			DomainId:       int32(c.domainId),
			MemberId:       id,
			ConversationId: c.ConversationID(),
			Failed:         failed,
		},
	)

	if err != nil {
		c.log.Error(err.Error())
	}
}

// IsNested повідомляє, чи ця схема була пушнута над іншою (grant з
// released_sub != 0).
func (c *Connection) IsNested() bool { return c.nested }

// ResumeParent локально повертає контроль на призупинену джерельну схему, якщо
// ця конекшн була пушнута над нею (див. server.resumeParentOf). Викликається на
// природному завершенні схеми.
func (c *Connection) ResumeParent() {
	c.srv.resumeParentOf(c.id)
}

// RunContext повертає контекст поточного прогону схеми (рветься на Suspend()).
func (c *Connection) RunContext() context.Context {
	c.RLock()
	defer c.RUnlock()

	return c.runCtx
}

// ResumeChan — сигнал park-loop продовжити виконання після Resume().
func (c *Connection) ResumeChan() <-chan struct{} {
	return c.resumeCh
}

func (c *Connection) IsSuspended() bool {
	return atomic.LoadInt32(&c.state) == connStateSuspended
}

func (c *Connection) IsTerminating() bool {
	return atomic.LoadInt32(&c.state) == connStateTerminating
}

// Suspend призупиняє поточний прогін схеми: виставляє state=suspended ПЕРЕД
// скасуванням runCtx (щоб park-loop надійно побачив suspend, а не сплутав із
// природним break), потім рве runCtx — joinQueue/receive розкручуються, а сама
// конекшн лишається живою.
func (c *Connection) Suspend() {
	atomic.StoreInt32(&c.state, connStateSuspended)

	c.Lock()
	cancel := c.runCancel
	c.Unlock()

	if cancel != nil {
		cancel()
	}
}

// Resume готує новий runCtx, перемикає state=running і штовхає токен у
// буферизований resumeCh (ранній сигнал не губиться).
func (c *Connection) Resume() {
	ctx, cancel := context.WithCancel(context.Background())

	c.Lock()
	c.runCtx = ctx
	c.runCancel = cancel
	c.Unlock()

	atomic.StoreInt32(&c.state, connStateRunning)

	select {
	case c.resumeCh <- struct{}{}:
	default:
	}
}

func (c *Connection) EnterQueue() <-chan struct{} {
	c.Lock()
	defer c.Unlock()

	c.queueReturn = make(chan struct{})

	return c.queueReturn
}

func (c *Connection) LeaveQueue() {
	c.Lock()
	c.queueReturn = nil
	c.Unlock()
}

func (c *Connection) InQueue() bool {
	c.RLock()
	defer c.RUnlock()

	return c.queueReturn != nil
}

func (c *Connection) ReturnFromQueue() bool {
	c.Lock()
	defer c.Unlock()

	if c.queueReturn == nil {
		return false
	}

	close(c.queueReturn)
	c.queueReturn = nil

	return true
}

// Break термінально знищує конекшн: state=terminating + скасування ОБОХ
// контекстів (run і lifetime), щоб park-loop гарантовано вийшов.
func (c *Connection) Break() {
	atomic.StoreInt32(&c.state, connStateTerminating)

	c.Lock()
	rc := c.runCancel
	lc := c.cancelCtx
	c.Unlock()

	if rc != nil {
		rc()
	}
	if lc != nil {
		lc()
	}
}

func (c *Connection) Stop(err error) {
	// A schema that reached its natural end leaves a record even if a Break lands afterwards
	// (a pop grant tearing down the finished child, a client leave): the record only holds
	// back events this dialog already received. After a leave it outlives the thread's
	// RemoveByThread until PruneConsumed drops it.
	c.endMu.Lock()
	c.ended = true

	var consumedUpTo model.IMConsumedUpTo
	if err == nil && c.completed.Load() {
		consumedUpTo = c.observed
	}

	c.endMu.Unlock()

	atomic.StoreInt32(&c.state, connStateTerminating)

	c.Lock()
	rc := c.runCancel
	lc := c.cancelCtx
	c.Unlock()

	if rc != nil {
		rc()
	}
	if lc != nil {
		lc()
	}

	c.srv.stopConnection(c, consumedUpTo)
}

func (c *Connection) receive(ctx context.Context, timeout int) ([]model.IMEventWrapper, *model.AppError) {
	ch := make(chan model.IMEventWrapper)
	defer func() {
		c.setStateWaitMessage(nil)
	}()

	err := c.setStateWaitMessage(ch)
	if err != nil {
		c.log.Warn("failed to set wait message chan")
		return nil, model.NewAppError("Conversation.WaitMessage", "conv.timeout.msg", nil, "Timeout", http.StatusInternalServerError)
	}

	t := time.After(time.Second * time.Duration(timeout))

	c.log.Debug("wait message", wlog.Duration("wait_sec", time.Second*time.Duration(timeout)))

	select {
	case <-c.Context().Done():
		c.log.Debug("context cancelled", wlog.Err(c.Context().Err()))
		return nil, model.NewAppError("Conversation.WaitMessage", "conv.timeout.msg.app_err", nil, c.Context().Err().Error(), http.StatusInternalServerError)
	case <-ctx.Done():
		c.log.Debug("run cancelled", wlog.Err(ctx.Err()))
		return nil, model.NewAppError("Conversation.WaitMessage", "conv.timeout.msg.app_err", nil, ctx.Err().Error(), http.StatusInternalServerError)
	case <-t:
		c.log.Debug("waiting message timeout", wlog.Int("timeout_sec", timeout))
		return nil, ErrWaitMessageTimeout
	case msgsProto := <-ch:
		c.log.Debug(fmt.Sprintf("receive message: %v", msgsProto))
		return []model.IMEventWrapper{msgsProto}, nil
	}
}

func (c *Connection) Type() model.ConnectionType { return model.ConnectionTypeIM }
func (c *Connection) Log() *wlog.Logger          { return c.log }
func (c *Connection) Id() string                 { return c.id }
func (c *Connection) SchemaId() int              { return c.schemaId }
func (c *Connection) NodeId() string             { return "" }
func (c *Connection) DomainId() int64            { return c.domainId }
func (c *Connection) Context() context.Context   { return c.ctx }

func (c *Connection) Get(key string) (string, bool) {
	c.RLock()
	defer c.RUnlock()

	idx := strings.Index(key, ".")
	if idx > 0 {
		nameRoot := key[0:idx]

		if m, ok := c.storeMessages[nameRoot]; ok {
			return gjson.GetBytes(m, key[idx+1:]).String(), true
		}

		if v, ok := c.variables[nameRoot]; ok {
			return gjson.GetBytes([]byte(v), key[idx+1:]).String(), true
		}
	}
	v, ok := c.variables[key]
	return v, ok
}

func (c *Connection) Set(ctx context.Context, vars model.Variables) (model.Response, *model.AppError) {
	c.Lock()
	defer c.Unlock()

	for k, v := range vars {
		c.variables[k] = fmt.Sprintf("%v", v) // TODO
	}

	return model.CallResponseOK, nil
}

func (c *Connection) ParseText(text string, ops ...model.ParseOption) string {
	return model.ParseText(c, text, ops...)
}

func (c *Connection) Close() *model.AppError { return nil }

func (c *Connection) Variables() map[string]string {
	c.RLock()
	defer c.RUnlock()

	return maps.Clone(c.variables)
}

func (c *Connection) treadInfo(ctx context.Context) (model.ThreadInfo, *model.AppError) {
	var info model.ThreadInfo
	result, err := c.srv.client.threadService.Api.Search(metadata.NewOutgoingContext(ctx, c.hdrs), &p.ThreadSearchRequest{
		Fields: nil,
		Ids:    []string{c.threadId},
		Size:   1,
	})
	if err != nil {
		return info, model.NewAppError("Connection.TreadInfo", "conv.thread_info.app_err", nil, err.Error(), http.StatusInternalServerError)
	}

	if len(result.Items) == 0 {
		return info, model.NewAppError("Connection.TreadInfo", "conv.thread_info.not_found", nil, "result thread info set contains zero records", http.StatusNotFound)
	}

	infoResult := result.Items[0]
	info.Subject = infoResult.Subject
	info.Description = infoResult.Description
	if infoResult.LastMsg != nil {
		info.LastMessage = infoResult.LastMsg.Body
	}

	for _, v := range infoResult.Members {
		info.Members = append(info.Members, model.ThreadMember{
			Type:     v.GetContact().GetType(),
			Name:     v.GetContact().GetName(),
			Iss:      v.GetContact().GetIss(),
			Sub:      v.GetContact().GetSub(),
			Role:     int(v.GetRole()),
			MemberId: v.GetId(),
		})
	}

	if infoResult.Variables == nil {
		return info, nil
	}
	info.Variables = make(map[string]string)

	for k, v := range infoResult.Variables.Variables {
		if v.Value == nil {
			continue
		}

		raw, err := v.Value.MarshalJSON()
		if err != nil {
			c.log.Error("failed to marshal thread variable", wlog.String("key", k), wlog.Err(err))

			continue
		}

		info.Variables[k] = string(raw)
	}

	return info, nil
}

func toVariables(in map[string]json.RawMessage) map[string]string {
	vars := make(map[string]string)

	for k, v := range in {
		vars[k] = string(v)
	}

	return vars
}

func messageToText(messages ...model.IMEventWrapper) []string {
	msgs := make([]string, 0, len(messages))

	for _, m := range messages {
		msg := m.GetPayload().Message()
		// File-only messages (image/document) carry no text. Fall back to the
		// attachment URL so the recv variable is not empty for such messages.
		if msg.Text == "" && len(msg.Documents) > 0 {
			msgs = append(msgs, msg.Documents[0].URL)
			continue
		}
		msgs = append(msgs, msg.Text)
	}

	return msgs
}

// identifyTimeout bounds one Identify call to im-thread.
const identifyTimeout = 12 * time.Second

// IdentifyContact asks im-thread to identify the chat's CRM contact. The
// criteria values are never logged: they hold the client's phone and email.
func (c *Connection) IdentifyContact(ctx context.Context, req model.ContactIdentificationRequest) (*model.ContactIdentificationResult, *model.AppError) {
	in := identifyRequest(c.threadId, c.domainId, req)

	// im-thread bounds its CRM search by 10s; this covers it and the call.
	ctx, cancel := context.WithTimeout(ctx, identifyTimeout)
	defer cancel()

	res, err := c.srv.client.identification.Api.Identify(c.IMOugoingContext(ctx), in)
	if err != nil {
		return nil, model.NewAppError("Conversation.IdentifyContact", "conv.identify_contact", map[string]any{"thread_id": in.GetThreadId()}, err.Error(), model.ExtractHTPPStatusCodeFromGRPC(err))
	}

	return identifyResult(res), nil
}

// identifyRequest maps a node run to im-thread's request: the node's
// conversation id, else the current chat. The node already bounded last-N to 0
// or 4..15 (PhoneLastDigitsOrWhole).
func identifyRequest(currentThreadID string, domainID int64, req model.ContactIdentificationRequest) *t.IdentifyContactRequest {
	in := &t.IdentifyContactRequest{
		ThreadId:        cmp.Or(req.ThreadID, currentThreadID),
		DomainId:        int32(domainID),             //nolint:gosec // domain ids fit int32
		PhoneLastDigits: uint32(req.PhoneLastDigits), //nolint:gosec // 0 or 4..15, see PhoneLastDigitsOrWhole
		Criteria:        make([]*t.IdentificationCriterion, 0, len(req.Criteria)),
	}

	if req.PrimaryOnly {
		in.PhoneScope = t.PhoneScope_PHONE_SCOPE_PRIMARY_ONLY
	}

	for _, cr := range req.Criteria {
		item := &t.IdentificationCriterion{Value: cr.Value}

		switch cr.Type {
		case model.IdentificationCriterionPhone:
			item.Type = t.IdentificationCriterionType_IDENTIFICATION_CRITERION_TYPE_PHONE
		case model.IdentificationCriterionEmail:
			item.Type = t.IdentificationCriterionType_IDENTIFICATION_CRITERION_TYPE_EMAIL
		default:
			item.Type = t.IdentificationCriterionType_IDENTIFICATION_CRITERION_TYPE_ATTRIBUTE
			item.Key = cr.Key
		}

		in.Criteria = append(in.Criteria, item)
	}

	return in
}

// identifyResult maps im-thread's summary to the schema variable.
func identifyResult(res *t.IdentifyContactResponse) *model.ContactIdentificationResult {
	out := &model.ContactIdentificationResult{FoundCount: int(res.GetFoundCount()), ContactID: res.GetCrmContactId()}

	switch res.GetTrust() {
	case t.IdentificationTrust_IDENTIFICATION_TRUST_VERIFIED:
		out.Trust = model.IdentificationTrustVerified
	case t.IdentificationTrust_IDENTIFICATION_TRUST_UNVERIFIED:
		out.Trust = model.IdentificationTrustUnverified
	case t.IdentificationTrust_IDENTIFICATION_TRUST_UNSPECIFIED:
	}

	return out
}
