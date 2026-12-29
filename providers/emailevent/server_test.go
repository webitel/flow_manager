package emailevent

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/store"
)

// The package starts background goroutines; none may outlive its tests.
func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

// launcherFunc stands in for the email router.
type launcherFunc func(ctx context.Context, conn model.EmailConnection) *model.AppError

func (f launcherFunc) LaunchEmailEvent(ctx context.Context, conn model.EmailConnection) *model.AppError {
	return f(ctx, conn)
}

func newTestServer(t *testing.T, st store.EmailEventStore, timeout time.Duration) *Server {
	t.Helper()

	cfg := model.EmailEventsSettings{Prefetch: 1, Workers: 1,
		Retention: time.Hour, CleanupInterval: time.Hour, CleanupBatch: 1,
		RouteTimeout: time.Minute, RouteWatcherInterval: time.Second, RouteWatcherBatch: 1, RouteLease: time.Minute,
		RouteRetryMaxInterval: time.Minute, RouteMaxAttempts: 1}
	s, err := NewServer("flow-1", cfg, "amqp://localhost", st, &fakeWaker{}, nil, testLog, false)
	if err != nil {
		t.Fatal(err)
	}
	s.stopTimeout = timeout

	return s
}

// A running Flow, e.g. in joinQueue, finishes before Stop cancels it; one that
// outlives stopTimeout is cancelled; a lost lease keeps it counted until it returns.
func TestServerStopWaitsForFlows(t *testing.T) {
	tests := []struct {
		name          string
		flowTime      time.Duration
		leaseLost     bool
		wantCancelled bool
		wantStop      time.Duration
	}{
		{name: "finishes in time", flowTime: 50 * time.Millisecond, wantStop: 50 * time.Millisecond},
		{name: "cancelled at timeout", flowTime: time.Hour, wantCancelled: true, wantStop: 200 * time.Millisecond},
		{name: "lost lease", flowTime: time.Hour, leaseLost: true, wantCancelled: true, wantStop: 100 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestServer(t, nil, 200*time.Millisecond)
				flowId := int64(1)
				conn := NewConnection(s.ctx, "flow-1", &InboundMessage{FlowId: &flowId}, testLog)
				s.flows.Add(1)
				conn.onClose = s.flows.Done

				var cancelled atomic.Bool
				done := make(chan struct{})
				go func() {
					defer close(done)
					defer conn.Close()
					select {
					case <-time.After(tt.flowTime):
					case <-conn.Context().Done():
						cancelled.Store(true)
						time.Sleep(100 * time.Millisecond) // flow.Route returning
					}
				}()
				if tt.leaseLost {
					conn.cancel() // as the worker does
				}

				start := time.Now()
				s.Stop()
				elapsed := time.Since(start)
				<-done
				if cancelled.Load() != tt.wantCancelled || elapsed != tt.wantStop {
					t.Fatalf("cancelled %v after %s; want %v after %s", cancelled.Load(), elapsed, tt.wantCancelled, tt.wantStop)
				}
			})
		})
	}
}

// Stop returns at stopTimeout even if a worker ignores the cancellation.
func TestServerStopIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestServer(t, nil, 100*time.Millisecond)
		block := make(chan struct{})
		defer close(block)
		s.spawn(func(context.Context) { <-block })

		start := time.Now()
		s.Stop()
		if elapsed := time.Since(start); elapsed != 100*time.Millisecond {
			t.Fatalf("Stop returned after %s; want 100ms", elapsed)
		}
	})
}

// claimStore hands out one row and holds MarkAccepted until release.
type claimStore struct {
	store.EmailEventStore
	row         *model.EmailEvent
	claims      atomic.Int32
	accepting   chan struct{}
	release     chan struct{}
	acceptCtxOk atomic.Bool
}

func (s *claimStore) Claim(context.Context, string, time.Duration) (*model.EmailEvent, *model.AppError) {
	if s.claims.Add(1) == 1 {
		return s.row, nil
	}

	return nil, nil
}

func (s *claimStore) InitRoute(_ context.Context, _, eventId string, _ bool, _ *int32, _ string, _ time.Duration) (*model.EmailRoute, *model.AppError) {
	return &model.EmailRoute{EventId: eventId, State: model.EmailRouteNotNeeded}, nil
}

func (s *claimStore) MarkAccepted(ctx context.Context, _, _ string) (model.EmailEventAcceptResult, *model.AppError) {
	close(s.accepting)
	<-s.release
	s.acceptCtxOk.Store(ctx.Err() == nil)

	return model.EmailEventAcceptApplied, nil
}

// Stop between the Flow start and accepted still records accepted and claims
// nothing new.
func TestServerStopFinishesClaimedEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		payload := strings.Replace(validEvent, `"thread_id": 4`, `"flow_id": 3, "thread_id": 4`, 1)
		st := &claimStore{row: &model.EmailEvent{EventId: "e", Payload: []byte(payload)},
			accepting: make(chan struct{}), release: make(chan struct{})}
		s := newTestServer(t, st, 2*time.Second)

		// The router: the Flow ends once accepted is recorded.
		s.StartWorkers(launcherFunc(func(_ context.Context, conn model.EmailConnection) *model.AppError {
			go func() {
				<-st.release
				conn.Close()
			}()
			return nil
		}))

		<-st.accepting
		stopped := make(chan struct{})
		go func() { s.Stop(); close(stopped) }()
		synctest.Wait() // Stop has ended intake
		close(st.release)

		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Fatal("Stop did not return")
		}
		if !st.acceptCtxOk.Load() || st.claims.Load() != 1 {
			t.Fatalf("accept ctx alive %v, claims %d; want true, 1", st.acceptCtxOk.Load(), st.claims.Load())
		}
	})
}
