package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/lib/pq"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/store"
)

// lastErrorLimit matches the length check of flow.email_event.last_error.
const lastErrorLimit = 1024

type SqlEmailEventStore struct {
	SqlStore
}

func NewSqlEmailEventStore(sqlStore SqlStore) store.EmailEventStore {
	return &SqlEmailEventStore{sqlStore}
}

func (s *SqlEmailEventStore) Insert(ctx context.Context, e *model.EmailEvent) (bool, *model.AppError) {
	res, err := s.GetMaster().WithContext(ctx).Exec(`insert into flow.email_event as inbox (
    event_id, domain_id, event_type, schema_version, thread_id, message_id, flow_id, payload
)
values (:EventId, :DomainId, :EventType, :SchemaVersion, :ThreadId, :MessageId, :FlowId, :Payload::jsonb)
on conflict (event_id) do update
set state = 'pending', attempts = 0, next_attempt_at = now(), last_error = null, updated_at = now()
where inbox.state = 'failed'`, map[string]any{
		"EventId":       e.EventId,
		"DomainId":      e.DomainId,
		"EventType":     e.EventType,
		"SchemaVersion": e.SchemaVersion,
		"ThreadId":      e.ThreadId,
		"MessageId":     e.MessageId,
		"FlowId":        e.FlowId,
		"Payload":       string(e.Payload),
	})

	affected, appErr := emailEventAffected("SqlEmailEventStore.Insert", res, err)

	return affected == 1, appErr
}

func (s *SqlEmailEventStore) RecoverExpired(ctx context.Context) (int64, *model.AppError) {
	// SKIP LOCKED: workers recovering at the same time do not wait for each other.
	res, err := s.GetMaster().WithContext(ctx).Exec(`update flow.email_event
set state = 'pending', locked_by = null, locked_until = null, updated_at = now()
where event_id in (
    select event_id from flow.email_event
    where state = 'processing' and locked_until < now()
    for update skip locked
)`)

	return emailEventAffected("SqlEmailEventStore.RecoverExpired", res, err)
}

func (s *SqlEmailEventStore) Claim(ctx context.Context, owner string, lease time.Duration) (*model.EmailEvent, *model.AppError) {
	var (
		e       model.EmailEvent
		flowId  sql.NullInt64
		payload string
	)

	// QueryRow takes $N: gorp expands named parameters only in Exec and Select*.
	err := s.GetMaster().WithContext(ctx).QueryRow(`with due as (
    select event_id from flow.email_event
    where state = 'pending' and next_attempt_at <= now()
    order by next_attempt_at, created_at, event_id
    limit 1
    for update skip locked
)
update flow.email_event e
set state = 'processing', locked_by = $1,
    locked_until = now() + $2 * interval '1 millisecond', updated_at = now()
from due
where e.event_id = due.event_id
returning e.event_id, e.domain_id, e.event_type, e.schema_version, e.thread_id, e.message_id,
    e.flow_id, e.payload::text, e.attempts`,
		owner, lease.Milliseconds()).Scan(
		&e.EventId, &e.DomainId, &e.EventType, &e.SchemaVersion, &e.ThreadId, &e.MessageId,
		&flowId, &payload, &e.Attempts,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, emailEventError("SqlEmailEventStore.Claim", err)
	}

	if flowId.Valid {
		e.FlowId = &flowId.Int64
	}
	e.Payload = []byte(payload)

	return &e, nil
}

func (s *SqlEmailEventStore) MarkAccepted(ctx context.Context, owner, eventId string) (model.EmailEventAcceptResult, *model.AppError) {
	const where = "SqlEmailEventStore.MarkAccepted"
	db := s.GetMaster().WithContext(ctx)
	res, err := db.Exec(`update flow.email_event
set state = 'accepted', accepted_at = now(), accepted_by = :Owner, locked_by = null,
    locked_until = null, last_error = null, payload = null, updated_at = now()
where event_id = :EventId and state = 'processing' and locked_by = :Owner`, map[string]any{
		"EventId": eventId,
		"Owner":   owner,
	})

	affected, appErr := emailEventAffected(where, res, err)
	if appErr != nil {
		return 0, appErr
	}
	if affected == 1 {
		return model.EmailEventAcceptApplied, nil
	}

	// Read a fresh snapshot in case a previous accept committed during the update.
	var alreadyAccepted bool
	err = db.QueryRow(`select exists (
    select 1 from flow.email_event
    where event_id = $1 and state = 'accepted' and accepted_by = $2
)`, eventId, owner).Scan(&alreadyAccepted)
	if err != nil {
		return 0, emailEventError(where, err)
	}
	if alreadyAccepted {
		return model.EmailEventAcceptAlready, nil
	}

	return model.EmailEventAcceptOwnershipLost, nil
}

func (s *SqlEmailEventStore) Release(ctx context.Context, owner, eventId, reason string, delay time.Duration) (bool, *model.AppError) {
	// Times are counted on the database clock, which Claim compares with.
	res, err := s.GetMaster().WithContext(ctx).Exec(`update flow.email_event
set state = 'pending', attempts = attempts + 1, last_error = left(:Reason, :ErrorLimit),
    next_attempt_at = now() + :DelayMs * interval '1 millisecond',
    locked_by = null, locked_until = null, updated_at = now()
where event_id = :EventId and state = 'processing' and locked_by = :Owner`, map[string]any{
		"EventId":    eventId,
		"Owner":      owner,
		"Reason":     reason,
		"DelayMs":    delay.Milliseconds(),
		"ErrorLimit": lastErrorLimit,
	})

	affected, appErr := emailEventAffected("SqlEmailEventStore.Release", res, err)

	return affected == 1, appErr
}

func (s *SqlEmailEventStore) MarkFailed(ctx context.Context, owner, eventId, reason string) (bool, *model.AppError) {
	res, err := s.GetMaster().WithContext(ctx).Exec(`update flow.email_event
set state = 'failed', attempts = attempts + 1, last_error = left(:Reason, :ErrorLimit),
    locked_by = null, locked_until = null, updated_at = now()
where event_id = :EventId and state = 'processing' and locked_by = :Owner`, map[string]any{
		"EventId":    eventId,
		"Owner":      owner,
		"Reason":     reason,
		"ErrorLimit": lastErrorLimit,
	})

	affected, appErr := emailEventAffected("SqlEmailEventStore.MarkFailed", res, err)

	return affected == 1, appErr
}

func (s *SqlEmailEventStore) DeleteAcceptedBefore(ctx context.Context, age time.Duration, limit int) (int64, *model.AppError) {
	// Batches with SKIP LOCKED keep cleanups of several instances from waiting on each other.
	res, err := s.GetMaster().WithContext(ctx).Exec(`delete from flow.email_event
where event_id in (
    select event_id from flow.email_event
    where state = 'accepted' and accepted_at < now() - :AgeMs * interval '1 millisecond'
    order by accepted_at, event_id
    limit :Limit
    for update skip locked
)`, map[string]any{
		"AgeMs": age.Milliseconds(),
		"Limit": limit,
	})

	return emailEventAffected("SqlEmailEventStore.DeleteAcceptedBefore", res, err)
}

func (s *SqlEmailEventStore) DeleteFailedBefore(ctx context.Context, age time.Duration, limit int) (int64, *model.AppError) {
	res, err := s.GetMaster().WithContext(ctx).Exec(`delete from flow.email_event
where event_id in (
    select event_id from flow.email_event
    where state = 'failed' and updated_at < now() - :AgeMs * interval '1 millisecond'
    order by updated_at, event_id
    limit :Limit
    for update skip locked
)`, map[string]any{
		"AgeMs": age.Milliseconds(),
		"Limit": limit,
	})

	return emailEventAffected("SqlEmailEventStore.DeleteFailedBefore", res, err)
}

func emailEventAffected(where string, res sql.Result, err error) (int64, *model.AppError) {
	if err != nil {
		return 0, emailEventError(where, err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return 0, emailEventError(where, err)
	}

	return affected, nil
}

// emailEventError reports data and constraint errors as 400: retrying the same
// event cannot fix them.
func emailEventError(where string, err error) *model.AppError {
	code := extractCodeFromErr(err)

	var pqErr *pq.Error
	if errors.As(err, &pqErr) && (pqErr.Code.Class() == "22" || pqErr.Code.Class() == "23") {
		code = http.StatusBadRequest
	}

	return model.NewAppError(where, "store.sql_email_event.app_error", nil, err.Error(), code)
}
