# Core's events

Core publishes Integration events of its own on `core.events` ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)): a person became or stopped being a Member or
YK, core started erasing an account, and the account of a person core
records was turned off or on in Keycloak. The first consumer is SkyMail,
which releases a club address when its owner leaves the club and asks YK
when the owner leaves YK ([ADR 0100](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0100-skymail-gives-yk-members-a-club-address-as-an-alias-of-info-and-runs-as-its-own-product.md)'s 2026-12-03 and 2026-12-04 addenda);
until now it learnt that by asking core every night. It also stops a
turned off account at its own door at once, instead of when the person's
last access token runs out (Microsoft Entra's continuous access
evaluation: a critical event from the source, the resource refuses).
SkyNotify consumes `core.account.*` on its queue `skynotify.core`
(skynotify-backend #180): `core.account.erasure_started` blocks the person
on SkyNotify's `/v1` (its own record, `account_blocks`), in the
transaction that records the event as consumed; the other `core.account`
types are acked and counted until it acts on them.

Code: `internal/coreevents` (the outbox, its relay, the envelope),
skykit-go's `events.Publisher` (the broker side), `internal/memberstate`
(the record of people's relations, the marks, the hourly pass), wired in
`cmd/core-backend/member_events.go` and `integration_events.go`.

## The contract

| Type | When |
| --- | --- |
| `core.member.joined` | The person became a Member: a Group in `/UYELER`'s tree. |
| `core.member.left` | The person is no Member any more: no Group left in the tree, or the account deleted in Keycloak outside an erasure. |
| `core.yk.joined` | The person entered a YK root's tree (a Privileged root whose last segment is `YK`: `/YK`, `/UYELER/YK` by default). |
| `core.yk.left` | The person is in no YK root's tree any more. |
| `core.account.erasure_started` | Core started erasing the account ([ADR 0051](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0051-core-orchestrates-cross-service-erasure.md)). A request is never withdrawn. |
| `core.account.erasure_requested` | The services are to erase the person now ([contract](account-erasure-command.md#13-erasure-event)). Only while `ACCOUNT_ERASURE_TRANSPORTS` asks a service with events. Its data is `{"request_id", "sub"}`, not the member data below. |
| `core.account.disabled` | The account was turned off in Keycloak (`enabled` false: the console, core's own route, kcadm, the Admin REST API), while core records the person (a Member or YK). |
| `core.account.enabled` | The account core recorded as turned off is on again. |

Member and YK are what `POST /v1/members/resolve` answers
([club-members.md](club-members.md)). After `core.account.erasure_started`
no member or YK event is published for the person, while the erasure runs or
once it is done (no `core.member.left` or `core.yk.left` follows). One event
of theirs can still come: `core.account.erasure_requested`, when a service is
asked to erase with an event; the Erasure command asks the others. A consumer treats `erasure_started` as the person
going: core answers them as erasing (`erasing: true`, no relations). A
person deleted in Keycloak outside an erasure is different: they leave as
a Member and as YK (`core.member.left`, `core.yk.left`).

`core.account.disabled` and `core.account.enabled` follow Keycloak's
`enabled` flag of a person core records (it is what
`POST /v1/members/resolve` answers as `enabled`):

- Only a person with a row: an account without a relation publishes
  nothing. A person first recorded with the account off (they join while
  it is off) gets `core.account.disabled` with `core.member.joined`; a
  person core has no row for counts as on.
- `core.account.disabled` goes only while the person keeps a row: turned
  off as they leave every tree, they get only `core.member.left` /
  `core.yk.left`. `core.account.enabled` goes whenever the account of a
  person recorded off is on again, even as they leave. A person whose row
  goes while the account is off (they leave every tree turned off) gets no
  `core.account.enabled` when it is turned on later: core no longer records
  them. A consumer that blocks asks core again when they come back
  (`core.member.joined`, `core.yk.joined`), so its block is not left
  behind.
- An erasure takes the place of both: core turns the account off itself
  ([ADR 0051](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0051-core-orchestrates-cross-service-erasure.md)), and `core.account.erasure_started` says more. While the
  erasure runs, and when it is done, neither is published.
- Keycloak's temporary lockout (brute force) leaves the account enabled:
  no event (no token is issued anyway). A permanent lockout turns it off
  without an admin event: the hourly pass finds it.

A consumer decides on core's answer, not on the type: an `enabled` that
arrives before the `disabled` it follows is harmless when the consumer
asks core.

The contract is machine-readable in `asyncapi.json` (`sendMemberEvents`
on `core.events`, a schema and an example per type; [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)): CI checks the examples against the schemas and the CloudEvents
rule (`scripts/asyncapi`), and `internal/memberstate`'s test writes each
example with core's own code.

**Data** (schema version 1), every type:

```json
{"sub": "5f7c2a8e-…", "version": 42}
```

Nothing else: no name, address, Group path or club address. The type says
which relation changed. A consumer that decides about the person asks core
what holds now (`POST /v1/members/resolve`, `members:read`): the event is a
hint, the decision is taken on a fresh read (Microsoft Graph's basic change
notification). `version` is one growing number (the `member_state_version`
sequence) over every change core records; the events of one change share
it. Order is not guaranteed: a consumer that decides on the data skips a
person's event older than the newest it handled; a consumer that asks core
does not need to.

**Envelope**: CloudEvents 1.0, structured JSON, by the platform's event rule
(CloudEvents' MUST and SHOULD, [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)): `specversion`
`1.0`, `id` (the outbox row's id, a UUIDv7, never changed by a retry),
`source` `https://api.yildizskylab.com` (core's, the same in every
environment), `type` reverse DNS (`com.yildizskylab.core.member.joined`),
`time` (when the change was recorded, UTC), `datacontenttype`
`application/json`, `dataschema`
`tag:yildizskylab.com,2026:schema:<routing key>:1` (an RFC 4151 tag URI;
the last part is the schema version), `data`. No `traceparent`: the
events come from background work. AMQP: the routing key is the type
without `com.yildizskylab.` (`core.member.joined`), `delivery-mode 2`,
`content-type application/cloudevents+json`, `message-id` = `id`, `type`
= the CloudEvents type, `app-id` `core`, `timestamp` (the row's time); at
most 64 KiB, mandatory. The table above names the types by routing key.

## Off by default

`EVENTS_PUBLISH_ENABLED` is `false` unless set. Off, core publishes nothing,
records nothing and marks nobody: at startup it writes the flag the erasure
request's trigger reads (`member_state_runs.enabled`) off, and the trigger
marks only while it is on (on, the recorder writes it on as it starts). On, it needs
`EVENTS_ENABLED=true` (the same broker settings and user,
[integration-events.md](integration-events.md#settings)) and Keycloak
(`KEYCLOAK_URL`); otherwise core stops, naming what is missing. Any value
other than `true` or `false` stops core.

## Where an event comes from

Keycloak holds the Groups. Core keeps its own record of each person's
relations, `member_states` (Member, YK, being erased; the version of the
last change; no row for a person with none). Whoever changed the Groups,
core reads the person again (`identity.ClubMembers.Resolve`, the same
answer as the route) and, in one transaction, writes the new row and an
outbox row per changed relation: the transactional outbox.

What brings a person to be read again is a durable mark in
`member_state_checks`:

| What | When the mark is written |
| --- | --- |
| Core's own membership writes: the member routes, a handover, an expired term's removal (`memberWatch`, under the Team audit record) | before the write to Keycloak, due in 2 minutes (longer than the write can take); again after it, due at once. A mark that cannot be written stops the write (`503 audit_unavailable`, as an audit row that cannot be opened); a crash after the write still leaves the first mark |
| Core turning an account off or on (`identity.UserAccounts.SetEnabled`, `accountWatch`) | as core's own membership writes: before the write to Keycloak, due in 2 minutes; again after it, due at once; a mark that cannot be written stops the write (`503 audit_unavailable`) |
| `core.keycloak`: a sign-up, a profile or e-mail change, an account console deletion, an admin's `USER` event (an account turned off or on, in the console or kcadm too), and `GROUP_MEMBERSHIP` (a person added to or removed from a Group, in the console too) | in the event's transaction |
| An erasure request | in the request's transaction (a trigger on `account_deletion_requests`, while the recorder is on and has run its first pass) |
| The hourly pass | for everyone the club's trees and the record disagree on |

A mark that comes while its person is being read moves the mark's
generation on, so it stays and the person is read again. Marks are leased
(2 minutes) to one replica at a time, 100 at a time, the most one Resolve
answers, under a token of the lease: a reader whose lease ran out and went
to another replica records nothing of it. A read that fails (Keycloak,
core's rows) is asked again one person at a time, so only who cannot be
answered waits; a mark that waits is put off 5 s doubling to 5 minutes,
never given up. A Keycloak that gives no answer (a timeout, a failed
connection, 5xx: `identity.ErrClubMembersUnreachable`) puts off at its
first failure every mark not answered yet, instead of asking the rest one
by one, and every question ends at three quarters of the lease (a context
deadline), so a Keycloak that hangs never keeps the marks past their lease.
A Keycloak event wakes the reader once its transaction has committed
(`events.AfterCommit`: not on a rollback, a duplicate or a redelivery).

**The hourly pass** (`ReconcileInterval`; one replica at a time, a session
advisory lock) walks `/UYELER`'s tree and the YK roots' trees
(`identity.ClubMembers.Tree`: every Group's direct members) and marks
whoever disagrees with the record: someone in the trees and not recorded
with that relation or with the account's flag the other way (the Group
member list carries `enabled`: no read of its own), someone recorded and
not in the trees, a person being erased. It only marks; the read decides. A deleted Group (`core.keycloak`'s
`GROUP DELETE`) and a Group moved or deleted through core bring it forward;
a wake within 30 seconds of the last one is put off until they are over,
never dropped. A tree that cannot be read marks nobody. Until
Keycloak publishes `GROUP_MEMBERSHIP`, a change made in Keycloak's console
reaches the events through this pass.

**The first pass** records everyone in the trees, with the account's flag,
with no event, and opens
the marks: before it, marks wait unread (a person without a row is not
known yet) and an erasure request marks nobody.

## Publishing

The relay (`coreevents.Relay`, one per replica) takes the due outbox rows,
20 at a time, with `FOR UPDATE SKIP LOCKED`, publishes them one by one and,
in the same transaction, deletes each one the broker confirmed. The
publisher (`events.Publisher`) has one long-lived confirm channel on core's
one publishing connection (`events.PublishConnection`,
`core-backend-publisher` in the management UI; RabbitMQ advises a
connection either publishes or consumes), which the consumer's delayed
retries share on a channel of theirs. Both are opened when the first event
needs them and again after they are lost, and the connection carries the
delayed retries' alarm protections ([integration-events.md](integration-events.md)):

- While the broker says the connection is blocked (`connection.blocked`: a
  memory or disk alarm) a publish fails at once (`blocked`); one the broker
  blocks mid-way gives up within 10 seconds, its channel let go and the
  connection kept, so the next goes as soon as the broker unblocks it.
- No call waits on the broker longer than 10 seconds (`ConfirmTimeout`):
  opening the connection or the channel, confirm mode, the publish and its
  confirm. A broker that leaves one unanswered otherwise costs the
  connection, closed with a 2-second deadline; so does the shutdown.
- A failure that is the broker's or the connection's (`not_connected`,
  `blocked`, `timeout`, `closed`) puts its row off and leaves the rest of
  the batch for the next pass.

- A row goes only on `basic.ack` for a message the broker did not return.
- Every message is `mandatory`. A type nobody binds goes to `unrouted`
  through the exchange's alternate exchange (ops' `events` policy):
  RabbitMQ counts that as routed, the row goes, and the watch alarms on
  `unrouted`. Without the alternate exchange the broker returns it
  (`basic.return`, which comes before the ack) and the row stays.
- `basic.nack`, a return, a closed channel and no confirm in 10 s leave
  the row, tried again 1 s doubling to 5 minutes. **A row is never given
  up** ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md) lets an outbox give up after 7 days; core's does not): the oldest row's
  age is a metric and the watch alarms on it.
- A row the broker confirmed whose delete is lost (the transaction fails
  after the ack) is published again with the same id: consumers drop
  repeats by `(source, id)`.

Core's RabbitMQ user (ops, `users.json`): write `^core\.(events|retry)$`,
topic write `^core\.` on `core.events`, read `^core\.(forms|keycloak)$`, no
configure ([integration-events.md](integration-events.md)). Core declares
nothing.

## Tables

Migrations `20261206140000` and `20261206180000` (the account's flag),
expand only. Ids and flags, no personal data. A row recorded before
`20261206180000` reads as on; the next hourly pass marks whoever is off,
and their `core.account.disabled` goes once.

| Table | | Kept |
| --- | --- | --- |
| `core_event_outbox` | `id`, `type`, `body` (the CloudEvents JSON), `created_at`, `attempts`, `next_attempt_at`, `last_error` (a failure's label) | until the broker confirms |
| `member_states` | `sub`, `member`, `yk`, `erasing`, `disabled` (Keycloak's `enabled` false), `version`, `changed_at` | while the person is a Member or YK or being erased |
| `member_state_checks` | `sub`, `generation`, `created_at` (the first mark), `requested_at`, `due_at`, `lease` (the reader's token), `leased_until`, `attempts` | until read |
| `member_state_runs` | `baseline_at`, `reconciled_at`, `enabled` (one row; core writes `enabled` from `EVENTS_PUBLISH_ENABLED` at startup, and the erasure trigger marks only while it is true) | |

The sequence `member_state_version` gives the versions. The trigger
`member_state_mark_erasure` marks an erasure request's person.

## What it tells

Log lines (JSON, ids only): `core_event_published` (type, id),
`core_event_publish_failed` (type, id, reason, attempts, retry_in),
`core_events_relay_failed`, `member_state_changed` (type, subject), `member_state_read_failed`,
`member_state_pass` (people, recorded, marked), `member_state_baseline`,
`member_state_pass_failed`, `member_state_mark_failed`.

`type`, in a log line and as a metric label, is the CloudEvents type
(`com.yildizskylab.core.member.joined`), never the routing key: one form
with the consumers' log lines and metrics (core's `events_handled`,
SkyMail's `skymail_core_events_total{type}`, SkyNotify's
`skynotify_core_events_total{type,result}`).

`/v1/metrics` (internal):

- `skylab_core_events_publish_enabled` (0 when off; no other series then)
- `skylab_events_publishing_connected`, `skylab_events_publishing_blocked` (the shared publishing connection; 0 until something publishes)
- `skylab_core_events_published_total{type}`
- `skylab_core_events_publish_failures_total{reason="not_connected|blocked|nacked|returned|timeout|closed"}`
- the outbox families ([outbox-metrics.md](outbox-metrics.md)):
  `skylab_outbox_pending{outbox="core_event_outbox"}`,
  `skylab_outbox_oldest_pending_seconds{outbox="core_event_outbox"}`, and the
  same for `member_state_checks`; neither is ever given up. The watch alarms
  on any outbox's oldest pending row past `OUTBOX_AGE_MAX` (an hour; hub
  `ops/wizards/rabbitmq/watch`): a broker or a Keycloak that keeps an event
  from going for that long.
- `skylab_member_state_changes_total{type}`, `skylab_member_state_read_failures_total`
- `skylab_member_state_passes_total{result="baseline|ok|failed"}`, `skylab_member_state_pass_marked`

## Turning it on

1. Ops: `core.events` (topic, durable), core's write permission, SkyMail's
   user, `skymail.core` with its DLQ and bindings, and `core.keycloak`'s
   binding for `GROUP_MEMBERSHIP` (topology and users files, the set-up
   wizard; that binding stays empty, and harmless, until step 5).
2. Core with this change, `EVENTS_PUBLISH_ENABLED=false` (nothing happens).
3. SkyMail's consumer, so that `skymail.core` has one before the first
   event (no `unrouted`, no queue without a consumer).
4. `EVENTS_PUBLISH_ENABLED=true` and a redeploy: the first pass records
   everyone, then changes are published.
5. Keycloak's provider that publishes `GROUP_MEMBERSHIP` (its binding is
   there since step 1).

## Tests

`internal/memberstate`: what each answer records and publishes (`Next`),
whom the pass marks (`Stale`), and against PostgreSQL the first pass, the
account's flag (turned off and on once each, the same answer read again,
a change only the pass finds, an erasure, an account without a relation,
turned on as they leave), the
marks before and after a write, the erasure request's trigger, a mark made
during a read, a failed read and pass, a Keycloak that does not answer or
hangs (every mark put off within the lease, nobody asked alone after the
first such failure), and the outbox rows' envelopes.
skykit-go's `events`: `AfterCommit` runs after a committed attempt only (not
after a rollback, a failed commit, a permanent error, a panic, an
unrelated event or a redelivery), and in the memory alarm core's own
events, sharing the delayed retries' connection, are refused at once, open
no second connection and go once the alarm is over.
`internal/coreevents`: the envelope (read back by core's own decoder) and,
against PostgreSQL and a real RabbitMQ 4.2 with ops' topology, a bound
type reaching its queue with the contract's properties, an unbound type
through the alternate exchange, a return without it (the row stays, put
off), core's user refused outside `core.events` on the shared connection
(one connection, the other job's channel unharmed), a reconnection, and a
memory alarm (`set_vm_memory_high_watermark`): the first event gives up
within the bound, the next at once, both rows stay, the relay stops at
once, and both go once the alarm is over.
`internal/identity`: the trees' walk, and which failures are no answer
from Keycloak. `cmd/core-backend`: which Keycloak
events mark whom, `memberWatch` and `accountWatch`.

## Against the standard

What matches: Microsoft Entra's continuous access evaluation for the
account's flag (the source publishes "user disabled" at once, the resource
refuses before the token runs out; a periodic comparison is the safety
net); the transactional outbox with a relay that tries until it
succeeds (microservices.io); RabbitMQ's publisher confirms, `mandatory`
with a return handler and an alternate exchange, a connection that only
publishes; CloudEvents 1.0 and `source` + `id` uniqueness; Microsoft
Graph's basic change notification (ids only, the receiver reads the
resource) with a periodic full comparison as the safety net (Graph's delta
query, Entra provisioning's incremental cycle and its first cycle that
records without acting).

Keycloak's own events follow the same pattern: its provider writes each
event to an outbox in the transaction of the change and publishes it with
publisher confirms, retrying until the broker confirms (provider 3.6.0, in
production since 2026-12-05; [Keycloak events to RabbitMQ](https://github.com/skylab-kulubu/e-skylab-keycloak/blob/main/docs/keycloak-events-to-rabbitmq.md)).

Deviations: production does not publish `GROUP_MEMBERSHIP` yet
(`KK_TO_RMQ_ADMIN_RESOURCES=USER,GROUP`), and Keycloak raises no event at
all for some changes (a membership an identity provider mapper gives at
sign-in; the members of a deleted Group, for whom only the Group's
`GROUP DELETE` comes, which brings the pass forward): those reach core
through the hourly pass.

## Rolling back

`EVENTS_PUBLISH_ENABLED=false` and a redeploy: nothing is recorded or
published; rows left in the outbox wait (on again, they go). The
migration's down drops the tables, the sequence and the trigger; the code
before this change reads none of them. `20261206180000`'s down drops the
`disabled` column; the code before it does not read it.
