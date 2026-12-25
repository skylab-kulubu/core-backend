# Outbox metrics

Every core outbox (a table a worker delivers from to another service) shows
on `/v1/metrics` in the same families, so the watchdog reads them all alike:
how many rows wait, how long the oldest has been due, and every delivery a
worker gave up on. A transactional outbox keeps trying until it succeeds or
gives up by design; these families make both the wait and the giving up
visible before and when they happen (RabbitMQ conformance audit,
2026-12-04). Code: `internal/outbox`.

Each outbox's own counters and backlog gauges (in its own document) stay as
they are; these families are added beside them.

## Families

`/v1/metrics` is internal (the edge answers it 404, and so does core to a
request that came through the ingress or from outside its container). Labels are table names and reason
words only: never a person, an address, an id or a Group path.

| Family | Type | What |
|---|---|---|
| `skylab_outbox_pending{outbox}` | gauge | rows still to be delivered, scheduled ones included |
| `skylab_outbox_oldest_pending_seconds{outbox}` | gauge | how long the oldest pending row has been due; 0 when none is due |
| `skylab_outbox_given_up_total{outbox,reason}` | counter | deliveries the worker gave up on (below) |
| `skylab_outbox_read_errors_total` | counter | failed reads of the two gauges |
| `skylab_outbox_last_read_timestamp_seconds` | gauge | Unix time of the last good read; 0 before the first |

The two gauges are read from the database every 30 seconds, in one
statement over every outbox (an aggregate each, on the indexes the workers
claim by), within 5 seconds. A failed read keeps the last values and counts
in `skylab_outbox_read_errors_total`; the rest of `/v1/metrics` is not
touched. Before the first good read the two gauges are not shown. Every
core replica reads the same tables, so the gauges agree across replicas.

`skylab_outbox_given_up_total` counts in the process: each replica counts
the rows its own worker gave up on, and a restart starts from 0 (counter
semantics: read it with `increase()` per instance, or sum the instances).
Every outbox and reason below is shown at 0 from the start, so `increase()`
sees the first give-up.

## Outboxes

"Due since" is when a row first became due, not when it was written: a
scheduled row (a reminder for tomorrow, a feedback mail waiting for the
person's day to end) has no age before its time. A table that keeps no
first due time uses the column named.

| `outbox` | Pending | Due since | `reason` |
|---|---|---|---|
| `team_membership_mails` | every row | `occurred_at` | `expired` (72 h), `refused` |
| `privilege_notice_mails` | every row | `occurred_at` | `expired` (72 h), `refused` |
| `management_term_mails` | every row | `occurred_at` | `expired` (72 h), `refused` |
| `team_invitations` ([team-invitations.md](team-invitations.md#the-mail)) | `mail_queued_at IS NOT NULL` | `mail_queued_at` (written again by a resend) | `expired` (72 h), `refused` |
| `access_request_mails` ([access-requests.md](access-requests.md#mails)) | every row | `occurred_at`; a mail to an approver: 24 hours after their last one, when that is later | `expired` (72 h), `refused` |
| `access_review_mails` ([access-reviews.md](access-reviews.md#mails)) | every row | `due_at` (a review's summary waits for the morning) | `expired` (48 h), `refused` |
| `event_status_mails` | `done_at IS NULL` | `created_at` | `expired` (72 h), `refused` (per recipient) |
| `ticket_notifications` | every row | `created_at` (written again when the Ticket's Notification is queued again) | `expired` (24 h), `refused` |
| `event_update_notifications` | every row | `created_at` + the 15-minute gathering window | `expired` (24 h), `refused` (per recipient) |
| `event_messages` ([Event messages](event-messages.md)) | `queued` or `sending` | `due_at` after the one-minute undo window | `expired` (2 h), `refused` (per recipient) |
| `feedback_mails` | `done_at IS NULL` | untried: `next_attempt_at` (its planned time); failed at least once: `created_at` (an upper bound: core keeps no first due time) | `expired` (72 h), `refused` |
| `event_reminder_mails` | `done_at IS NULL` | `created_at` (written when it is due) | `expired` (the Event's day began), `refused` |
| `certificate_mails` | `status = 'queued'` | `created_at` | `expired` (retry window or key limit), `refused` |
| `attendance_mails` | `done_at IS NULL` | `created_at` + the 2-minute delay (a day's summary is due when it is written: its age reads 2 minutes low) | `expired` (24 h), `refused` |
| `door_staff_notifications` | every row | untried: `next_attempt_at` (a draft Event's mail waits for its publication without a try); failed at least once: `created_at` + the 2-minute delay | `expired` (30 days), `refused` |
| `co_organizer_notifications` | every row | `created_at` + the 2-minute delay | `expired` (7 days), `refused` |
| `news_publications` | `state = 'pending'` | `first_failed_at`, or `next_attempt_at` while it has not failed (a job may be written for later) | `refused` (the job stopped) |
| `news_notices` | `done_at IS NULL` | `due_at` | `expired` (a day), `refused` |
| `news_mail_outbox` | `state = 'pending'` | `created_at` | `expired` (a day), `refused` |
| `news_revalidations` | every row | `created_at` | `expired` (3 attempts, a removal's 5 over an hour; the site's own cache time refreshes the page) |
| `media_cdn_purges` | every row | `queued_at` | `expired` (48 h), `refused` |
| `mail_outbox` ([mail-outbox.md](mail-outbox.md)) | `done_at IS NULL` | `created_at`; a notice written for later (`problem_reported`, `task_assigned`, `task_reviewed`, `guest_items_linked`, `app_role_changed`, `certificate_revoked`, `competition_entry_added`, `competition_entry_removed`, `competition_result_published`, and the nine `team_*` kinds of a [team's work](team-workspace.md#work-notifications)): its first try, before it `next_attempt_at` | `expired` (24 h retry window or the 48 h key limit), `refused` |
| `users` (the Welcome mail, [user-sync.md](user-sync.md)) | `welcome_tried_at IS NOT NULL AND welcome_sent_at IS NULL`: a try that may have reached SkyNotify, not answered for good yet | `welcome_tried_at` | `expired` (48 h from that try, every pass, whatever became of the person), `refused` |
| `core_event_outbox` | every row | `created_at` | none: tried again until the broker confirms ([core-events.md](core-events.md)) |
| `member_state_checks` | every row | `created_at` (the first mark; a mark before a write waits 2 minutes on purpose) | none: read again until core answers |

A row the worker is sending holds a lease; while it does, an untried
scheduled row (`feedback_mails`, `door_staff_notifications`,
`news_publications`) shows no age.

## Giving up

`reason` is one of:

- `expired`: the worker's age limit, retry window or key limit ran out
  before the delivery went (the limits in the table above), or
  `mail_outbox`'s hourly clean-up found a problem report's answer past it;
- `refused`: the receiver refused it for good: SkyNotify's 400 or 422 (not
  `notification.type_unknown`, which is tried again), Cloudflare's refusal,
  inscribed's refusal that stops the news job (unauthorized after a fresh
  token, forbidden, not found, moved, alias, taken: a person has to look).

One count is one delivery: a row, one recipient of a row sent to many
(`event_status_mails`, `event_update_notifications`: a refused recipient
is counted at each try of the row), or the rows gathered into one mail
(`feedback_mails`, `event_reminder_mails`, `attendance_mails`).

Not counted, as designed endings: a preference or a kind switched off
(`skipped_kind_off`, no template key, no Notify yet), nobody to write to
(no address, account erased or blocked), the thing deleted or no longer
news (Event cancelled, archived, moved or over, Ticket cancelled), a row
superseded by a newer one (an opposite membership change, a newer news
job, a changed answer to a problem report, even if SkyNotify refuses the
old one, a new review of a submission), a cancellation undone, a guest mail whose answer was lost
(`uncertain`: the mail may have gone). A row of a kind switched off keeps
waiting and counts as pending until its kind is on again.

## Watchdog thresholds

- `skylab_outbox_oldest_pending_seconds > 3600`: warning (a delivery has
  waited an hour since it was due).
- any `increase(skylab_outbox_given_up_total[…]) > 0`: alarm (a delivery
  was given up).
- `skylab_outbox_last_read_timestamp_seconds` older than a few minutes, or
  `skylab_outbox_read_errors_total` rising: the gauges are stale.

## Not covered

- `communication_tracking_withdrawals`: no worker since every mail is tracked (2026-11-24,
  docs/communication-preferences.md); core queues none and delivers none.
- `account_deletion_outbox`: nothing publishes it.
- `account_deletion_requests`: the erasure saga, with its own watchdog
  (`skylab_account_erasure_*`, docs/account-lifecycle.md).
- `respondent_ticket_jobs`, `certificate_jobs`, `form_pulls`: work core
  does for itself or reads from Forms; nothing is delivered to another
  service from them.
