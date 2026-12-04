# Email-service event Flows

Flows that the `EmailEvents` server starts for inbound emails of email-service;
see the README for enabling it.

## Variables

The variables keep the names and formats of the IMAP path: `message_id`, `from`,
`to`, `cc`, `sender` and `reply_to` (addresses without display names, comma
separated), `in_reply_to`, `subject`, `body` (plain text, possibly truncated),
`attachments` (JSON of stored files) and `wbt_contact_id` (when the contact is
known). `id` is not set, since on the IMAP path it is the `cc_email` row: the
Message ID in email-service is `email_message_id`.

New variables: `email_event_id`, `email_profile_id`, `email_thread_id`,
`email_message_id`, `body_truncated`, and `from_truncated`,
`sender_truncated`, `reply_to_truncated`, `to_truncated`, `cc_truncated` and
`attachments_truncated` (`true` when email-service cut the list).
`cc_wakeup_result` is the result of waking the Thread up, and
`cc_fallback_queue_id` the queue the email joins when the Flow chooses none; it
is empty when there is no such queue.
An undefined variable in these event Flows expands to `""`, not `"<nil>"`.

There is no `body_html`. The `reply` application returns an error, and the
applications that read `cc_email`, such as email properties, do not work with
these Flows yet; the contact is not linked by the router, `wbt_contact_id`
comes from email-service.

## joinQueue

`joinQueue` puts the email-service Thread of the event into an Inbound Email
Queue of `call_center`, given as `queue.id` or `queue.name`. It returns as soon
as `call_center` creates the `waiting` attempt or finds the existing active
attempt of the Thread, and the Flow goes on with its next step. When Email
distribution is enabled, `call_center` assigns the attempt asynchronously; the
Flow neither waits for an agent nor receives queue events.

Routing arguments: `priority` is an integer `0–2147483647` (default `0`, also for an
empty/whitespace string after variable substitution),
`extraEmailCount` allows Extra capacity (default `false`), and optional
`agent.id` or `agent.extension` supplies the Sticky candidate. An explicit ID,
including `0` or an empty Flow value (no candidate), takes precedence over
extension. Extension lookup is domain-scoped; not found means no candidate, but database errors fail the
application. Without a candidate there is no implicit history lookup.
Invalid priority or agent ID fails with `email.join_queue.valid.priority` or
`email.join_queue.valid.agent` before the join RPC; numeric Flow variables are
validated without integer truncation. Agent IDs must be in `0–2147483647`.

The join address is the trimmed, lowercased first `snapshot.from[].address`,
captured when the connection starts, not the editable `from` Flow variable.
Missing/invalid first address or `from_truncated=true` sends an empty address;
later addresses are not a fallback. Missing address does not stop the Flow.

The Thread and `email_event_id` come from the event, never from Flow variables.
`call_center` keeps one active attempt per Thread, so a Flow started twice for
the same event, or another email of a Thread that is already queued, creates no
second attempt and moves no queue while that attempt is active; a join after it
has ended queues the Thread again.

On success the Flow gets `cc_attempt_id` and `cc_queue_id` (the queue of the
attempt, which may differ from the requested one); an attempt of a repeated
event or an already queued Thread may already be assigned to an agent.
A temporarily unavailable `call_center` is retried; any other error, and the
IMAP path, fail the application. A failed join sets
`cc_join_error` to its ID, such as `email.join_queue.queue_disabled` or
`email.join_queue.queue_type` for a disabled queue or a queue of another type;
a successful join clears it.

## Routing a reopened Thread

When `call_center` finds no active attempt of the Thread (`cc_wakeup_result` is
`not_active`), the Flow has `email_route_timeout` to call `joinQueue`, counted
from the wake-up. Call it as early as possible: what counts is the intent
`joinQueue` records before it calls `call_center`, not the end of the Flow.

- An intent recorded before the deadline is kept: if the join fails with an
  unclear error or `flow_manager` stops, the route watcher repeats it into the
  same queue with the same priority, Sticky agent and Extra permission, without
  a new lookup. A repeated `joinQueue` into that queue keeps the first intent and
  repeats no agent lookup; a queue given only by `queue.name` is looked up to
  compare it with the queue of the intent.
- Without an intent, the watcher joins the queue of the last finished attempt
  of the Thread (`cc_fallback_queue_id`) with priority 0, without Sticky and
  Extra; the Inbox keeps these values until the Flow records its intent and
  again after a join the queue rejects. Without such a queue, or when the queue
  is gone or disabled, the email stays without a queue (`unrouted`).
- A `joinQueue` after the deadline or after the fallback join fails with
  `email_route.window_closed` and does not call `call_center`. A second
  `joinQueue` to another queue while the first one runs fails with
  `email_route.queue_conflict`; repeating the same queue, or any `joinQueue`
  after the Flow's own route, answers with the active attempt of the Thread, or
  a new one if that attempt has already ended. These
  repeats and `window_closed` are decided by the stored route before any agent
  lookup.
- An event without `flow_id` is routed by the watcher at once.
- Both joins of the watcher send the normalized initial From of the event, kept
  at wake-up, so the address history and `lastBridged` cover them too.

A retried event, for example after `flow_manager` stopped, starts its Flow again
only while the deadline is not over and no queue was chosen. Steps after the
join of an interrupted Flow are not repeated, and a Flow that could not start
within `email_route_timeout` does not run for that email at all, auto-replies
included.

## postpone and resume

`postpone` postpones the attempt of the Thread, given exactly one of positive
`seconds` or `until` (Unix milliseconds); `resume` resumes it. Neither selects
an agent. Both set `cc_attempt_id`, `cc_attempt_state`, `cc_attempt_version`
and `cc_postponed_until` (empty when there is no deadline); a temporarily
unavailable `call_center` is retried.

## lastBridged

Email Flows use an Email-specific lookup, not Call history. Supply `number`
(the email address), required `hours` (the existing hours-string format), optional
`filter.queue_ids`, and `set`, e.g. `{"sticky_agent":"agent_id","sticky_ext":"extension","previous_queue":"queue_id"}`.
Only these three result fields are supported; unknown fields return
`store.sql_email.get_last_bridged.invalid_field`; Chat selectors such as `id`,
`description` and `variables.*` cannot be reused in Email subflows. Values are strings; no match
or an invalid/empty normalized address clears the requested variables to `""`.
Omitted queue IDs mean all queues; an explicit empty array matches none.

The result is the agent of the latest completed attempt of that address within
`hours` that reached an agent, transfers excluded. A deleted agent gives no
candidate; agent status and capacity are checked by `call_center` at the join.
A database error, or empty or invalid `hours` for a valid address, fails the
application with `store.sql_email.get_last_bridged.app_error`.

The Flow must explicitly pass the lookup result to `joinQueue.agent`; the lookup
does not change routing or replace the immutable join address. Pass
`filter.queue_ids` when the intended lookup is limited to those queues. The
lookup runs only when the Flow calls `lastBridged`.
