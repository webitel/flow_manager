# flow_manager

## Email-service events

The `EmailEvents` server starts Flows for new inbound emails of email-service.
It runs only with `email_events=true` and leaves the IMAP email path unchanged.

- A consumer reads `flow.email.inbound` from the RabbitMQ of `AMQP` and stores
  each event in the Inbox, the `flow.email_event` table, before acknowledging it.
- Inbox workers claim the stored events and hand them to the email router, which
  starts the Flow of the event's `flow_id`. An event without `flow_id` is
  accepted with no Flow.

The event contract, the RabbitMQ topology and the rollout order are described in
`docs/events.md` of email-service (the `webitel-emails` repository). The Inbox
table is created by the `call_center` migration `26.dev/email_service_inbox.sql`.

### Configuration

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `email_events` | `EMAIL_EVENTS` | `false` | Enable the server |
| `email_events_prefetch` | `EMAIL_EVENTS_PREFETCH` | `20` | Unacknowledged deliveries per consumer, at most 65535 |
| `email_events_workers` | `EMAIL_EVENTS_WORKERS` | `4` | Inbox workers per instance |
| `email_events_retention` | `EMAIL_EVENTS_RETENTION` | `720h` | Retention from acceptance for `accepted` and from last update for `failed` |
| `email_events_cleanup_interval` | `EMAIL_EVENTS_CLEANUP_INTERVAL` | `1h` | Interval between Inbox cleanups |
| `email_events_cleanup_batch` | `EMAIL_EVENTS_CLEANUP_BATCH` | `1000` | Expired events deleted per statement, at most 10000 |

Durations use Go syntax (`720h`, not `30d`). Startup fails when a value is zero,
negative or unparsable, or exceeds its limit.

### Flow variables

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

### Joining a queue

`joinQueue` puts the email-service Thread of the event into an Inbound Email
Queue of `call_center`, given as `queue.id` or `queue.name`. It returns as soon
as `call_center` creates the `waiting` attempt or finds the existing active
attempt of the Thread, and the Flow goes on with its next step. When Email
distribution is enabled, `call_center` assigns the attempt asynchronously; the
Flow neither waits for an agent nor receives queue events.

The Thread and `email_event_id` come from the event, never from Flow variables.
`call_center` keeps one active attempt per Thread and one result per event, so a
Flow started twice for the same event, or another email of a Thread that is
already queued, creates no second attempt and moves no queue.

On success the Flow gets `cc_attempt_id` and `cc_queue_id` (the queue of the
attempt, which may differ from the requested one); an attempt of a repeated
event or an already queued Thread may already be assigned to an agent.
`call_center` being unavailable is retried up to 5 times within 25 seconds; any
other error, and the IMAP path, fail the application. A failed join sets
`cc_join_error` to its ID, such as `email.join_queue.queue_disabled` or
`email.join_queue.queue_type` for a disabled queue or a queue of another type;
a successful join clears it.

### Operations

An Inbox row is `pending` until a worker claims it, `processing` while a worker
holds its lease, `accepted` once its Flow started (or it has no `flow_id`), and
`failed` when launch attempts stop, such as when a schema is still missing after
5 launches. Redelivery with the same `event_id` returns a `failed` row to
`pending` and resets the attempt count. To inspect failed events within the
retention period, query the Inbox:

```sql
SELECT event_id, domain_id, thread_id, message_id, flow_id, attempts, last_error, updated_at
FROM flow.email_event
WHERE state = 'failed'
ORDER BY updated_at DESC;
```

Acceptance clears `payload` and retains the row for deduplication. Apply the
`call_center` migration `26.dev/email_service_inbox.sql` before updating
`flow_manager`.

Events that could not be stored at all, or delivered 20 times, are in the
`flow.email.inbound.dlq` queue. A `delivery-limit` policy can lower the limit,
since RabbitMQ applies the smaller value, but not raise it. A lease of a stopped worker expires after a minute, and another worker
takes the event over.

Each event carries the whole email, so limit the dead letter queue with a
RabbitMQ policy; queue arguments cannot change on a queue that already exists.
Expired or overflowing messages are dropped, so handle an event within the TTL:

```bash
rabbitmqctl set_policy flow-email-inbound-dlq '^flow\.email\.inbound\.dlq$' \
  '{"message-ttl":604800000,"max-length":10000,"max-length-bytes":1073741824,"overflow":"drop-head"}' \
  --apply-to queues --priority 10
```

Only one policy applies to a queue, the one with the highest priority.
