package emailevent

import (
	"context"
	"fmt"

	"github.com/webitel/webitel-go-kit/infra/pubsub/rabbitmq"
)

// Topology of email-service events; every object is durable and its parameters
// match docs/events.md of email-service, since a redeclare with others fails.
const (
	Exchange                = "email.events"
	InboundQueue            = "flow.email.inbound"
	DeadLetterExchange      = "flow.email.inbound.dlx"
	InboundDeadLetterQueue  = "flow.email.inbound.dlq"
	HeaderEventId           = "x-event-id"
	deadLetterAnyRoutingKey = ""
)

// deliveryLimit is fixed: the argument of a quorum queue cannot change, and a
// delivery-limit policy can only lower it.
const deliveryLimit = 20

// inboundQueue is the consumed queue; deliveryLimit moves an event that keeps
// coming back unacknowledged to the dead letter queue.
func inboundQueue() (*rabbitmq.QueueConfig, error) {
	return rabbitmq.NewQueueConfig(InboundQueue,
		rabbitmq.WithQueueTypeQuorum(),
		rabbitmq.WithQueueArgument("x-dead-letter-exchange", DeadLetterExchange),
		rabbitmq.WithQueueArgument("x-delivery-limit", deliveryLimit),
	)
}

// declare creates the topology; the connection replays it after a reconnect,
// but only once it succeeded, so callers retry a failure.
func declare(ctx context.Context, conn *rabbitmq.Connection, inbound *rabbitmq.QueueConfig) error {
	exchange, err := rabbitmq.NewExchangeConfig(Exchange, rabbitmq.ExchangeTypeTopic)
	if err != nil {
		return err
	}
	deadLetter, err := rabbitmq.NewExchangeConfig(DeadLetterExchange, rabbitmq.ExchangeTypeFanout)
	if err != nil {
		return err
	}
	deadLetterQueue, err := rabbitmq.NewQueueConfig(InboundDeadLetterQueue, rabbitmq.WithQueueTypeQuorum())
	if err != nil {
		return err
	}

	for _, e := range []*rabbitmq.ExchangeConfig{exchange, deadLetter} {
		if err := conn.DeclareExchange(ctx, e); err != nil {
			return fmt.Errorf("declare exchange %s: %w", e.Name, err)
		}
	}
	if err := conn.DeclareQueue(ctx, inbound, exchange, InboundMessageRoutingKey); err != nil {
		return fmt.Errorf("declare queue %s: %w", inbound.Name, err)
	}
	if err := conn.DeclareQueue(ctx, deadLetterQueue, nil, ""); err != nil {
		return fmt.Errorf("declare queue %s: %w", deadLetterQueue.Name, err)
	}
	// DeclareQueue skips an empty routing key, which the fanout binding uses.
	if err := conn.BindQueue(deadLetterQueue.Name, deadLetterAnyRoutingKey, deadLetter.Name, false, nil); err != nil {
		return fmt.Errorf("bind queue %s: %w", deadLetterQueue.Name, err)
	}

	return nil
}
