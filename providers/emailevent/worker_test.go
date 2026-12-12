package emailevent

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/store"
)

// acceptStore answers MarkAccepted with results in turn; a zero result is a
// database error.
type acceptStore struct {
	store.EmailEventStore
	results []model.EmailEventAcceptResult
	calls   int
}

func (s *acceptStore) MarkAccepted(context.Context, string, string) (model.EmailEventAcceptResult, *model.AppError) {
	result := s.results[s.calls]
	s.calls++
	if result == 0 {
		return 0, model.NewAppError("test", "test", nil, "db", http.StatusInternalServerError)
	}

	return result, nil
}

// Only a lost lease may cancel a Flow that already started.
func TestWorkerAcceptKeepsStartedFlow(t *testing.T) {
	tests := []struct {
		name      string
		results   []model.EmailEventAcceptResult
		cancelled bool
	}{
		{"ownership lost", []model.EmailEventAcceptResult{model.EmailEventAcceptOwnershipLost}, true},
		{"already accepted", []model.EmailEventAcceptResult{model.EmailEventAcceptAlready}, false},
		{"database error is retried", []model.EmailEventAcceptResult{0, model.EmailEventAcceptApplied}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &acceptStore{results: tt.results}
			w := &worker{srv: &Server{store: st}, log: testLog, minBackoff: time.Millisecond, maxBackoff: time.Millisecond}
			flowId := int64(1)
			conn := NewConnection(context.Background(), "flow-1", &InboundMessage{FlowId: &flowId}, testLog)
			uncounted := false
			conn.onClose = func() { uncounted = true }

			w.accept(context.Background(), &model.EmailEvent{EventId: "e"}, conn, testLog)

			// The Flow stays counted until the router closes it after flow.Route.
			if st.calls != len(tt.results) || (conn.Context().Err() != nil) != tt.cancelled || uncounted {
				t.Fatalf("calls %d, flow cancelled %v; want %d, %v", st.calls, conn.Context().Err() != nil, len(tt.results), tt.cancelled)
			}
		})
	}
}

// launch bounds the schema load by flowStartTimeout; a failed or stopped launch
// closes the connection, which uncounts its Flow.
func TestWorkerLaunch(t *testing.T) {
	waitCtx := func(ctx context.Context) *model.AppError {
		<-ctx.Done()
		return model.NewAppError("test", "test", nil, ctx.Err().Error(), http.StatusGatewayTimeout)
	}
	tests := []struct {
		name     string
		launch   func(context.Context) *model.AppError
		stopAt   time.Duration // 0: the worker is not stopped
		want     launchOutcome
		wantTime time.Duration
		closed   bool
	}{
		{name: "started", launch: func(context.Context) *model.AppError { return nil }, want: outcomeStarted},
		{name: "schema load timed out", launch: waitCtx, want: outcomeFailed, wantTime: flowStartTimeout, closed: true},
		{name: "stopped", launch: waitCtx, stopAt: time.Second, want: outcomeStopped, wantTime: time.Second, closed: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tt.stopAt > 0 {
					time.AfterFunc(tt.stopAt, cancel)
				}
				launcher := launcherFunc(func(ctx context.Context, _ model.EmailConnection) *model.AppError { return tt.launch(ctx) })
				w := &worker{srv: &Server{launcher: launcher}, log: testLog}
				flowId := int64(1)
				conn := NewConnection(context.Background(), "flow-1", &InboundMessage{FlowId: &flowId}, testLog)
				closed := false
				conn.onClose = func() { closed = true }

				start := time.Now()
				got, _ := w.launch(ctx, conn)
				if elapsed := time.Since(start); got != tt.want || elapsed != tt.wantTime || closed != tt.closed {
					t.Fatalf("outcome %d after %s, closed %v; want %d after %s, %v", got, elapsed, closed, tt.want, tt.wantTime, tt.closed)
				}
				conn.Close()
			})
		})
	}
}
