package emailevent

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
)

const (
	// missingSchemaAttempts fails an event whose schema is still missing after
	// this many launches; earlier ones may hit a lagging replica.
	missingSchemaAttempts = 5
	maxRetryDelay         = 30 * time.Second
)

type launchOutcome int

const (
	outcomeStarted launchOutcome = iota
	outcomeFailed
	outcomeStopped
)

// worker claims Inbox rows one at a time and starts their Flows.
type worker struct {
	srv *Server

	owner      string
	log        *wlog.Logger
	minBackoff time.Duration
	maxBackoff time.Duration
}

func newWorker(s *Server, index int) *worker {
	// fm.id is shared by every worker and by restarts, so it cannot own a lease alone.
	owner := fmt.Sprintf("%s/%s/%d", s.nodeId, s.runId, index)

	return &worker{
		srv:        s,
		owner:      owner,
		log:        s.log.With(wlog.String("worker_id", owner)),
		minBackoff: retryInitialInterval,
		maxBackoff: retryMaxInterval,
	}
}

func (w *worker) run(ctx context.Context) {
	var backoff time.Duration

	for ctx.Err() == nil {
		row, appErr := w.srv.store.Claim(ctx, w.owner, leaseDuration)
		switch {
		case appErr != nil:
			if ctx.Err() != nil {
				return
			}
			backoff = nextBackoff(backoff, w.minBackoff, w.maxBackoff)
			w.log.Warn("email event claim failed", wlog.Duration("retry_in", backoff), wlog.Err(appErr))
			sleep(ctx, backoff)
		case row == nil:
			backoff = 0
			sleep(ctx, pollInterval)
		default:
			backoff = 0
			// A claimed event is finished even when intake stops.
			w.process(w.srv.ctx, row)
		}
	}
}

func (w *worker) process(ctx context.Context, row *model.EmailEvent) {
	log := w.log.With(
		wlog.String("email_event_id", row.EventId),
		wlog.Int64("domain_id", row.DomainId),
		wlog.Int64("email_thread_id", row.ThreadId),
		wlog.Int64("email_message_id", row.MessageId),
		wlog.Int("attempts", int(row.Attempts)),
	)

	// The consumer validated it already; a mismatch here means the contract moved.
	event, err := Decode(row.Payload)
	if err != nil {
		w.fail(ctx, row, err.Error(), log)
		return
	}

	log.Debug("waking a deferred email attempt is not implemented yet")

	if event.FlowId == nil {
		if w.accept(ctx, row, nil, log) {
			log.Info("email thread has no route")
		}
		return
	}

	conn := NewConnection(w.srv.ctx, w.srv.nodeId, event, w.srv.log)
	w.srv.flows.Add(1)
	conn.onClose = w.srv.flows.Done
	switch outcome, launchErr := w.launch(ctx, conn); outcome {
	case outcomeStarted:
		w.accept(ctx, row, conn, log)
	case outcomeFailed:
		w.retry(ctx, row, launchErr, log)
	case outcomeStopped:
		// The lease returns the row; a shutdown does not spend an attempt.
	}
}

// launch starts the Flow through the email router; flowStartTimeout bounds the
// schema load.
func (w *worker) launch(ctx context.Context, conn *Connection) (launchOutcome, *model.AppError) {
	launchCtx, cancel := context.WithTimeout(ctx, flowStartTimeout)
	defer cancel()

	if appErr := w.srv.launcher.LaunchEmailEvent(launchCtx, conn); appErr != nil {
		conn.Close()
		if ctx.Err() != nil {
			return outcomeStopped, nil
		}
		return outcomeFailed, appErr
	}

	return outcomeStarted, nil
}

// accept records a started (or routeless) event, retrying database errors past
// the lease; only a lost lease cancels the Flow. conn is nil without a Flow.
func (w *worker) accept(ctx context.Context, row *model.EmailEvent, conn *Connection, log *wlog.Logger) bool {
	var backoff time.Duration

	for {
		result, appErr := w.srv.store.MarkAccepted(ctx, w.owner, row.EventId)
		if appErr == nil {
			if result == model.EmailEventAcceptOwnershipLost {
				if conn != nil {
					// The router uncounts the Flow once flow.Route returns.
					conn.cancel()
				}
				log.Warn("email event lease lost before it was accepted; its flow is cancelled")
				return false
			}

			log.Info("email event accepted", wlog.String("result", result.String()))
			return true
		}
		if ctx.Err() != nil {
			return false
		}

		backoff = nextBackoff(backoff, w.minBackoff, w.maxBackoff)
		log.Warn("email event accept failed", wlog.Duration("retry_in", backoff), wlog.Err(appErr))
		if !sleep(ctx, backoff) {
			return false
		}
	}
}

// retry returns the row to pending after a failed launch, or fails it once a
// missing schema outlasts replica lag.
func (w *worker) retry(ctx context.Context, row *model.EmailEvent, launchErr *model.AppError, log *wlog.Logger) {
	attempts := row.Attempts + 1
	if launchErr.StatusCode == http.StatusNotFound && attempts >= missingSchemaAttempts {
		w.fail(ctx, row, launchErr.Error(), log)
		return
	}

	delay := retryDelay(attempts)
	released, appErr := w.srv.store.Release(ctx, w.owner, row.EventId, launchErr.Error(), delay)
	if !w.settled(released, appErr, log) {
		return
	}

	log.Warn("email flow launch failed", wlog.Int("attempt", int(attempts)),
		wlog.Duration("retry_in", delay), wlog.Err(launchErr))
}

func (w *worker) fail(ctx context.Context, row *model.EmailEvent, reason string, log *wlog.Logger) {
	failed, appErr := w.srv.store.MarkFailed(ctx, w.owner, row.EventId, reason)
	if !w.settled(failed, appErr, log) {
		return
	}

	log.Error("email event failed", wlog.String("reason", reason))
}

// settled logs why a guarded write did not apply; no Flow runs at that point,
// and the lease returns a row the write could not reach.
func (w *worker) settled(applied bool, appErr *model.AppError, log *wlog.Logger) bool {
	switch {
	case appErr != nil:
		log.Error("email event update failed", wlog.Err(appErr))
	case !applied:
		log.Warn("email event lease lost")
	}

	return appErr == nil && applied
}

// retryDelay is 1, 2, 4… seconds after the given failed attempt, capped.
func retryDelay(attempts int32) time.Duration {
	return min(time.Second<<min(max(attempts-1, 0), 5), maxRetryDelay)
}
