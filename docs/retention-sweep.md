# Retention sweep (periodic destruction)

Core's periodic destruction run: the retention periods are decided in
[ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md). Once a day it empties the personal fields of the rows its rules find past
their retention period, or deletes a row whose removal is the fact itself,
and counts the rows core's hourly cleanups should already have removed. Every
run writes a record without personal data that is kept at least three years.
Code: `internal/retention`; command: `core-backend retention-sweep`.

Other services (SkyNotify, Forms, Place, Guessr) destroy their own data with
their own runs ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md): each service its own data); core never writes
another service's database.

## Modes

`RETENTION_SWEEP_MODE`:

| Value | What core does |
|---|---|
| `off` (or unset; default) | nothing: no query, no metric. The record tables exist (the migration creates them) and stay empty |
| `dry-run` | the daily run counts what apply would change, per rule, and changes nothing |
| `apply` | the daily run changes the rows |

Any other value stops core at startup, naming the variable. The dry run and
apply are generated from the same rule definition (one `WHERE` clause per
rule), so they cannot drift: apply's batch selects exactly the rows the dry
run counted (`TestDryRunAndApplyShareOneWhereClause`,
`TestDryRunCountsWhatApplyChangesAndApplyIsIdempotent`).

**The News rules have a second switch.** `NEWS_RETENTION`: `dry-run` (or
unset; default) or `apply`; `off` is `dry-run`, any other value stops core at startup while the
sweep is on, and the command. Until it is `apply`, an apply run, the
command's `--apply --allow-large --rule` included, only counts what the
News rules (below) find: the rule is recorded and logged as `dry_run` (or
`would_refuse_large`), nothing is deleted, and its rows raise no `overdue`.
With it `apply`, the daily run deletes when `RETENTION_SWEEP_MODE` is `apply`
too; the command's `--apply` deletes at any `RETENTION_SWEEP_MODE`, as for
every rule.

**So does the club membership rule**: `CLUB_MEMBERSHIP_RETENTION`, with the same
values, the same default and the same effect on the club membership rule
(below).

**Apply also changes two hourly cleanups**, because only apply has something
that empties an address after a year ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md) consequences):

| Cleanup | `off`, `dry-run` (as before) | `apply` |
|---|---|---|
| short-link clicks (`url_hits`) | the hourly cleanup deletes rows older than 90 days | rows are kept; `url_hits_scrub` empties their personal fields after a year |
| private Media access log (`media_read_links`, `_opens`) | the hourly cleanup deletes links and opens older than a year | kept three years; `read_link_ip` empties an open's address after a year |

Switching apply off brings the old windows back at the next start (the
hourly cleanup then deletes the kept rows older than 90 days / a year). The
click list and a form's channel statistics keep looking 90 days back
(`shorturl.HitListWindow`) in every mode.

**Side effect on the click counter:** in apply, `urls.click_count` (the
"clicks" figure of a short link in the admin panel) no longer drops when
clicks turn 90 days old. Until apply it is the clicks of the last 90 days;
from apply on it only grows, counting every click since then.

## Rules (rule set v42)

"Event end" is the Event's `end_date`, else its last day's `end_date`, else
its `start_date` ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md)). For `guest_identity`, an Event with none of them
counts from when the Ticket on it was taken (`tickets.created_at`, the
registration; v3), so that rule dates every row. For `guest_phone` and
`door_staff` such a row is never changed; it is counted as `anchorless`: a
phone 90 days after the registration could go before an undated Event even
took place, and door staff rows have no date of their own. Archived Events count like any other:
archiving does not stop the clock ([ADR 0042](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0042-durable-domain-records-are-archived-not-deleted.md)). A guest is a Ticket without an
owner, as in account erasure; for `guest_phone` (v2) a guest's phone is the
phone on any `GUEST` Ticket, one linked to an account
([guest-account-links.md](guest-account-links.md)) included: the phone was
asked for the Event alone. A linked Ticket's name and e-mail are the
account's and go with it (account erasure), not by `guest_identity`; a
Walk-in's university, department and grade on it go by `linked_guest_details`.
`guest_identity` v5 dates an address's person by every `GUEST` Ticket of the
address, linked or not.

| Rule | Table, columns | Anchor | Period | Action | Kept / left out |
|---|---|---|---|---|---|
| `guest_phone` | `tickets.guest_phone_number` of a `GUEST` Ticket, linked or not (v2; v1 only without an owner) | the Ticket's Event end | 90 days | emptied | consent or not ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md)) |
| `guest_identity` | `tickets.guest_first_name`, `guest_last_name`, `guest_email`, `guest_phone_number`, and a Walk-in's `guest_university`, `guest_department`, `guest_grade` (v4, [walk-in.md](walk-in.md)); `certificates.recipient_email` of the Ticket's certificates without an owner, in the same statement | the person's **latest** Event end: every guest Ticket of the same address (trimmed, lower-cased), and every Ticket of the account whose `email` or `school_email` is that address (a guest who later became a member; v2); a Ticket without an address, its own Event. An undated Event counts from the Ticket's registration (v3): before v3 one undated Event made the person `anchorless`, and a member who had registered for one kept their old guest Tickets for good | 2 years | emptied; the Ticket, its check-ins and its certificate (name, serial, PDF) stay | a Ticket with a queued or running certificate job; an address with an active (confirmed, open) `event_invitations` consent given for the address |
| `linked_guest_details` | `tickets.guest_university`, `guest_department`, `guest_grade` of a `GUEST` Ticket linked to an account ([guest-account-links.md](guest-account-links.md)) | the Ticket's Event end, else its registration | 2 years | emptied; the name and e-mail stay (the account's) | |
| `door_staff` | `event_door_staff` | the Event end | 90 days | row deleted (a relationship row) | |
| `url_hits_scrub` | `url_hits.ip`, `user_agent`, `user_id`, `utm_campaign`, `utm_term`, `utm_content`, `referer`; `utm_source`, `utm_medium` | `at` | 1 year | emptied; `referer` keeps its origin (`scheme://host`, lower-case, no user information, port, path, query or fragment); `utm_source` and `utm_medium` keep a known channel and become `other` otherwise (v3, below); the row (time, link, alias, channel) stays. The free UTM fields are whatever the link's author or the visitor typed into the address (an e-mail, a student number), so they go with the address (v2; account erasure already clears them) | only does anything in apply (above) |
| `read_link_ip` | `media_read_link_opens.client_ip` | `opened_at` | 1 year | emptied; the open stays | only does anything in apply (above) |

**Channels (`url_hits_scrub` v3).** A click's `utm_source` and `utm_medium`
come from the address too, so a visitor can type anything into them. A year
on, the rule keeps them only when they name a known channel
(`shorturl.KnownSources`, `KnownMediums`), lower-cased and in its usual
spelling, and writes `other` otherwise; an untagged click stays untagged:

| Field | Kept (spellings read as the channel) |
|---|---|
| `utm_source` | `instagram` (`ig`, `insta`), `whatsapp` (`wa`, `wp`), `linkedin` (`in`, `li`), `youtube` (`yt`), `email` (`ma`, `mail`, `e-mail`, `e-posta`, `eposta`), `x` (`twitter`), `website` (`web`, `site`), `qr`, `other` |
| `utm_medium` | `qr`, `referral`, `social`, `messaging`, `email`, `print`, `other` |

These are the channels core writes (the link suffixes, the sources it infers,
`qr`, `referral`) and the ones Forms offers and derives (its share channels,
and the spellings its attribution normalizer reads as one channel). Clicks
are stored as they came, and the rule rewrites them in the sweep, not on
write: a form's channel statistics and the click list look back 90 days
(`shorturl.HitListWindow`), so they never see a rewritten click, and a
channel an organizer named under Forms' "Diğer" keeps its name there; and the
tag core forwards to the form must stay the one the click was counted under,
or Forms could not match its answers to the clicks. Free text is kept a year,
as the free UTM fields are. A new channel is a new spelling in
`internal/shorturl/utm.go`, a new rule version and a new index (below).

Audits count, in every mode, what an hourly cleanup should already have
removed, a day past its window (the policy's "at the latest" is a period plus
a day):

| Audit | Counts | Window | Alarms |
|---|---|---|---|
| `url_hits_age` | `url_hits` rows | 90 days + 1 day; not applicable in apply | yes |
| `read_links_age` | `media_read_links` | 1 year (3 in apply) + 1 day | yes |
| `read_link_opens_age` | `media_read_link_opens` | 1 year (3 in apply) + 1 day | yes |
| `mail_snapshots_age` | `event_mail_snapshots` past `expires_at` | + 1 day | yes |
| `media_archived_objects` | archived Media whose object is still stored | `MEDIA_BLOB_RECOVERY_DAYS` + 1 day | no: an archived Media still used by a record keeps its object |
| `media_expired_objects` | expired Media whose object is still stored | + 1 day | no, for the same reason |

The periods are code, not configuration: the policy text names them, and a
change is a new rule version (and `RuleSetVersion`). Rules are added in
`internal/retention/rules.go` and nowhere else; the record, metrics and alarm
follow.

Contact consents ([`contact-consents.md`](contact-consents.md)), from the
consent package's own durations:

| Rule | Selects | Period | Action |
|---|---|---|---|
| `consent_pending` | a grant never confirmed: still pending, or ended before it was (`superseded` by a verified grant, or withdrawn while pending). It was never consent, so it is no proof. Counted from its last confirmation mail (its link works that long), else from when it was given | `consent.PendingTTL`, 30 days | row deleted |
| `consent_renewal_unanswered` | an open, confirmed grant whose standing renewal question went unanswered: asked before the cutoff, and no renewal and no check-in since (`consent.RenewalQuestionSQL`). A question older than the last renewal or check-in was answered by it and is void: it never ends the grant, the audience does not show it, and the grant is asked again once it is due again | `consent.RenewalAnswerWindow`, 60 days after the question | ended as `expired` (`ended_via=renewal_unanswered`), address cleared; the row stays as proof |
| `consent_proof` | a grant once confirmed that has ended (withdrawn or expired); a never-confirmed one goes with `consent_pending` | `consent.ProofRetention`, 3 years after its end | row deleted |

Once `consent_pending` has deleted a never-confirmed row, the links in its
confirmation mail find nothing: the confirm link says so, the withdraw link
has nothing left to end. Every invitation carries the withdraw link of a
confirmed grant, which stays as long as the grant (and then as proof).

The Team audit record ([`team-audit.md`](team-audit.md); rule set v4):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `team_audit_age` | a `team_audit_records` row, whatever its outcome (a `pending` row is as old as its write) | `teamaudit.Retention`, 3 years after `occurred_at` | row deleted |

The feedback invites and mails ([`event-feedback.md`](event-feedback.md); rule set v5, `feedback_mails_age` v7):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `feedback_invites_age` | a `feedback_invites` row, answered or not | `FeedbackInvitePeriod`, 90 days after `sent_at` | row deleted; the target's `feedback_invite_counts` stay |
| `feedback_mails_age` | a `feedback_mails` row (a request or a reminder, sent or not) | `FeedbackMailPeriod`, 90 days after `done_at`, or `created_at` for one never done with | row deleted with its `feedback_mail_items`; `feedback_mail_targets` (no person) stay |

The tracking preference's audit trail ([`communication-preferences.md`](communication-preferences.md#tracking); rule set v6):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `tracking_changes_age` | a `communication_tracking_changes` row, on or off | `TrackingChangesPeriod`, 3 years after `changed_at` | row deleted; the person's tracking preference stays |

The KVKK md. 11 data subject requests ([`subject-requests.md`](subject-requests.md); rule set v8):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `subject_requests_age` | a `subject_requests` row answered or rejected | `SubjectRequestPeriod`, 3 years after `answered_on` (a day: due once it lies before the cutoff's day) | row deleted with its `subject_request_events`; an open request is never selected |

The management membership terms ([`management-membership-terms.md`](management-membership-terms.md#data); rule set v9):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `management_terms_age` | a `management_membership_terms` row whose membership ended (`ended_at` set: removed through core, handed over, or found gone from Keycloak) | `ManagementTermPeriod`, 3 years after `ended_at` | row deleted; an open term, expired or not (its holder is still in the Group), is never selected. The Team audit rows of the term go by `team_audit_age` |

The record of the editors' answers about telling an Event's Ticket holders ([`event-updated-notification.md`](event-updated-notification.md#the-editors-choice); rule set v10):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `event_change_notices_age` | an `event_change_notice_choices` row | `EventChangeNoticePeriod`, 3 years after `decided_at` (as the Team audit record) | row deleted |

An Event's Co-organizer people ([`co-organizers.md`](co-organizers.md#data); rule set v11):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `co_organizer_people` | an `event_co_organizers` person row (`user_id` set) | `CoOrganizerPeoplePeriod`, 90 days after the Event end, as `door_staff`; an Event with no date is counted as `anchorless`, never changed | row deleted (a relationship row). The person's rights end 30 days after the Event, before the row goes; a team row lives with the Event |

The Unticketed respondents ([`form-respondents.md`](form-respondents.md#data); rule set v12; v11 is taken by the Co-organizer people rule of a parallel change):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `form_respondents` | an `event_form_respondents` row | `FormRespondentPeriod`, the Event end + 2 years (as `guest_identity`); an Event with no date counts from the row's `created_at`, so every row is dated | row deleted (it holds nothing but who answered, with a guest's optional details) |

The door's taken-back marks ([`venue-entry.md`](venue-entry.md#taking-back); rule set v15, 2026-11-28):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `door_undos_age` | a `door_undos` row: a Check-in or Venue entry the door took back | `DoorUndoPeriod`, 3 years after `undone_at`, as the Team audit record (it records an operator's action at the door) | row deleted; the Check-ins and Venue entries that stand live with their Ticket |

The team workspace ([`team-workspace.md`](team-workspace.md#retention-and-erasure); rule set v16, [ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md) and [ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md)):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `team_absence_notes` | a `team_absence_notices` row | `TeamAbsenceNoticePeriod`, 30 days after its meeting's start | row deleted; the Excused it made stays |
| `team_attendance_changes_age` | a `team_meeting_attendance_changes` row | `TeamAttendanceChangePeriod`, a year after `changed_at` | row deleted |
| `team_attendance_people` | a `team_meeting_attendance` row that still names a person | once two Seasons that began after the meeting's Season (its end; a meeting without one: its start) have both ended, a day after the second's last day (`TeamAttendancePeopleSlack`); a Season without a start or an end, or archived, counts for nothing | `user_id` and `marked_by` emptied, `person_removed_at` set (v2, rule set v21); the row stays as a count |
| `team_checkin_failures_age` | a `team_checkin_failures` row: a wrong meeting code a person entered | `TeamCheckinFailurePeriod`, a day after `failed_at`, whatever `TEAM_WORKSPACE` says (the workspace job deletes them an hour old while it runs) | row deleted |
| `team_action_item_requests_age` | a `team_action_item_requests` row: the digests of the `Idempotency-Key` and the body a meeting's action item was made with (rule set v21) | `TeamActionItemRequestPeriod`, 30 days after `created_at` | row deleted; the task stays |

Team tasks ([`team-workspace.md`](team-workspace.md#retention-and-erasure); rule set v17, [ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md)):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `team_task_files` | a `team_task_submission_files` row: a file of a task submission | `TeamTaskFilePeriod`, a year after the task's Season ended (the day after its last day; for a Season with no end date, its archiving or the task's due, whichever is later, and never while it runs); a task without a Season, a year after its due | row deleted; its Media is detached and purged 30 days later as any detached Media (v2, rule set v23) |
| `team_task_submission_content` | a `team_task_submissions` row not yet emptied | the same | `links` and `body` emptied, `content_removed_at` set; the version, its time and lateness stay (v2, rule set v23) |
| `team_task_people` | a `team_task_assignments` row that still names a person | once two Seasons after the task's Season (its end; without one, its due) have both ended, a day after the second's last day (`TeamTaskPeopleSlack`), as `team_attendance_people` | `user_id`, `reviewed_by`, `updated_by` emptied, `person_removed_at` set (v2, rule set v21); the row, its status and score stay as counts |
| `team_task_comments` | a `team_task_comments` row (the conversation under an assignment, reviews included) | the same | row deleted |
| `team_task_named_people` | a `team_task_people` row: a person a task named | the same | row deleted |

Team polls ([`team-workspace.md`](team-workspace.md#retention-and-erasure); rule set v22):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `team_poll_votes` | a `team_poll_votes` row: who gave which vote in a Team's poll | `TeamPollVotePeriod`, 30 days after the poll's `closed_at`; an open poll's votes are never selected, and the workspace job closes every poll at its date, whatever `TEAM_WORKSPACE` says | row deleted; the counts, written at the close, stay |

The learning path and the resource library ([`team-workspace.md`](team-workspace.md#retention-and-erasure); rule set v23):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `team_resource_files` | a `team_resources` row that still has its file, archived or not | `TeamResourceFilePeriod`, a year after the Season it was added in ended (as `team_task_files`); one without a Season, a year after it was added | `media_id` emptied, `file_removed_at` set; the resource, its title and tags stay; its Media is detached and purged 30 days later as any detached Media |
| `team_module_progress_people` | a `team_module_progress` row that still names a person | once two Seasons that began after the module was completed have both ended, a day after the second's last day (`TeamModuleProgressSlack`) | `user_id` emptied; the row stays as a count |

Team status ([`team-workspace.md`](team-workspace.md#team-status); rule set v28):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `team_status_updates_age` | a `team_status_updates` row: how a Team stood, as its Leader wrote it | `TeamStatusUpdatePeriod`, three years after `written_at` | row deleted |

Notices ([`team-workspace.md`](team-workspace.md#notices); rule set v30):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `team_notices_archived` | an archived `team_notices` row; one nobody archived is never selected | `TeamNoticePeriod`, 365 days after `archived_at` | row deleted, its text and scope with it |

News e-mails ([`news-workflow.md`](news-workflow.md#e-mail); rule set v35):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `news_mail_outbox_age` | a `news_mail_outbox` row that ended (sent, failed or cancelled): to whom a News was e-mailed, who asked for it and who approved it | `NewsMailPeriod`, three years after `done_at`; one still waiting is never selected | row deleted |

News ([`news-workflow.md`](news-workflow.md#retention-and-erasure); rule set
v36). They only count until `NEWS_RETENTION=apply` ([Modes](#modes)); the
order is a run's, so a News the second rule leaves without a version goes in
the same run:

| Rule | Selects | Period | Action |
|---|---|---|---|
| `news_trash` | a `news` row in the trash | `NewsTrashPeriod`, 30 days after `trashed_at` | row deleted, with its versions, their Media links and its notices |
| `news_unpublished_versions` | a `news_versions` row that came back (`returned`, `rejected`, `withdrawn`, `dropped`) and was never published, of any News; a draft or one still waiting is never selected | `NewsUnpublishedPeriod`, 365 days after `updated_at`, its last change | row deleted, with its Media links |
| `news_without_versions` | a `news` row without a version (the rule above or account erasure took the last one) | `NewsTrashPeriod`, 30 days after `updated_at` | row deleted |
| `news_events_age` | a `news_events` row, the publisher's too | `NewsAuditPeriod`, three years after `occurred_at` | row deleted |
| `news_surface_pins_ended` | a `news_surface_pins` row whose pin ended; who pinned is in the audit rows | `NewsPinPeriod`, 30 days after `pinned_until` | row deleted |

`news_trash` and `news_without_versions` never select a News that is live,
waits, was ever published, or that inscribed knows, whatever its other
columns say. A published version is kept as long as its News, and nothing
here writes to inscribed. A Media no version links any more is detached with
the row and purged 7 days later; one that another version shows stays.

Club memberships ([`club-membership.md`](club-membership.md#retention); rule set
v37, one rule since v38). It only counts until `CLUB_MEMBERSHIP_RETENTION=apply`
([Modes](#modes)):

| Rule | Selects | Period | Action |
|---|---|---|---|
| `club_membership_cancelled_people` | a cancelled `club_memberships` row that still has a name and an address, whatever its year | `ClubMembershipCancelledPersonPeriod`, 90 days after `cancelled_at` | `person_name`, `person_email` and `duplicate_of` emptied, `person_expired_at` written; the payment (year, amount, day, method) stays |

A row that is not cancelled is never selected, however old its year is.
A row linked to an account holds neither and is never selected.

Problem reports (rule set v18, their screenshots v20)

| Rule | Selects | Period | Action |
|---|---|---|---|
| `problem_reports_age` | a `problem_reports` row, open or closed | `ProblemReportPeriod`, 365 days after `created_at` | row deleted, including the description, device details, reply and request key digest; its screenshots are detached and expire at once |

Event messages (rule set v19)

| Rule | Selects | Period | Action |
|---|---|---|---|
| `event_messages_age` | an `event_messages` row in any status | `EventMessagePeriod`, 365 days after `created_at` | deletes the message and its `event_message_sends` rows |

The cutoff uses the submission time. A retry, delivery or withdrawal leaves
that time unchanged. The rule runs independently of `EVENT_MESSAGES` and
follows the sweep mode above. The delivery worker handles the separate
[two-hour deadline](data-lifecycle.md#event-messages).

Team invitations ([`team-invitations.md`](team-invitations.md#data-and-retention); rule set v24), whatever `TEAM_INVITATIONS` says

| Rule | Selects | Period | Action |
|---|---|---|---|
| `team_invitations_age` | a `team_invitations` row that is finished (accepted, declined, expired, revoked or void); its address went with that ending | `TeamInvitationPeriod`, 90 days after `finished_at` | row deleted |
| `team_invitation_address_counts_age` | a `team_invitation_address_counts` row: how many invitations an address got on a day, by its SHA-256 | `TeamInvitationCountPeriod`, 30 Istanbul days after `day` | row deleted |

Access reviews (rule set v25)

| Rule | Selects | Period | Action |
|---|---|---|---|
| `access_review_items_age` | an `access_review_items` row: a person reviewed in one Group or app role, the answer and who gave it | `AccessReviewItemPeriod`, 30 days after the review closed; one that waits in `closing` counts from its last moment | row deleted; the `access_reviews` row stays with its counts, which name nobody |

Access requests ([`access-requests.md`](access-requests.md#data-and-retention); rule set v26), whatever `ACCESS_REQUESTS` says

| Rule | Selects | Period | Action |
|---|---|---|---|
| `access_requests_age` | an `access_requests` row that is finished (approved, denied, expired, cancelled or void); its justification went with that ending | `AccessRequestPeriod`, 365 days after `finished_at` | row deleted |

Published competition results (rule set v27; the members of teams v31)

| Rule | Selects | Period | Action |
|---|---|---|---|
| `competition_result_names` | a `competition_result_rows` row that still shows the name of an individual Entrant whose Ticket no longer names anybody: a guest's emptied by `guest_identity`, or a member's without an owner | `CompetitionResultNamePeriod`, a day after the version was published | `display_name` emptied, `name_state` `erased`; the place and score stay ([competitions.md](competitions.md) "Result publication") |
| `competition_result_member_names` | a `competition_result_members` row (a member of a team) that still shows such a name | the same | the same |

They run after `guest_identity`, so a guest's name leaves the published results
in the run that empties their Ticket. Account erasure clears a member's rows
itself. A team's own name stays.

A Competition's staff ([`competitions.md`](competitions.md#staff); rule set v34; the versions between are taken by rules of parallel changes)

| Rule | Selects | Period | Action |
|---|---|---|---|
| `competition_staff` | a `competition_staff` row, taken back or not | `CompetitionStaffPeriod`, 90 days after the Event end, as `co_organizer_people`; one of an Event with no date is counted as `anchorless`, never changed | row deleted (a relationship row). The person's rights end 30 days after the Event, before the row goes. The lifecycle record then no longer names them |

What Entrants handed in ([`competition-submissions.md`](competition-submissions.md#retention); rule set v39), whatever `COMPETITION_SUBMISSIONS` says

| Rule | Selects | Period | Action |
|---|---|---|---|
| `competition_submission_files` | a `competition_submission_files` row, but one of the last version of an Entrant with an award in the last published result (the Club archive's) | `CompetitionSubmissionPeriod`, a year after the Event end; one of an Event with no date is counted as `anchorless`, never changed | row deleted; its Media is detached and purged 30 days later as any detached Media |
| `competition_submission_content` | a `competition_submission_versions` row that still has its content, but the same last version | the same | `links` and `status_reason` emptied, `submitted_by` and `status_by` cleared, `content_removed_at` set; the version, its time and its status stay |

A Competition's judges ([`competition-judging.md`](competition-judging.md#retention); rule set v40), whatever the settings say

| Rule | Selects | Period | Action |
|---|---|---|---|
| `competition_judge_comments` | a `competition_judge_scores` row with a comment | `CompetitionSubmissionPeriod`, a year after the Event end, with what the comment is about; one of an Event with no date is counted as `anchorless`, never changed | `comment` emptied; the scores stay |
| `competition_judge_people` | a `competition_judges` row that names somebody | `CompetitionStaffPeriod`, 90 days after the Event end, as the staff | `user_id`, `assigned_by`, `revoked_by` and `scores_excluded_by` cleared, `revoked_at` set where it was not; the row and its scores stay, but for what the judge gave an Entrant they are in, which never counted: revoked with them |
| `competition_judge_record` | a `competition_audit_events` row a judge made on their own right (`actor_basis` `judge`) that names them | the same | `actor_id` cleared; the row stays, with the assignment it is about |

Files of predictions ([`competition-predictions.md`](competition-predictions.md#retention); rule set v41), whatever `COMPETITION_METRIC` says

| Rule | Selects | Period | Action |
|---|---|---|---|
| `competition_prediction_files` | a `competition_predictions` row that still has its file or names who sent it | `CompetitionPredictionPeriod`, 90 days after the Event end; one of an Event with no date is counted as `anchorless`, never changed | `media_id` and `submitted_by` cleared; the Media is detached and purged 30 days later as any detached Media. The scores and the choice stay; a file still queued becomes `failed` with `removed` |

Flags the Entrants tried ([`competition-flags.md`](competition-flags.md#retention); rule set v42), whatever `COMPETITION_CTF` says

| Rule | Selects | Period | Action |
|---|---|---|---|
| `competition_flag_attempts` | a `competition_flag_attempts` row | `CompetitionFlagAttemptPeriod`, 90 days after the Event end; one of an Event with no date is counted as `anchorless`, never changed | the row is deleted; how many were wrong (`competition_flag_counts`) and the solves in the ledger stay |

## Schedule, lock and periods

- Every replica looks once an hour (`retention.CheckInterval`). The run is due
  when no scheduled full run of the configured mode ended `ok` or `partial`
  in the last 23 hours, read from `retention_runs`: a restart or a release
  never makes a run due, and runs stay at most a day apart. A run by hand
  does not count: it never stands in for the schedule's day.
- One run at a time across replicas: a run holds a session advisory lock
  (`pg_try_advisory_lock`) on its own connection, which it closes at the end
  (so a crash releases it too). A run that finds it taken records
  `skipped_locked` and does nothing; the command exits 3.
- A run still marked `running` when the next one takes the lock was left by a
  process that went away; it is marked `abandoned`.
- **Periods** are `PERIODIC_DESTRUCTION_INTERVAL` long (default 90 days, at
  most 184; read whether or not the erasure worker is on). The first run opens
  one. The first run after a period's end closes it, writes its mode and
  totals (successful full apply and dry runs, rows changed) and opens the
  next one where it ended; periods with no run in them are closed with
  zeros. `apply_runs` and `dry_runs` are the schedule's successful full runs;
  runs by hand are in the record but not in these counts (`rows_changed`
  counts every run's changes). The closed periods are the destruction record
  (`retention_periods`, with the runs and per-rule counts that point to
  them).
- **A period's mode decides what meets it.** An *apply period* needs a
  successful full apply run; a *dry-run period* (the rollout) a successful
  full run of either mode. A period is an apply period when one of its
  scheduled runs was an apply run (the schedule runs in the configured mode,
  failed runs included), or, when the schedule did not run in it at all, when
  core is in apply mode as it closes; otherwise it is a dry-run period. A
  successful apply run by hand does not meet an apply period. So the
  rollout raises no alarm, switching to apply does not alarm on the dry-run
  period before it, and a period in apply mode with only dry runs (or failed
  apply runs) alarms.

## Batches and the brake

- Apply changes at most 500 rows per statement, each in its own transaction
  under a 30-second statement timeout, with `FOR UPDATE SKIP LOCKED`: a row
  another transaction holds waits for the next run. A run that stops midway
  loses only its current batch; the next run carries on. Every rule leaves
  out the rows it has handled, so a second run changes nothing.
- A run never changes more rows than its own count found at the start.
- **The brake:** a rule that would change more than 50,000 rows, or more than
  a fifth of its table once it would change more than 1,000 rows
  (`BrakeShareFloor`), is refused: apply changes nothing for it
  (`refused_large`), the run ends `partial`, and the alarm fires. The dry run
  says `would_refuse_large`. Below 1,000 rows the share is not checked: a
  normal day's work can be most of a small table (one large Event's guests
  90 days on, 401 phones of 2,000 Tickets; a young consent table's first
  expiries), and refusing it would alarm on every such day. So a wrong rule
  can change at most 1,000 rows of a table in a day before the share stops
  it; the dry-run rollout, the record and `overdue` are what catch a smaller
  mistake. A backlog (the first apply, or a refused large day) is cleared on
  purpose, one rule at a time, from the command line:
  `core-backend retention-sweep --apply --allow-large --rule NAME`. The
  schedule never passes the brake.

**Index for the clicks.** `url_hits` keeps its rows in apply mode, so it
only grows. `url_hits_personal_at_v3_idx` (migration `20261007120000`;
`20261007120100` drops v2's `url_hits_personal_at_idx` of `20261005140000`)
indexes by time the rows that still hold something personal, with
`url_hits_scrub`'s own predicate (`hitPersonalSQL`; a test compares the
migration with the rule and checks the plans read the index): a scrubbed
row leaves the index, and a day's count and scrub read a day's rows however
many clicks are kept. It is built with `CREATE INDEX CONCURRENTLY`, which
never blocks a click (the table takes `SHARE UPDATE EXCLUSIVE`; reads and
writes go on), as the only statement of its migration file (it cannot run in
a transaction). A build that stopped midway leaves an invalid index; the
next start drops it (concurrently) and builds it again
(`migrate.concurrentIndexes`). A change of the rule's predicate needs a new
index.

## Record

`retention_runs` (one per run: mode, trigger, full or one rule, the brake
override, rule set version, times, status, error code),
`retention_run_rules` (one per rule and run: rule, version, kind, action,
table, cutoff, `matched`, `changed`, `related_changed`, `overdue`,
`anchorless`, `table_rows`, status, error code) and `retention_periods`.

- No personal data: no address, name, IP, subject, Ticket, Event or row id,
  no free text. Rule, table and error code are identifiers the table checks
  hold to a fixed shape; an error is recorded as its SQLSTATE
  (`sqlstate_57014`), never its message, which can quote a value.
- Kept at least three years: no code
  path deletes these rows (`TestNoCodePathDeletesRetentionRecords`), nothing
  cascades into them, and the down migration refuses while any exists.
- Log lines carry the same: `retention_rule rule=guest_phone version=1
  mode=apply status=ok cutoff=… matched=3 changed=3 related=0 overdue=0
  anchorless=0 code=-`, `retention_run …`, `retention_period_closed …`.

## Metrics and alarm

On `/v1/metrics` while the mode is on, read from the record (not kept by the
process, so every replica reports the same and a restart loses nothing), once
an hour. Everything that alarms (the latest run's rule states and counts,
the last success, staleness, a period's runs) is read from the **schedule's**
runs only: a run by hand is recorded (`triggered_by=cli`) but neither hides
what the schedule's last run found (a dry run to look after a refused apply
leaves `refused_large` and `overdue` standing) nor stands in for a run the
schedule did not make. The change and failure counters count every run.

| Metric | Meaning |
|---|---|
| `skylab_retention_mode{mode}` | 1 for the configured mode |
| `skylab_retention_attention` | how many states need a person (below); the alarm reads this |
| `skylab_retention_last_success_timestamp_seconds{mode}` | start of the latest full run that ended ok or partial |
| `skylab_retention_period_seconds_left` | until the open period ends |
| `skylab_retention_rows_matched{rule}`, `skylab_retention_overdue_rows{rule}`, `skylab_retention_refused_large{rule}`, `skylab_retention_rule_status{rule,status}` | the latest full run |
| `skylab_retention_rows_changed_total{rule,table}` | every apply run's changes (the related table separately) |
| `skylab_retention_rule_failures_total{rule}` | failed rule runs |

Attention (each logged once per state as `retention_attention reason=…
rule=…`):

- `stale`: no successful full run in the configured mode for 48 hours,
  counted from its last success, from the switch to the mode when that came
  later, or from the first run when none succeeded (a deploy does not reset
  it);
- `run_failed`: the latest run stopped before its end;
- `rule_failed`, `refused_large`: in the latest run;
- `overdue`: rows a day past their period remain after an apply run's rule,
  or an alarming audit counts any (its hourly cleanup is not working); not
  the rows of a rule its own switch only lets count;
- `period_without_run`: the last period closed without the run its mode
  needed (above): an apply run for an apply period, any run for a dry-run
  period.

The server alarm (`ops/wizards/erasure/erasure-alarm.sh` pattern: read the
metrics through the container's loopback, mail `/ADMIN` directly over SMTP)
reads `skylab_retention_attention`; wiring it is an ops step.

## Known behaviours

- **A run by hand while the mode is `off` opens a period.** The command
  works in every mode, and its first run opens the first period
  (`PERIODIC_DESTRUCTION_INTERVAL`, 90 days). If the mode is switched on
  only after that period ended, the first scheduled run closes it (and any
  empty period after it) without a scheduled run, and
  `period_without_run` alarms until the next period closes with its run.
  That is the record telling the truth: no destruction ran in that period.
  The rollout does not meet it (the mode is `dry-run` before anyone runs
  the command, and the first scheduled run opens the first period); to
  avoid it elsewhere, do not run the command while the mode is `off`, or
  switch the mode on within 90 days of doing so.
- **`consent_renewal_unanswered` stayed version 1** when the void question
  (`consent.RenewalQuestionSQL`) replaced its first condition ("no renewal
  and no check-in since the question"). The two select different grants
  only when the question and the last renewal or check-in carry the same
  timestamp (then the question is void now, and was standing before). No run
  of the first condition was ever recorded (both shipped in the same
  release), so no record holds a version 1 count that meant something else.
  A later change of the rule is version 2.

## Command

Inside the core container (it has the environment; the rules' windows follow
`RETENTION_SWEEP_MODE` as the server's do):

```
core-backend retention-sweep                       # dry run: counts per rule, changes nothing
core-backend retention-sweep --rule guest_phone    # one rule (not the day's run)
core-backend retention-sweep --apply               # changes the rows, under the brake
core-backend retention-sweep --apply --allow-large --rule url_hits_scrub
                                                   # one rule past the brake, for a backlog
```

It prints one row per rule (`RULE V KIND ACTION TABLE CUTOFF MATCHED CHANGED
RELATED OVERDUE ANCHORLESS TABLE_ROWS STATUS`), the periods it closed and the
run's status, counts only, and records the run as `triggered_by=cli`. Exit
codes: 0 done (a dry run: counted), 1 a rule failed or was refused (or the
run failed), 2 usage or configuration, 3 another run holds the lock.

**After restoring a backup**, run `core-backend retention-sweep --apply` once:
the restore brings back rows past their period, and the rules are set
operations on age, so one run removes them again.

## Rollout

1. Release with the mode unset (`off`): the migration creates the three
   empty record tables; nothing else changes.
2. `RETENTION_SWEEP_MODE=dry-run` and redeploy. Read the next day's counts:
   `core-backend retention-sweep` in the container prints the same table, or
   read `retention_run_rules` of the latest run. Check that `matched` fits
   expectations per rule, `anchorless` is explained, no audit alarms, and
   which rules say `would_refuse_large`.
3. The operator decides when to apply. First `core-backend retention-sweep --apply
   --allow-large --rule NAME` for each rule the dry run says
   `would_refuse_large` about, then `RETENTION_SWEEP_MODE=apply` and
   redeploy.
4. The News rules apart: read their counts, clear a `would_refuse_large` one
   as above (with `NEWS_RETENTION=apply` in the command's environment), then
   `NEWS_RETENTION=apply` and redeploy. A deleted version does not come back;
   the switch taken off stops the next run.
5. The club membership rule the same way, with `CLUB_MEMBERSHIP_RETENTION`. An
   emptied name does not come back, and such a record can no longer be linked.
6. Rollback: `RETENTION_SWEEP_MODE=dry-run` (or `off`) and redeploy. Emptied
   fields do not come back (backups hold them for 31/90 days, [ADR 0053](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0053-erasure-is-replayed-after-a-restore-from-matching-backups.md)); the
   hourly cleanups return to 90 days and a year.
