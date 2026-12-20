# Mail outbox

The mails core used to post once, inline, telling nobody when SkyNotify did not answer, go through a durable outbox, `mail_outbox` (migration `20261207140000`; package `internal/mailoutbox`). Sector alignment audit, December 2026: a mail that is owed is written in the transaction that makes it owed and is sent if and only if that transaction commits (the transactional outbox pattern); SkyNotify being down only delays it.

Commands to SkyNotify stay HTTP with an `Idempotency-Key` (commands go over HTTP with a local outbox, events over RabbitMQ; [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)). The other mails core sends already have their own outboxes of the same shape (`certificate_mails`, `attendance_mails`, `event_status_mails` …, [outbox-metrics.md](outbox-metrics.md)).

## Kinds

| `kind` | Owed when | `ref_id` | Written in | Sent by |
| --- | --- | --- | --- | --- |
| `consent_confirmation` | a pending contact consent is recorded, or the same grant is given again and its resend is due ([contact-consents.md](contact-consents.md)) | the `contact_consents` row | the grant's transaction (`consent.Service.Grant`) | `consent.Service.DeliverMail` |
| `certificate_auto_finalized` | an Event's attendance closes by itself ([certificate-rule.md](certificate-rule.md)) | the finalization's `certificate_batches` row | the batch's transaction (`certificate.PostgresStore.CreateBatch`) | the certificate service's `DeliverMail` |
| `problem_answered` | a problem report's answer changes | one pending `problem_report_answer_notices` revision | the report update transaction | the answer deliverer when registered |

A row holds ids only: no address, name or variable. The deliverer reads them when it sends, so a row of a person erased since (their consent rows are deleted, their account gone) has nothing left to send and is settled `skipped`. One row of a kind and ref waits at a time (`mail_outbox_waiting_key`); a finalization's mail is written once ever (`mail_outbox_auto_finalized_key`).

The immediate certificate issuance (`certificate.NewService`, `LegacyImmediate`) used to send the certificate mail inline when its queue could not be written. It now writes the certificate and its `certificate_mails` row in one transaction ([certificate-mail.md](certificate-mail.md)).

## Private answers

Migration `20261219151000` adds one pending copy of each changed answer, a named deviation from the ids-only rule above ([data-lifecycle.md](data-lifecycle.md)). Closing or reopening alone creates none. An earlier revision blocks a later one for the same report while its outbox row is pending and unexpired, including during a lease or retry delay. A correction can proceed as soon as its predecessor expires, even before cleanup. Every retry uses the same outbox row and the same text. Only the reporter receives the notification. The answer belongs in the email body. The inbox summary omits it.

Finishing a revision removes its pending text in the same transaction. Deleting the report also removes all copies. The original report keeps its current answer under its [normal retention rule](data-lifecycle.md). The worker also limits this kind to `MailKeyLimit` (48 hours) from enqueue, including time before the first claim. It checks the time left before dispatch. If the worker loses its lease first, it leaves the revision for another worker to claim under the same key. The worker checks its hourly purge schedule after every batch. The purge settles expired rows, skips missing reports and removes obsolete copies even without an answer deliverer. After downtime the first purge does that work. The down migration refuses pending revisions and removes this kind's settled identifiers before restoring the previous kinds.

## Worker

`mailoutbox.Worker` runs in every core (`mail outbox` in the worker list), every 10 seconds and whenever a grant that wrote a row kicks it. Replicas share the table: a claim takes due rows `FOR UPDATE SKIP LOCKED` under a lease and a claim token, so a row is sent by one replica at a time. A worker claims only the kinds it has a deliverer for.

Each try sends under the row's own key, `core-mail-outbox:<kind>:<row id>`, the same on every try: SkyNotify answers a repeat with its first answer, so a try whose answer was lost does not mail twice.

| Answer | Row |
| --- | --- |
| SkyNotify took it | `sent` |
| SkyNotify refused the key as used for another body (`*.idempotency_key_reused`): the first request went, the variables read since differ | `sent`, code `key_reused` |
| nothing owed any more (consent confirmed, ended or erased; link expired; publisher unknown or gone) | `skipped` |
| the mail is turned off (no template key, no SkyNotify) | `skipped`, code `mail_unconfigured` |
| refused for good (400, 422) | `refused`, code `skynotify_<status>`; counted `skylab_outbox_given_up_total{outbox="mail_outbox",reason="refused"}` |
| anything else (5xx, 429, 401/403, 404, no answer, a database error) | due again after 1, 2, 4 … 60 minutes, then hourly |
| still not taken 24 hours after its first try, or a try due 48 hours after it (SkyNotify keeps a key 72 hours) | `expired`; counted `reason="expired"` |

Every time the worker compares is the database's: `first_tried_at` and the claim's `now()`, and the next try is written as `now()` plus the backoff, so a skewed application clock does not shift the backoff, the window or the key limit. A worker that is stopping tries no further row of its claim; the rows it did not try wait for their lease to run out and are taken up again under the same key.

A row settled `skipped` with `mail_unconfigured` is not counted as given up, as `certificate_mails` does with `failed mail_unconfigured`: a missing `SKYNOTIFY_URL` shows in `skylab_skynotify_url_missing` and the startup warning of the template keys.

A contact consent asked again while its earlier mail still waits in the outbox counts toward the three mails (`confirmation_mails`) and moves the link's start (`confirmation_sent_at`), but no second row is written: the waiting row sends the newest link.

Settled rows are deleted after 30 days. The backlog shows as `skylab_outbox_pending{outbox="mail_outbox"}` and `skylab_outbox_oldest_pending_seconds{outbox="mail_outbox"}` ([outbox-metrics.md](outbox-metrics.md)). Log lines name the kind and the row id, never an address.

## Rollout and rollback

The table comes with the release that writes it. The release before neither reads nor writes it; its down migration drops it, and a mail still waiting then is not sent by the older release.
