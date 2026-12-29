package model

import (
	"encoding/json"
)

// EmailEventState is the stage of an email-service event in the Inbox.
type EmailEventState string

const (
	EmailEventStateAccepted EmailEventState = "accepted"
	EmailEventStateFailed   EmailEventState = "failed"
)

// EmailEvent is a row of flow.email_event, the Inbox of email-service events.
type EmailEvent struct {
	EventId       string          `db:"event_id"`
	DomainId      int64           `db:"domain_id"`
	EventType     string          `db:"event_type"`
	SchemaVersion int32           `db:"schema_version"`
	ThreadId      int64           `db:"thread_id"`
	MessageId     int64           `db:"message_id"`
	FlowId        *int64          `db:"flow_id"`
	Payload       json.RawMessage `db:"payload"`
	Attempts      int32           `db:"attempts"`
}

// EmailEventAcceptResult tells how MarkAccepted ended for the worker that called it.
type EmailEventAcceptResult int

const (
	// EmailEventAcceptApplied means this call accepted the row.
	EmailEventAcceptApplied EmailEventAcceptResult = iota + 1
	// EmailEventAcceptAlready means this worker already accepted the row, e.g.
	// in a commit whose reply was lost.
	EmailEventAcceptAlready
	// EmailEventAcceptOwnershipLost means the caller could not accept the row and has
	// no record of having accepted it before.
	EmailEventAcceptOwnershipLost
)

func (r EmailEventAcceptResult) String() string {
	switch r {
	case EmailEventAcceptApplied:
		return "applied"
	case EmailEventAcceptAlready:
		return "already_accepted"
	case EmailEventAcceptOwnershipLost:
		return "ownership_lost"
	default:
		return "unknown"
	}
}

// EmailRouteState is the route of an event whose Thread had no active attempt.
type EmailRouteState string

const (
	// EmailRouteUnset is a row written before routing existed or not woken up yet.
	EmailRouteUnset     EmailRouteState = ""
	EmailRouteNotNeeded EmailRouteState = "not_needed"
	// EmailRoutePending waits for the intent of the Flow until the deadline.
	EmailRoutePending EmailRouteState = "pending"
	// EmailRouteJoining joins the queue the Flow chose before the deadline.
	EmailRouteJoining EmailRouteState = "joining"
	// EmailRouteResolving joins the fallback queue after the deadline.
	EmailRouteResolving EmailRouteState = "resolving"
	EmailRouteRouted    EmailRouteState = "routed"
	// EmailRouteUnrouted ends without a queue; the reason says why.
	EmailRouteUnrouted EmailRouteState = "unrouted"
	// EmailRouteFailed ends after the retries of unexpected errors ran out.
	EmailRouteFailed EmailRouteState = "route_failed"
)

// Sources of a route queue.
const (
	EmailRouteSourceFlow     = "flow"
	EmailRouteSourceFallback = "fallback"
)

// EmailRoute is the route part of an Inbox row.
type EmailRoute struct {
	EventId         string
	DomainId        int64
	ThreadId        int64
	State           EmailRouteState
	Source          string
	QueueId         *int32
	FallbackQueueId *int32
	// DuePassed reports that the deadline of the Flow is over, by the database clock.
	DuePassed bool
	Attempts  int32
	// Intent holds the stored JoinQueue values: of the Flow once it chose a queue, the fallback
	// defaults before; nil for a row written before them. QueueId is 0 without route_queue_id.
	Intent *EmailRouteIntent
	// FromAddress is the normalized initial From of the event; "" when it has none.
	FromAddress string
}

// EmailRouteIntent is the queue and the JoinQueue values the Flow chose, kept for a repeat.
type EmailRouteIntent struct {
	QueueId         int32
	Priority        int32
	StickyAgentId   int32
	ExtraEmailCount bool
}

// EmailRouteResult is the outcome of a join that ends a route step: the new state, and
// for routed the queue call_center answered.
type EmailRouteResult struct {
	State     EmailRouteState
	QueueId   *int32
	Source    string
	Reason    string
	LastError string
}

// Error ids of call_center EmailJoinToQueue for a queue that cannot take emails.
const (
	EmailJoinQueueType     = "store.sql_member.email_join.queue_type"
	EmailJoinQueueDisabled = "store.sql_member.email_join.queue_disabled"
)

// EmailJoinErrorId reads the error id from a call_center status message: the id of its
// AppError JSON, or the message itself when it is a bare id.
func EmailJoinErrorId(message string) string {
	var appErr struct {
		Id string `json:"id"`
	}
	if json.Unmarshal([]byte(message), &appErr) == nil {
		return appErr.Id
	}

	return message
}
