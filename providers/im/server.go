package im

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc/metadata"

	"github.com/webitel/engine/pkg/discovery"
	"github.com/webitel/wlog"

	p "github.com/webitel/flow_manager/gen/im/api/gateway/v1"
	"github.com/webitel/flow_manager/model"
)

const (
	// consumedRecordTTL bounds how long a finished dialog's consumption record is kept. It
	// only has to outlive the delivery lag between nodes (milliseconds to seconds); a short
	// TTL keeps flow.session small for the prefix scans of RemoveByThread.
	consumedRecordTTL = 10 * time.Minute
	// consumedPruneInterval is how often each node drops expired consumption records.
	consumedPruneInterval = 5 * time.Minute
)

type SessionStore interface {
	Touch(id, appID, conversationID, memberID string) (*int, *model.AppError)
	Remove(id, appID string) error
	Release(id, appID string, consumedUpTo model.IMConsumedUpTo) error
	Consumed(id, kind string, at int64) (bool, error)
	PruneConsumed(olderThan time.Duration) error
	RemoveByThread(threadID string) error
	RemoveAll(appID string) error
	RemoveAllReturning(ctx context.Context, appID string) ([]*model.RemoveAllSessionsResponse, *model.AppError)
}

type FlowReporter interface {
	ReportLost(ctx context.Context, threadID, memberID, conversationID string) error
	ReportLostBatch(ctx context.Context, sessions []*model.RemoveAllSessionsResponse) error
}

var _ FlowReporter = (*noopFlowReporter)(nil)

type noopFlowReporter struct{}

func NewNoopReporter() *noopFlowReporter { return &noopFlowReporter{} }

func (r *noopFlowReporter) ReportLost(ctx context.Context, threadID, memberID, conversationID string) error {
	return nil
}

func (r *noopFlowReporter) ReportLostBatch(ctx context.Context, sessions []*model.RemoveAllSessionsResponse) error {
	return nil
}

type server struct {
	id              string
	receiver        <-chan any
	consume         chan model.Connection
	didFinishListen chan struct{}
	stopped         chan struct{}
	startOnce       sync.Once
	client          *Client
	log             *wlog.Logger
	connectionStore *ConnectionStore
	sessionStore    SessionStore
	gateFactory     *GateHandlerFactory
	// pushParent тримає зв'язок child→parent для локального pop без гранта від
	// thread-service: ключ — sessionID пушнутої (вкладеної) схеми, значення —
	// sessionID призупиненої джерельної схеми. Коли child завершується природно,
	// FM локально резюмить parent (див. resumeParentOf). Ідемпотентно з майбутнім
	// owner-грантом (той побачить parent уже running → no-op).
	pushParent sync.Map // map[string]string

	reporter FlowReporter
}

func NewServer(
	id, consulAddr string,
	receiver <-chan any,
	log *wlog.Logger,
	t *tls.Config,
	store SessionStore,
	reporter FlowReporter,
) model.Server {
	client := NewClient(consulAddr, log, t)
	fabric := NewGateHandlerFactory(
		NewFacebookGateHandler(client),
		NewViberGateHandler(client),
		NewCustomGateHandler(client),
	)

	return &server{
		id:              id,
		receiver:        receiver,
		consume:         make(chan model.Connection, 100),
		didFinishListen: make(chan struct{}),
		stopped:         make(chan struct{}),
		client:          client,
		sessionStore:    store,
		connectionStore: NewConnectionStore(log, reporter),
		log:             log,
		gateFactory:     fabric,
		reporter:        reporter,
	}
}

func (s *server) Name() string { return "IM" }

func (s *server) Start() *model.AppError {
	var appErr *model.AppError

	s.startOnce.Do(func() {
		if err := s.client.Start(); err != nil {
			appErr = model.NewAppError(
				"IM.Start",
				"im.server.start.im_client",
				nil,
				err.Error(),
				http.StatusInternalServerError,
			)

			return
		}

		if err := s.cleanupSessions(context.Background()); err != nil {
			s.log.Error("cleaning up previous start sessions", wlog.Err(err))
		}

		go s.pruneConsumedRecords()
		go s.listen()
	})

	return appErr
}

// pruneConsumedRecords drops expired consumption records on start and then periodically, until
// the server stops. Every node runs it; the delete is idempotent.
func (s *server) pruneConsumedRecords() {
	ticker := time.NewTicker(consumedPruneInterval)
	defer ticker.Stop()

	for {
		if err := s.sessionStore.PruneConsumed(consumedRecordTTL); err != nil {
			s.log.Warn("failed to prune session consumption records", wlog.Err(err))
		}

		select {
		case <-s.didFinishListen:
			return
		case <-ticker.C:
		}
	}
}

func (s *server) Stop() {
	close(s.didFinishListen)

	if err := s.cleanupSessions(context.Background()); err != nil {
		s.log.Error("gracefully cleanup sessions", wlog.Err(err))
	}

	s.client.Stop()

	<-s.stopped
}

func (s *server) cleanupSessions(ctx context.Context) *model.AppError {
	timeoutCtx, cancel := context.WithTimeout(ctx, time.Second*10)
	defer cancel()

	sessions, err := s.sessionStore.RemoveAllReturning(timeoutCtx, s.id)
	if err != nil {
		return err
	}

	if err := s.reporter.ReportLostBatch(timeoutCtx, sessions); err != nil {
		return model.NewAppError(
			"IM.CleanupSessions",
			"im.server.cleanup_sessions.report_batch",
			nil,
			err.Error(),
			http.StatusInternalServerError,
		)
	}

	return nil
}

func (s *server) Consume() <-chan model.Connection {
	return s.consume
}

func (s *server) Type() model.ConnectionType {
	return model.ConnectionTypeIM
}

func (s *server) Cluster(discovery discovery.ServiceDiscovery) *model.AppError {
	return nil
}

func (s *server) listen() {
	defer func() {
		wlog.Debug("stop listen IM channel server...")
		close(s.stopped)
	}()

	wlog.Debug("start listen IM channel")

	for {
		select {
		case <-s.didFinishListen:
			return
		case c, ok := <-s.receiver:
			if !ok {
				continue //? switch to return or break to skip infinity loop?
			}

			switch m := c.(type) {
			case model.IMBotControlGrantedEvent:
				if err := s.handleBotControlGranted(m); err != nil {
					s.log.Error("handling bot control granted",
						wlog.String("thread_id", m.ThreadID),
						wlog.Int("sub", m.Sub),
						wlog.Err(err),
					)
				}

			case model.IMEventWrapper:
				if m.GetType() == model.IMEventTypeBotControlReleased {
					s.handleBotControlReleased(m)

					continue
				}

				if m.GetPayload().GetThreadID() == "" {
					s.log.Warn("received message with empty thread ID", wlog.String("message_id", m.GetPayload().MessageID()))

					continue
				}

				if err := s.nodeMessage(m); err != nil {
					s.log.Error("handling message", wlog.String("message_id", m.GetPayload().MessageID()), wlog.Err(err))
				}
			}
		}
	}
}

func (s *server) handleBotControlReleased(msg model.IMEventWrapper) {
	released, ok := msg.GetPayload().(model.BotControlReleased)
	if !ok {
		s.log.Warn("bot control released: unexpected payload type")

		return
	}

	if released.Reason == model.BotControlReasonAgentTakeover {
		s.suspendForAgent(released)

		return
	}

	if released.Reason != model.BotControlReasonClientLeave {
		return
	}

	threadID := released.GetThreadID()
	broken := s.connectionStore.BreakByThread(threadID)

	if err := s.sessionStore.RemoveByThread(threadID); err != nil {
		s.log.Error("bot control released: failed to clear sessions",
			wlog.String("thread_id", threadID),
			wlog.Err(err),
		)
	}

	s.log.Debug("bot control released: stopped running schema",
		wlog.String("thread_id", threadID),
		wlog.Int("connections", broken),
	)
}

// handleBotControlGranted reacts to a bot.control.granted.v1 event. Push vs pop is
// derived from LOCAL state (no is_resume flag):
//   - a suspended connection already exists for the granted Sub  -> POP: resume it and
//     tear down the released (finished) bot;
//   - a live non-suspended connection exists for the Sub         -> duplicate grant, no-op;
//   - no connection for the Sub                                  -> PUSH: suspend the
//     released bot (the transfer source) and start a fresh schema for the granted bot
//     IMMEDIATELY, without waiting for the next inbound client message;
//   - no connection and reason=initial (thread just created)     -> no-op: the thread has
//     no messages yet, the first customer message starts the schema via nodeMessage.
//
// The grant event carries no customer peer, so the thread participants are fetched to
// synthesize the start message (from = customer, to = bot).
func (s *server) handleBotControlGranted(m model.IMBotControlGrantedEvent) error {
	compositeSessionID := m.ThreadID + "." + strconv.Itoa(m.Sub)

	s.log.Debug("bot control granted",
		wlog.String("thread_id", m.ThreadID),
		wlog.Int("bot_sub", m.Sub),
		wlog.Int("released_sub", m.ReleasedSub),
		wlog.String("member_id", m.MemberID),
		wlog.String("reason", m.Reason),
		wlog.Any("is_resume", m.IsResume),
		wlog.Any("auto_leave", m.AutoLeave),
		wlog.String("session_id", compositeSessionID),
	)

	releasedSessionID := ""
	if m.ReleasedSub != 0 && m.ReleasedSub != m.Sub {
		releasedSessionID = m.ThreadID + "." + strconv.Itoa(m.ReleasedSub)
	}

	// Розрізняємо push vs pop з ЛОКАЛЬНОГО стану (без is_resume):
	//   POP  — призупинена конекшн для Sub уже існує → повертаємось на неї
	//          (Resume), а released-бота (що завершився) зносимо.
	//   PUSH — новий бот зверху → призупиняємо released-бота (джерело трансфера)
	//          і стартуємо Sub свіжою схемою.
	if conn, ok := s.connectionStore.Get(compositeSessionID); ok {
		if conn.IsSuspended() {
			// POP: повертаємось на призупинену схему.
			s.log.Debug("resuming suspended connection on grant (pop)",
				wlog.String("session_id", compositeSessionID),
			)

			if releasedSessionID != "" {
				if released, ok := s.connectionStore.Get(releasedSessionID); ok {
					s.log.Debug("breaking released bot on pop",
						wlog.String("released_session_id", releasedSessionID),
						wlog.Int("released_sub", m.ReleasedSub),
					)
					released.Break()
				}
			}

			conn.Resume()

			return nil
		}

		if m.Reason == model.BotControlReasonAgentHandback && conn.ReturnFromQueue() {
			s.log.Debug("operator handed the thread back, returning schema from queue",
				wlog.String("session_id", compositeSessionID),
			)

			return nil
		}

		if releasedSessionID != "" {
			s.adoptPush(compositeSessionID, releasedSessionID, m.ReleasedSub)

			return nil
		}

		// Живий, але НЕ suspended для цього Sub — повторний grant уже активного
		// бота (напр. дубль події). Нічого не робимо, щоб не рестартувати схему.
		s.log.Debug("grant for already-active connection, ignoring",
			wlog.String("session_id", compositeSessionID),
		)

		return nil
	}

	if m.Reason == model.BotControlReasonInitial {
		s.log.Debug("initial grant on thread creation, schema starts only on first message",
			wlog.String("session_id", compositeSessionID),
		)

		return nil
	}

	if m.Reason == model.BotControlReasonAgentHandback || m.Reason == model.BotControlReasonAgentLeft {
		s.log.Debug("no live schema to hand the thread back to, next customer message starts it",
			wlog.String("session_id", compositeSessionID),
			wlog.String("reason", m.Reason),
		)

		return nil
	}

	// PUSH: живої конекшн для Sub немає. Призупиняємо released-бота (джерело
	// трансфера) — це головне виправлення: Suspend, а не Break, щоб потім
	// відновитись на pop. Далі стартуємо Sub свіжою схемою.
	if releasedSessionID != "" {
		if released, ok := s.connectionStore.Get(releasedSessionID); ok {
			s.log.Debug("suspending source bot on push",
				wlog.String("released_session_id", releasedSessionID),
				wlog.Int("released_sub", m.ReleasedSub),
			)
			released.Suspend()
			// Запам'ятовуємо parent, щоб на природному завершенні Sub локально
			// повернутись на призупинену джерельну схему (без гранта на pop).
			s.pushParent.Store(compositeSessionID, releasedSessionID)
		}
	}

	s.log.Debug("no live connection, starting a fresh schema (push)",
		wlog.String("session_id", compositeSessionID),
	)

	to := model.ImEndpoint{
		Sub:      strconv.Itoa(m.Sub),
		Issuer:   IMUserTypeBot,
		MemberID: m.MemberID,
	}

	from, err := s.resolveCustomerPeer(m, to)
	if err != nil {
		s.log.Error("resolve customer peer failed, schema will not start",
			wlog.String("thread_id", m.ThreadID),
			wlog.Int("bot_sub", m.Sub),
			wlog.Err(err),
		)

		return err
	}

	if from.Sub == "" {
		s.log.Error("no customer peer in thread, schema will not start",
			wlog.String("thread_id", m.ThreadID),
			wlog.Int("bot_sub", m.Sub),
		)

		return fmt.Errorf("bot control granted: no customer peer resolved for thread %s", m.ThreadID)
	}

	s.log.Debug("starting schema on grant",
		wlog.String("thread_id", m.ThreadID),
		wlog.Int("bot_sub", m.Sub),
		wlog.String("customer_sub", from.Sub),
		wlog.String("customer_name", from.Name),
		wlog.String("session_id", compositeSessionID),
	)

	msg := s.synthesizeGrantMessage(m, from, to)

	// nested=true, якщо це push над іншою схемою (є released_sub).
	return s.startDialog(compositeSessionID, to, msg, releasedSessionID != "")
}

// adoptPush applies a push grant to a schema that an inbound message already started
// before the grant arrived: the source bot is suspended and linked as the parent,
// exactly as if the grant had started the schema.
func (s *server) adoptPush(sessionID, releasedSessionID string, releasedSub int) {
	released, ok := s.connectionStore.Get(releasedSessionID)
	if !ok {
		s.log.Debug("push grant for already-active connection, source bot not running",
			wlog.String("session_id", sessionID),
			wlog.String("released_session_id", releasedSessionID),
		)

		return
	}

	s.log.Debug("push grant for already-active connection, suspending source bot",
		wlog.String("session_id", sessionID),
		wlog.String("released_session_id", releasedSessionID),
		wlog.Int("released_sub", releasedSub),
	)

	if !released.IsSuspended() && !released.IsTerminating() {
		released.Suspend()
	}

	s.pushParent.Store(sessionID, releasedSessionID)
}

func (s *server) suspendForAgent(released model.BotControlReleased) {
	if released.Sub == 0 {
		return
	}

	sessionID := released.GetThreadID() + "." + strconv.Itoa(released.Sub)

	conn, ok := s.connectionStore.Get(sessionID)
	if !ok || conn.IsSuspended() || conn.IsTerminating() || conn.InQueue() {
		return
	}

	s.log.Debug("operator took the thread over, suspending schema",
		wlog.String("session_id", sessionID),
	)

	conn.Suspend()
}

// resolveCustomerPeer loads the thread participants and returns the customer endpoint —
// the non-bot member that is not the granted bot itself. It reuses the same gateway
// Search RPC as Connection.treadInfo, addressed with schema metadata for the granted bot.
func (s *server) resolveCustomerPeer(m model.IMBotControlGrantedEvent, to model.ImEndpoint) (model.ImEndpoint, error) {
	schemaID, _ := strconv.Atoi(to.Sub)
	hdrs := metadata.New(map[string]string{
		"x-webitel-type":   "schema",
		"x-webitel-schema": fmt.Sprintf("%d.%d", m.DomainID, schemaID),
	})

	result, err := s.client.threadService.Api.Search(
		metadata.NewOutgoingContext(s.client.ctx, hdrs),
		&p.ThreadSearchRequest{
			Ids:  []string{m.ThreadID},
			Size: 1,
		},
	)
	if err != nil {
		return model.ImEndpoint{}, fmt.Errorf("searching thread %s: %w", m.ThreadID, err)
	}

	if len(result.GetItems()) == 0 {
		return model.ImEndpoint{}, fmt.Errorf("thread %s not found", m.ThreadID)
	}

	members := result.GetItems()[0].GetMembers()

	peer := selectCustomerPeer(members, to.Sub)
	s.log.Debug("resolved customer peer from thread members",
		wlog.String("thread_id", m.ThreadID),
		wlog.String("bot_sub", to.Sub),
		wlog.String("customer_sub", peer.Sub),
		wlog.Any("found", peer.Sub != ""),
		wlog.Int("members_count", len(members)),
	)

	return peer, nil
}

// selectCustomerPeer returns the customer of the thread, mapped to an ImEndpoint: the human
// (non-bot) owner. On a transfer the operator who handed the thread over is still a member
// when the grant arrives (call_center removes it only after closing its attempt), and the
// members come in no particular order, so "the first human" may be that operator. Falls back
// to the first human when the thread has no human owner. Returns a zero endpoint (Sub == "")
// when the thread carries no resolvable customer.
func selectCustomerPeer(members []*p.ThreadMember, botSub string) model.ImEndpoint {
	var fallback *p.ThreadMember

	for _, member := range members {
		contact := member.GetContact()
		if contact == nil {
			continue
		}

		// Skip bots (both the granted one and any other automatic participant).
		if contact.GetIsBot() || contact.GetSub() == botSub {
			continue
		}

		if member.GetRole() == p.ThreadRole_ROLE_OWNER {
			return customerEndpoint(member)
		}

		if fallback == nil {
			fallback = member
		}
	}

	if fallback == nil {
		return model.ImEndpoint{}
	}

	return customerEndpoint(fallback)
}

func customerEndpoint(member *p.ThreadMember) model.ImEndpoint {
	contact := member.GetContact()

	return model.ImEndpoint{
		Sub:      contact.GetSub(),
		Issuer:   contact.GetIss(),
		Name:     contact.GetName(),
		MemberID: member.GetId(),
		Role:     int(member.GetRole()),
	}
}

// synthesizeGrantMessage builds a MessageWrapper that mimics an inbound customer
// message so newConnection/setupVariables can start the schema. It satisfies the
// IMEvent contract (Sender/Receivers/GetThreadID/GetDomainID/Message) with the
// resolved customer peer as sender and the granted bot as the receiver.
func (s *server) synthesizeGrantMessage(m model.IMBotControlGrantedEvent, from, to model.ImEndpoint) model.IMEventWrapper {
	return model.MessageWrapper[model.Message]{
		DomainID: int64(m.DomainID),
		Type:     model.IMEventTypeMessage,
		Message: model.Message{
			ThreadID: m.ThreadID,
			DomainID: m.DomainID,
			From:     from,
			To:       []model.ImEndpoint{to},
		},
		ConversationID: m.ConversationID,
	}
}

// stopConnection drops the dialog and its session claim. A non-zero consumedUpTo (a natural
// end) also leaves the session's consumption record, see SessionStore.Release.
func (s *server) stopConnection(c *Connection, consumedUpTo model.IMConsumedUpTo) {
	c.srv.connectionStore.Delete(c)
	// Прибираємо будь-який висячий parent-запис для цієї конекшн (на випадок
	// термінального Break без природного pop).
	s.pushParent.Delete(c.id)

	if !consumedUpTo.IsZero() {
		err := s.sessionStore.Release(c.id, s.id, consumedUpTo)
		if err == nil {
			return
		}

		// Without the record a lagging node may rerun the schema; a claim left behind would
		// pin the thread to this node until the next leave or restart.
		s.log.Warn("failed to release session, dropping the claim only", wlog.String("id", c.id), wlog.Err(err))
	}

	if err := s.sessionStore.Remove(c.id, s.id); err != nil {
		s.log.Warn("failed to remove session store connection", wlog.String("id", c.id), wlog.Err(err))
	}
}

// resumeParentOf викликається, коли схема childID завершилася природно (pop зі
// стека контролю). Якщо для неї збережено призупинену джерельну схему — локально
// її резюмимо, не чекаючи grant від im-thread-service. Ідемпотентно: якщо parent
// уже не suspended (напр. грант випередив), нічого не робимо.
func (s *server) resumeParentOf(childID string) {
	v, ok := s.pushParent.LoadAndDelete(childID)
	if !ok {
		return
	}

	parentID, _ := v.(string)
	if parentID == "" {
		return
	}

	parent, ok := s.connectionStore.Get(parentID)
	if !ok {
		s.log.Debug("parent connection gone, nothing to resume",
			wlog.String("child_session_id", childID),
			wlog.String("parent_session_id", parentID),
		)

		return
	}

	if !parent.IsSuspended() {
		s.log.Debug("parent not suspended, skip local resume",
			wlog.String("child_session_id", childID),
			wlog.String("parent_session_id", parentID),
		)

		return
	}

	s.log.Debug("locally resuming parent schema on child completion",
		wlog.String("child_session_id", childID),
		wlog.String("parent_session_id", parentID),
	)

	parent.Resume()
}

const IMUserTypeBot string = "bot"

func (s *server) nodeMessage(msg model.IMEventWrapper) error {
	if msg.GetPayload().Sender().Issuer == IMUserTypeBot {
		return nil
	}

	// System messages (member added/removed, transfer notice, bot_stopped, ...) are
	// administrative events, not customer input. They must never START a bot schema, but a
	// bot that is already running still needs to observe them (e.g. to react to a close and
	// finish/leave). So we only guard the startDialog path below, never OnMessage.
	m := msg.GetPayload().Message()
	isSystem := isSystemMessage(m)

	for _, endpoint := range msg.GetPayload().Receivers() {
		if endpoint.Issuer != IMUserTypeBot {
			continue
		}

		compositeSessionID := msg.GetPayload().GetThreadID() + "." + endpoint.Sub

		if conn, ok := s.connectionStore.Get(compositeSessionID); ok {
			conn.OnMessage(msg)
			continue
		}

		// No live connection for this bot receiver. A system notice must NOT start a fresh
		// schema — only real customer input does.
		if isSystem {
			systemType := ""
			if m.System != nil {
				systemType = m.System.Type
			}

			s.log.Debug("skipping start on system message (not a bot trigger)",
				wlog.String("thread_id", msg.GetPayload().GetThreadID()),
				wlog.String("message_id", msg.GetPayload().MessageID()),
				wlog.String("message_type", m.Type),
				wlog.String("system_type", systemType),
			)

			continue
		}

		// Plain thread start (no transfer/grant): the first customer message kicks the bot
		// off. startDialog is idempotent and claims the session, so it will not double-start
		// or run on another node's session.
		//
		// TODO: WMSG-544
		if err := s.startDialog(compositeSessionID, endpoint, msg, false); err != nil {
			return err
		}
	}

	return nil
}

// consumedByFinishedDialog reports whether msg was already received by a dialog of this
// session that has finished since, and if so gives back the claim just taken for it. Every
// node receives every IM event, so a node lagging behind the one that ran the dialog can
// win the freed claim with an event that dialog already received; starting from it would
// rerun the schema without any new customer input. The check runs only after a won claim:
// the finished dialog wrote its record in the statement that freed the claim.
func (s *server) consumedByFinishedDialog(compositeSessionID string, msg model.IMEventWrapper) bool {
	kind, at := eventMark(msg)
	if at == 0 {
		return false
	}

	consumed, err := s.sessionStore.Consumed(compositeSessionID, kind, at)
	if err != nil {
		// Fail open: losing a real customer message is worse than an occasional rerun.
		s.log.Warn("checking session consumption record failed, starting the dialog",
			wlog.String("id", compositeSessionID),
			wlog.Err(err),
		)

		return false
	}

	if !consumed {
		return false
	}

	s.log.Debug("skipping dialog start: event already received by a finished dialog",
		wlog.String("id", compositeSessionID),
		wlog.String("thread_id", msg.GetPayload().GetThreadID()),
		wlog.String("message_id", msg.GetPayload().MessageID()),
		wlog.String("event_kind", kind),
		wlog.Int64("event_time", at),
	)

	if err = s.sessionStore.Remove(compositeSessionID, s.id); err != nil {
		s.log.Warn("failed to give back the session claim",
			wlog.String("id", compositeSessionID),
			wlog.Err(err),
		)
	}

	return true
}

// startDialog claims the session for this node and, if the claim succeeds and no
// dialog is already running for the composite id, builds a new connection and hands
// it to the schema runner via s.consume. It is shared by the inbound-message path
// (nodeMessage) and the bot-control-granted path (handleBotControlGranted) so a fresh
// schema starts identically regardless of what triggered it.
func (s *server) startDialog(
	compositeSessionID string,
	to model.ImEndpoint,
	msg model.IMEventWrapper,
	nested bool,
) error {
	if _, ok := s.connectionStore.Get(compositeSessionID); ok {
		// A dialog for this thread+bot already exists: do not double-start.
		return nil
	}

	seq, err := s.sessionStore.Touch(compositeSessionID, s.id, msg.GetConversationID(), to.MemberID)
	if err != nil {
		return err
	}

	if seq == nil {
		s.log.Warn("session owned by another node, skipping dialog start",
			wlog.String("id", compositeSessionID),
			wlog.String("thread_id", msg.GetPayload().GetThreadID()),
			wlog.String("message_id", msg.GetPayload().MessageID()),
		)

		return nil
	}

	if s.consumedByFinishedDialog(compositeSessionID, msg) {
		return nil
	}

	if *seq > 1 {
		s.log.Warn("received message with sequance thread ID", wlog.Int("sequance", *seq))
	}

	dialog := newConnection(s, compositeSessionID, to, msg, nested)
	dialog.setupVariables()

	s.connectionStore.Add(dialog)
	dialog.log.Debug("dispatched dialog to schema runner",
		wlog.String("session_id", compositeSessionID),
		wlog.String("bot_sub", to.Sub),
	)
	s.consume <- dialog

	return nil
}
