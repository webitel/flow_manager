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
