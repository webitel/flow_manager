package model

import (
	"context"
	"time"
)

type IMVariableScope string

const (
	IMVariableScopeDefault      IMVariableScope = ""
	IMVariableScopeConversation IMVariableScope = "conversation"
	IMVariableScopeThread       IMVariableScope = "thread"
)

const (
	IMEventTypeMessage            string = "message"
	IMEventTypeCallback           string = "callback"
	IMEventTypeBotControlReleased string = "bot_control_released"
)

const (
	BotControlReasonClientLeave   string = "client_leave"
	BotControlReasonAgentTakeover string = "agent_takeover"
	BotControlReasonAgentHandback string = "agent_handback"
	BotControlReasonAgentLeft     string = "agent_left"
	BotControlReasonInitial       string = "initial"
)

const CCResultBot string = "bot"

// IMMessageTypeSystem is the payload-level Message.Type for administrative system
// notices (member added/removed, transfer, bot_stopped, ...). Such messages must never
// trigger or feed a bot schema.
const IMMessageTypeSystem string = "system"

const (
	IMVariableThreadID       = "thread_id"
	IMVariableConversationID = "conversation_id"
)

// IMConsumedUpTo is how far a finished IM dialog read its thread: the newest event time (Unix
// ms, from the delivery payload) per event kind. Messages and interactive callbacks reach
// flow_manager through separate im-delivery pipelines, so their times are only ordered within
// a kind and are tracked apart.
type IMConsumedUpTo struct {
	Messages  int64
	Callbacks int64
}

func (c IMConsumedUpTo) IsZero() bool { return c.Messages == 0 && c.Callbacks == 0 }

type IMDialog interface {
	Connection

	Via() string
	DeviceID() string
	ThreadId() string
	From() ImEndpoint
	To() ImEndpoint
	LastMessage() Message
	SchemaId() int
	Stop(err error)
	// MarkCompleted records that the schema reached its natural end.
	MarkCompleted()
	Complete(id string, failed bool)
	CompleteId() string
	RunContext() context.Context
	ResumeChan() <-chan struct{}
	IsSuspended() bool
	IsTerminating() bool
	Suspend()
	Resume()
	EnterQueue() <-chan struct{}
	LeaveQueue()
	ResumeParent()
	IsNested() bool
	SendMessage(ctx context.Context, msg ChatMessageOutbound) (Response, *AppError)
	// IdentifyContact runs CRM contact identification for the chat.
	IdentifyContact(ctx context.Context, req ContactIdentificationRequest) (*ContactIdentificationResult, *AppError)
	SendTextMessage(ctx context.Context, text string) (Response, *AppError)
	SendSystemMessage(ctx context.Context, msg SystemMessageOutbound) (Response, *AppError)
	SendDocumentMessage(ctx context.Context, msg ChatMessageOutbound) (Response, *AppError)
	SendFile(ctx context.Context, text string, f *File, kind string) (Response, *AppError)
	SendMenu(ctx context.Context, menu *ChatMenuArgs) (Response, *AppError)
	ReceiveMessage(ctx context.Context, name string, timeout, messageTimeout int) ([]string, *AppError)
	Export(ctx context.Context, vars []string, scope IMVariableScope) (Response, *AppError)
	UnSet(ctx context.Context, varKeys []string) (Response, *AppError)
	TreadInfo() ThreadInfo
	GetQueueKey() *InQueueKey
	SetQueue(*InQueueKey) bool
	DumpExportVariables() map[string]string
	SendInteractive(ctx context.Context, interactive SendInteractiveRequest) (Response, *AppError)
	GetAuthSession(ctx context.Context, query *AuthSessionQuery) (IMUserInfo, *AppError)
	HandleGateInfo(ctx context.Context, gateType IMGateType, id string) (*IMGate, *AppError)
	BeginConversation(ctx context.Context, threadID, memberID, startMessageID string, domainID int32) (string, *AppError)
	SetConversationID(id string)
	ConversationID() string
	StartMessageID() string
	ReportFlowLostBatch(ctx context.Context, batch []*ReportFlowLost) *AppError
	ReportFlowLost(ctx context.Context) *AppError
	UpdateConversationID(ctx context.Context) *AppError
}

type AuthSessionQuery struct {
	DeviceID        string
	AuthIputContact *AuthIputContact
}

func NewAuthSessionQuery(deviceID string, authIputContact *AuthIputContact) *AuthSessionQuery {
	return &AuthSessionQuery{
		DeviceID:        deviceID,
		AuthIputContact: authIputContact,
	}
}

type AuthIputContact struct {
	Sub string
	Iss string
}

func NewAuthIputContact(sub, iss string) *AuthIputContact {
	return &AuthIputContact{
		Sub: sub,
		Iss: iss,
	}
}

type ThreadMember struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Iss      string `json:"iss"`
	Sub      string `json:"sub"`
	MemberId string `json:"member_id"`
	Role     int    `json:"role"`
}

type ThreadInfo struct {
	Subject     string            `json:"subject"`
	Description string            `json:"description"`
	Members     []ThreadMember    `json:"members"`
	LastMessage string            `json:"last_message"`
	Variables   map[string]string `json:"variables"`
}

type CCQueueEvent struct {
	AttemptId int64  `json:"attempt_id"`
	Event     string `json:"event"`
	Result    string `json:"result"`
}

type IMEventWrapper interface {
	GetID() string
	GetUserID() string
	GetDomainID() int64
	IsEcho() bool
	GetPayload() IMEvent
	GetType() string
	JWTPayload() string
	DeviceID() string
	Via() string
}

type IMEvent interface {
	GetConversationID() string
	GetThreadID() string
	MessageID() string
	Sender() ImEndpoint
	Receivers() []ImEndpoint
	Message() Message
}

// MessageWrapper представляє кореневий об'єкт
type MessageWrapper[T IMEvent] struct {
	ID         string `json:"id"`
	Message    T      `json:"payload"`
	UserID     string `json:"user_id"`
	DomainID   int64  `json:"domain_id"`
	Echo       bool   `json:"echo"`
	jwtPayload string `json:"-"`
	deviceID   string `json:"-"`
	Type       string `json:"-"`
	via        string `json:"-"`
}

type IMBotControlGrantedEvent struct {
	ThreadID    string `json:"thread_id"`
	DomainID    int    `json:"domain_id"`
	MemberID    string `json:"member_id"`
	AutoLeave   bool   `json:"auto_leave"`
	IsResume    bool   `json:"is_resume"`
	ReleasedSub int    `json:"released_sub"`
	Sub         int    `json:"sub"`
	Reason      string `json:"reason"`
}

func (w MessageWrapper[T]) GetID() string                 { return w.ID }
func (w MessageWrapper[T]) GetUserID() string             { return w.UserID }
func (w MessageWrapper[T]) GetDomainID() int64            { return w.DomainID }
func (w MessageWrapper[T]) IsEcho() bool                  { return w.Echo }
func (w MessageWrapper[T]) GetPayload() IMEvent           { return w.Message }
func (w MessageWrapper[T]) GetType() string               { return w.Type }
func (w MessageWrapper[T]) JWTPayload() string            { return w.jwtPayload }
func (w *MessageWrapper[T]) SetJWTPayload(payload string) { w.jwtPayload = payload }
func (w MessageWrapper[T]) DeviceID() string              { return w.deviceID }
func (w *MessageWrapper[T]) SetDeviceID(deviceID string)  { w.deviceID = deviceID }
func (w *MessageWrapper[T]) SetVia(via string)            { w.via = via }
func (w MessageWrapper[T]) Via() string                   { return w.via }

// Message описує вкладений об'єкт повідомлення
type Message struct {
	ID             string           `json:"id"`
	ConversationID string           `json:"conversation_id,omitempty"`
	ThreadID       string           `json:"thread_id"`
	DomainID       int              `json:"domain_id"`
	From           ImEndpoint       `json:"from"`
	To             []ImEndpoint     `json:"to"`
	Text           string           `json:"text"`
	CreatedAt      int64            `json:"created_at"` // Unix timestamp у мілісекундах
	Subject        string           `json:"subject"`
	Description    string           `json:"description"`
	Type           string           `json:"type"`
	Contact        *Contact         `json:"contact,omitempty"`
	Location       *Location        `json:"location,omitempty"`
	Documents      []MessageFile    `json:"documents,omitempty"`
	System         *SystemIMMessage `json:"system,omitempty"`
}

type Contact struct {
	Name  string `json:"name"`
	Phone string `json:"phone"`
	Email string `json:"email"`
}

type Location struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Address   string  `json:"address"`
	Name      string  `json:"name"`
}

type MessageFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
	URL  string `json:"url"`
}

type SystemIMMessage struct {
	Type     string         `json:"type,omitempty"`
	Sub      int            `json:"sub"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// MetadataString returns the metadata value under key as a string, or "" when the key is
// absent or not a string.
func (s *SystemIMMessage) MetadataString(key string) string {
	if s == nil {
		return ""
	}

	if v, ok := s.Metadata[key].(string); ok {
		return v
	}

	return ""
}

// IMSystemTypeIdentityLinked is the system message im-thread writes into the surviving thread
// when a guest (anonymous) client logs in and its thread membership is handed over to the
// authenticated contact. The metadata carries the IMIdentityLinked* keys below.
const IMSystemTypeIdentityLinked string = "identity_linked"

// Metadata keys of an IMSystemTypeIdentityLinked system message.
const (
	IMIdentityLinkedSourceMemberID  string = "source_member_id"
	IMIdentityLinkedSourceSub       string = "source_sub"
	IMIdentityLinkedTargetMemberID  string = "target_member_id"
	IMIdentityLinkedTargetContactID string = "target_contact_id"
	IMIdentityLinkedTargetSub       string = "target_sub"
	IMIdentityLinkedTargetIss       string = "target_iss"
	IMIdentityLinkedTargetName      string = "target_name"
)

// IMEventRoleOwner is the thread role of an owner as carried by im-delivery message events
// (from.role): im-thread's own numbering, where owner is 4. It differs from the gateway API
// ThreadRole enum (ROLE_OWNER = 3).
const IMEventRoleOwner int = 4

func (m Message) GetConversationID() string { return m.ConversationID }
func (m Message) GetThreadID() string       { return m.ThreadID }
func (m Message) MessageID() string         { return m.ID }
func (m Message) Sender() ImEndpoint        { return m.From }
func (m Message) Receivers() []ImEndpoint   { return m.To }
func (m Message) Message() Message          { return m }

type SystemMessageOutbound struct {
	Type     string         `json:"type"`
	Text     string         `json:"text"`
	Metadata map[string]any `json:"metadata"`
}

// From описує відправника
type ImEndpoint struct {
	ID       string `json:"id"`
	Type     int    `json:"type"`
	Sub      string `json:"sub"`
	Issuer   string `json:"issuer"`
	Name     string `json:"name"`
	MemberID string `json:"member_id"`
	Role     int    `json:"role"`
	IsBot    bool   `json:"is_bot"`
}

func (e *ImEndpoint) GateType() IMGateType { return IMGateTypeFromString(e.Issuer) }

type InteractiveCallback struct {
	DomainID       int
	ConversationID string     `json:"conversation_id,omitempty"`
	ReactedBy      ImEndpoint `json:"reacted_by"`
	Receiver       ImEndpoint `json:"receiver"`
	InReplyTo      string     `json:"in_reply_to"`
	ThreadID       string     `json:"thread_id"`
	ButtonCode     string     `json:"button_code"`
	CallbackData   string     `json:"callback_data"`
	ReactedAt      time.Time  `json:"reacted_at"`
}

func (c InteractiveCallback) GetConversationID() string { return c.ConversationID }
func (c InteractiveCallback) GetThreadID() string       { return c.ThreadID }
func (c InteractiveCallback) MessageID() string         { return c.InReplyTo }
func (c InteractiveCallback) Sender() ImEndpoint        { return c.ReactedBy }
func (c InteractiveCallback) Message() Message          { return Message{Text: c.ButtonCode} }
func (c InteractiveCallback) Receivers() []ImEndpoint   { return []ImEndpoint{c.Receiver} }
func (c InteractiveCallback) System() any               { return nil }

type BotControlReleased struct {
	ConversationID string `json:"conversation_id,omitempty"`
	ThreadID       string `json:"thread_id"`
	DomainID       int64  `json:"domain_id"`
	MemberID       string `json:"member_id"`
	NextMemberID   string `json:"next_member_id,omitempty"`
	Reason         string `json:"reason"`
	Sub            int    `json:"sub"`
}

func (b BotControlReleased) GetConversationID() string { return b.ConversationID }
func (b BotControlReleased) GetThreadID() string       { return b.ThreadID }
func (b BotControlReleased) MessageID() string         { return "" }
func (b BotControlReleased) Sender() ImEndpoint        { return ImEndpoint{} }
func (b BotControlReleased) Receivers() []ImEndpoint   { return nil }
func (b BotControlReleased) Message() Message          { return Message{} }

type ReportFlowLost struct {
	ThreadID       string `json:"thread_id" db:"thread_id"`
	ConversationID string `json:"conversation_id" db:"conversation_id"`
	MemberID       string `json:"member_id" db:"member_id"`
}
