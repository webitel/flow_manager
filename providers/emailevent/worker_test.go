package emailevent

import (
	"context"
	"net/http"
	"testing"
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
