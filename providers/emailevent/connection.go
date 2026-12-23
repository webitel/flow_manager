package emailevent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/tidwall/gjson"

	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
)

// Connection hands one Inbox event to the email router.
type Connection struct {
	mu                 sync.RWMutex
	event              *InboundMessage
	initialFromAddress string
	nodeId             string
	schemaId           int
	variables          model.Variables
	ctx                context.Context //nolint:containedctx // Context(); cancelled by Close
	cancel             context.CancelFunc
	log                *wlog.Logger
	// onClose runs once: when the Flow ends or its launch fails.
	onClose   func()
	closeOnce sync.Once
}

// maxRoutingAddressSize is the RFC 5321 mailbox limit; webitel-emails cuts only longer addresses.
const maxRoutingAddressSize = 254

// NewConnection needs an event with flow_id. ctx belongs to the server, so the
// Flow outlives the worker.
func NewConnection(ctx context.Context, nodeId string, event *InboundMessage, log *wlog.Logger) *Connection {
	ctx, cancel := context.WithCancel(ctx)

	return &Connection{
		event:              event,
		initialFromAddress: RoutingFromAddress(event),
		nodeId:             nodeId,
		schemaId:           int(*event.FlowId),
		variables:          variables(event),
		ctx:                ctx,
		cancel:             cancel,
		log: log.With(
			wlog.Namespace("context"),
			wlog.String("email_event_id", event.EventId),
			wlog.Int64("email_thread_id", event.ThreadId),
			wlog.Int64("email_message_id", event.MessageId),
		),
	}
}

// variables keeps the names and formats of the IMAP connection, so existing
// schemas read them unchanged.
func variables(event *InboundMessage) model.Variables {
	s := event.Snapshot
	vars := model.Variables{
		"message_id":  s.InternetMessageId,
		"from":        addresses(s.From),
		"to":          addresses(s.To),
		"cc":          addresses(s.Cc),
		"sender":      addresses(s.Sender),
		"reply_to":    addresses(s.ReplyTo),
		"in_reply_to": s.InReplyTo,
		"subject":     s.Subject,
		"body":        s.BodyText,

		"email_event_id":   event.EventId,
		"email_profile_id": strconv.FormatInt(event.ProfileId, 10),
		"email_thread_id":  strconv.FormatInt(event.ThreadId, 10),
		"email_message_id": strconv.FormatInt(event.MessageId, 10),
		"body_truncated":   strconv.FormatBool(s.BodyTextTruncated),

		"from_truncated":        strconv.FormatBool(s.FromTruncated),
		"sender_truncated":      strconv.FormatBool(s.SenderTruncated),
		"reply_to_truncated":    strconv.FormatBool(s.ReplyToTruncated),
		"to_truncated":          strconv.FormatBool(s.ToTruncated),
		"cc_truncated":          strconv.FormatBool(s.CcTruncated),
		"attachments_truncated": strconv.FormatBool(s.AttachmentsTruncated),
	}

	if len(s.Attachments) != 0 {
		// The JSON of model.File, as the IMAP path sets it.
		files := make([]model.File, 0, len(s.Attachments))
		for _, a := range s.Attachments {
			files = append(files, model.File{Id: int(a.Id), Name: a.Name, Size: a.Size, MimeType: a.Mime, Channel: model.FileChannelMail})
		}
		if attachments, err := json.Marshal(files); err == nil {
			vars["attachments"] = string(attachments)
		}
	}
	if s.ContactId != nil {
		vars["wbt_contact_id"] = strconv.FormatInt(*s.ContactId, 10)
	}

	return vars
}

func addresses(list []Address) string {
	values := make([]string, 0, len(list))
	for _, a := range list {
		values = append(values, a.Address)
	}

	return strings.Join(values, ",")
}

func (c *Connection) Type() model.ConnectionType {
	return model.ConnectionTypeEmail
}

func (c *Connection) Id() string {
	return c.event.EventId
}

func (c *Connection) NodeId() string {
	return c.nodeId
}

func (c *Connection) DomainId() int64 {
	return c.event.DomainId
}

func (c *Connection) EventId() string {
	return c.event.EventId
}

func (c *Connection) ThreadId() int64 {
	return c.event.ThreadId
}

// RoutingFromAddress is the normalized first From of the event, the routing key of the history;
// "" when From is missing, longer than an address can be or not an address.
func RoutingFromAddress(event *InboundMessage) string {
	if len(event.Snapshot.From) == 0 || len(event.Snapshot.From[0].Address) > maxRoutingAddressSize {
		return ""
	}

	return model.NormalizeEmailRoutingAddress(event.Snapshot.From[0].Address)
}

func (c *Connection) InitialFromAddress() string {
	return c.initialFromAddress
}

func (c *Connection) SchemaId() int {
	return c.schemaId
}

func (c *Connection) Context() context.Context {
	return c.ctx
}

func (c *Connection) Log() *wlog.Logger {
	return c.log
}

// Email is nil: the event has no cc_email row behind it.
func (c *Connection) Email() *model.Email {
	return nil
}

func (c *Connection) Reply(string) (*model.Email, *model.AppError) {
	return nil, model.NewAppError("EmailEvent.Reply", "email_event.reply.not_supported", nil,
		"reply is not supported for email-service events", http.StatusNotImplemented)
}

func (c *Connection) Get(name string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if idx := strings.Index(name, "."); idx > 0 {
		if v, ok := c.variables[name[:idx]]; ok {
			return gjson.Get(fmt.Sprintf("%v", v), name[idx+1:]).String(), true
		}
	}

	v, ok := c.variables[name]
	if !ok {
		return "", false
	}

	return fmt.Sprintf("%v", v), ok
}

func (c *Connection) Set(_ context.Context, vars model.Variables) (model.Response, *model.AppError) {
	c.mu.Lock()
	defer c.mu.Unlock()

	maps.Copy(c.variables, vars)

	return model.CallResponseOK, nil
}

func (c *Connection) Variables() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	vars := make(map[string]string, len(c.variables))
	for k, v := range c.variables {
		vars[k] = fmt.Sprintf("%v", v)
	}

	return vars
}

func (c *Connection) ParseText(text string, ops ...model.ParseOption) string {
	return model.ParseText(c, text, ops...)
}

// Close cancels the Flow and uncounts it once; the router calls it after
// flow.Route returns.
func (c *Connection) Close() *model.AppError {
	c.cancel()
	c.closeOnce.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
	})

	return nil
}
