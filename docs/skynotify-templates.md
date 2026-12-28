# SkyNotify templates

Core sends two mails through SkyNotify: the welcome mail a new account receives
and the certificate mail that follows an issued certificate. Both are posted to
`/v1/mail_tasks/single`; an account's certificate mail goes as a Notification
once `CERTIFICATE_NOTIFICATION=on`, so it lands in the inbox too
([certificate-mail.md](certificate-mail.md#to-the-inbox)). An Award
certificate has a mail of its own
([award-certificates.md](award-certificates.md#the-mail)). The certificate mail goes through core's queue,
which reads SkyNotify's answer and tries again under one Idempotency-Key
([certificate-mail.md](certificate-mail.md)); it never fails the issuance
that produced it. The welcome
mail is sent by the user sync, which reads what became of it and marks the
person welcomed ([user-sync.md](user-sync.md)).

That is also how these mails used to disappear. SkyNotify refuses a send whose
template is archived or unknown, and writes no `mail_tasks` row at all. Core
threw the response away without reading its status, so a wrong or archived
template left no mail, no row, no error and no log line — the send looked
identical to a delivered one from inside core.

## Addressing a template

A send carries exactly one addressing:

- `template_key` — a stable name SkyNotify resolves at send time. `core.welcome`
  and `core.certificate` are system templates there: they cannot be archived and
  their key cannot be renamed, so a template can be replaced underneath core
  without core being redeployed.
- `template_id` — the template's UUID. It stops matching the moment the row is
  archived or replaced, which is the failure this page exists for.

A key, a Notification type's too, is 3 to 64 lowercase letters, digits, `.` and
`-`, with a letter or a digit at both ends: SkyNotify refuses any other, `_`
included. A test holds every key in the code to it.

The key wins whenever it is set, and the id is then not sent at all. SkyNotify
stops looking at the key as soon as an id is present, so a body holding both
would silently pin the mail to the id and hide which addressing the deployment
believed it was using.

One exception runs in the other direction. If the key is set and SkyNotify answers
`404` — the key is not seeded yet — core retries that send once with the
template id, if one is configured, and says so in the log. There is no reverse
fallback: a refused id is never retried with a key.

The welcome mail sends `FirstName`, `LastName`, `Email`, `Username`,
`SchoolEmail`, `SkyNumber` and `CreatedAt`. `Username` and `SchoolEmail` come
from the User row and can be empty; neither is derived from
the primary e-mail. The welcome template shows the username when present and
offers YTÜ linking only when `SchoolEmail` is empty. Deploy this additive sender
change before seeding that template; older templates ignore the extra values.

A third mail, the contact consent confirmation (double opt-in,
[contact-consents.md](contact-consents.md)), is sent only while
`CONTACT_CONSENT_KEY` is set. It is addressed by key alone,
`SKYNOTIFY_CONSENT_CONFIRM_TEMPLATE_KEY` (unset: `core.contact-consent-confirm`),
with no id fallback, and carries `confirmUrl`, `withdrawUrl` and `purpose`
(`event_invitations`, `promotional`; `recruitment_pool` once it is taken) and
no recipient name: whoever typed the address may have typed any name. Seed it with
`PUT /v1/templates/by-key/core.contact-consent-confirm` before the products
show the consent box; a refused send writes
`{"event":"skynotify_call_failed","kind":"consent_confirmation",…}` and the
grant stays pending. The mail must carry no sponsor or other commercial
content ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md)).

A fourth, the membership mail, goes to a person added to a Group or removed
from one: `club.team-membership` for a team, `club.role-membership` for a
Privileged Group (YK, DK, ADMIN) and `club.group-membership` for any other
Group. Unlike the others it is queued in core's database and sent by a worker
that reads SkyNotify's answer and retries, so a SkyNotify outage delays it instead
of losing it. Each is addressed by key alone,
`SKYNOTIFY_TEAM_MEMBERSHIP_TEMPLATE_KEY`, `SKYNOTIFY_ROLE_MEMBERSHIP_TEMPLATE_KEY`
and `SKYNOTIFY_GROUP_MEMBERSHIP_TEMPLATE_KEY` (unset: the key above; empty: that
kind off). Each goes as a Notification once `MEMBERSHIP_NOTIFICATION=on`, so it
lands in the inbox too; so do the privilege notice and the management term
mails (`club.management-term`). See
[team-membership-mail.md](team-membership-mail.md#to-the-inbox).

A fifth, the privilege notice `club.privilege-change`, rides the same worker
on a queue of its own: a Group's role mapping changed tells ADMIN, and a
Privileged Group's membership changed tells ADMIN and that root's members.
`SKYNOTIFY_PRIVILEGE_NOTICE_TEMPLATE_KEY` addresses it the same way. See
[privilege-change-mail.md](privilege-change-mail.md).

A sixth and a seventh, the Event status mails `core.event-cancelled` and
`core.event-reinstated`, ride a queue of their own the same way: a cancelled
Event's Ticket holders are told when the organizer asks, and told again when
the cancellation is undone. `SKYNOTIFY_EVENT_CANCELLED_TEMPLATE_KEY` and
`SKYNOTIFY_EVENT_REINSTATED_TEMPLATE_KEY` address them (unset: the key above;
empty: off). A member's goes as a Notification once
`EVENT_STATUS_NOTIFICATION=on`, so it lands in the inbox too. See
[event-cancel.md](event-cancel.md#mails).

An eighth, `event.ticket-created`, is no mail of core's own but a
Notification ([ADR 0070](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0070-communication-is-one-service-core-says-what-and-to-whom-the-service-picks-the-channel.md)): core posts `POST /v1/notifications` with the
Ticket holder's subject and SkyNotify picks the channels (inbox and e-mail)
and the text; a guest, who has no subject, gets the type's e-mail template
by address through `/v1/mail_tasks/single`. It rides a queue of its own and is
off until `TICKET_CREATED_NOTIFICATION=on`. See
[ticket-created-notification.md](ticket-created-notification.md).

`event.updated` goes the same way, off until
`EVENT_UPDATED_NOTIFICATION=on`: a published Event's new start, end or
location tells its Ticket holders, the changes of 15 minutes gathered in one
Notification. See [event-updated-notification.md](event-updated-notification.md).

`event.door-staff-added` goes the same way to a member, off until
`DOOR_STAFF_MAIL=on`: a person added to an Event's door staff is told once
the Event is published. See [door-staff-mail.md](door-staff-mail.md).

`core.event-co-organizer-added` and `core.event-co-organizer-removed` go the
same way, off until `CO_ORGANIZER_MAIL=on`: a person, or a team's Leaders,
added to or removed from an Event's Co-organizers. See
[co-organizers.md](co-organizers.md#mails).

`team.task.assigned`, `team.task.returned` and `team.task.reviewed` go the
same way, off until `TEAM_TASK_NOTIFICATION=on`: a team workspace's task
assigned to a person, their submission returned, or accepted. They are
optional types: every recipient carries `allowed_channels`. See
[team-workspace.md](team-workspace.md#task-notifications).

`team.task.due-soon`, `team.task.changed`, `team.meeting.reminder`,
`team.meeting.changed`,
`team.meeting.minutes-published`, `team.poll.opened`, `team.poll.closing`,
`team.notice.posted`, `team.leader.weekly-digest` and `team.status.reminder`
go the same way, each off until its stream's setting is on. A request with a
variable missing would lose its inbox item, so every variable of a type
always goes. See [team-workspace.md](team-workspace.md#work-notifications).

The News workflow's ten `news.*` types go the same way, off until
`NEWS_NOTIFICATION=on`: a version waiting for a Leader or an approver, the
decision and the publication to its submitter, and the publisher's or an e-mail's trouble to
the approvers. See [news-workflow.md](news-workflow.md#notices).

`core.guest-items-linked` goes to the inbox alone, off until
`RECORD_NOTIFICATION=on`: guest Tickets and certificates linked to a person's
account. `club.app-role` goes by the same setting to the person an app role was
given to or taken from, as an app assignment or directly, and
`core.certificate-revoked` to a revoked
certificate's owner, by its template key to a guest's address; its `AwardName`
is empty for a participation certificate. `competition.entry-added` and
`competition.entry-removed` go to a person somebody else entered in a
competition or took out. See [record-notices.md](record-notices.md).

`competition.result-published` goes to the people in a published Competition
result, by its template key to a guest's address, off until
`COMPETITION_RESULT_NOTIFICATION=on`. It never carries a place or a score. See
[competitions.md](competitions.md#telling-the-competitors).

`club.membership-recorded`, `club.membership-invite` and
`club.membership-cancelled` tell a person of their yearly club membership, off
until `CLUB_MEMBERSHIP_NOTIFICATION=on`. The invite goes by its template key to
the address of a member without an account, and so does a cancellation of
theirs. See [club-membership.md](club-membership.md#mails).

`club.membership-renewal` asks last year's members to renew, when somebody
sends it, off until `CLUB_MEMBERSHIP_RENEWAL_MAIL=on`. It is an announcement: a
Notification by e-mail alone, to an account with core's unsubscribe link and to
a member without one by address, with SkyNotify's. See
[club-membership.md](club-membership.md#the-renewal-mail).

`event.reminder` too, off until `EVENT_REMINDER_NOTIFICATION=on`: at 18:00
Istanbul time the day before a published Event starts, everyone holding an
active Ticket of it is reminded once, one mail per address, at most
`EVENT_REMINDER_PER_MINUTE` (20) mails a minute.
`SKYNOTIFY_EVENT_REMINDER_TEMPLATE_KEY` addresses it (unset: the key above;
empty: off). See [event-reminder.md](event-reminder.md).

`event.attendance-welcome` and `event.attendance-recorded` too, off until
`ATTENDANCE_MAIL=on`: the door's "hoş geldin" on a Ticket's first Venue entry
of a day and "katılımın alındı" on each Session Check-in, two minutes after
the scan, at most `ATTENDANCE_MAIL_PER_MINUTE` (20) mails a minute.
`SKYNOTIFY_ATTENDANCE_WELCOME_TEMPLATE_KEY` and
`SKYNOTIFY_ATTENDANCE_RECORDED_TEMPLATE_KEY` address them (unset: the keys
above; empty: that kind off). See [attendance-mail.md](attendance-mail.md).

`event.attendance-day-summary` goes from the same queue, off until
`ATTENDANCE_SUMMARY_MAIL=on` as well: half an hour (`ATTENDANCE_SUMMARY_DELAY`)
after a day's last Session, once a day, to whoever checked in to a Session that
day. `SKYNOTIFY_ATTENDANCE_SUMMARY_TEMPLATE_KEY` addresses it (unset: the key
above; empty: off).

A ninth, `club.management-term`, rides a queue of its own the same way: the
warning 14 days and 1 day before a YK, DK or Team Leader membership's term
ends (to the holder and those over them), the list of terms marked expired
that day and the weekly summary (both to ADMIN). One template; its `Notice`
variable says which. `SKYNOTIFY_MANAGEMENT_TERM_TEMPLATE_KEY` addresses it
(unset: the key above; empty: off). See
[management-membership-terms.md](management-membership-terms.md#mails).

`club.team-invitation` goes to an address invited to a Team, account or not,
by `POST /v1/mail_tasks/single` from a queue of its own.
`SKYNOTIFY_TEAM_INVITATION_TEMPLATE_KEY` addresses it (unset: the key above;
empty with `TEAM_INVITATIONS=on` stops core). See
[team-invitations.md](team-invitations.md#the-mail).

`club.access-request` tells a Team's approvers of a request to join it, and
the person of a denial or the end, the same way.
`SKYNOTIFY_ACCESS_REQUEST_TEMPLATE_KEY` addresses it (unset: the key above;
empty with `ACCESS_REQUESTS=on` stops core). See
[access-requests.md](access-requests.md#mails).

The feedback mails (`core.feedback-request`, `core.feedback-reminder`) go the
same way to a member once `FEEDBACK_NOTIFICATION=on`: a Notification whose
type is the template's key, so it lands in the inbox too; a guest's stays an
e-mail. See [event-feedback.md](event-feedback.md#to-the-inbox).

The account deletion notices, `account.deletion-requested` and
`account.deletion-completed`, go by key alone from the erasure worker once
`ACCOUNT_DELETION_NOTICES=on`, with no recipient name and with
`erase_after_send`: SkyNotify neither tracks them nor keeps their row
(`SKYNOTIFY_ACCOUNT_DELETION_RECEIVED_TEMPLATE_KEY`,
`SKYNOTIFY_ACCOUNT_DELETION_COMPLETED_TEMPLATE_KEY`; unset: the key above;
empty: off). See [account-lifecycle.md](account-lifecycle.md#deletion-notices).

The account security notices, `account.security-alert` and
`account.primary-email-changed`, are Notifications too, off until
`SECURITY_NOTIFICATION=on`; a closed account's goes by the same key to
`/v1/mail_tasks/single`. Their keys are fixed: a notice of a changed password has
no setting of its own that turns it off. See
[account-security-notices.md](account-security-notices.md).

## Configuration

| Variable | Unset | Empty |
| --- | --- | --- |
| `SKYNOTIFY_WELCOME_TEMPLATE_KEY` | `core.welcome` | welcome mail falls back to its id |
| `SKYNOTIFY_CERTIFICATE_TEMPLATE_KEY` | `core.certificate` | certificate mail falls back to its id |
| `SKYNOTIFY_AWARD_CERTIFICATE_TEMPLATE_KEY` | `core.award-certificate` | an Award certificate's mail is `failed`, `mail_unconfigured` ([award-certificates.md](award-certificates.md#the-mail)) |
| `SKYNOTIFY_WELCOME_TEMPLATE_ID` | no id addressing | no id addressing |
| `SKYNOTIFY_CERTIFICATE_TEMPLATE_ID` | no id addressing | no id addressing |

An unset key variable takes the seeded default, because addressing by key is
what core wants everywhere. A variable set to an empty value is the way back
onto the template id without a code change; in compose that difference is why
the keys use `${VAR-default}` rather than `${VAR:-default}`.

A mail kind with neither a key nor an id is never sent, exactly as before. The
difference is that startup now says so once.

## What a refused call writes

Every SkyNotify call — both sends, the mailing list calls and the token request —
checks the response status. Anything outside `2xx` writes one line:

```
{"event":"skynotify_call_failed","level":"warn","kind":"welcome","status":404,"reason":"template_missing","code":"template_not_found"}
```

- `kind` — `welcome`, `certificate`, `team_membership`, `role_membership`,
  `group_membership`, `account_deletion_notice`, `token`, or the list call (`list_create`,
  `list_delete`, `list_read`, `list_recipients`, `list_recipient_add`,
  `list_recipient_remove`).
- `status` — the raw status SkyNotify answered with. Nothing is inferred from it
  beyond the reason below, because an archived template has not been observed
  often enough to promise it is always a `404`.
- `reason` — `template_missing` for a `404` to a send,
  `template_key_missing_fallback_to_id` for the line that precedes the one
  retry, `erase_after_send_unconfirmed` for a deletion notice SkyNotify took
  without saying it keeps no record of it, and `upstream_error` for
  everything else. The welcome mail also
  writes a line, with no `status`, when it never got an answer:
  `token_unavailable` (no token from Keycloak), `unreachable` (SkyNotify could not
  be connected to) and `no_answer` (the request went out and nothing came back;
  SkyNotify may have taken it).
- `code` — the `error` or `message` field of a small JSON body, and only when it
  is a bare code: short, and made of letters, digits, `_`, `-` and `.`. Prose,
  mail addresses and identifiers are dropped. The line carries no recipient, no
  template, no token and no body; at most 2 KB of a failed response is read at
  all, and a longer one is truncated before it is parsed.

A mailing list call that answers `404` writes nothing: callers already receive
`ErrListNotFound` and act on it.

Startup writes one line per mail kind that cannot be addressed at all:

```
{"event":"skynotify_template_unconfigured","level":"warn","kind":"certificate","reason":"template_unconfigured"}
```

The send path stays silent for that case, so a half-configured deployment is
visible once at boot instead of once per user.

## Moving a template onto its key

The keys are not in the live SkyNotify database yet; what is there are the older
rows addressed by UUID. The order matters, because the half-configured state in
between is exactly what used to lose mail silently.

1. Seed the template in SkyNotify: `PUT /v1/templates/by-key/:key` for
   `core.welcome` and `core.certificate`.
2. Deploy core with the key variables (or with them unset, which is the same
   thing). Until step 1 has run for a key, core logs
   `template_key_missing_fallback_to_id` and the mail still goes out through the
   template id.
3. Archive the old UUID-addressed rows and remove `SKYNOTIFY_WELCOME_TEMPLATE_ID`
   and `SKYNOTIFY_CERTIFICATE_TEMPLATE_ID`.

Dropping the id path from core is a separate change, made once step 3 has held
in production, and it is worth making: a deployment that keeps both addressings
configured is the state this page keeps warning about.
