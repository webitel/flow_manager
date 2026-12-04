package emailevent

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/webitel/flow_manager/gen/cc"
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

type fakeWaker struct {
	err   error
	res   *cc.EmailWakeUpResponse
	calls []*cc.EmailWakeUpRequest
}

func (f *fakeWaker) EmailWakeUp(_ context.Context, in *cc.EmailWakeUpRequest) (*cc.EmailWakeUpResponse, error) {
	f.calls = append(f.calls, in)
	if f.err != nil {
		return nil, f.err
	}
	if f.res != nil {
		return f.res, nil
	}
	return &cc.EmailWakeUpResponse{Result: cc.EmailWakeUpResponse_RESULT_NOOP}, nil
}

// settleStore records which write settled the event; route is what InitRoute returns.
type settleStore struct {
	store.EmailEventStore
	settled  string
	route    model.EmailRoute
	needed   bool
	fallback *int32
	due      time.Duration
}

func (s *settleStore) InitRoute(_ context.Context, _, eventId string, needed bool, fallback *int32, _ string, due time.Duration) (*model.EmailRoute, *model.AppError) {
	s.needed, s.fallback, s.due = needed, fallback, due
	if s.route.State != model.EmailRouteUnset {
		return &s.route, nil
	}
	if !needed {
		return &model.EmailRoute{EventId: eventId, State: model.EmailRouteNotNeeded}, nil
	}

	return &model.EmailRoute{EventId: eventId, State: model.EmailRoutePending, FallbackQueueId: fallback}, nil
}

func (s *settleStore) MarkAccepted(context.Context, string, string) (model.EmailEventAcceptResult, *model.AppError) {
	s.settled = "accepted"
	return model.EmailEventAcceptApplied, nil
}

func (s *settleStore) Release(context.Context, string, string, string, time.Duration) (bool, *model.AppError) {
	s.settled = "released"
	return true, nil
}

func (s *settleStore) MarkFailed(context.Context, string, string, string) (bool, *model.AppError) {
	s.settled = "failed"
	return true, nil
}

// Wake-up runs for every event before its Flow; only an unretriable error fails the event.
func TestWorkerWakesUpBeforeFlow(t *testing.T) {
	tests := map[string]struct {
		err  error
		want string
	}{
		"accepted without a flow": {nil, "accepted"},
		"unavailable is retried":  {status.Error(codes.Unavailable, "down"), "released"},
		"deadline is retried":     {status.Error(codes.DeadlineExceeded, "slow"), "released"},
		"event conflict fails":    {status.Error(codes.AlreadyExists, "cc.email_wakeup.event_conflict"), "failed"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			st, waker := &settleStore{}, &fakeWaker{err: tt.err}
			w := &worker{srv: &Server{store: st, waker: waker}, log: testLog, minBackoff: time.Millisecond, maxBackoff: time.Millisecond}

			w.process(context.Background(), &model.EmailEvent{EventId: "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", Payload: []byte(eventWithoutFlow)})

			if st.settled != tt.want || len(waker.calls) != 1 {
				t.Fatalf("settled %q after %d wake-ups; want %q after 1", st.settled, len(waker.calls), tt.want)
			}
			if in := waker.calls[0]; in.GetDomainId() != 1 || in.GetThreadId() != 4 || in.GetEmailEventId() != "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60" {
				t.Fatalf("wake-up request %v", in)
			}
		})
	}
}

func TestWorkerWithoutFlowStartsImmediateFallback(t *testing.T) {
	fallback := int32(7)
	st := &settleStore{}
	w := &worker{
		srv: &Server{
			store: st,
			waker: &fakeWaker{res: &cc.EmailWakeUpResponse{
				Result: cc.EmailWakeUpResponse_RESULT_NOT_ACTIVE, FallbackQueueId: &fallback,
			}},
			cfg: model.EmailEventsSettings{RouteTimeout: time.Minute},
		},
		log: testLog, minBackoff: time.Millisecond, maxBackoff: time.Millisecond,
	}

	w.process(context.Background(), &model.EmailEvent{
		EventId: "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", Payload: []byte(eventWithoutFlow),
	})

	if st.settled != "accepted" || !st.needed || st.fallback == nil || *st.fallback != fallback || st.due != 0 {
		t.Fatalf("route without Flow: settled=%q needed=%v fallback=%v due=%v",
			st.settled, st.needed, st.fallback, st.due)
	}
}

const eventWithoutFlow = `{"event_id": "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", "event_type": "email.message.inbound",
  "schema_version": 1, "domain_id": 1, "profile_id": 2, "thread_id": 4, "message_id": 5,
  "snapshot": {"message_kind": "regular", "thread_kind": "regular"}}`

// A retried event starts its Flow only while the Flow may still choose the queue.
func TestWorkerLaunchesFlowOnlyBeforeRouteDecided(t *testing.T) {
	tests := []struct {
		route  model.EmailRoute
		launch bool
	}{
		{model.EmailRoute{State: model.EmailRouteNotNeeded}, true},
		{model.EmailRoute{State: model.EmailRoutePending}, true},
		{model.EmailRoute{State: model.EmailRoutePending, DuePassed: true}, false},
		{model.EmailRoute{State: model.EmailRouteJoining}, false},
		{model.EmailRoute{State: model.EmailRouteResolving, DuePassed: true}, false},
		{model.EmailRoute{State: model.EmailRouteRouted}, false},
		{model.EmailRoute{State: model.EmailRouteUnrouted, DuePassed: true}, false},
	}

	for _, tt := range tests {
		if got := launchFlow(&tt.route); got != tt.launch {
			t.Errorf("%s (due passed %v): launch %v, want %v", tt.route.State, tt.route.DuePassed, got, tt.launch)
		}

		if tt.launch {
			continue
		}
		// The event is accepted without handing a connection to the router.
		st := &settleStore{route: tt.route}
		w := &worker{srv: &Server{store: st, waker: &fakeWaker{}}, log: testLog, minBackoff: time.Millisecond, maxBackoff: time.Millisecond}
		w.process(context.Background(), &model.EmailEvent{EventId: "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", Payload: []byte(eventWithFlow)})
		if st.settled != "accepted" {
			t.Errorf("%s: settled %q, want accepted", tt.route.State, st.settled)
		}
	}
}

const eventWithFlow = `{"event_id": "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", "event_type": "email.message.inbound",
  "schema_version": 1, "domain_id": 1, "profile_id": 2, "flow_id": 3, "thread_id": 4, "message_id": 5,
  "snapshot": {"message_kind": "regular", "thread_kind": "regular"}}`

// The Flow learns the fallback queue, and an empty value when there is none.
func TestWorkerPassesFallbackQueue(t *testing.T) {
	fallback := int32(7)
	tests := map[string]struct {
		res  *cc.EmailWakeUpResponse
		want string
	}{
		"not active":    {&cc.EmailWakeUpResponse{Result: cc.EmailWakeUpResponse_RESULT_NOT_ACTIVE, FallbackQueueId: &fallback}, "7"},
		"active thread": {&cc.EmailWakeUpResponse{Result: cc.EmailWakeUpResponse_RESULT_WOKEN}, ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			st := &settleStore{}
			got := make(chan string, 1)
			launcher := launcherFunc(func(_ context.Context, conn model.EmailConnection) *model.AppError {
				v, ok := conn.Get("cc_fallback_queue_id")
				if !ok {
					v = "<unset>"
				}
				got <- v
				return nil
			})
			s := &Server{store: st, waker: &fakeWaker{res: tt.res}, log: testLog, launcher: launcher, ctx: context.Background()}
			w := &worker{srv: s, log: testLog, minBackoff: time.Millisecond, maxBackoff: time.Millisecond}

			w.process(context.Background(), &model.EmailEvent{EventId: "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", Payload: []byte(eventWithFlow)})
			if v := <-got; v != tt.want || st.settled != "accepted" {
				t.Fatalf("cc_fallback_queue_id %q, settled %q; want %q, accepted", v, st.settled, tt.want)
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
