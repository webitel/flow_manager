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

Optional arguments: `priority` (integer `0–2147483647`, default `0`),
`extraEmailCount` (`true` lets the email use the agents' Extra capacity,
default `false`) and `agent.id` or `agent.extension`, the preferred (Sticky)
agent; `agent.id` wins when both are set. An invalid `priority` or `agent.id`
fails the application.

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

## postpone and resume

`postpone` postpones the attempt of the Thread, given exactly one of positive
`seconds` or `until` (Unix milliseconds); `resume` resumes it. Neither selects
an agent. Both set `cc_attempt_id`, `cc_attempt_state`, `cc_attempt_version`
and `cc_postponed_until` (empty when there is no deadline); a temporarily
unavailable `call_center` is retried.

## lastBridged

Finds the agent of the latest handled email from `number` within `hours`, to
pass it to `joinQueue`. `set` maps variables to `agent_id`, `extension` or
`queue_id`; with no match they are `""`. `filter.queue_ids` limits the queues.

```json
{"lastBridged": {"number": "${from}", "hours": "72", "set": {"sticky_agent": "agent_id"}}}
{"joinQueue": {"queue": {"name": "Support"}, "agent": {"id": "${sticky_agent}"}}}
```
