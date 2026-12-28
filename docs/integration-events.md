# Integration events

Core consumes Integration events (CONTEXT "Integration event", [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)): facts
another service publishes through RabbitMQ ("a response was created", "a form
closed") without knowing who reads them. Code: the shared module
[`github.com/skylab-kulubu/skykit-go/events`](https://github.com/skylab-kulubu/skykit-go)
(SkyMail runs the same consumer), core's switches, connection name and retry
exchange in `cmd/core-backend/events_settings.go`, Keycloak's format in
`internal/keycloakevents`, wired in `cmd/core-backend/integration_events.go`.

Queues core reads: `core.keycloak`, whose events wake the user sync (below), and, with its own switch, `core.forms`, whose events write
Tickets, mark feedback invites answered and close feedback forms' reminders
by the one Ticket rule (below).

## Off by default

`EVENTS_ENABLED` is `false` unless set. Off, core never connects to RabbitMQ
and reads none of the `RABBITMQ_*` variables. The migration and the hourly
cleanup of `consumed_events` (below) run either way: the cleanup of an empty
table is one indexed `DELETE`, and records left from a time the consumer was
on still go on time.

On, core connects in the background. A broker that is down or refuses core
never stops startup and never fails `/v1/ready` ([health-and-shutdown.md](health-and-shutdown.md)):
an event waits in its queue (or the publisher's outbox) and the daily pull and
the user sync's pass catch up. The log and `/v1/metrics` say core is not
connected.

## Settings

| Variable | Default | Meaning |
| --- | --- | --- |
| `EVENTS_ENABLED` | `false` | `true` turns the consumer on. Any other value stops core. |
| `RABBITMQ_HOST` | none | The broker's host name on the environment's events network. Required when on. |
| `RABBITMQ_PORT` | `5672`, `5671` with TLS | The broker's AMQP port. With TLS, `5672` (plain AMQP's) stops core: leave it unset. |
| `RABBITMQ_TLS` | `false` | `true`: AMQP over TLS (below, "TLS"). Any other value stops core. |
| `RABBITMQ_CA_CERT_FILE` | none | With TLS, the PEM file of the CA certificates trusted for the broker (in a deployment the platform's internal root CA, a Dokploy File Mount at `/etc/skylab/rabbitmq/ca.crt`). Unset: the system's roots. |
| `RABBITMQ_VHOST` | `skylab` | The vhost ops sets up. |
| `RABBITMQ_USERNAME` | none | Core's user, `core_a` or `core_b` (the rotation alternates them). Required when on. |
| `RABBITMQ_PASSWORD` | none | Its password. Required when on. |
| `EVENTS_FORMS_ENABLED` | `false` | The one switch of Forms' integration: `true` reads `core.forms` too, while `EVENTS_ENABLED=true`, and runs the pulls from Forms ([form-pulls.md](form-pulls.md)) either way. Off, its events wait in the queue and nothing is pulled. Any other value stops core. On, it needs `FORMS_INTERNAL_URL` and core's service account (below), else core stops naming what is missing. |
| `FORMS_INTERNAL_URL` | `ACCOUNT_ERASURE_FORMS_URL` | Forms' address on the internal network, for the single answer read of `core.forms` and the pulls ([form-pulls.md](form-pulls.md)). Unset: the Erasure command's Forms address. |

`EVENTS_FORMS_ENABLED` is a switch of its own (the plan
had proposed no new variable): production runs `EVENTS_ENABLED=true` for
`core.keycloak` since 2026-11-22, and a release that reads `core.forms`
must not open Forms' events by itself. Ops turns it on, same image, once
Forms publishes.

In a deployment `RABBITMQ_HOST`, `RABBITMQ_VHOST`, `RABBITMQ_USERNAME` and
`RABBITMQ_PASSWORD` are OpenBao references (`kv/<env>/core/RABBITMQ_*`,
[ADR 0049](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0049-secrets-live-in-openbao-and-services-hold-references.md)); `RABBITMQ_TLS`, `RABBITMQ_PORT` and `RABBITMQ_CA_CERT_FILE` are
plain lines (hub `ops/wizards/rabbitmq-tls-wizard.sh` writes them). The password is sent as SASL PLAIN on the connection, never put in a
URL, and never written to a log line, an error or a metric (an error that
quoted it would show `[redacted]`). A setting core cannot read stops startup
with the variable's name, never its value.

## What core may do on the broker

Core's user has no `configure` permission, `read` of the queues it consumes,
by name (`^core\.(forms|keycloak)$`, [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md) §4.1; not its exchanges, not
the DLQs or the wait queues), and `write` of `core.retry`, which takes a
delivery's copy to its wait queue for a delayed retry (below), and of
`core.events`, with `core.`-prefixed routing keys only, for its own events
([core-events.md](core-events.md)). Through
`core.retry` it reaches its wait queues and, by their way back (the binding
`core.retry` → each queue by its name), the queues it consumes; it cannot
publish to their DLQs, `dlx` or a publisher's exchange. Core declares nothing: ops sets up the exchanges, the
queues, their bindings, the DLQs, the wait queues and the policies from a file
(hub `ops/wizards/rabbitmq/topology.json`, `users.json`). A queue that is
missing closes its channel (`404`); core logs it, says
`skylab_events_consuming{queue} 0` and tries again with a growing wait, and the
other queues go on.

## Connection

amqp091-go (the RabbitMQ team's client) does not reconnect by itself (its
experimental recovery is left off), so core does:

- one connection (`core-backend` in the management UI), heartbeat 10 s, a
  dial bounded at 10 s;
- lost or refused: core waits and dials again, 1 s doubling to a minute, with
  up to a fifth more at random so replicas do not come back in step; the wait
  starts again from 1 s after a connection succeeds;
- a channel per queue, with its own prefetch of 20; a channel the broker
  closes is opened again with the same growing wait while the connection
  stays;
- each queue's deliveries are handled two at a time (a database transaction
  each; core's pool is small); the rest wait in the prefetch. A channel that
  closes, or a consumer the broker cancels, while both are busy (two handlers
  in their six seconds of in-process retries, or publishing a copy to a wait
  queue) stops them at once, not after their retries;
- core's one publishing connection, `core-backend-publisher`
  (`events.PublishConnection`), publishes the delayed retries' copies
  (below), one at a time on one long-lived confirm channel, and core's own
  events on a confirm channel of theirs ([core-events.md](core-events.md)).
  It is opened when the first copy or event needs it and again after it is
  lost, and closed at shutdown with a 2-second deadline. Publishing on a
  connection of its own is RabbitMQ's advice: a resource alarm blocks a
  connection that publishes, and the consumer's must keep acking. While the
  broker says it is blocked (`connection.blocked`: a memory or disk alarm)
  a copy and an event fail at once; no call on it (opening a channel,
  confirm mode, the publish and its confirm) waits longer than 10 seconds,
  and one the broker leaves unanswered otherwise costs the connection.

When a connection or a channel is lost, the handlers running on it are
stopped: their transactions roll back, their deliveries were not acked, and
the broker delivers them again. A shutdown does the same: core stops the
consumer after the HTTP drain and before the database pool closes
([health-and-shutdown.md](health-and-shutdown.md)).

## TLS

Connections to the broker are AMQP over TLS
(CloudEvents' "protocol level security"; [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)). The broker listens on 5671 with a
certificate from the platform's internal CA (OpenBao PKI, 30 days, renewed
by ops without a restart) whose name is the broker's host name on the events
network, the value of `RABBITMQ_HOST`. With `RABBITMQ_TLS=true`:

- every connection, the consumer's and the publishing one (all go through
  `dialAs`), is `amqps`, TLS 1.2 at least (the broker offers 1.3 and 1.2);
- core verifies the broker's certificate chain against
  `RABBITMQ_CA_CERT_FILE` (else the system's roots) and its name against
  `RABBITMQ_HOST`; nothing skips the check. A broker that fails either is
  refused like one that is down: the log says why (`events_connect_failed`),
  `skylab_events_connect_failures_total` grows, and core dials again with the
  growing wait;
- the CA file is read at startup, and a file that cannot be read or holds no
  certificate stops core with the variable's name; it is read again at every
  dial, so a CA file replaced in place is taken without a restart;
- `RABBITMQ_PORT=5672` with TLS stops core at startup (a TLS handshake on the
  plain listener never succeeds); unset, the port is 5671;
- the CA file may hold the root alone: the broker presents its certificate
  with the intermediate CA, and the certificate names the broker by its host
  name, not an address;
- the TLS handshake shares the dial's 10-second bound;
- no client certificate: core's identity on the broker is its user and
  password, sent inside TLS ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md) says why).

Off (the default) core speaks plain AMQP, as it did before; the broker keeps
its plain listener only until the last publisher (Forms) moves to TLS.

## A delivery

1. **Decode.** A queue's decoder reads the message; the default is CloudEvents
   1.0 ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)) in either content mode of the
   CloudEvents AMQP binding, told apart by the AMQP content type as the
   binding says: structured JSON mode when it is `application/cloudevents+json`
   (or absent and the message has no CloudEvents headers), binary mode
   otherwise, the attributes in headers named `cloudEvents_<attribute>` (or
   `cloudEvents:<attribute>`), strings or an AMQP timestamp for `time`, the
   body the data and the content type its `datacontenttype`. Either way:
   `specversion` `1.0`, a non-empty `id`, `source` and `type` (each at most 255
   bytes), `time` RFC 3339 when present, JSON `data` (no `data_base64`,
   `datacontenttype` absent or `application/json`; another event format such
   as `application/cloudevents+avro` is refused), the body at most 64 KiB.
   Attributes core does not know are ignored. The optional `traceparent` extension is read
   (below); an invalid one is ignored, never a reason to refuse. A queue
   whose publisher has its own format (Keycloak's provider, `core.keycloak`
   below) registers its own decoder. A
   message that does not decode is rejected without requeue, to the queue's
   DLQ.
2. **Claim and handle, in one transaction.** Core inserts
   `(consumer, source, event_id)` into `consumed_events` and runs the handler
   with the same transaction. The consumer is the queue's name unless the
   subscription names another.
   - The row is already there: the event was handled before (a publisher's
     retry, a redelivery after a lost ack). Nothing runs; acked as a
     duplicate. Two replicas handed the same event at once: the second waits
     on the first's insert and finds the row.
   - The handler returns nil: the transaction commits (its writes and the
     record together), then the delivery is acked.
   - `ErrUnrelated` (an event core has no business with, a form core does not
     know): rolled back, acked, nothing recorded.
   - `Permanent(err)` (data that fails validation, an unknown schema
     version): rolled back, nacked without requeue, to the DLQ.
   - A panic: recovered, rolled back, to the DLQ (a bug: the message waits
     there for the fix).
   - Any other error is transient (the database, a peer's 5xx or 429): rolled
     back and tried again in the process after 1 and 5 seconds; after the
     third failure, a delayed retry through the queue's next wait queue
     (10 seconds, then 1, 10 and 60 minutes; below). When the four are spent,
     to the DLQ.
3. **Never requeued at once.** A quorum queue does not count an explicit
   requeue against its `delivery-limit`, so `requeue=true` would loop on a
   poison message. A core that crashes while it holds a delivery leaves it
   to the broker, which returns it to the queue; the queue's `delivery-limit`
   (5, ops' policy, [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md) §3.2) is what then sends a message that keeps
   failing that way to the DLQ. That is the broker's behaviour and its
   topology's: core's tests do not cover it.

A handler that calls another service must be idempotent by itself as well: a
rollback does not take back a call that went out. Its errors reach the log
line, so they carry ids, never personal data. Core masks what a handler may
wrap without meaning to: a PostgreSQL error is written as its SQLSTATE and
constraint (its message and detail can quote a value), a panic as its type (a
Go runtime error keeps its text), e-mail and IPv4 addresses as `[e-mail]` and
`[ip]`, the password as `[redacted]`.

DLQ messages are put back by an ops command
(`skylab-rabbitmq-watch --dlq-geri-al`); nothing does it automatically. A
message put back starts its delayed retries over.

## Delayed retries

A transient failure that outlasts the in-process retries (Forms or the
database down for more than a few seconds, a redeploy of a peer) waits in
the broker, not in core, and comes back on its own: the two-level retry of
NServiceBus' recoverability (immediate retries, then delayed retries, then
the error queue) and MassTransit's delayed redelivery, built from what
RabbitMQ has (TTL and dead-lettering; no delayed-message plugin).

What ops sets up for each queue core reads (`core.forms`, `core.keycloak`):

- the exchange `core.retry` (direct), core's only `write`;
- four wait queues, `<queue>.retry.10s`, `.1m`, `.10m`, `.1h`: quorum, no
  consumer, their wait as `x-message-ttl`, `x-dead-letter-exchange`
  `core.retry` with `x-dead-letter-routing-key` the queue's name,
  at-least-once dead-lettering (`x-overflow` `reject-publish`), and a
  `max-length` of 50,000 by the `retries` policy. A queue-wide TTL keeps them
  first in, first out: no message waits behind a longer one. The wait is the
  name: a new wait is a new queue (a queue's arguments cannot change);
- bindings `core.retry` → each wait queue by its name, and `core.retry` →
  the queue by its name, the way back.

A delivery whose in-process retries are spent:

1. Core publishes its copy to `core.retry` with the next wait queue's name as
   the key, mandatory, on a confirm channel: the same body, message id, type,
   content type and timestamp (the same event, so its record in
   `consumed_events` still drops repeats), persistent, without the broker's
   `x-death` and `x-delivery-count` headers, the user id or an expiration,
   and with two headers of its own: `skylab-retry-count` (1 in the first wait
   queue) and `skylab-retry-routing-key` (the key the event was first
   published with; Keycloak's provider puts the realm in it).
2. Once the broker confirms the copy was routed and stored, the delivery is
   acked (`outcome` `delayed`). A crash between the two leaves both: the
   second to be handled is a duplicate.
3. When its wait is over the broker dead-letters the copy through
   `core.retry` back to the queue, where it is a new delivery with the
   in-process retries again. Core reads `skylab-retry-count` only from a
   delivery that came through `core.retry`, so a publisher's header cannot
   shorten an event's retries, and a put-back from the DLQ (a shovel to the
   queue through the default exchange) starts from 0. Decoding uses
   `skylab-retry-routing-key` on both.
4. A failure after the fourth wait goes to the DLQ (`retries_exhausted`):
   about an hour and eleven minutes and fifteen tries after the first.

A copy no wait queue takes (missing: the broker returns it as unroutable;
full: it nacks it; core's user without the permission: the broker closes the
channel; a resource alarm: the broker blocks the connection, the first copy
gives up after 10 seconds and the next at once; no confirm within 10
seconds) is not lost: the delivery goes to the DLQ (`retry_unavailable`) and
the log says why (`events_retry_unavailable`). A copy the broker takes after
all (once the alarm is over) is a duplicate later. A shutdown during the
publish leaves the delivery unsettled: it goes back to the queue, and a copy
that went is a duplicate later.

Events of one record can overtake each other while one of them waits. That
was already so ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md) §5): `core.forms` keeps the latest version it
handled, and `core.keycloak`'s events wake a fresh read or tell of one change
each.

### Envelope extension: `traceparent`

| Attribute | Required | Format | Core |
| --- | --- | --- | --- |
| `traceparent` | no | W3C Trace Context version `00`: `00-<32 hex>-<16 hex>-<2 hex>`, lower case, trace id and parent id not all zeros (CloudEvents Distributed Tracing extension). A later version (`01`..`fe`) is read by its first 55 characters in version `00`'s layout, followed by nothing or `-`; the rest is dropped | Its trace id goes into the event's log lines as `trace_id`. Missing, invalid (upper case, wrong length, all-zero ids, version `ff`, version `00` with more after it, not a string): empty, the event is handled as before. Not stored in `consumed_events`, not a metric label. |

The publisher sets it from the request that caused the event (Forms: .NET's
`Activity.Current` when its id is W3C), and leaves it out in background work;
`tracestate` is not used. Keycloak's events (`core.keycloak`) do not carry it:
Keycloak's relay publishes them in the background after the commit, outside
the request. Passing it on as a `traceparent`
header when a handler calls another service is not done yet.

## `core.keycloak`: Keycloak's events

Keycloak's RabbitMQ provider (keycloak-to-rabbitmq, on `keycloak.events`)
publishes Keycloak's own event JSON as the data of a CloudEvent in the AMQP
binding's binary mode from 3.4.0 ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)): the
`cloudEvents_*` headers carry the `id` (Keycloak's event id), the `source`
(the realm's issuer, `https://e.yildizskylab.com/realms/<realm>`), the
reverse-DNS `type` (`com.yildizskylab.keycloak.register`,
`com.yildizskylab.keycloak.admin.user.update`), `time`, `subject` and
`dataschema`. Before 3.4.0 the body came alone (the legacy format below,
still read until the migration's last step, "Names"). Ops binds
`core.keycloak` to the `e-skylab` realm's successful `REGISTER`,
`UPDATE_EMAIL`, `UPDATE_PROFILE`, `DELETE_ACCOUNT`, `UPDATE_CREDENTIAL`,
`REMOVE_CREDENTIAL` (from the provider's 3.7.0), `FEDERATED_IDENTITY_LINK` and
`REMOVE_FEDERATED_IDENTITY` (from its 3.8.0) user events, to every
admin event on a `USER`, and to the admin `GROUP DELETE`
(`KK.EVENT.ADMIN.e-skylab.SUCCESS.GROUP.DELETE`; the provider publishes no
other `GROUP` event).

Its decoder (`events.DecodeKeycloak`) reads, from 3.4.0's headers, the
event's `id`, `source`, `type` (it must start with
`com.yildizskylab.keycloak.` and match the body's kind), `time`, `subject`
and `dataschema`; the body's `id`, when there, must be the same id. From the
body, as from the legacy format:

- an admin event (an `operationType` and a `resourceType`) or a user event (a
  `type`), each an upper-case Keycloak name; anything else goes to the DLQ;
- in the legacy format (no CloudEvents headers): the id is Keycloak's event
  id, else the message-id, else the body's SHA-256 (the provider before SKY
  LAB's fork sends none; the same body is the same event),
  the source `/keycloak`, the type `keycloak.register`,
  `keycloak.admin.user.update`;
- `realmId`, `clientId`, `userId`, whether Keycloak sent an `error`, and
  `time` when it is Keycloak's milliseconds;
- an admin event's `resourcePath` when it is `users/<id>`, `groups/<id>`
  or `users/<id>/groups/<id>` (a `GROUP_MEMBERSHIP` event; any other path
  is left out, the event is still read);
- the realm's name from the routing key's fourth word
  (`KK.EVENT.ADMIN.<realm>.…`, `KK.EVENT.CLIENT.<realm>.…`): `realmId` is
  Keycloak's internal id of the realm, which core does not know;
- a credential event's `credentialType` when it is `password`, `otp`,
  `webauthn-passwordless` or `webauthn`; any other, or none, is `other`;
- the AMQP content type absent or `application/json`, the body at most
  64 KiB.

It keeps nothing else: the IP address, the details (a sign-up's e-mail, a
change's old and new address), the session, an admin event's representation
and auth details are dropped when the provider still sends them, and fields
it does not know are ignored.

But for a credential event's notice, an event only wakes something: what
changes is decided on a fresh read of Keycloak, and the order of events does not
matter. Keycloak does not lose
them: its provider writes each event to an outbox in the transaction of the
change and publishes it with publisher confirms, retrying until the broker
confirms (provider 3.6.0, in production since 2026-12-05). A retry can hand
the same event over twice with the same id; `consumed_events` drops the
second. The periodic passes stay, for the changes Keycloak raises no event
about and, in production, for Group memberships: `GROUP_MEMBERSHIP` is not
published there yet (`KK_TO_RMQ_ADMIN_RESOURCES=USER,GROUP`). The handler:

- **Wakes the user sync** ([user-sync.md](user-sync.md)) on the user events
  above and an admin's `USER` `CREATE`, `UPDATE` or `DELETE`: it reads
  Keycloak and brings core's row in line, a pass at most every 30 seconds;
  the `USER_SYNC_INTERVAL` pass catches the rest.
- **Removes a person deleted outside the erasure saga.** On an admin's
  `USER DELETE` (the person from `resourcePath`) or a `DELETE_ACCOUNT` (from
  `userId`): when core has an erasure request for the person
  (`account_deletion_requests`, any state), it is the saga's and nothing else
  is done. Otherwise core reads the person from Keycloak: still there, nothing
  is deleted; "not found", their communication preferences and App
  preferences go in the event's transaction (the same rows as the saga's
  `erase_communication_preferences` and `erase_app_preferences` steps and
  the daily deleted people cleanup),
  with the warning
  `keycloak_user_deleted_outside_erasure` (the event id and the person's id,
  no address) and a count: a deletion from the Keycloak console skips the
  saga, and should be seen. Any other Keycloak error is transient (tried
  again, then the DLQ).
- **Wakes the deleted teams cleanup** on a `GROUP DELETE`
  ([communication-preferences.md](communication-preferences.md)): it reads
  the whole Group list, so a deleted Group's sub-Groups, which get no event,
  go too. The first event runs it at once; events that come within 30
  seconds of a run make one more run when the 30 seconds are up (that run
  sees a deletion the first one may have read before). The handler does not
  wait for either. Core's in-process Group caches are not emptied: the event
  reaches one replica of competing consumers, and the caches refresh within a
  minute. What else a deleted Group leaves in core is in
  [group-deletion.md](group-deletion.md#what-a-deletion-leaves-in-core).

- **Marks the person for core's member events** with
  `EVENTS_PUBLISH_ENABLED=true` ([core-events.md](core-events.md)): the
  person of a user event above, of an admin's `USER` event and of an admin
  `GROUP_MEMBERSHIP` event (a person added to or removed from a Group;
  the provider publishes it once `KK_TO_RMQ_ADMIN_RESOURCES` includes it,
  not yet in production, and ops bind
  `KK.EVENT.ADMIN.<realm>.SUCCESS.GROUP_MEMBERSHIP.*`), in the event's
  transaction; a `GROUP DELETE` brings the hourly pass forward.

- **Tells the person of a credential or sign-in account change** with `SECURITY_NOTIFICATION=on`
  ([account-security-notices.md](account-security-notices.md)): an
  `UPDATE_CREDENTIAL`, a `REMOVE_CREDENTIAL`, a `FEDERATED_IDENTITY_LINK` or a
  `REMOVE_FEDERATED_IDENTITY` queues a notice in the event's transaction. Off,
  they are acked.

A `DELETE_ACCOUNT` (deletion from Keycloak's account console, off in our
realm) is also logged as a warning, `keycloak_account_deleted_by_user` with
the event id. An event of another realm, a failed event and any other event
(a sign-in, an admin's `ACTION` e-mail, a `GROUP` `UPDATE`) are acked
unrecorded. So is an event whose part is off: the user sync's with
`USER_SYNC_ENABLED=false`, the deletions' without Keycloak. The startup log
says which parts are on.

## `core.forms`: Forms' events

Forms publishes CloudEvents 1.0 on `forms.events` from its outbox
([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md); the contract Forms writes to: e-skylab
`docs/events/forms.asyncapi.json`, until Forms carries it). Ops binds
`core.forms` to `forms.response.*` and `forms.form.*` (and, for [ADR 0075](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0075-domain-services-do-not-know-each-other-core-decides-notifications-and-forms-mail-moves-to-core.md), to
`forms.workflow_run.*` and `forms.attempt.*`): the routing key is the type
without its `com.yildizskylab.` prefix. The default decoder reads the
envelope; code: `internal/formsfeed`. The table's types are the reverse-DNS
ones (`com.yildizskylab.forms.response.created`); until Forms' release moves
to them, its legacy types (`forms.response.created`) and source (`/forms`)
are read the same way ("Names").

| Type | `data` core reads | What core does |
| --- | --- | --- |
| `forms.response.created` | `formId`, `responseId`, `status` (`accepted`, `pending`, `declined`), `userId` (null for a guest), `hasGuest`, `submittedAt` (RFC 3339 with a zone), `hiddenFields` (name → value), `version` | the Ticket rule ([form-response-tickets.md](form-response-tickets.md)) |
| `forms.response.status_changed` | `formId`, `responseId`, `status`, `userId`, `version` (`nextFormId`, `returnedQuestionCount`, `reviewedAt` are [ADR 0075](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0075-domain-services-do-not-know-each-other-core-decides-notifications-and-forms-mail-moves-to-core.md)'s, read later) | the same rule, on the answer's state now |
| `forms.form.updated` | `formId`, `status` (`open`, `closed`, `deleted`), `closesAt` (null or RFC 3339), `version` | the feedback reminders ([event-feedback.md](event-feedback.md): a closed form's are cancelled for good) |
| any other (`forms.workflow_run.reopened`, `forms.attempt.updated` until [ADR 0075](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0075-domain-services-do-not-know-each-other-core-decides-notifications-and-forms-mail-moves-to-core.md)'s mail moves to core) | | unrelated: acked, not recorded |

An event whose `source` is neither `https://forms.yildizskylab.com` nor the
legacy `/forms`, whose `dataschema` names a version other than 1 (the number
after its last colon: `tag:yildizskylab.com,2026:schema:forms.response.created:1`,
the legacy `urn:skylab:schema:forms.response.created:1`), or whose data lacks an id, a known status or a `version` goes
to the DLQ. A `dataschema` that is absent is read as version 1.

**Version order.** Events of one record may come out of order ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)
§5). Core keeps the latest `version` it handled of each answer and form
(`forms_record_versions`, migration `20261124160000`: kind, the record's
id, the version, when; no personal data) in the event's transaction: an
event of an older or equal version changes nothing (`outcome` `stale`). A
`version` is a whole number (a row version) or an RFC 3339 time (Forms'
`UpdatedAt`, read as its microseconds); a publisher uses one or the other.
A row goes 30 days after its last change, hourly, with `consumed_events`.

**One rule.** An answer becomes a `ticket.FormResponse` and goes to
`ticket.Service.RecordFormResponse`, with the forms service's authority
(only Forms' RabbitMQ user may publish on `forms.events`): `submittedAt`
against the registration closure (a late answer is judged by when it was sent; [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)), the `davet` hidden
field as the feedback
invite's code, a feedback form's answers marking invites and writing no
Ticket, capacity and the waiting list ([event-capacity.md](event-capacity.md)),
and whatever the rule does with a declined answer. A test runs the same
answers both ways (an event, the rule called directly) and compares the
Tickets. The deprecated HTTP report writes no Ticket
([form-response-tickets.md](form-response-tickets.md)); the rule is safe to
repeat, so the later of an event and a pull of the same answer finds the
Ticket there.

**Not one transaction (a deviation on purpose).** The event's record in
`consumed_events` and its version in `forms_record_versions` are written in
the delivery's transaction, but the Ticket rule writes the Tickets (and
queues their mail) through its own store, in transactions of its own: the
idempotent consumer pattern's "the message id in the same transaction as
the business change" does not hold here. What closes the gap is the rule
being safe to repeat: when the Tickets are written and the delivery's
transaction then fails (a lost connection, a crash before the ack), the
broker hands the event over again and the rule finds the Tickets there,
writing nothing and mailing nobody a second time. Moving the rule into the
consumer's transaction would have split it from the pulls', which is the
one thing every way in must share.

**Claim check.** An event never carries a guest's name or e-mail, so personal
data stays out of the queues ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)). For an accepted answer to an application form (a current Event's
application or extra form) core reads the answer from Forms when the event
lacks what a Ticket needs: a guest's answer (`userId` null and `hasGuest`),
and every `status_changed` (which carries no `submittedAt` or hidden
fields):

```http
GET {FORMS_INTERNAL_URL}/internal/v1/forms/{formId}/responses/{responseId}
Authorization: Bearer <core's service account token: aud ∋ forms, skyforms:responses:read-service>
```

It answers `forms.response.created`'s data with `guest`
(`{"firstName", "lastName", "email"}`, null for a signed-in person's answer).
The read is the answer's state now: its version, when newer, is kept. The
name and e-mail live in memory for the call to the Ticket rule; no log
line, metric, error or table holds them. A pending or declined answer, an
answer to a feedback form, and a form core does not know are never read.

**Outcomes.** A form no current Event lists and none uses for feedback is
unrelated (not recorded, never read). Permanent, to the DLQ: data the rule
refuses (`ticket.ErrInvalid`: a guest without a name), and a read that
finds nothing (`404`: the answer was deleted, or Forms has no such route
yet). Transient (1 and 5 seconds, then the wait queues, then the DLQ):
Forms down, `401`,
`403` (core's account lacks the role: the realm's fix makes the next try
go; `skylab_forms_answer_reads_total{result="forbidden"}`), `429`, `5xx`,
the database. The daily catch-up pull ([form-pulls.md](form-pulls.md))
catches what an event missed.

Each answer writes one line, `"event":"form_response"`, as the HTTP
report's: `via` (`event`), `event_id`, `form_id`, `response_id`, `status`,
`outcome` (the rule's, or `stale`, `gone`, `invalid`, `failed`),
`tickets_written`, `listing_events`; never the `userId`, a name or an
e-mail. A form's state writes `"event":"form_state"` with `form_id`,
`status`, `outcome` and `reminders_cancelled`.

## Names and the catalog

The catalog is machine-readable (AsyncAPI, [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)): each publisher carries the AsyncAPI 3 document of what it
sends (Keycloak: `e-skylab-keycloak` `rabbitmq-provider/asyncapi.json`;
Forms: e-skylab `docs/events/forms.asyncapi.json` until Forms carries it),
e-skylab `docs/events/README.md` lists them with the exchanges, queues, DLX,
DLQs and the alternate exchange, and core's [`asyncapi.json`](../asyncapi.json)
says what core reads, on which queue, with `core.retry` and the wait queues
of the delayed retries. CI checks core's document, its examples against
their schemas and the CloudEvents rule (each event's `dataschema` is the
`$id` of its data's schema) (`lint`, `scripts/asyncapi`), and
`cmd/core-backend`'s test reads every example through core's own decoders.

The consumer-driven side: core's receive schemas are its contract.
`contracts/` holds copies of the producers' documents, each pinned by its
repository, path and SHA-256 in `contracts/producers.json`; `lint` checks
every copy against its digest offline (`scripts/asyncapi/upstream.cjs`), and
`TestProducerExamplesAreReadByCore` reads every producer example through
the decoder of the queue it lands on. e-skylab's `tools/asyncapi/contracts.cjs`
checks the producers' examples against core's receive schemas (and core's
examples against the producers' send schemas, so a producer narrowing an
enum is caught) on every e-skylab pull request and nightly, and fails the
nightly run when a producer's main file no longer has the pinned digest:
then the copy and the digest are updated here. A producer's own pull request
runs the same check against core's receive schemas with its candidate
document (e-skylab's `event-contract` action). Core's receive schemas carry
no `$id`: that is the producer's schema's.

The rule (CloudEvents 1.0, its MUSTs and SHOULDs): `type` reverse-DNS under
`com.yildizskylab.` (the routing key is the type without that prefix, so the
topology's bindings and users' write prefixes do not change), `source` an
absolute URI (`https://forms.yildizskylab.com`; Keycloak's realm issuer),
`time` RFC 3339, `dataschema` a URI whose last number is the data's version
(`tag:yildizskylab.com,2026:schema:<type>:<n>`, RFC 4151), structured mode
or the AMQP binding's binary mode.

The move to these names, publisher and consumer together (short downtime
over a compatibility window):

1. This release: core reads the new names and the legacy ones (Forms'
   `/forms` and `forms.response.created`, Keycloak's body without headers).
2. Keycloak 3.4.0 and Forms' release that publishes the new names, in any
   order after step 1. An outbox row keeps the envelope it was written with,
   so a retry never mixes the two.
3. When `core.forms`, `core.keycloak`, their DLQs, their wait queues and
   Forms' outbox hold no message of the legacy names (the release log
   checks, not a window of days; core counts every delivery in a legacy
   envelope, `skylab_events_legacy_envelope_total{queue}`, and logs
   `events_legacy_envelope`): core drops the legacy reading (`formsfeed.LegacySource`, the
   legacy types, `events.KeycloakSource` and the headerless Keycloak path).

A consumed event's record keys on its source: an event Keycloak or Forms
published before its move and handed over again after it is recorded under
its old source, still the same event; its handlers are safe to repeat
either way.

## `consumed_events`

Migration `20261021153000` (expand only):

| Column | |
| --- | --- |
| `consumer` | the subscription's consumer name, 1 to 100 bytes |
| `source`, `event_id` | the CloudEvents source and id, 1 to 255 bytes each |
| `processed_at` | when it was handled |

The primary key is the first three; an index on `processed_at` serves the
cleanup. Ids only, no personal data.

A row goes 30 days after it was handled ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md) §2.7): longer than a
publisher's outbox (7 days) and a DLQ (14 days) can hand the same event over
again. The cleanup runs at startup and then hourly on every replica, 1,000 rows
a statement.

## What it tells

Log lines are JSON with an `event` name and carry the queue, the event's type
and id, the error, and `trace_id` when the event has a valid `traceparent`,
never the event's data or the password:
`events_connected`, `events_connect_failed`, `events_connection_lost`,
`events_consuming`, `events_channel_closed`, `events_handled` (with its
outcome: processed, duplicate or unrelated), `events_retry` (an in-process
retry), `events_retry_delayed` (handed to a wait queue: which retry of how
many, the wait), `events_retry_unavailable` (no wait queue took the copy, and
why), `events_dead_lettered` (with the in-process tries and the delayed
retries it had), `events_legacy_envelope` (an event in a legacy name or
format, still read), `events_settle_failed`,
`events_record_cleanup_failed`, `keycloak_account_deleted_by_user`,
`keycloak_user_deleted_outside_erasure`, `form_response` (`via` `event`),
`form_response_submitted_at_ignored`, `form_state`,
`forms_record_versions_cleanup_failed`.

`/v1/metrics` (internal):

- `skylab_events_enabled` (0 when off; the consumer has no other series then,
  the cleanup's two counters at the end stay)
- `skylab_events_connected`, `skylab_events_connect_failures_total`
- `skylab_events_consuming{queue}`
- `skylab_events_consumed_total{queue,outcome="processed|duplicate|unrelated|delayed|dead_lettered"}`
- `skylab_events_redelivered_total{queue}`, `skylab_events_retries_total{queue}` (in-process)
- `skylab_events_delayed_retries_total{queue,wait="10s|1m|10m|1h"}`
- `skylab_events_legacy_envelope_total{queue}`: deliveries in a legacy
  envelope (Keycloak's body without CloudEvents headers, Forms' `/forms`,
  `forms.*` or `urn:skylab:schema:` names); the migration's last step waits
  for it to stop growing
- `skylab_events_dlq_total{queue,reason="invalid_envelope|permanent|retries_exhausted|retry_unavailable|handler_panic"}`
- `skylab_events_records_deleted_total`, `skylab_events_record_cleanup_failures_total`
- `skylab_keycloak_users_deleted_outside_erasure_total` (with the consumer on)
- with `core.forms` on, or the pulls ([form-pulls.md](form-pulls.md)): `skylab_forms_answers_total{via,outcome}`,
  `skylab_forms_answer_reads_total{result="ok|not_found|forbidden|invalid|failed|off"}`,
  `skylab_forms_form_states_total{outcome="processed|stale|failed"}`

## Tests

skykit-go's `events` has unit tests for the settings, the envelope (both
content modes) and its `traceparent`, every outcome of a delivery, the masking of a handler's error in the
log, the reconnection wait and a broker that cannot be reached, and integration tests against PostgreSQL and a real RabbitMQ 4.2
(skykit-go's `testkit/rabbitmq`, the image e-skylab-keycloak's tests run). The broker
test sets up [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)'s topology (quorum queue, `delivery-limit`,
at-least-once dead-lettering to a DLQ, wait queues with a short TTL and the
retry exchange) and a core user without `configure` whose only `write` is
`core.retry`, and checks: an event handled once however often it comes, the
four ways to the DLQ with nothing written (the transient one after both wait
queues), a delayed retry that comes back after its wait and goes, a put-back
from the DLQ that starts the delayed retries over, a missing wait queue and a
user without the permission sending a transient failure to the DLQ
(`retry_unavailable`), a memory alarm (`set_vm_memory_high_watermark`)
under which two copies reach the DLQ within the publish's bound and a
shutdown ends, unrelated events, a reconnection after
the broker drops the connection, a missing queue that leaves the others alone
and is picked up once declared, a shutdown that returns the delivery in
hand to its queue, and a consumer the broker cancels while both handlers are
busy. `internal/keycloakevents` tests Keycloak's format (3.4.0's CloudEvents
and the legacy body; no id: the same body is the same event).
`cmd/core-backend` tests which Keycloak events wake the user sync, the
`EVENTS_FORMS_ENABLED` switch and that the forms events' authority passes the
real authorizer, and reads every example of `asyncapi.json` through core's
decoders. `internal/formsfeed` tests Forms' data, the legacy names, the version order
(and `forms_record_versions` against PostgreSQL), the claim check with a
fake Forms (a guest's name never in a log line), every way to the DLQ, the
form state, and the same answers through an event and through the HTTP
report's call ending in the same Tickets (room, a waiting list, full,
pending, declined).

## Against the standard

What matches: CloudEvents 1.0 and its AMQP binding (both content modes read,
reverse-DNS types, absolute sources; RabbitMQ 4 hands AMQP 0-9-1 headers to an
AMQP 1.0 consumer as application properties, where the binding puts the
attributes), an AsyncAPI 3 catalog checked in CI, RabbitMQ's data safety guidance (manual acknowledgements after
the work is committed, a bounded prefetch, an idempotent consumer, no
immediate requeue on a quorum queue), the idempotent consumer pattern
(microservices.io: the message id recorded in the same transaction as the
business change), CloudEvents' `source` + `id` uniqueness, Azure Service
Bus' model of a bounded delivery count with a dead-letter queue, the
two-level retry of NServiceBus' recoverability and MassTransit (immediate
retries in the process, then delayed retries through the broker, then the
DLQ) with the delayed retries on RabbitMQ's own TTL and dead-lettering (a
wait queue per wait, as NServiceBus' RabbitMQ transport builds its delays;
no delayed-message plugin), a publish confirmed before the ack (RabbitMQ's
reliability guide), publishing on a connection of its own, and for
`core.keycloak` Microsoft Entra provisioning's model: a periodic sync is the
truth, a change notification only brings the next pass forward.

Deviations: dropping repeats is the consumer's, the broker has no duplicate
detection window ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)); prefetch 20 is under RabbitMQ's suggested 100 to 300, for a
low volume with a database write each; `traceparent` follows CloudEvents'
Distributed Tracing extension, but core has no tracing (no OpenTelemetry
spans or collector): the trace id only joins log lines.

## Rolling back

`EVENTS_ENABLED=false` and a redeploy: core closes its connection and stops
consuming; the events wait in the queues. `EVENTS_FORMS_ENABLED=false` and a
redeploy stops `core.forms` alone; its events wait. The pulls are off too,
and the deprecated HTTP report writes no Ticket: no Ticket comes from Forms
until the switch is on again, then the queued events and the daily pull
close the gap. Nothing is lost. `forms_record_versions`' down drops it;
the code before reads no version. The table stays and is cleaned up as
before; the migration's down drops it, and the code before this change does
not read it.

The delayed retries roll back with the image: the core before them never
publishes a copy and retries in the process (1, 5, 30 seconds) as before.
Copies still in a wait queue come back to their queue when their wait is
over and are handled the same way (it ignores the two headers). The wait
queues, `core.retry` and core's `write` on it can stay; ops removes them only
once the wait queues are empty. Applying the topology before this image (the
order of a release) changes nothing for the core before it: nothing publishes
to `core.retry`. This image without the topology, or without the
permission, sends each transient failure that outlasts the in-process
retries to the DLQ (`retry_unavailable`), where the put-back finds it.
