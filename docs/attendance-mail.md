# The door's mails

SkyNotify templates `event.attendance-welcome`, `event.attendance-recorded`
(skynotify-frontend, seeded in production 2026-11-24) and
`event.attendance-day-summary`.

A Ticket's holder hears from the door:

| Mail | Type (template key) | When |
|---|---|---|
| Hoş geldin | `event.attendance-welcome` | the Ticket's first Venue entry of a day ([venue-entry.md](venue-entry.md)): a door scan, the desk, or a Session Check-in that wrote the day's entry; once a day, every day of a several-day Event |
| Katılımın alındı | `event.attendance-recorded` | each Session Check-in, however written: the door's scan, the attendance QR, `check-in/me`, a guest's own (the attendance form), the desk |
| Günün özeti | `event.attendance-day-summary` | once a day's last Session is over ([below](#the-days-summary)); off until turned on by itself |

The first two go two minutes after the scan (`ticket.AttendanceMailDelay`).
All three are **transactional mails** of the holder's own scan ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md)): `bilgi@`,
SkyNotify's `system` lane, required types (the person cannot turn them off), no
unsubscribe header. A member gets a Notification (`POST /v1/notifications`:
inbox + e-mail); a guest the template by address
(`POST /v1/mail_tasks/single`). Both go under an Idempotency-Key.

## The day's summary

Half an hour (`ATTENDANCE_SUMMARY_DELAY`) after an EventDay's last live Session
ends, each active Ticket with a Session Check-in that day gets one mail: the
day's Sessions with the attended ones marked, the certificate rule's count and
what is left. A several-day Event sends one each day. Whoever left early hears
at the same time as everyone; whoever only came in at the venue's door, or
never came, hears nothing.

**When it goes.** Every one of these must hold; with any missing, nothing is
planned and the day is not used up:

1. `ATTENDANCE_MAIL=on` and `ATTENDANCE_SUMMARY_MAIL=on`, with SkyNotify
   configured and `SKYNOTIFY_ATTENDANCE_SUMMARY_TEMPLATE_KEY` not empty;
2. the Event is published, not archived, and its `attendanceSummaryMail` is on;
3. the day is current, has a live Session, and the last of them (its end time,
   else its day's, else the Event's) ended the delay ago or earlier, at most
   seven days ago;
4. the summary was already on when the day was due.

**No old day.** The fourth condition is what turning it on for the first time
rests on: core records since when the summary is on
(`attendance_summary_since`), and a day that was due before that is never told.
Turned off (any setting of the first condition, seen when core starts), the
record goes; turned on again, it starts from then. An outage or a release in
between keeps it, so the days due meanwhile are told when core is back, up to
seven days late. The Event's own switch is no such line: turned on later, the
days of the last seven days are told.

**Once.** The worker looks once a minute, one replica at a time
(`pg_try_advisory_xact_lock`), and writes the day (`attendance_summary_days`)
and its rows in one transaction. A Check-in written after that (at the desk, by
an offline door) queues no summary. A summary dropped between the plan and the
send is not planned again: turning the Event's switch off and on, or cancelling
the Event and taking that back, in those minutes leaves the day untold. A day
that cannot be planned stops no other day: it is logged, counted in
`skylab_attendance_summary_plan_errors_total` on `/v1/metrics` and tried again a
minute later, up to seven days after it. A day put off after it was planned (a
live Session of it ends in the future again) is planned again once it is over:
whoever was told already is not told again.

**One mail an address.** Tickets of the Event under the same address (a guest
and a member's) share `lead_ticket_id` and go as one mail, to the member's
subject when there is one: a Session counts as attended when any of them
attended it, and the certificate's numbers are the Ticket's nearest to it, as
the certificate goes to one Ticket.

**With the receipts.** From the plan on, the Ticket's waiting receipts of that
day are held for the summary; it takes them along and they are done as
`merged`. When it does not go, they go on their own; also after its sixth
failed try.

**In the inbox** it does not expire: the welcome and the receipt go with the
Event's end, which is past when the summary comes.

**Read again** when it goes: the Event, its switch, the Ticket, the day still
over, and the Ticket's Check-ins. An undone last Check-in, a cancelled Ticket, a
cancelled, archived or put-off Event: no mail (`dropped`).

`CertificateNote`, the mail's one line about it:

| State | Line |
|---|---|
| no rule | empty |
| condition met, a later day to come, or attendance already closed | "Sertifika koşulunu sağladın." |
| condition met on the last day, attendance closes by itself | "Sertifikan katılım kapanınca gelecek." |
| condition met on the last day, closed by hand | "Sertifikan, düzenleyen katılımı kapatınca gelecek." |
| still possible, counted Sessions missing | "Sertifika için N oturum daha gerekiyor." |
| still possible, only required Sessions missing | "Sertifika için zorunlu oturumlara katılman gerekiyor." |
| last day and not met, or out of reach before it (a required Session missed, fewer Sessions left than it takes) | "Bu etkinlikte sertifika koşulu sağlanmadı." |

## The attendee note

`attendeeNote` is the organizer's note for
whoever enters: the venue's Wi-Fi, the way to the room. Plain text, at most
1000 characters (`events.attendee_note`, a database check too), trimmed, line
breaks kept; a longer text, a control character other than a line break or a
tab, a direction override or isolate (U+202A–U+202E, U+2066–U+2069) or a
zero-width character (U+200B–U+200D, U+2060, U+FEFF) is
`400 event_attendee_note_invalid`.

- `POST /v1/events` and `PUT /v1/events/{id}` take it (left out keeps it);
  `PATCH` writes it, `null` or `""` clears it. A copy takes it only
  with `includeAttendeeNote` ([event-copy.md](event-copy.md)); the panel's
  copy form has that box ticked at first.
- **Only who may edit the Event, or read its Tickets (DK, read-only), reads
  it**: their Event answer carries `attendeeNote` (`""` for none). Every other answer, the public ones, the
  lists, the door's and sky-app's, leaves the key out: the stored field never
  goes into JSON by itself (`Event.AttendeeNote` is `json:"-"`; `ProjectFor`
  copies it for an editor).
- It goes in the welcome mail alone (`AttendeeNote`; SkyNotify masks no
  variable, [ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md): it is mail content whoever holds
  `mails:read` reads, and its links are tracked as any other), with
  `AttendeeNoteParts`: the same text cut at its `http(s)://`
  addresses (`[{Text, Url}]`, trailing punctuation left out) for the template
  to link them. Empty, the template leaves the section out. Logs and metrics
  never carry it.

## Switches

| Setting | Default | Effect |
|---|---|---|
| `ATTENDANCE_MAIL` | `off` | `on` queues the mails. Off, no scan queues anything; turned on later, the scans of meanwhile are not told. Anything but `on`/`off` stops core. |
| `SKYNOTIFY_ATTENDANCE_WELCOME_TEMPLATE_KEY` | `event.attendance-welcome` | empty: no welcome is queued |
| `SKYNOTIFY_ATTENDANCE_RECORDED_TEMPLATE_KEY` | `event.attendance-recorded` | empty: no receipt is queued |
| `ATTENDANCE_MAIL_PER_MINUTE` | `20` | mails a minute across replicas, all three kinds together; `0` no bound |
| `ATTENDANCE_SUMMARY_MAIL` | `off` | `on`, with `ATTENDANCE_MAIL=on`, sends the day's summary. Anything but `on`/`off` stops core. |
| `SKYNOTIFY_ATTENDANCE_SUMMARY_TEMPLATE_KEY` | `event.attendance-day-summary` | empty: no summary is planned |
| `ATTENDANCE_SUMMARY_DELAY` | `30m` | how long after the day's last Session, `0s` to `12h`. Anything else stops core. |
| Event `attendanceWelcomeMail` | `true` | the organizer's switch for the welcome |
| Event `attendanceRecordedMail` | `true` | the organizer's switch for the receipt |
| Event `attendanceSummaryMail` | `true` | the organizer's switch for the day's summary |

Whether a scan queues each mail now, with every setting above but the Event's
switches applied, is in `GET /v1/users/me/capabilities` as
`features.attendanceWelcomeMail`, `features.attendanceRecordedMail` and
`features.attendanceSummaryMail`
(`ticket.PostgresStore.AttendanceMailOn`): the panel greys the Event's switches
out while they are `false`.

The Event's three switches are on the Event JSON (anyone who sees the Event sees
them); `POST /v1/events` takes them (none is `true`), `PATCH`/`PUT
/v1/events/{id}` turn them on or off (left out keeps them, `null` is `400`). A
copy keeps them. A switch turned off drops the rows still waiting.

Startup logs `attendance mail: on (welcome …, recorded …, summary …; 20/min)`
or why it is off.

## Queue

`attendance_mails` (migrations `20261125203000`, `20261223170000`) holds ids
only: `kind` (`welcome` | `recorded` | `summary`), `ticket_id`, `event_id`,
`entry_date` (Istanbul day), `session_id` (a receipt's), `event_day_id` and
`lead_ticket_id` (a summary's), the attempt columns and `outcome`.

- **Same statement.** While on, the statement that writes the day's Venue entry
  writes the welcome row, and the one that writes a Check-in the receipt row
  (`ticket.PostgresStore.NotifyAttendance`): neither is there without the other.
- **Once.** One welcome a Ticket a day (`ticket_id, entry_date`), one receipt a
  Ticket a Session (`ticket_id, session_id`). A second scan is refused (`409`)
  and queues nothing; a scan after an undo finds the row and queues nothing, so
  nobody is told twice. A row that was **dropped** (its scan undone before it
  went) is queued again by the next scan.
- **Undo.** Just before it sends, the worker reads again whether the Venue entry
  or the Check-in is still there, and a receipt's Session still live (not
  cancelled or archived); otherwise that row goes `dropped`. A mail already
  sent is not taken back.
- **Merging.** The worker claims welcomes first. A welcome takes the same
  Ticket's waiting receipts of that day into one mail (`Recorded` lists them); a
  receipt takes the same Ticket's other due receipts (`Sessions` lists them).
  The Idempotency-Key is `core:attendance-mail:<kind>:<hash of the rows' Ticket,
  day and Session>:v1`: the same rows always carry the same key.
- **Retry.** The first try writes its key on its rows (`mail_key`). A retry
  takes only the rows of that try and sends under that key, whatever dropped
  out since: SkyNotify may have taken the first try without an answer, and then
  answers the retry from it instead of mailing again; SkyNotify's
  `idempotency_key_reused` (fewer rows since) means the first try went, and the
  rows are `sent`. A row queued since goes in a mail of its own.
- **Pace.** One replica at a time counts the minute's mails under an advisory
  lock (the reminder's pattern, [event-reminder.md](event-reminder.md)); a pass
  runs every 15 seconds. A mail counts once in the minute, also when the row
  that led it dropped out and another row of it went. 300 people checking in at a Session's start go out in
  about 15 minutes at 20 a minute (an accepted delay).
- **Read again** when it sends: the Event published and not archived, the
  Ticket active, the holder's account active, the switch on. Otherwise the row
  is `dropped` (or `skipped`: nobody to write to).
- **Failures.** SkyNotify's `400`/`422` refusal ends the row (`rejected`);
  `422 notification.type_unknown` and every other failure are tried again,
  30 seconds doubling up to 30 minutes, a guest's mail that went out with no
  answer too, under its key; a row a day old is `expired`. (Rows of older
  releases may hold `uncertain`: a guest's mail without an answer, which was
  not tried again.)
- **Keep.** A done row stays 30 days (it keeps the "once"), then the worker
  deletes it. Rows name no person: an erased account's Tickets keep only ids.

## Variables

Every variable always goes (SkyNotify renders with `missingkey=error`).

Counts are the certificate rule's as it stands when the mail goes
([certificate-rule.md](certificate-rule.md)): N = live counted Sessions, x =
the Ticket's Check-ins on them, M = the rule's threshold. With no rule, or
N = 0, there are none: `HasRule` false, the numbers 0, the lists empty.
Required Sessions not attended are split: still to come (`MissingRequired`)
and over (`MissedRequired`).

**Welcome:** `FirstName`, `EventName`, `EventId`, `OwnerTeam`, `DayLabel`
("14 Mart Cuma"; "2. gün · 15 Mart Cumartesi" on an Event of several days),
`Program` (`[{Time, Title}]`, the day's live Sessions, "10:00–10:45"),
`AttendeeNote` (the organizer's note, empty for none), `AttendeeNoteParts`
(`[{Text, Url}]`, the note cut at its web addresses), `CertificateLine` ("Sertifika için 16 oturumdan
en az 12 tanesine katılmalısın. Zorunlu: Açılış, Final."; on an Event with
no live Session and a rule, "Girişin sertifika için sayıldı."; empty without a
rule), `Recorded` (`[{Title}]`, the receipts that went along), `Attended`,
`CountedTotal`, `MinRequired`, `MissingRequired`, `MissedRequired`.

**Receipt:** `FirstName`, `EventName`, `EventId`, `OwnerTeam`, `Sessions`
(`[{Title}]`), `HasRule`, `Attended`, `CountedTotal`, `MinRequired`,
`MissingRequired`, `MissedRequired`, `NotCounted` (the mail's Sessions that do
not count).

**Summary:** `FirstName`, `EventName`, `EventId`, `OwnerTeam`, `DayLabel`,
`DaySessions` (`[{Time, Title, Attended}]`, the day's live Sessions),
`DayAttended`, `DayTotal`, `HasRule`, `Attended`, `CountedTotal`, `MinRequired`,
`Remaining` (M − x, never below 0), `MissingRequired`, `MissedRequired`,
`Eligible`, `IsLastDay` (no other day's live Session ends later),
`CertificateNote`.

A scan an offline door sends later queues these mails only when it was
taken less than an hour before it reached core ([offline-door.md](offline-door.md#mails)).

## Turning it on

1. Core with this release (`ATTENDANCE_MAIL` stays off).
2. The welcome template's seed with `AttendeeNoteParts` (skynotify-frontend
   #186); the templates and types themselves are in production since
   2026-11-24.
3. `ATTENDANCE_MAIL=on`.
4. Rollback: `ATTENDANCE_MAIL=off` (waiting rows stay and are not sent while
   off; they expire after a day). Rolling the migration back drops the queue
   and the two switches.

The day's summary, on its own:

1. Core with migrations `20261223170000`–`20261223172000`.
2. The type `event.attendance-day-summary` and its template in SkyNotify
   (skynotify-frontend's seed). Without them its sends are tried again for a
   day, then given up.
3. `ATTENDANCE_SUMMARY_MAIL=on`, with `ATTENDANCE_MAIL=on`. The startup log
   names the summary's type and its delay. Only days due from then on are told,
   so the deploy must not fall half an hour (the delay) after any Event's last
   Session of the day: a day due just before core starts is never told.
4. Rollback: `ATTENDANCE_SUMMARY_MAIL=off` (rows waiting are dropped). Rolling
   the migrations back drops the summary's rows and the Event's switch; the
   other two mails stay.
