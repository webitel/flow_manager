package emailevent

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/webitel/webitel-go-kit/infra/pubsub/rabbitmq"

	"github.com/webitel/flow_manager/model"
)

// fakeInbox returns errs in turn, then succeeds; onCall runs before each insert.
type fakeInbox struct {
	errs   []int
	calls  int
	onCall func(call int)
}

func (f *fakeInbox) Insert(context.Context, *model.EmailEvent) (bool, *model.AppError) {
	f.calls++
	if f.onCall != nil {
		f.onCall(f.calls)
	}
	if f.calls > len(f.errs) {
		return true, nil
	}

	return false, model.NewAppError("test", "test", nil, "db", f.errs[f.calls-1])
}

const validEvent = `{"event_id": "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", "event_type": "email.message.inbound",
  "schema_version": 1, "domain_id": 1, "profile_id": 2, "thread_id": 4, "message_id": 5,
  "snapshot": {"message_kind": "regular", "thread_kind": "regular"}}`

func TestConsumerHandlesDeliveries(t *testing.T) {
	const transient, invalidData = http.StatusInternalServerError, http.StatusBadRequest
	forever := make([]int, 1000)
	for i := range forever {
		forever[i] = transient
	}

	tests := []struct {
		name     string
		body     string
		errs     []int
		cancelAt int // the delivery is cancelled on this insert, like a closed channel
		inserts  int
		wantErr  error // nil acknowledges the delivery
	}{
		{name: "invalid payload", body: `{"event_type": "x"}`, wantErr: rabbitmq.ErrConsumerReject},
		{name: "stored", body: validEvent, inserts: 1},
		{name: "transient errors are retried", body: validEvent, errs: []int{transient, transient}, inserts: 3},
		{name: "invalid data", body: validEvent, errs: []int{invalidData}, inserts: 1, wantErr: rabbitmq.ErrConsumerReject},
		{name: "closed channel stops retries", body: validEvent, errs: forever, cancelAt: 3, inserts: 3, wantErr: context.Canceled},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			inbox := &fakeInbox{errs: tt.errs, onCall: func(call int) {
				if call == tt.cancelAt {
					cancel()
				}
			}}
			c := &consumer{inbox: inbox, log: testLog, minBackoff: time.Millisecond, maxBackoff: time.Millisecond}

			err := c.handle(ctx, amqp.Delivery{Body: []byte(tt.body)})
			if inbox.calls != tt.inserts || !errors.Is(err, tt.wantErr) || (tt.wantErr == nil) != (err == nil) {
				t.Fatalf("inserts %d, err %v; want %d, %v", inbox.calls, err, tt.inserts, tt.wantErr)
			}
		})
	}
}
