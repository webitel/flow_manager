package emailevent

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/webitel/engine/pkg/discovery"
	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/gen/cc"
	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/store"
)

const (
	pollInterval     = time.Second
	leaseDuration    = time.Minute
	flowStartTimeout = 10 * time.Second
	wakeUpTimeout    = 5 * time.Second
	recoverInterval  = 5 * time.Second
	// stopTimeout bounds Stop: claimed events and running Flows get this long
	// to finish, within the 30 s TimeoutStopSec of systemd.
	stopTimeout = 20 * time.Second
)

// AttemptWaker wakes the active Email attempt of a Thread in call_center.
type AttemptWaker interface {
	EmailWakeUp(ctx context.Context, in *cc.EmailWakeUpRequest) (*cc.EmailWakeUpResponse, error)
}

// Server consumes email-service events into the Inbox and starts their Flows
// through the email router; workers start with StartWorkers.
type Server struct {
	nodeId   string
	runId    string
	cfg      model.EmailEventsSettings
	store    store.EmailEventStore
	waker    AttemptWaker
	joiner   AttemptJoiner
	consumer *consumer
	log      *wlog.Logger
	launcher model.EmailEventLauncher

	// ctx carries claimed events and their Flows; it outlives intake.
	ctx    context.Context //nolint:containedctx // cancelled by Stop after Flows end
	cancel context.CancelFunc
	// intake runs the consumer, claims and upkeep; Stop ends it first.
	intake      context.Context //nolint:containedctx // cancelled first by Stop
	stopIntake  context.CancelFunc
	flows       sync.WaitGroup
	stopTimeout time.Duration

	mu          sync.Mutex
	stopped     bool
	workersOnce sync.Once
	wg          sync.WaitGroup
}

var _ model.Server = (*Server)(nil)

// otelLogs sends the logs of the RabbitMQ client to OpenTelemetry, stderr otherwise.
func NewServer(nodeId string, cfg model.EmailEventsSettings, amqpUrl string, st store.EmailEventStore, waker AttemptWaker, joiner AttemptJoiner, log *wlog.Logger, otelLogs bool) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("email events: %w", err)
	}

	// Tells workers and consumers of one process apart from its restarts.
	runId := model.NewId()
	log = log.With(wlog.String("node_id", nodeId))
	ctx, cancel := context.WithCancel(context.Background())
	intake, stopIntake := context.WithCancel(ctx)

	return &Server{
		nodeId:   nodeId,
		runId:    runId,
		cfg:      cfg,
		store:    st,
		waker:    waker,
		joiner:   joiner,
		consumer: newConsumer(amqpUrl, nodeId, runId, cfg, st, log, otelLogs),
		log:      log.With(wlog.String("component", "email_events")),
		ctx:      ctx,
		cancel:   cancel,

		intake:      intake,
		stopIntake:  stopIntake,
		stopTimeout: stopTimeout,
	}, nil
}

func (s *Server) Name() string {
	return "EmailEvents"
}

func (s *Server) Host() string {
	return ""
}

func (s *Server) Port() int {
	return 0
}

func (s *Server) Type() model.ConnectionType {
	return model.ConnectionTypeEmail
}

func (s *Server) Cluster(discovery.ServiceDiscovery) *model.AppError {
	return nil
}

// Start runs the consumer, the Inbox upkeep and the route watcher; it runs before the
// email router exists, so workers wait for StartWorkers.
func (s *Server) Start() *model.AppError {
	if !s.spawn(s.consumer.Run, s.recoverLoop, s.cleanupLoop, newRouteWatcher(s).run) {
		return model.NewAppError("EmailEvents.Start", "email_events.start.stopped", nil, "server is stopped", http.StatusInternalServerError)
	}

	return nil
}

// Consume returns nil: workers start Flows through the launcher.
func (s *Server) Consume() <-chan model.Connection {
	return nil
}

// StartWorkers starts the Inbox workers once the email router exists.
func (s *Server) StartWorkers(launcher model.EmailEventLauncher) {
	s.workersOnce.Do(func() {
		s.launcher = launcher
		runs := make([]func(context.Context), 0, s.cfg.Workers)
		for i := range s.cfg.Workers {
			runs = append(runs, newWorker(s, i).run)
		}
		s.spawn(runs...)
	})
}

// Stop ends intake, then gives claimed events and running Flows stopTimeout to
// finish before cancelling them.
func (s *Server) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.mu.Unlock()

	s.stopIntake()
	drained := make(chan struct{})
	go func() {
		s.wg.Wait()
		// No worker is left to start a Flow.
		s.flows.Wait()
		close(drained)
	}()

	timer := time.NewTimer(s.stopTimeout)
	defer timer.Stop()
	select {
	case <-drained:
	case <-timer.C:
		s.log.Warn("email flows cancelled at shutdown", wlog.Duration("timeout", s.stopTimeout))
	}

	s.cancel()
}

// spawn starts goroutines unless the server is stopped.
func (s *Server) spawn(runs ...func(context.Context)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.stopped {
		return false
	}

	s.wg.Add(len(runs))
	for _, run := range runs {
		go func() {
			defer s.wg.Done()
			run(s.intake)
		}()
	}

	return true
}

// recoverLoop returns rows of workers that stopped holding them to pending.
func (s *Server) recoverLoop(ctx context.Context) {
	ticker := time.NewTicker(recoverInterval)
	defer ticker.Stop()

	var failures repeated
	for {
		recovered, appErr := s.store.RecoverExpired(ctx)
		switch {
		case appErr != nil:
			if ok, suppressed := failures.failed(time.Now()); ok && ctx.Err() == nil {
				s.log.Error("email event lease recovery failed", wlog.Err(appErr), wlog.Int("suppressed", suppressed))
			}
		case failures.recovered():
			s.log.Info("email event lease recovery works again")
		}
		if recovered > 0 {
			s.log.Warn("expired email event leases recovered", wlog.Int64("events", recovered))
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) cleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.CleanupInterval)
	defer ticker.Stop()

	for {
		s.cleanup(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// cleanup deletes in batches, so one statement never holds many row locks.
func (s *Server) cleanup(ctx context.Context) {
	s.cleanupBefore(ctx, s.cfg.Retention, model.EmailEventStateAccepted, s.store.DeleteAcceptedBefore)
	s.cleanupBefore(ctx, s.cfg.Retention, model.EmailEventStateFailed, s.store.DeleteFailedBefore)
}

func (s *Server) cleanupBefore(ctx context.Context, age time.Duration, state model.EmailEventState,
	remove func(context.Context, time.Duration, int) (int64, *model.AppError)) {
	var total int64
	for ctx.Err() == nil {
		deleted, appErr := remove(ctx, age, s.cfg.CleanupBatch)
		if appErr != nil {
			if ctx.Err() == nil {
				s.log.Error("email event cleanup failed", wlog.String("state", string(state)), wlog.Err(appErr))
			}

			break
		}

		total += deleted
		if deleted < int64(s.cfg.CleanupBatch) {
			break
		}
	}

	if total > 0 {
		s.log.Info("expired email events removed", wlog.String("state", string(state)), wlog.Int64("deleted", total))
	}
}
