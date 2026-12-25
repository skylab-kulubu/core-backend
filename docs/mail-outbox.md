# Mail outbox

The mails core used to post once, inline, telling nobody when SkyNotify did not answer, go through a durable outbox, `mail_outbox` (migration `20261207140000`; package `internal/mailoutbox`). Sector alignment audit, December 2026: a mail that is owed is written in the transaction that makes it owed and is sent if and only if that transaction commits (the transactional outbox pattern); SkyNotify being down only delays it.

Commands to SkyNotify stay HTTP with an `Idempotency-Key` (commands go over HTTP with a local outbox, events over RabbitMQ; [ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)). The other mails core sends already have their own outboxes of the same shape (`certificate_mails`, `attendance_mails`, `event_status_mails` …, [outbox-metrics.md](outbox-metrics.md)).

## Kinds

| `kind` | Owed when | `ref_id` | Written in | Sent by |
| --- | --- | --- | --- | --- |
| `consent_confirmation` | a pending contact consent is recorded, or the same grant is given again and its resend is due ([contact-consents.md](contact-consents.md)) | the `contact_consents` row | the grant's transaction (`consent.Service.Grant`) | `consent.Service.DeliverMail` |
| `certificate_auto_finalized` | an Event's attendance closes by itself ([certificate-rule.md](certificate-rule.md)) | the finalization's `certificate_batches` row | the batch's transaction (`certificate.PostgresStore.CreateBatch`) | the certificate service's `DeliverMail` |
| `problem_answered` | a problem report gets its first answer or a different one ([below](#problem-report-answers)) | the `problem_reports` row | the report update transaction | the answer deliverer when registered |
| `problem_reported` | a new problem report while team notices are on | one `problem_report_team_notices` row, due when the notice may go | the report's transaction | the team notice deliverer when registered |
| `task_assigned` | an assignment of a team workspace's task is opened while task notices are on ([team-workspace.md](team-workspace.md#task-notifications)) | the `team_task_assignments` row, due two minutes later | the publish's, the job's or the read's transaction | `workspace.TaskNotices.Assigned` |
| `task_reviewed` | a submission is returned or accepted while they are on; a new review replaces the waiting row | the same, due two minutes later | the review's transaction | `workspace.TaskNotices.Reviewed` |
| `security_notice` | a person's password, passkey, authenticator app or e-mail address changed while account security notices are on ([account-security-notices.md](account-security-notices.md)) | the `account_security_notices` row | the event's, the comparison's or the administrator write's transaction | `securitynotice.Notices.DeliverMail`, whenever core has Keycloak and SkyNotify |
| `guest_items_linked` | the user sync's pass links a guest Ticket or certificate while record notices are on ([record-notices.md](record-notices.md)); a waiting row takes further links in | the account, due two minutes later | the link's transaction | `recordnotice.Notices` |
| `app_role_changed` | somebody gives a person an app role directly, or takes it back, while record notices are on | the change's `team_audit_records` row, due two minutes later | the transaction that writes the row's outcome | `recordnotice.Notices` |
| `certificate_revoked` | somebody but its owner revokes a certificate while record notices are on | the certificate, due ten minutes later | the revocation's transaction | `recordnotice.Notices` |
| `competition_entry_added`, `competition_entry_removed` | somebody enters a person in a competition, moves an entry to them or brings it back; somebody takes it out, while record notices are on | the competitor, due two minutes later; undoing the other kind's untried row settles that one instead | the change's transaction | `recordnotice.Notices` |
| `competition_result_published` | the first version of a Competition's result is published while its notices are on ([competitions.md](competitions.md#telling-the-competitors)) | the Entrant, one row for each in the result, due two minutes later; each of a team's members is told under the row's key and their Ticket | the publication's transaction | `recordnotice.Results` |
| `club_membership_recorded`, `club_membership_cancelled` | a yearly club membership is recorded, or its mail asked for again; a record is cancelled as a mistake, while their mails are on ([club-membership.md](club-membership.md#mails)) | the `club_memberships` row | the transaction of the record, the request or the cancellation | `membership.Mails` |
| `club_membership_renewal` | somebody sends the mail that asks last year's members to renew ([club-membership.md](club-membership.md#the-renewal-mail)) | last year's `club_memberships` row, one for each person, three seconds apart | the sending's transaction | `membership.Renewals` |
| `team_minutes_published`, `team_poll_opened`, `team_notice_posted` | a meeting's minutes are published, a poll is opened, a Team's notice is written while the stream is on ([team-workspace.md](team-workspace.md#work-notifications)) | the `team_meetings`, `team_polls` or `team_notices` row, due two minutes later | the write's transaction | `workspace.WorkNotices` |
| `team_task_changed` | the due of a person who still owes a team workspace's task moves | a `team_work_notices` row with the due before, due two minutes later | the write's transaction | `workspace.WorkNotices` |
| `team_meeting_changed` | a team workspace's meeting its people heard of, or that starts within 24 hours, is called off, on again, or at another time or place | a `team_work_notices` row with the start and place before, due two minutes later | the write's transaction | `workspace.WorkNotices` |
| `team_meeting_reminder`, `team_task_due_soon`, `team_poll_closing`, `team_weekly_digest`, `team_status_reminder` | their time comes within six hours; a Monday at 09:00; a status update 14 days old | a `team_work_notices` row, one for a thing and its time, due at the notice's time (the last two, two minutes after they are queued) | the notice job's transaction (every minute) | `workspace.WorkNotices` |

A row holds ids only: no address, name or variable. The deliverer reads them when it sends, so a row of a person erased since (their consent rows are deleted, their account gone) has nothing left to send and is settled `skipped`. One row of a kind and ref waits at a time (`mail_outbox_waiting_key`); a finalization's mail is written once ever (`mail_outbox_auto_finalized_key`).

The immediate certificate issuance (`certificate.NewService`, `LegacyImmediate`) used to send the certificate mail inline when its queue could not be written. It now writes the certificate and its `certificate_mails` row in one transaction ([certificate-mail.md](certificate-mail.md)).

## Problem report answers

A `problem_answered` row holds the report's ID and no text; the worker reads the answer when it sends ([problem-reports.md](problem-reports.md#answer-close-or-reopen-a-report)). Only the reporter is notified. The answer belongs in the email body, and the inbox summary omits it.

A changed answer replaces the waiting row (`mailoutbox.Replace`) in the transaction that saves it: the old row is settled `skipped`, code `superseded`, and a new row owes the new text. SkyNotify keeps one body per key, so each text has a row, and with it a key, of its own.

- Corrected before the notice went: one notice, with the latest text.
- Corrected while a worker was preparing to send: the worker checks its row again right before the request and drops the old text.
- Corrected with the request already on its way: that notice cannot be called back. The new row is claimed only after the old send has ended, so the correction arrives as a second notice. If the worker died, the new row waits until its lease runs out, at most eight and a half minutes. The old row ends `sent` if SkyNotify took it.
- Corrected after a try SkyNotify did not answer (15 seconds, a broken connection): it may have taken the old text or still be working on it. The row keeps that try's lease, and the new row waits until it has run out, between one and eight and a half minutes, so the correction does not overtake the old text. The old row ends `superseded`, and the reporter may get both. Without a correction the lease delays nothing: the row itself goes again after its usual backoff, under the same key.
- Changed back to a text that already went, before the change between them was sent: that text goes again. Core keeps no sent text to compare with.

A row waits at most `MailKeyLimit` (48 hours) from the save that wrote it, including time before the first claim. Nothing moves that limit. A new text gets 48 hours of its own, because it is a new notice to the reporter; saving the same text, closing or reopening writes no row. If a worker loses its lease before the request, it leaves the row for another worker to claim under the same key.

The hourly purge settles a row past its 48 hours as `expired` and one whose report or answer is gone, however old, as `skipped`, even when no core has an answer deliverer. It counts the expired ones as given up and writes one line with their number. The worker checks the purge's schedule after every batch, and after downtime the first purge catches up. The down migration of `20261219151000` refuses to run while a row of this kind waits, and removes the settled ones before restoring the previous kinds.

## Team notices

Migration `20261219180000` adds `problem_report_team_notices`: one row per
notice of an app and its owner team, with the number of reports, never
which. A new report joins the notice not tried yet, or starts one whose
outbox row is due at once or an hour after the previous notice's first try
([problem-reports.md](problem-reports.md#team-notices)). A transaction lock
per app and team keeps a report from joining a notice while its first try
freezes it. Until it is due the row is not counted as late: the backlog
gauge reads it from its due time, or from its first try.

The purge settles a waiting row 48 hours after its first report as
`expired`, counted as given up, and one whose notice is gone as `skipped`,
even without a team notice deliverer. It deletes a
notice once its row settled and, if it was tried, an hour after that try.
The down migration refuses pending rows of this kind and removes the
settled ones before restoring the previous kinds.

## Security notices

Migration `20261222130000` adds `account_security_notices`, one row per notice.
The purge settles a waiting row 48 hours old as `expired`, counted as given up,
and one whose notice is gone (its person erased) as `skipped`, also when security
notices are off. It then deletes every notice whose row settled, with the old
address it may hold, and the recorded addresses
(`account_security_addresses`) of accounts that are no longer active. The down
migration refuses pending rows of this kind and removes the settled ones before
restoring the previous kinds.

## Record notices

Migration `20261222140000` adds the kinds of a person's own records at once:
`guest_items_linked`, `app_role_changed`, `certificate_revoked`,
`competition_entry_added` and `competition_entry_removed`. With
`RECORD_NOTIFICATION` off nothing is queued and what still waits is settled
`skipped`. `guest_items_linked` is the only kind whose ref is a person:
anonymizing the account deletes its rows. The down migration refuses pending
rows of these kinds and removes the settled ones.

## Club membership mails

Migration `20261225110000` adds `club_membership_recorded` and
`club_membership_cancelled`. With `CLUB_MEMBERSHIP_NOTIFICATION` off nothing is
queued and what still waits is settled `skipped`. A record waiting to be told
that is cancelled meanwhile settles `skipped`: the cancellation is told alone,
or not at all while the person has another record in the year.
The down migration refuses pending rows of these kinds and removes the settled
ones.

Migration `20261226100000` adds `club_membership_renewal`. With
`CLUB_MEMBERSHIP_RENEWAL_MAIL` off what still waits is settled `skipped`. Its
deliverer writes `club_membership_renewal_mails` before the row settles, so
nobody is mailed twice for a year once the row is purged; once somebody was
mailed, that table stays when the migration goes down.

## Team work notices

Migration `20261224011000` adds the nine kinds of a team workspace's work at
once, and `team_work_notices`, which makes one notice of each thing and time
([team-workspace.md](team-workspace.md#work-notifications)). A stream that is
off queues nothing and what still waits is settled `skipped`, one due at a
time once it is ten minutes old: until then it may be the notice of the core
that replaces this one. The down migration refuses pending rows of these kinds
and removes the settled ones. Migration `20261224013000` adds
`team_meeting_changed` the same way.

## Worker

`mailoutbox.Worker` runs in every core (`mail outbox` in the worker list), every 10 seconds and whenever a grant that wrote a row kicks it. Replicas share the table: a claim takes due rows `FOR UPDATE SKIP LOCKED` under a lease and a claim token, so a row is sent by one replica at a time. A worker claims only the kinds it has a deliverer for.

Each try sends under the row's own key, `core-mail-outbox:<kind>:<row id>`, the same on every try: SkyNotify answers a repeat with its first answer, so a try whose answer was lost does not mail twice.

| Answer | Row |
| --- | --- |
| SkyNotify took it | `sent` |
| SkyNotify refused the key as used for another body (`*.idempotency_key_reused`): the first request went, the variables read since differ | `sent`, code `key_reused` |
| nothing owed any more (consent confirmed, ended or erased; link expired; publisher unknown or gone; report, answer or reporter gone) | `skipped` |
| the answer changed before it went | `skipped`, code `superseded`; not counted as given up, whatever SkyNotify answers the old request |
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
