package emailevent

import (
	"context"
	"fmt"
	"net/http"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"go.opentelemetry.io/otel/trace"

	"github.com/webitel/webitel-go-kit/infra/pubsub/rabbitmq"
	"github.com/webitel/webitel-go-kit/pkg/logging"
	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
)

const (
	retryInitialInterval = time.Second
	retryMaxInterval     = 30 * time.Second
	shutdownTimeout      = 10 * time.Second
	redeclareInterval    = 30 * time.Second
)

// inboxWriter is the part of the Inbox store the consumer needs.
type inboxWriter interface {
	Insert(ctx context.Context, e *model.EmailEvent) (bool, *model.AppError)
}

// consumer moves events from RabbitMQ to the Inbox; a delivery is acknowledged
// only after its row is committed.
type consumer struct {
	url        string
	tag        string
	cfg        model.EmailEventsSettings
	inbox      inboxWriter
	log        *wlog.Logger
	kitLog     *logging.Logger
	minBackoff time.Duration
	maxBackoff time.Duration
}

func newConsumer(url, nodeId, runId string, cfg model.EmailEventsSettings, inbox inboxWriter, log *wlog.Logger, otelLogs bool) *consumer {
	// go-kit logs only through OpenTelemetry, which is configured with it.
	kitLog := logging.Bootstrap()
	if otelLogs {
		kitLog = logging.New()
	}

	return &consumer{
		url:        url,
		tag:        nodeId + "/" + runId,
		cfg:        cfg,
		inbox:      inbox,
		log:        log.With(wlog.String("component", "email_events_consumer")),
		kitLog:     kitLog,
		minBackoff: retryInitialInterval,
		maxBackoff: retryMaxInterval,
	}
}

// Run consumes until ctx is done; an unavailable broker never fails it.
func (c *consumer) Run(ctx context.Context) {
	defer c.log.Info("email events consumer stopped")

	queue, err := inboundQueue(c.cfg.DeliveryLimit)
	if err != nil {
		c.log.Error("email events queue config", wlog.Err(err))
		return
	}
	connCfg, err := rabbitmq.NewConfig(c.url, rabbitmq.WithLazyConnect(true))
	if err != nil {
		c.log.Error("email events broker config", wlog.Err(err))
		return
	}
	consumerCfg, err := rabbitmq.NewConsumerConfig(c.tag,
		rabbitmq.WithConsumerPrefetch(c.cfg.Prefetch),
		rabbitmq.WithConsumerProcessingTimeout(0),
		rabbitmq.WithConsumerRedeliverOnCancel(true),
	)
	if err != nil {
		c.log.Error("email events consumer config", wlog.Err(err))
		return
	}

	conn, err := rabbitmq.NewConnection(connCfg, c.kitLog)
	if err != nil {
		c.log.Error("email events broker connection", wlog.Err(err))
		return
	}
	defer conn.Close()

	var backoff time.Duration
	for {
		err := declare(ctx, conn, queue)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		backoff = c.next(backoff)
		c.log.Warn("email events topology not declared", wlog.Duration("retry_in", backoff), wlog.Err(err))
		if !sleep(ctx, backoff) {
			return
		}
	}

	mc := rabbitmq.NewConsumer(conn, queue, consumerCfg, c.handle, c.kitLog)
	if err := mc.Start(ctx); err != nil {
		c.log.Error("email events consumer start", wlog.Err(err))
		return
	}
	c.log.Info("email events consumer started", wlog.String("queue", InboundQueue), wlog.String("consumer_tag", c.tag))

	// go-kit restores the topology only after a reconnect, so a queue deleted on
	// a live connection is declared again here.
	ticker := time.NewTicker(redeclareInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-ticker.C:
			if err := declare(ctx, conn, queue); err != nil && ctx.Err() == nil {
				c.log.Warn("email events topology not declared", wlog.Err(err))
			}
		}
	}

	// Handlers are cancelled with ctx, so in-flight deliveries end quickly.
	stopCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := mc.Shutdown(stopCtx); err != nil {
		c.log.Warn("email events consumer shutdown", wlog.Err(err))
	}
}

// handle stores one delivery: nil acknowledges it, rabbitmq.ErrReject sends it
// to the dead letter queue, and a cancelled ctx leaves it for redelivery.
func (c *consumer) handle(ctx context.Context, d amqp.Delivery) error {
	headerId := headerString(d.Headers[HeaderEventId])
	log := c.log.With(wlog.String("email_event_id", headerId))

	event, err := Decode(d.Body)
	if err == nil && headerId != "" && headerId != event.EventId {
		err = fmt.Errorf("header %s %q differs from event_id %q", HeaderEventId, headerId, event.EventId)
	}
	if err != nil {
		return c.reject(d, log, "invalid_event", err)
	}

	row := &model.EmailEvent{
		EventId:       event.EventId,
		DomainId:      event.DomainId,
		EventType:     event.EventType,
		SchemaVersion: event.SchemaVersion,
		ThreadId:      event.ThreadId,
		MessageId:     event.MessageId,
		FlowId:        event.FlowId,
		Payload:       d.Body,
	}
	fields := []wlog.Field{
		wlog.String("email_event_id", event.EventId),
		wlog.Int64("domain_id", event.DomainId),
		wlog.Int64("email_thread_id", event.ThreadId),
		wlog.Int64("email_message_id", event.MessageId),
	}
	if sc := trace.SpanContextFromContext(ctx); sc.HasTraceID() {
		fields = append(fields, wlog.String("trace_id", sc.TraceID().String()))
	}
	log = c.log.With(fields...)

	var backoff time.Duration
	for {
		inserted, appErr := c.inbox.Insert(ctx, row)
		switch {
		case appErr == nil:
			if inserted {
				log.Info("email event stored in the inbox")
			} else {
				log.Debug("email event already in the inbox")
			}

			return nil
		case appErr.StatusCode == http.StatusBadRequest:
			return c.reject(d, log, "invalid_data", appErr)
		case ctx.Err() != nil:
			return ctx.Err()
		}

		backoff = c.next(backoff)
		log.Warn("email event inbox write failed", wlog.Duration("retry_in", backoff), wlog.Err(appErr))
		if !sleep(ctx, backoff) {
			return ctx.Err()
		}
	}
}

// reject marks a delivery that no retry can store for the dead letter queue.
func (c *consumer) reject(d amqp.Delivery, log *wlog.Logger, category string, reason error) error {
	log.Warn("email event sent to the dead letter queue",
		wlog.String("category", category), wlog.String("routing_key", d.RoutingKey), wlog.Err(reason))

	return fmt.Errorf("%w: %s: %w", rabbitmq.ErrReject, category, reason)
}

func (c *consumer) next(backoff time.Duration) time.Duration {
	return nextBackoff(backoff, c.minBackoff, c.maxBackoff)
}

// nextBackoff doubles the previous pause within [lo, hi].
func nextBackoff(prev, lo, hi time.Duration) time.Duration {
	return min(max(2*prev, lo), hi)
}

func headerString(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	default:
		return ""
	}
}

// sleep waits for d and reports whether ctx is still running.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
