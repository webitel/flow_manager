# flow_manager

## Email-service events

The `EmailEvents` server starts Flows for new inbound emails of email-service.
It runs only with `email_events=true` and leaves the IMAP email path unchanged.

The event contract, the RabbitMQ topology and the rollout order are described in
`docs/events.md` of email-service (the `webitel-emails` repository). Flow
variables and applications are described in [docs/email-flow.md](docs/email-flow.md).

Apply the `call_center` migrations `26.dev/email_service_inbox.sql` and
`26.dev/email_last_bridged_indexes.sql`, and deploy the matching `call_center`,
before updating `flow_manager`: an older `call_center` rejects a `joinQueue`
priority above 100 and may ignore its routing arguments.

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

### Dead letter queue

Each event carries the whole email, so limit `flow.email.inbound.dlq` with a
RabbitMQ policy; queue arguments cannot change on a queue that already exists.
Expired or overflowing messages are dropped, so handle an event within the TTL:

```bash
rabbitmqctl set_policy flow-email-inbound-dlq '^flow\.email\.inbound\.dlq$' \
  '{"message-ttl":604800000,"max-length":10000,"max-length-bytes":1073741824,"overflow":"drop-head"}' \
  --apply-to queues --priority 10
```

Only one policy applies to a queue, the one with the highest priority.
