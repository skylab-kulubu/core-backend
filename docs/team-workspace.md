# Team workspace

A Team's own working place in the panel ("Ekibim", "İşlerim"; e-skylab
[ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md)): its meeting series and meetings with their attendance and
minutes, its tasks with their submissions and reviews, its courses and
resource library, its polls, its notices, its report and its status, and the club's
overview of every Team. **A team meeting is no Event**: nothing here
refers to the Event, Session, Ticket, Check-in, door or certificate tables,
and no Event reader sees a team meeting. Its attendance is its own
(`team_meeting_attendance`), not a Check-in. Code: `internal/workspace`, the
Keycloak reads in `internal/identity/workspace.go`, the routes in
`internal/handlers/workspaces.go`. What sky-app calls, and the contract
tests that fix it: [sky-app-team-workspace.md](sky-app-team-workspace.md).

Contents: [switch](#switch-team_workspace) · [scopes](#a-workspace-and-its-scopes) ·
[who](#who) · [Team settings](#team-settings) · [series](#meeting-series) ·
[meetings](#meetings) · [attendance](#attendance) · [minutes](#minutes) · [tasks](#tasks) · [learning](#learning) · [resources](#resources) · [polls](#polls) · [notices](#notices) · [report](#report) ·
[Team status](#team-status) · [alerts](#alerts) · [club overview](#club-overview) · [routes](#routes) ·
[capabilities](#capabilities) · [data](#data) ·
[retention and erasure](#retention-and-erasure) · [industry practice](#industry-practice)

## Switch: TEAM_WORKSPACE

`TEAM_WORKSPACE=off|pilot|on`, `off` when unset; any other value stops
startup.

- **off**: none of the routes below is served (404), the job only closes
  the [polls](#polls) past their date, and the
  capabilities' `workspace` says `{"mode": "off", "teams": [],
  "clubOverview": false}`.
- **pilot**: only the Teams `TEAM_WORKSPACE_PILOT_TEAMS` names, by code
  (comma-separated, case aside), have a workspace; every other Team's is
  404. Pilot without Teams, or Teams named with another mode, stops
  startup.
- **on**: every top Team has one.

The workspace's Leaders are Team managers, so `pilot` and `on` need
`TEAM_DELEGATION=on`; without it core does not start. Roll back with `off`
and a redeploy: the records stay.

Order ([ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md)): sandbox, then production with
`TEAM_WORKSPACE=pilot` and `TEAM_WORKSPACE_PILOT_TEAMS=AIRLAB` for two or
three weeks, then `on`.

## A workspace and its scopes

A workspace is a **top Team**'s (`/UYELER/<area>/<team>`), named by its
Keycloak Group id, never by its code: a rename or a move keeps its records.
A Sub-team has no workspace of its own (404): it is a **scope**. Every
record has a scope, a list of Groups of the Team's tree (its Sub-teams);
none is the whole Team. A Leader group, an area or another Team's Group is
no scope (`400 scope_invalid`); a Group named twice counts once; at most 20
Groups. The Team's own id in a scope means the whole Team.

## Who

Decided in one place (`workspace.caller.access`), from what core reads from
Keycloak with its own service account, each answer kept a minute and
dropped by core's own membership writes, renames and moves, as team
delegation's reads are ([team-delegation.md](team-delegation.md#caches)).
Nothing is read from the token's paths: a person in more Groups than a
token carries (the Group overage) is read whole.

| Who | Reads a record | Manages it |
|---|---|---|
| a member of the scope (in a scope Group or a Group under it, its Leader groups included) | yes | no |
| a Leader who manages every Group of the scope (`authz.Policy.Manages`: a Leader of the Group or of a Team above it; not a Protected group) | yes | yes |
| ADMIN, YK (`workspace:manage` where the role mode reads roles) | yes | yes |
| DK, `global:read` | yes | no |
| anyone else, a service account | no | no |

So a Sub-team's Leader manages that Sub-team's records only, and the Team's
Leader manages them all. DK writes nothing ([authz-roles.md](authz-roles.md#privileged-readers-dk)),
but a DK member who is in a Team does their own work there (their check-in,
their absence notice). Area Leaders get nothing new ([ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md)). A record whose
scope Groups are all gone (a Sub-team deleted) is read and managed by the
whole Team's managers and Privileged only.

Answers: a workspace the caller does not read is `403`; a record in it they
do not read is `404`; a record they read but may not change is `403`.

`authz.TypeWorkspace` is Privileged's half: Read and List for Privileged
readers too, every other action for `workspace:manage` (an admin role: a
Group that maps it is a Protected group). Keycloak maps the role to ADMIN
and YK (e-skylab-keycloak); until it does, the startup check lists it as
missing and the `groups` role mode decides by the Privileged roots, as for
every role.

## Team settings

Read from the top Team's Group attributes, written by its Leaders (and
Privileged) through `PUT /v1/groups/{id}/settings`
`{"meetingLateMinutes": 15, "absenceNoticeExcused": false, "memberResources": false}`
([team-delegation.md](team-delegation.md#team-settings); a Team audit
`group.attributes` row each):

| Attribute | Setting | Default |
|---|---|---|
| `team_meeting_late_minutes` | minutes after a meeting's start past which a check-in is Late (0–240) | 10 |
| `team_absence_notice_excused` | `false` turns off counting an absence notice as Excused at the close | on |
| `team_member_resources` (`memberResources`) | `false` leaves adding to the [resource library](#resources) to its managers | on |

A meeting copies the late setting when it is made.

The three are a workspace's, so only a top Team whose workspace is open
(`TEAM_WORKSPACE=on`, or `pilot` naming it) takes and answers them. Elsewhere
(`off`, a Team outside the pilot, a Sub-team: the workspace reads only its
top Team's) the route leaves them out of its answer and ignores them in a
body; a body that sets nothing else is `400`, as an empty one. A value out
of range is `400` either way. `GET /v1/groups/{id}` still shows the Group's
attributes as they are.

## Meeting series

A weekly series: `weekday` (1 Monday … 7 Sunday), `startTime` (`"18:00"`)
and `durationMinutes` (5–720) in **Europe/Istanbul**, `location` (≤ 200),
`onlineUrl` (an `http(s)` address, ≤ 500), `startsOn` (a day; today when
left out), `endsOn` (a day, at most 400 days after the start; none: the
active Season's last day), `leadersIncluded` (whether the Leaders are
expected at the meetings; on), `scope`.

- Core makes the series' meetings of the next **eight weeks**, at once and
  then every 15 minutes (the job; replicas never make a day twice: one
  meeting per series and Istanbul day). A meeting already over is not made.
- **A change reaches only the meetings to come** that are still as the
  series made them (scheduled, not yet begun, not changed on their own),
  and changes them in place: each keeps its id and its absence notices and
  takes the new title, place, link, time, `leadersIncluded`, scope and the
  Season of its new start (its late minutes stay its own). A day the series
  no longer has (another weekday, an end moved earlier) is taken away, with
  its absence notices (archived, once its people [heard of
  it](#work-notifications)); a new day is made at once. A meeting held, begun,
  moved, edited or cancelled on its own stays ([ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md)). The job
  makes nothing from a series read before an edit or an archive that
  committed meanwhile: it looks at the series' `updated_at` under its lock.
- **Archiving** (`DELETE`) stops it: its meetings to come that nobody
  changed on their own are archived with it; what was held stays.

## Meetings

A meeting of a series, or one on its own (`POST …/meetings`). Fields:
`title` (1–120), `startsAt`, `endsAt` or `durationMinutes` (5–720 minutes),
`location`, `onlineUrl`, `agenda` (Markdown text the panel renders without
HTML, ≤ 10 000), `leadersIncluded`, `scope`. Its **Season** is the one its
start falls in (from Istanbul's midnight its first day begins to the one
its last day ends), else the one active Season, else
none. `status` is `scheduled`, `open`, `closed` ([attendance](#attendance)) or
`cancelled`.

- `PATCH` changes a meeting before its close; its time, scope and
  `leadersIncluded` only while it is `scheduled`. A closed or cancelled one
  is `409 meeting_not_editable`. A meeting of a series changed this way is
  `detached`: its series' changes no longer reach it.
- `POST …/cancel` cancels a scheduled one (`409 meeting_not_scheduled`
  otherwise); `POST …/restore` takes it back (`409 meeting_not_cancelled`
  when it is not cancelled). A cancelled day of a series is never made
  again.
- Meetings are never deleted, but for the one case above: a day of a
  series, still as the series made it and to come, that the series no
  longer has after its edit. A series' archive archives its meetings to
  come.

## Attendance

Four statuses ([ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md)): `present` (Var), `late` (Geç), `excused`
(Mazeretli), `absent` (Yok). **Attendance rate** = (Var + Geç) / (Var + Geç
+ Yok); Mazeretli is left out of both; no weights; `null` with nothing to
divide. Only closed meetings that are not archived count.

- **Open** (`POST …/meetings/{id}/open`, the meeting's managers): a
  `scheduled` meeting, from 15 minutes before its start
  (`409 attendance_not_yet` before; `409 meeting_not_scheduled` for any
  other state). It draws the meeting's code secret.
- **The code** (`GET …/meetings/{id}/code`, managers only: DK is `403`):
  six digits of HMAC-SHA256 over the meeting's id and the 30-second slot
  under the meeting's secret (HOTP's truncation, RFC 4226 §5.3). The
  current slot's code and the one before are accepted; **no code is
  stored**, each check derives it again. The answer is
  `{"meetingId", "code", "slotSeconds": 30, "validUntil", "secondsLeft"}`;
  the panel polls it and draws the QR itself, of its own "katıl" address
  with the code (the person's id is never in it).
- **Check-in** (`POST /v1/workspaces/check-in` `{"code", "via"?: "code" |
  "qr", "meetingId"?}`, any person): the person's Teams now
  (`PersonTeams`), their open meetings, the code, then the scope. A
  check-in after the start plus the meeting's `lateAfterMinutes` is `late`,
  before it `present`. A person with a row already (their own, a
  manager's) keeps it: `200` with `"already": true`.

  | Answer | When | Counts as a wrong code |
  |---|---|---|
  | `200 {"meeting": {id, title, startsAt, endsAt, team}, "status", "markedAt", "already"}` | the code is open at one meeting of their scopes | no |
  | `422 code_invalid` | not six digits, or no open meeting of their Teams has it | yes |
  | `422 code_expired` | an open meeting's real code of an older slot, within 10 minutes (a slow network, a photo of the screen) | no: it tells a guesser nothing |
  | `409 meeting_closed` | the code of a meeting closed in the last 10 minutes | no |
  | `403 not_in_scope` | the meeting is not their scope's | no |
  | `409 not_expected` | their account's erasure was asked for, or it is anonymized: no row is written | no |
  | `409 ambiguous` + `options` | the code is open at two meetings of their scopes (one in a million): send again with `meetingId` | no |
  | `429 rate_limited` + `Retry-After`, `retryAfterSeconds` | five wrong codes in the last ten minutes (attempts sent at once included) | — |

- **Absence notice** (`PUT …/meetings/{id}/absence-notice` `{"note"}`,
  `DELETE` to take it back): the person themselves, in the scope, while the
  meeting is `scheduled` or `open`; a note of at most 200 characters, one
  line. There is no reason field: the panel says not to write health
  details there (the status is only Mazeretli), and the note goes 30
  days after the meeting.
- **The list** (`GET …/meetings/{id}/attendance`): `counts` (`present`,
  `late`, `excused`, `absent`, `pending`, `notices`) for everyone who reads
  the meeting; `rows` (each person's `userId`, names, `status`, `source`,
  `markedAt`, `notice`) only for its managers and Privileged readers, `[]`
  when nobody is on it; a member gets `rows: null` and their own `mine`.
  While the attendance is not closed the people of the scope now without a
  row are `pending`, but for one whose account's erasure was asked for or
  who is anonymized (no row would be written for them). `notices` counts the notices of the people on the list
  only: one sent before the scope narrowed, by someone it no longer holds,
  is not counted (it stays until its 30 days, as any).
- **Marks** (`PUT …/meetings/{id}/attendance/{userId}` `{"status"}`, the
  meeting's managers; DK `403`): while open, for a person of the scope now
  or with a row; once closed, only for a person with a row
  (`409 not_expected` otherwise: who joined later is not expected), never
  for a person whose account's erasure was asked for or who is anonymized
  (`409 not_expected`, a row of theirs is not changed either). Each
  change is kept with who, when, the old and the new status and the basis
  (`leader`, `privileged`): `GET …/meetings/{id}/attendance/changes`
  (managers and Privileged readers).
- **Close** (`POST …/meetings/{id}/close`, managers; `409 meeting_not_open`
  unless open), or the job two hours past the end (or past a late
  opening). The people of the scope now are read fresh from Keycloak and
  frozen: each without a row gets `absent` (`source: close`), or `excused`
  (`source: notice`) when they sent a notice and the Team counts notices.
  The Leader groups count unless the meeting says `leadersIncluded:
  false`. Who joins the Team later is never expected; who left keeps their
  row. A closed meeting does not open again; its rows still take marks.
  The job closes too a meeting whose workspace is no longer open: while its
  Team's Group is a top Team (the Team left the pilot) as any other, else
  (the Group deleted, or moved under another Team) with the rows it has,
  nobody else expected. With `off` the job closes no meeting: they close at its
  first run after the switch opens again.
  The close decides only on what Keycloak answers for certain. A Team's or
  a scope Group that the workspace's read does not find is read again by
  id alone: it is certainly no Team of the workspace when Keycloak no
  longer knows it (404) or when its own path is no Team's (moved out of
  the members' tree, under a Privileged root or to an area's level, or
  renamed `LIDERLER`/`KOORDINATORLER`). Such a Team's meeting closes with
  the rows it has; such a scope Group is left out of the people expected.
  A Group whose own path is still a Team's but whose ancestors by id and by
  path disagree (the tree changing under the read), or Keycloak failing,
  leaves the meeting open: the job tries again at its next run (and logs
  it), a manager's close is `503 directory_unavailable`. The safety net: an
  attendance still open a day past its end (or its late opening) closes at
  the job's next run with the rows it has, nobody else expected, and is
  logged; it is not bound by the regular close's batch of 200.
- **Rates**: `GET /v1/users/me/work` answers `attendanceRates`, the
  person's own per Team and Season (`teamId`, `seasonId`, `present`,
  `late`, `excused`, `absent`, `rate`, `current`), in the Teams' order and
  each Team's by its Seasons' start, oldest first (a Season without a start,
  then no Season, last). `current` marks the Season of today: the one today
  falls in, else the one active Season, as a meeting held now would take; each meeting in a list carries
  `mine` (`status`, `source`, `markedAt`, `notice`, `awaitingCode`: open
  and no row yet), so "İşlerim" shows the code field and a member's
  own history. Nobody sees another member's rate.

The wrong codes are counted in Postgres (`team_checkin_failures`), so every
replica counts the same. An attempt is counted before its code is looked
at, under a transaction advisory lock on the person's id: five sent at once
never pass together, a right guess among them included; an attempt that
turns out right, or refused for another reason (an older slot's real code,
closed, not in scope, ambiguous, Keycloak), is taken back. An old code is
no guess: members on a slow classroom network who send the code they saw a
minute ago are not locked out. The job deletes the rows an hour old
while the workspace is open; the retention sweep's
`team_checkin_failures_age` deletes those a day old whatever
`TEAM_WORKSPACE` says.

## Minutes

A meeting's minutes are its notes (Markdown, up to 20 000 characters), its
decisions (up to 50 lines of 500), who chaired it when said, and the action
items made from them. Who came is not written again: the minutes show the
meeting's [attendance](#attendance). Core makes no PDF; the panel prints the
page. **Core does not strip HTML from the text**: a client draws it as plain
text (the panel's `TaskText`) and never renders HTML in it.

- **Who.** The meeting's managers write them. **Until they are published
  only its managers read them**: to anyone else who reads the meeting, a
  Privileged reader (DK) too, the answer is `404 minutes_not_published`,
  the same with a draft as without one. Published, everyone who reads the
  meeting reads them, and the meeting says so (`minutesPublishedAt`).
  Whoever leaves the scope no longer reads them.
- **When.** Once the meeting has begun, or its attendance is open; never
  for a cancelled meeting. Published minutes can still be corrected, and
  stay published; there is no way back to a draft. A correction shows:
  `correctedAt` and `correctedBy` are the last change of the text (or of the
  chair) after the publication. Older texts are not kept.
- **Two writers.** A write replaces the text and names the `version` it
  read (0 for the first); if somebody wrote since, it is
  `409 minutes_changed` and nothing is lost: read again, then write.
  `POST …/minutes/publish` names it too, and raises it: nobody publishes a
  text they have not read, and a save begun on the draft is refused after
  the publication instead of going public.
- **The chair.** `chairId` in a write (left out: nobody) is a person of the
  Team, its Leaders too, or the writer; else `400 people_invalid`. Everyone
  who reads the minutes reads the `chair`'s name.
- **Participants.** Counts by status for everyone who reads the minutes;
  the names of who came (present, late) for the managers and Privileged
  readers only, as in the attendance: a member never reads another
  member's.
- **Action items.** `POST …/minutes/action-items` with a title, a person
  and a due makes one **published task** in one step: for that person
  (`people`), in the meeting's scope, submitted with "Tamamladım"
  (`none`), its `sourceMeeting` the meeting. The person must be in the
  scope now, a Leader included, and is told as of any new task. With an
  `Idempotency-Key` (up to 128 characters, a new one for each item) a
  request repeated by the same person for the meeting makes no second task
  and no second notice: it answers the first one's task. The same key with
  another title, description, person or due is `409 idempotency_conflict`,
  so a corrected request is never lost: a client takes a new key whenever
  the body changes. Core keeps the digests of the key and of the body only,
  for 30 days. From there
  it is a task like any other, changed and archived by the
  [task routes](#tasks). The minutes list the meeting's action items; one
  archived after the publication stays with `archived` true. One archived
  before it, or within the two minutes before its person is told, is left
  out: opened by mistake, it shows nowhere. Each names who has it: those who read the minutes read those
  names, not whether the work is done. Minutes need not be written first.
- **Search.** `GET /v1/workspaces/{groupId}/minutes?q=&season=` looks in
  the meetings' titles and agendas and in the notes and decisions, the
  case and the Turkish letters aside ("cozum" finds "Çözüm"), latest
  meeting first, at most 200. A person finds published minutes of the
  scopes they read; a draft only its managers. `excerpt` is the first line
  that holds the text.

```
GET /v1/workspaces/7d1c…/meetings/{id}/minutes
→ {"meetingId": "…", "state": "published", "version": 3, "notes": "## Notlar\n…", "decisions": ["YOLO ile başlanacak"],
   "createdAt": "…", "updatedAt": "…", "publishedAt": "…", "correctedAt": null, "correctedBy": null,
   "author": {"userId": "…", "firstName": "Ayşe", "lastName": "Y", "erased": false, "removed": false}, "chair": null,
   "participants": {"counts": {"present": 11, "late": 2, "excused": 1, "absent": 3, "pending": 0, "notices": 1}, "people": null},
   "actionItems": [{"taskId": "…", "title": "Sunucu fiyatı al", "dueAt": "…", "assignee": {"userId": "…", "firstName": "Ali", …}, "archived": false}],
   "can": {"manage": false}}

PUT /v1/workspaces/7d1c…/meetings/{id}/minutes
{"version": 3, "notes": "…", "decisions": ["…"], "chairId": "…"}
→ 200 {…the minutes…, "version": 4}

POST /v1/workspaces/7d1c…/meetings/{id}/minutes/publish
{"version": 4}
→ 200 {…the minutes…, "state": "published", "version": 5}

POST /v1/workspaces/7d1c…/meetings/{id}/minutes/action-items
{"title": "Sunucu fiyatı al", "userId": "…", "dueAt": "2026-12-08T20:59:00Z"}
→ 201 {…the task…, "sourceMeeting": {"id": "…", "title": "Haftalık toplantı", "startsAt": "…"}}
```

**Errors** (RFC 9457 problems with `code`):

| Status | `code` | Extension | When |
|---|---|---|---|
| 400 | `invalid_body` | | the body is not the route's JSON, or has an unknown field |
| 400 | `field_required` | `field` | a write without `version`, `notes` or `decisions`; a publication without `version`; an action item without `title`, `userId` or `dueAt` |
| 400 | `field_invalid` | `field` | a negative `version` |
| 400 | `field_too_long` | `field`, `max` | `notes`, one of `decisions`, `title` or `description` is too long |
| 400 | `too_many_decisions` | `field`, `max` | more than 50 decisions |
| 400 | `people_invalid` | (`field`: `chairId`) | the action item's person is not in the meeting's scope now, or the chair not in the Team; or their account is being erased |
| 400 | `request_key_too_long` | | the `Idempotency-Key` is longer than 128 characters |
| 400 | `invalid_query` | `param` | the search's `q` is over 100 characters, or `season` is no id |
| 404 | `minutes_not_published` | | the caller reads the meeting, and its minutes are not published |
| 409 | `meeting_not_begun`, `meeting_cancelled` | | a write, a publication or an action item |
| 409 | `minutes_changed` | | the write's or the publication's `version` is no longer the last |
| 409 | `minutes_empty`, `minutes_published` | | nothing to publish, or published already |
| 409 | `idempotency_conflict` | | the caller already used the `Idempotency-Key` for an action item with another body |
| 409 | `task_due_passed` | | the action item's due is not ahead |

## Tasks

A Team's task ([ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md); AIR LAB's "görev/ödev"): its managers
write a **draft**, then **publish** it; every person it is for gets their
own **assignment**, and each submits, gets reviewed and talks under it on
their own. One person's completion completes nobody else's. Code:
`internal/workspace/task.go`, `tasks.go`, `assignments.go`,
`postgres_tasks.go`; routes in `internal/handlers/workspace_tasks.go`.

**Fields.** `title` (1–120), `description` (Markdown text the panel renders
without HTML, ≤ 10 000), `dueAt` (RFC 3339; minutes), `closeAt` (optional,
not before `dueAt`; `null` clears), `submissionType` (`file` | `link` |
`text` | `none`: "Tamamladım"), `maxScore` (optional, 1–1000; `null` is no
score), `leadersIncluded` (whether people only in the scope's Leader groups
get an assignment; off by default, as Google Classroom's teachers get no
assignment), `scope` (Groups of the Team's tree as for a
meeting; none is the whole Team), `people` (optional: named people inside
the scope, at most 200; the task is then for them alone), `moduleId` (optional:
the [course module](#learning) it belongs to). A new task needs
`title`, `dueAt` and `submissionType`. Its **Season** is the one its due
falls in (else the one active Season, else none), set again when the due
moves. `status` is `draft` or `published`; `archivedAt` marks an archived
one.

- A **draft** changes any field (`PATCH`). Published, only `title`,
  `description`, `dueAt`, `closeAt` and `moduleId` change; the type, score, Leaders,
  scope and people are `409 task_not_editable`. An archived task does not
  change.
- **Publish** (`POST …/publish`): a draft whose due is ahead
  (`409 task_due_passed`; `409 task_not_draft` when published already).
  The people it is for now are read fresh from Keycloak and each gets an
  assignment: the named people still in the scope, else everyone of the
  scope (its Leader groups too only with `leadersIncluded`).
- **The scope moves on**: until the task's due, the job (every 15 minutes)
  and the person's own first read open an assignment for who joins the
  scope; who leaves keeps theirs, `outOfScope: true` (not counted, but they
  may still submit while they read the workspace). Past the task's due
  nobody new is added.
- **Archive** (`POST …/archive`, `/restore`): kept (and in reports), out of
  the list unless `?archived=true`, read by its readers; no submission,
  review, extension or comment (`409 task_not_open`). `409 task_archived` /
  `task_not_archived` when it already is / is not.

**Assignment.** Stored `status`: `assigned`, `submitted`, `returned`
(Düzeltme istendi), `accepted`, `excused` (Muaf). What the panel shows is
`state`, computed at each answer:

| `state` | When |
|---|---|
| `assigned` (Atandı) | no submission, the person's due ahead |
| `missing` (Eksik) | no submission, the person's due passed |
| `submitted` (Teslim edildi) | the last version came by the person's due |
| `late` (Geç) | the last version came after it (`late: true`, frozen at the submission) |
| `returned` (Düzeltme istendi) | reviewed back; a new version is awaited |
| `accepted` (Kabul edildi) | reviewed and accepted (`late` still says how it came) |
| `excused` (Muaf) | the person is excused |

The person's **due** (`dueAt` in the assignment) is the later of the
task's due and their own extension: a task's due moved later leaves
nobody behind. `extendedDueAt` is that extension only while it is after
the task's due (it is then `dueAt`); `null` without one, and `null` once
the task's due is moved to it or past it. Their **close** (`closeAt`) is
the task's close, moved to their due when that is later: past it they
cannot submit (`409 submission_closed`); a task without a close takes
late submissions, marked late. No points are deducted. An extension only moves
a due forward: one person's is ahead and not before the task's due, the
one for everyone after the task's due (`400` otherwise), and it leaves a
person whose own due is later as they are.

**Submission** (`POST …/tasks/{id}/submission`, the person themselves,
`201` with their assignment): each one is a new **version**; none is
deleted (but by retention and account erasure). Its content is the task's
kind:

| `submissionType` | Body |
|---|---|
| `file` | `{"files": [mediaId, …], "text"?}`: 1–10 files |
| `link` | `{"links": ["https://…", …], "text"?}`: 1–5 http(s) links of at most 500 characters (GitHub, Kaggle, Colab) |
| `text` | `{"text": "…"}`: at most 10 000 characters |
| `none` | `{}` or `{"text"?}`: "Tamamladım" |

`text` beside a file, a link or "Tamamladım" is a note. Another kind's
content is `400`. An excused person (`409 assignment_excused`) and an
accepted submission (`409 assignment_accepted`) take no new version; a
person without an assignment (one who joined after the due, or is no
named person) is `403 not_assigned`; one no longer in the task's scope
now (read from Keycloak; one's own work only inside
the scope, [ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md)) is `403 not_in_scope`, their assignment kept; a draft or an
archived task `409 task_not_open`. The caller's own assignment (`mine` in
a task, `tasks[].assignment` in İşlerim, the detail) carries `canSubmit`
and, when false, `submitRefusal`: the code a submission would answer now
(`task_not_open`, `assignment_excused`, `assignment_accepted`,
`submission_closed`, `not_in_scope`). Other people's assignments carry
neither.

**Files.** A file is uploaded first, as any Media, with
`POST /v1/media` (multipart `purpose=team_submission`, `file`): private,
encrypted, malware-scanned, 50 MiB at most, PDF, JPEG, PNG, DOCX or ZIP (a
ZIP is one whose directory reads; a notebook, `.ipynb`, goes inside a ZIP,
a bare one is `415 media_type_not_allowed`); any person may upload while a
workspace is open (`403 purpose_forbidden` with `TEAM_WORKSPACE=off` and
for a service account). The answer's `id` goes into `files`. Until a
submission links it, the upload waits 24 hours (removing a wrong file
before submitting is leaving it out). The submission takes only a
`team_submission` Media **the caller uploaded** that is linked to nothing
but this same assignment's earlier versions (a second version may keep a
file): another person's file, one already sent for another task, or no
such Media is the same `422 file_invalid`, which tells nothing of
another's Media. A file shows `scan`: `pending` while the scan runs,
`clean`, or `rejected` (the file is gone).

**Read link** (`POST …/assignments/{userId}/files/{mediaId}/link`, `201
{"url", "expiresAt"}`): for the person, their reviewers and Privileged
readers; only for a file of that person's own versions (`404` otherwise),
and only once clean (`409 media_scanning` with `retryAfterSeconds`,
`410 media_rejected`). The link opens the file for five minutes without a
token; every link and every open is in the access log
(`media_read_links`, `media_read_link_opens`), as the other private Media's.

**Review** (`POST …/assignments/{userId}/review`
`{"version", "decision": "accept" | "return", "comment"?, "score"?, "dueAt"?}`):
by a reviewer (below); an assignment with a submission (`409
not_submitted` otherwise). `version` is the version the reviewer opened
(required): when a newer one came meanwhile the review is
`409 submission_changed` (open it again). `score` only when the task has a
`maxScore`, 0 to it (`400` otherwise); a comment of at most 2 000
characters; `dueAt` only with `return`: the person's own new due in the
same step, as an extension (ahead, not before the task's due; the panel
offers it when the person's close has passed). It sets the status and
score (`null` clears the score) and writes the review into the
conversation (`decision`, `score`). A returned person submits again; a
review may be given again.

**One person's due** (`PATCH …/assignments/{userId}`
`{"dueAt": "…" | null, "excused": true | false}`, a reviewer): an
extension (`null` takes it back; ahead and not before the task's due,
`400` otherwise) and/or the excuse. An excuse clears the score and the
review (`reviewedBy`, `reviewedAt`); taking it back leaves `submitted`
when they have a version, else `assigned` (the earlier review is not
restored). **Everyone at once** (`POST …/extensions` `{"dueAt"}`, the
task's managers, a due ahead and after the task's): every assignment
still `assigned` and in the scope whose due is earlier gets that due; the
answer is
`{"updated": n, "dueAt"}` (AIR LAB's "reassign", without a copy of the
task).

**Conversation** (`GET|POST …/assignments/{userId}/comments`, `{"body"}`
of 1–2 000 characters): the person and their reviewers write and read;
Privileged readers read. Entries are oldest first, each with `authorId`,
names (`erased: true`, "Silinmiş kullanıcı", for an erased author),
`body`, `decision` and `score` (a review's), `createdAt`.

**Who** (the task's scope decides as a meeting's, [Who](#who)):

| Who | Reads the task | Its table (`GET …/assignments`) | Reviews, extends, excuses | Manages (edit, publish, archive, `extensions`) | Own work |
|---|---|---|---|---|---|
| the scope's manager (a Leader of every scope Group, ADMIN, YK) | drafts too | everyone | everyone but themselves | yes | yes, if assigned |
| a Sub-team's Leader who does not manage the whole scope | published, when the task is for one of the people of the Sub-teams they lead inside the scope (a named task: one of those named) | those people | those people | no | yes, if assigned |
| a member of the scope | published (a named task: when named) | no (`403`); `mine` only | no | no | yes |
| DK, `global:read` | drafts too | everyone (`canReview: false`) | no (`403`) | no (`403`) | in their own Team |
| anyone else, a service account | no | no | no | no | no |

A task the caller does not read is `404`; one person's assignment, their
conversation and their files are `404` for anyone but the person, their
reviewers and Privileged readers. A member never sees another member's
assignment, version, file or conversation, nor the named people (`people`
is `[]` for them); everyone who reads a task reads its `counts`.

**İşlerim**: `GET /v1/users/me/work` answers `tasks`, the person's open
assignments (`assigned`, `submitted`, `returned`) of published tasks due
from 30 days ago on, by the person's own due, each with `canSubmit` (and
`submitRefusal`).

**Account erasure under way** (from `anonymize_core` until the identity is
deleted in Keycloak the person is still in their Groups): nobody whose
erasure was asked for, or who is anonymized, gets an assignment (publish,
the job, a read) or an attendance row (the close, a check-in, a manager's
mark: `409 not_expected`).

**Errors** (RFC 9457 problems with `code`):

| Status | `code` | When |
|---|---|---|
| 400 | `workspace_invalid` | a field breaks its rule, another kind's content, a score without a maximum or above it: `field` names it; without `field`, a change of an assignment that changes nothing |
| 400 | `invalid_body`, `invalid_query` | an unknown field or a body that is no object; a filter (`param`) with a value the route does not take |
| 400 | `scope_invalid` | as for a meeting |
| 400 | `people_invalid` | a named person not in the scope now, or more than 200 |
| 403 | — | the caller reads it but may not do this (a member managing, DK writing) |
| 403 | `not_assigned` | a submission without an assignment |
| 404 | — | no such task or assignment, or one the caller does not read |
| 409 | `task_not_draft`, `task_due_passed` | publish |
| 409 | `task_not_editable` | a published task's draft-only field, or an archived task's |
| 409 | `task_archived`, `task_not_archived` | archive, restore |
| 409 | `task_not_open` | a draft or an archived task's submission, review, extension, comment |
| 409 | `submission_closed` | past the person's close |
| 409 | `assignment_excused`, `assignment_accepted` | a new version of an excused person, after acceptance |
| 409 | `not_submitted` | a review without a submission |
| 409 | `submission_changed` | a review of a version that is no longer the last |
| 403 | `not_in_scope` | a submission of a person no longer in the task's scope |
| 422 | `file_invalid` | a file not the caller's own for this task |
| 409, 410 | `media_scanning`, `media_rejected` | a read link before the scan found the file clean |
| 503 | `directory_unavailable` | Keycloak could not be read |

### Task notifications

`TEAM_TASK_NOTIFICATION=off|on`, `off` when unset; any other value stops
startup. On, and only while `TEAM_WORKSPACE` is on or pilot, core tells
through SkyNotify (`POST /v1/notifications`, inbox and e-mail):

| Type | Who | When |
|---|---|---|
| `team.task.assigned` | the person an assignment was opened for | the task is published, or they joined its scope before its due (the job, or their own first read) |
| `team.task.returned` | the submission's owner | a review returns it |
| `team.task.reviewed` | the submission's owner | a review accepts it |

- **One each.** Every assignment has its own row in
  [`mail_outbox`](mail-outbox.md), written in the transaction that opens
  or reviews it. A draft tells nobody. Whoever publishes a task for
  themself too is told nothing; nobody reviews their own submission. A
  Leader is told only when the task is for them.
- **Two minutes later, as it stands then.** An assignment is told while
  the person may still hand it in and has not: a task archived, a person
  excused, out of the scope or past their close meanwhile is told to
  nobody. A review is told as the assignment says when it is sent: a new
  review takes the place of the one waiting, and nothing goes once the
  person sent a newer version, was excused, left the Team, or, returned,
  the task was archived. A closed workspace and an account being erased or
  erased get nothing. What was skipped is not told later (an archived task
  restored, an excuse taken back). A Team moved or renamed meanwhile is no
  person who left: "not in the Team" is read from Keycloak once more before
  the row is settled. Keycloak or SkyNotify not answering, or a Group tree
  changing while it is read, is tried again.
- **E-mail** follows the person's choice for the Team,
  `team:<groupId>:calisma`, on until turned off
  ([communication-preferences.md](communication-preferences.md#team-work)).
  The inbox has no switch.
- **What goes**: `TeamName` (the Team's Turkish name, else its code),
  `TeamId`, `TaskTitle`, `TeamTaskId` and `DueAt` (the person's own due,
  `31.12.2026 23:59` in Istanbul), all five always; `source`
  `{"kind": "team_task", "ref": <task id>}`; the person by `sub` alone. No
  score, comment or reviewer's name. The template makes the link to the
  panel's task page from the two ids.

Turn it on once SkyNotify has the three types. Assignments and reviews from
before are not told. Off again, nothing is queued and what still waits is
settled `skipped`. An image from before this feature leaves the waiting rows
alone; they go once a newer one runs.

### Task requests

```
POST /v1/workspaces/7d1c…/tasks
{"title": "Hafta 3 ödevi", "description": "CNN eğitimi; notebook ZIP içinde.", "dueAt": "2026-12-08T20:59:00Z",
 "closeAt": "2026-12-10T20:59:00Z", "submissionType": "file", "maxScore": 10, "scope": ["1a2b…"]}
→ 201 {"id": "…", "teamId": "7d1c…", "seasonId": "…", "title": "Hafta 3 ödevi", "description": "…",
       "dueAt": "2026-12-08T20:59:00Z", "closeAt": "2026-12-10T20:59:00Z", "submissionType": "file", "maxScore": 10,
       "leadersIncluded": false, "status": "draft", "publishedAt": null, "scope": ["1a2b…"], "people": [],
       "createdBy": "…", "createdAt": "…", "updatedAt": "…",
       "can": {"manage": true, "review": true, "self": false, "readAssignments": true},
       "counts": {"assigned": 0, "missing": 0, "submitted": 0, "late": 0, "returned": 0, "accepted": 0, "excused": 0, "outOfScope": 0, "total": 0},
       "mine": null}

POST /v1/workspaces/7d1c…/tasks/{id}/publish
→ 200 {…the task…, "status": "published", "publishedAt": "…", "counts": {…, "assigned": 12, "total": 12}}

GET /v1/workspaces/7d1c…/tasks?status=published&scope=1a2b…&season=…&archived=true
→ 200 [{…a task as above…, "mine": {…the caller's assignment, as below…} | null}]
```

`can.manage`: edits, publishes, archives, extends everyone; `can.review`:
reviews somebody; `can.readAssignments`: reads the table; `can.self`: has an
assignment. `counts` count the assignments by `state` (out-of-scope ones
only in `outOfScope`; `total` the rest).

```
POST /v1/media   (multipart: purpose=team_submission, file=@odev.zip)
→ 201 {"id": "9c3e…", "purpose": "team_submission", "status": "scanning", …}

POST /v1/workspaces/7d1c…/tasks/{id}/submission
{"files": ["9c3e…"], "text": "Notebook ZIP içinde"}
→ 201 {"id": "…", "taskId": "…", "userId": "…", "firstName": "Ayşe", "lastName": "Y", "erased": false,
       "status": "submitted", "state": "submitted", "dueAt": "2026-12-08T20:59:00Z", "extendedDueAt": null,
       "closeAt": "2026-12-10T20:59:00Z", "outOfScope": false, "submittedAt": "…", "late": false, "versions": 1,
       "score": null, "reviewedBy": null, "reviewedAt": null, "createdAt": "…", "updatedAt": "…", "canReview": false,
       "submissions": [{"id": "…", "version": 1, "kind": "file", "late": false, "submittedAt": "…", "contentRemoved": false,
                        "text": "Notebook ZIP içinde", "links": [],
                        "files": [{"mediaId": "9c3e…", "name": "odev.zip", "type": "application/zip", "size": 48213, "scan": "pending"}]}],
       "canSubmit": true,
       "can": {"submit": true, "review": false, "comment": true}}
```

`GET …/tasks/{id}/assignments` answers the lines (an assignment with
`firstName`, `lastName`, `erased`, `canReview`; no `submissions`), by name;
`GET …/assignments/{userId}` one person's with every version, newest
first, as above.

```
POST /v1/workspaces/7d1c…/tasks/{id}/assignments/{userId}/review
{"version": 1, "decision": "return", "comment": "Kayıp eğrisini de ekle", "score": null, "dueAt": "2026-12-12T20:59:00Z"}
→ 200 {…the assignment…, "status": "returned", "state": "returned", "reviewedBy": "…", "reviewedAt": "…"}

PATCH /v1/workspaces/7d1c…/tasks/{id}/assignments/{userId}
{"dueAt": "2026-12-12T20:59:00Z"}          (or {"excused": true}, {"dueAt": null})
→ 200 {…the assignment…, "extendedDueAt": "2026-12-12T20:59:00Z", "dueAt": "2026-12-12T20:59:00Z", "closeAt": "2026-12-12T20:59:00Z"}

POST /v1/workspaces/7d1c…/tasks/{id}/extensions
{"dueAt": "2026-12-12T20:59:00Z"}
→ 200 {"updated": 3, "dueAt": "2026-12-12T20:59:00Z"}

POST /v1/workspaces/7d1c…/tasks/{id}/assignments/{userId}/comments
{"body": "Eğriyi ekledim"}
→ 201 {"id": "…", "authorId": "…", "firstName": "Ayşe", "lastName": "Y", "erased": false, "body": "Eğriyi ekledim",
       "decision": null, "score": null, "createdAt": "…"}

POST /v1/workspaces/7d1c…/tasks/{id}/assignments/{userId}/files/9c3e…/link
→ 201 {"url": "https://api…/v1/media/9c3e…/content?token=…", "expiresAt": "…"}
→ 409 {"code": "media_scanning", "retryAfterSeconds": …, …}

GET /v1/users/me/work
→ {…, "tasks": [{"id": "…", "title": "Hafta 3 ödevi", "dueAt": "…", "closeAt": "…", "submissionType": "file",
                 "maxScore": 10, "team": {"id": "7d1c…", "code": "AIRLAB", …},
                 "assignment": {…the caller's assignment, without names and submissions…}}]}
```

## Learning

A Team's **courses**, each a path of ordered **modules** ("Hafta 3: CNN"),
and who completed which module (AIR LAB's "eğitim takibi"). Code:
`internal/workspace/learning.go`, `courses.go`, `postgres_learning.go`;
routes in `internal/handlers/workspace_learning.go`.

**Course.** `title` (1–120), `summary` (Markdown, ≤ 5000), `scope` as a
meeting's. At most 100 that are not archived. **Module.** `title`,
`summary`, `startsOn` (a day the Team plans it for, or `null`; it locks
nothing), `position` (1 the first; past the end is the end; the others move
aside) and `completion`. At most 100 in a course. Every write answers the
whole course again.

**Who.** The managers of a course's scope write it and its modules; the
people of the scope and the Privileged readers read it; to anyone else it is
404. An archived course or module is its managers' and the Privileged
readers' to see (`archived=true`) and changes only by `"archived": false`.

**Completion.**

- `manual`: the person says it themself ("Tamamladım", `PUT
  …/modules/{id}/progress`; `DELETE` takes it back). Only for themself, and
  only in the course's scope (`403 not_in_scope`); nobody marks it for
  another.
- `task`: the module completes once a task linked to it (`moduleId`) is
  **accepted** for the person. With more tasks linked, one is enough. When
  that acceptance goes (the task is returned after all, the person excused,
  the task linked elsewhere) and no other accepted task holds it, the
  completion goes with it, whichever way the module completes by then. The
  person's own mark is `409 module_by_task`.

Changing how a module completes, moving or archiving it takes no completion
back; turned to `task`, it also completes for who was accepted before.

A `PATCH` of a course, a module or a resource writes the fields it has over
the record as it is at that moment: what somebody else changed meanwhile
stays, and a change of its scope or archive is decided on again.

`mine` on a module is the caller's own completion (`completedAt`, `source`
`manual` or `task`), `completed` on the course how many of its modules they
completed. Nobody sees another member's but the managers:
`GET …/courses/{id}/progress` is the member × module matrix (`modules` the
columns with `completed`, `total`, `rate` and `others`; `people` the rows).
`total` counts the scope's members now, without its Leader groups;
`others` the Leaders, those who left and the rows that name nobody any
more. A Sub-team's Leader reads it with `scope` for their own people.

```
POST /v1/workspaces/7d1c…/courses
{"title": "Derin öğrenme", "summary": "On hafta, haftada bir modül", "scope": []}
→ 201 {"id": "c0a1…", "title": "Derin öğrenme", "completed": 0, "modules": [], "can": {"manage": true, "complete": true}, …}

POST /v1/workspaces/7d1c…/courses/c0a1…/modules
{"title": "Hafta 3: CNN", "startsOn": "2026-12-07", "completion": "task"}
→ 201 {"id": "c0a1…", …, "modules": [{"id": "d3f2…", "position": 1, "title": "Hafta 3: CNN", "summary": "", "startsOn": "2026-12-07",
       "completion": "task", "mine": null, …}]}
```

| Status | `code` | Extension | When |
|---|---|---|---|
| 400 | `field_required`, `field_invalid`, `field_too_long` | `field` (`max`) | a value outside its rule |
| 400 | `scope_invalid` | | a Group that is not the Team's; a matrix's `scope` the course is not for |
| 400 | `module_invalid` | `field` | a task's or a resource's `moduleId` that is no module the caller reads, or an archived one |
| 403 | `not_in_scope` | | a completion by somebody not in the course's scope |
| 409 | `course_archived`, `module_archived` | | |
| 409 | `module_by_task` | | an own mark on a module that completes by task, or taking back what a task gave |
| 409 | `too_many_courses`, `too_many_modules` | `max` | a 101st |

## Resources

The Team's library: `link` (`url`, http(s), ≤ 500), `file` (one private
Media) and `note` (Markdown, ≤ 10 000), each with a `title`, up to 10
`tags` (≤ 30 characters each), a `scope` and, if wanted, the `moduleId` it
belongs to. Code: `internal/workspace/resources.go`,
`postgres_learning.go`.

**Who.** The people of its scope read a resource, and the Privileged
readers. The managers of the scope add and change every one of it. A member
adds too while the Team's `memberResources` is on (the default), to the
whole Team or to Sub-teams they are in, and changes and archives their own;
they bring back what they archived themself, while one a manager archived is
the managers' alone to see and bring back. Off, that is
`403 resources_closed`, and what they added stays. A member adds at most
100, a Team keeps at most 500, archived ones aside; bringing one back counts
as adding it.

**Files.** Uploaded first with `POST /v1/media` (`purpose=team_resource`):
private, malware-scanned, 50 MiB at most, PDF, JPEG, PNG, DOCX, PPTX or ZIP.
The resource takes one the **caller uploaded** that is linked to nothing yet
(else `422 file_invalid`), and keeps its kind and its file: another file is
another resource. `POST …/resources/{id}/link` gives whoever reads the
resource a five-minute read link, written to the read link log
(`409 media_scanning` until the scan is over).

**Finding.** `q` looks in the title, address, note and tags, the case and
the Turkish letters aside; `tag`, `module` and `kind` narrow; the newest
first. The list has a note's beginning (`excerpt`, 300 characters), the
resource itself the whole `note`.

```
POST /v1/workspaces/7d1c…/resources
{"kind": "file", "title": "CNN sunumu", "mediaId": "9c3e…", "tags": ["cnn"], "moduleId": "d3f2…"}
→ 201 {"id": "…", "kind": "file", "title": "CNN sunumu", "url": "", "note": null, "excerpt": "",
       "file": {"mediaId": "9c3e…", "name": "cnn.pptx", "type": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
                "size": 482113, "scan": "pending"}, "fileRemoved": false, "tags": ["cnn"], "moduleId": "d3f2…", "seasonId": "…", "scope": [],
       "addedBy": {"userId": "…", "firstName": "Ayşe", …}, "can": {"edit": true}, …}
```

| Status | `code` | Extension | When |
|---|---|---|---|
| 400 | `field_required`, `field_invalid`, `field_too_long` | `field` (`max`) | a value outside its rule; `kind` or `mediaId` in a change |
| 400 | `scope_invalid`, `module_invalid` | | as above |
| 400 | `invalid_query` | `param` | the list's `q` (over 100 characters, or no valid text), `tag` (no valid text), `kind` or `module` |
| 403 | `resources_closed` | | the Team keeps its library to its managers |
| 409 | `resource_archived` | | a change of an archived one |
| 409 | `too_many_resources`, `too_many_own_resources` | `max` | |
| 422 | `file_invalid` | | a file that is not the caller's own `team_resource` upload, or is linked already |

## Polls

A Team's poll asks one of three things: an opinion on each idea of a board
(`ideas`: support, neutral or against), or a choice of one (`single`) or of
several options (`multi`).

- **Who.** The scope's managers open, change, close and archive it; everyone
  who reads the scope reads it; only the people in the scope vote, each for
  themself (`403 not_in_scope` to a manager or a Privileged person who is
  not in it). Ideas are added by its managers and, while `membersMayAdd`
  (true on a board, false on a choice unless given), by the people of the
  scope, ten each at most (`409 too_many_own_options`; the managers are not
  bound by it); who proposed one is shown.
- **Votes are secret.** No answer, to anybody, says who voted or how: the
  counts, how many people voted (`voters`) and one's own vote (`mine`) are
  all there is. The option is in the body of a vote, never in its address,
  which request logs keep; no log line or audit row names a voter. With few
  voters the counts themselves may tell: that is not hidden.
- **Voting.** `PUT …/vote` with `optionId` and `value`: 1, 0 or −1 on an
  idea, 1 on a choice; `null` takes it back. While the poll is open the last
  vote counts; on a single choice a new one takes the place of the one
  before, two sent at once included.
- **Order.** An idea's `score` is its support, neutral and against counts
  times the poll's `weights` (10, 2 and −5 unless changed; one left out of a
  write stays as it is); the higher score
  first, on a tie the more supported, then the older. The counts are always
  beside the score. A choice's score is its count.
- **When the results show.** `live`: at once. `after_close`: until the close
  only `voters`, to its managers too (`resultsVisible` false, `result`
  null). It cannot change once somebody voted.
- **The close.** By hand, with what was decided (`outcome`, Markdown), or at
  `closesAt` (within 366 days; votes stop at once, the job writes the close
  within 15 minutes). The job does this with `TEAM_WORKSPACE=off` too: every
  poll has its date, so none stays open and no vote is kept without an end.
  It is final. The counts are written then, and the votes go 30 days later:
  `mine` is null from there. `outcome` can still be written.
- **To a task.** Once closed, a manager makes an option a **draft** task of
  the poll's scope (`to-task`, with its due): title, description and link
  taken from it, submitted with "Tamamladım". An option has one such task
  that is not archived. Its `taskId` is the managers' and Privileged
  readers' to see, and null once the task is archived: another can be made
  then.
- **Removing.** A manager takes an option out of an open poll, its votes with
  it. An archived poll takes nothing until restored.

Core does not strip HTML from a poll's texts: a client draws them as plain
text (the panel's `TaskText`).

**İşlerim** answers `polls`: the open polls the person may vote in, the
first to close first, and whether they voted.

```
POST /v1/workspaces/7d1c…/polls
{"title": "Sıradaki proje", "kind": "ideas", "closesAt": "2026-12-08T18:00:00Z", "options": [{"title": "Drone"}]}

PUT /v1/workspaces/7d1c…/polls/{id}/vote
{"optionId": "…", "value": 1}
→ 200 {"id": "…", "title": "Sıradaki proje", "kind": "ideas", "status": "open", "closesAt": "…", "closedAt": null,
   "weights": {"support": 10, "neutral": 2, "against": -5}, "membersMayAdd": true, "resultVisibility": "live", "outcome": "",
   "voters": 12, "resultsVisible": true,
   "options": [{"id": "…", "title": "Drone", "description": "", "link": "", "proposedBy": {"userId": "…", "firstName": "Ayşe", …},
                "mine": 1, "result": {"support": 8, "neutral": 3, "against": 1, "score": 81}, "taskId": null}],
   "can": {"manage": false, "vote": true, "addOption": true}, …}
```

**Errors** (RFC 9457 problems with `code`):

| Status | `code` | Extension | When |
|---|---|---|---|
| 400 | `invalid_body` | | the body is not the route's JSON, or has an unknown field |
| 400 | `field_required` | `field` | a poll without `title`, `kind` or `closesAt`; an option without `title`; a vote without `optionId` or `value`; a task without `dueAt` |
| 400 | `field_invalid` | `field` | a value outside its rule; `kind`, `scope` or `options` in a change; `outcome` with another field |
| 400 | `field_too_long` | `field`, `max` | a text is too long |
| 400 | `too_few_options`, `too_many_options` | `field`, `min` or `max` | a choice its members cannot add to with fewer than two options; more than 100 |
| 400 | `scope_invalid` | | a Group that is not the Team's |
| 400 | `invalid_query` | `param` | the list's `status`, `season` or `scope` |
| 403 | `not_in_scope` | | a vote by somebody not in the poll's scope |
| 403 | `options_closed` | | a member's option while the poll takes none |
| 404 | `option_unknown` | | a vote on, or a task from, an option the poll does not have |
| 409 | `poll_closed`, `poll_not_closed` | | a vote, an option or a setting after the close; an outcome alone or a task before it |
| 409 | `poll_archived`, `poll_not_archived` | | |
| 409 | `poll_has_votes` | | another `resultVisibility` after a vote |
| 409 | `too_many_options` | `max` | a 101st option |
| 409 | `too_many_own_options` | `max` | a member's 11th option |
| 409 | `option_has_task` | `taskId` | the option has a task that is not archived |
| 409 | `task_due_passed` | | the task's due is not ahead |

## Notices

A short text a Leader leaves for the people of a scope ("bu hafta toplantı
Zoom'da"): no approval, no title, and read only in the workspace; no public
page, site or feed shows one. Code: `internal/workspace/notices.go`.

**Switch.** `TEAM_NOTICES=off|on`, `off` when unset; any other value stops
startup. `on` takes effect in the open workspaces only (`TEAM_WORKSPACE`
`pilot` or `on`). Off, the four routes are `404 workspace_not_found`,
"İşlerim" answers `notices: []` and the capabilities'
`features.teamNotices` is `false`, which is how the panel knows whether to
offer them. Turn it on once the panel shows them; back with `off`, the
notices stay.

**Who.** The people of its scope read a notice, and the Privileged readers.
The managers of the scope write, change and archive one: the Team's Leaders,
ADMIN and YK every one, a Sub-team's Leader their Sub-team's. A new scope is
managed too.

**The text.** `body`, 1 to 1 000 characters, Markdown the client sanitizes.
Everyone in the scope reads it, so it says nothing about anyone's health:
the panel's field says "Sağlık bilgisi yazma". core writes it to no log and
no audit row, and no notification carries it.

**Pinned.** `pinnedUntil` keeps it on top until then (ahead, a year at
most); `null` takes the pin off, and past it the notice is as the others.
`pinned` says whether it is now. The list has the pinned ones first, then
the newest, 100 at most; a Team keeps at most 500, archived ones aside.

**Archive.** `DELETE` archives (repeated: 204 still), `PATCH` with
`archived: false` brings it back and is the only change an archived one
takes. `?archived=true` lists the archived ones alone, to their managers and
the Privileged readers. A year after its archive a notice is deleted.

`author` is `null` once the writer's account is being erased or is erased
("Silinmiş kullanıcı"). Sending the same words by e-mail is Notify's mail to
the Team, with its own approval: the panel links to it, core sends nothing.

```
POST /v1/workspaces/7d1c…/notices
{"body": "Bu hafta toplantı **Zoom**'da.", "pinnedUntil": "2026-12-08T21:00:00Z", "scope": []}
→ 201 {"id": "…", "teamId": "7d1c…", "body": "Bu hafta toplantı **Zoom**'da.", "pinnedUntil": "2026-12-08T21:00:00Z", "pinned": true,
       "scope": [], "author": {"userId": "…", "firstName": "Ayşe", "lastName": "Kaya"}, "createdAt": "…", "updatedAt": "…", "can": {"edit": true}}
```

| Status | `code` | Extension | When |
|---|---|---|---|
| 400 | `field_required`, `field_too_long` | `field` (`max`) | no `body`, or one over 1 000 characters |
| 400 | `field_invalid` | `field` | `pinnedUntil` past or over a year ahead; `archived` on a new one |
| 400 | `scope_invalid`, `invalid_body` | | as above |
| 400 | `invalid_query` | `param` | `archived` is not `true` or `false` |
| 403 | `workspace_forbidden` | | the caller does not manage the scope, or does not read the workspace |
| 404 | `workspace_not_found` | | no notice the caller reads, no open workspace, or notices are off |
| 409 | `notice_archived` | | a change of an archived one |
| 409 | `too_many_notices` | `max` | |

## Report

`GET /v1/workspaces/{groupId}/report` counts a Team's meetings and tasks
over a period, for the whole Team or for one Sub-team (`scope`). Nothing is
stored: it is counted when it is read (`internal/workspace/report.go`).

**Who.** The managers of the scope and the Privileged readers. A Sub-team's
Leader reads their Sub-team's, with `scope`; the whole Team's is 403 to
them, as it is to a member. A person reads their own card
(`GET …/members/{userId}/progress`); the whole Team's managers and
Privileged readers read everybody's; a Sub-team's Leader reads that of the
people who are in their Sub-team now, with only the records that reach it.
Any other card is 404, as is that of someone who was never in the Team or
whose account is being erased or erased.

**Period.** `season` (an id), `from` (inclusive) and `to` (exclusive), by a
meeting's start and a task's due; `season` with `from` or `to` means both;
none is the Season of now. When no Season holds today, `period.noSeason` is
`true` and no meeting and no task is counted (the files then have none
either): give a `season`, `from` or `to`. An archived Season is read by its
id as any other. `period.asOf` is now, or the period's end once it
is over (a Season's is Istanbul's midnight after its last day): the "last four weeks" are the 28 days before it.

**What counts.** The closed meetings that are not archived, and the
published tasks, archived ones too (an archived task was still done).
A Sub-team's report counts its people of now at every meeting and task that
reaches them, the whole Team's too; of the records that are for that
Sub-team alone it also counts those who left it and the anonymous rows, so
nobody of another Sub-team shows in it.

| Field | Is |
|---|---|
| `members.total`, `members.active` | the scope's people now (its Leaders too), and those of them who, in the 28 days before now, came to a meeting of the Team (Present or Late), submitted a task of it or marked a module of it completed. A vote does not count, neither in a person's `active` nor in the total: the report would tell who voted |
| `attendance` | the four statuses and `rate` = (Present + Late) / (Present + Late + Absent), `null` with nothing to divide by; `recent` the last four weeks, `previous` the four before, `change` the difference of their rates (`null` when either has none); `weeks` one entry per week from the first meeting's to the last's (`week` its Monday, Istanbul), `rate` `null` in a week without a meeting |
| `tasks` | the assignments: `onTime` and `late` (submitted, by the last version), `missing` (none by the person's due), `pending` (none yet), `excused`, `outOfScope` (the person left the task's scope; counted nowhere else); `rate` = onTime / (onTime + late + missing); `open` the tasks still waiting (not archived, due ahead); `items` each task's |
| `learning` | the modules that are not archived and have begun by `asOf` (a planned day that came, or none): `completed` of `total` expected completions, the members of the course's scope without its Leaders; `modules` each one's. It is how the paths stand, whichever `season`, `from` or `to` was asked |
| `meetings` | each meeting's counts, by start: the columns of the member × meeting matrix |
| `people` | its rows: each person's counts, `meetings` (their status by meeting id; none where they were not expected) and `tasks`. `former: true` (who has a record but is no longer in the scope) come last. An erased person has no row; their records count above |
| `alerts` | the Team's [alerts](#alerts) of now, whatever period is asked for; `null` in a Sub-team's report |
| `clubAverage` | what the whole Team is compared with: `attendance` and `onTime`, the club's rates of the Season over every open Team ([club overview](#club-overview)), in whole percents (0.71). It names no Team and does not say how many it counts. A rate is `null` unless at least five Teams have a record for it: a Leader knows their own Team's numbers, and from few Teams would work out another's. The whole field is `null` without either rate, in a Sub-team's report, when the other Teams could not be read (the report itself does not fail for them), and with `from` or `to`: the difference of two narrow averages would tell of the few Teams that met in between |
| `people[].attention` | why a member needs their Leader: `absent_in_a_row` (Absent at their last three meetings or more; any other status, Excused too, ends the run) and `missing_tasks` (two or more missing among the tasks due in the last four weeks), each with its `count`; `[]` for none and for a former member. The person's own card does not carry it |

```
GET /v1/workspaces/7d1c…/report?scope=1a2b…
→ {"team": {"id": "7d1c…", "code": "AIRLAB", …}, "scope": {"id": "1a2b…", "code": "CV", …},
   "period": {"seasonId": "…", "from": null, "to": null, "asOf": "2026-12-01T09:00:00Z", "noSeason": false},
   "members": {"total": 12, "active": 9, "activeSince": "2026-11-03T09:00:00Z"},
   "attendance": {"present": 41, "late": 6, "excused": 3, "absent": 9, "rate": 0.839,
                  "recent": {…}, "previous": {…}, "change": -0.05,
                  "weeks": [{"week": "2026-11-23", "meetings": 1, "present": 9, "late": 1, "excused": 0, "absent": 2, "rate": 0.833}]},
   "tasks": {"onTime": 20, "late": 3, "missing": 5, "pending": 8, "excused": 1, "outOfScope": 0, "rate": 0.714, "open": 2,
             "items": [{"id": "…", "title": "Hafta 3 ödevi", "dueAt": "…", "scope": [], "archived": false, "onTime": 9, …}]},
   "learning": {"completed": 31, "total": 44, "rate": 0.705, "modules": [{"id": "d3f2…", "title": "Hafta 3: CNN", "completed": 7, "total": 11, "rate": 0.636, …}]},
   "meetings": [{"id": "9f0e…", "title": "Haftalık toplantı", "startsAt": "…", "scope": [], "present": 9, …}],
   "people": [{"userId": "…", "firstName": "Ayşe", "lastName": "Y", "former": false, "active": true,
               "attendance": {"present": 5, …, "rate": 1, "recent": {…}, "previous": {…}, "change": 0},
               "meetings": {"9f0e…": "present"}, "tasks": {"onTime": 2, …}, "learning": {"completed": 3, "total": 4, "rate": 0.75}, "attention": []}],
   "alerts": null, "clubAverage": null}

GET /v1/workspaces/7d1c…/members/{userId}/progress
→ {"team": {…}, "period": {…}, "person": {"userId": "…", "firstName": "Ayşe", "lastName": "Y", "former": false, "active": true},
   "attendance": {…, "recent": {…}, "previous": {…}, "change": 0},
   "meetings": [{"id": "9f0e…", "title": "Haftalık toplantı", "startsAt": "…", "status": "present"}],
   "tasks": {"onTime": 2, …},
   "assignments": [{"taskId": "…", "title": "Hafta 3 ödevi", "maxScore": 10, "dueAt": "…", "state": "accepted", "late": false,
                    "submittedAt": "…", "score": 9, "outOfScope": false}],
   "learning": {"completed": 3, "total": 4, "rate": 0.75, "modules": [{"id": "d3f2…", "course": "Derin öğrenme", "title": "Hafta 3: CNN",
                "expected": true, "done": {"completedAt": "…", "source": "task"}, …}]}}
```

**Files.** `GET …/exports/attendance.csv`, `attendance.xlsx`, `tasks.csv`
and `tasks.xlsx`, for whoever reads the report, with the same query: the
matrix (Ad, Soyad, Üyelik, a column per meeting with Var, Geç, Mazeretli or
Yok, the totals and Devam oranı) and a row per person and task (Görev, Son
tarih, Ad, Soyad, Üyelik, Durum, Teslim zamanı, Geç, Puan, En yüksek puan).
They are written as the attendee export's files
([attendee-export.md](attendee-export.md#answer)): in memory, `no-store`, a
CSV cell a spreadsheet would read as a formula, a date or a number kept a
text. No e-mail address and no erased person is in them. Each download is a
`workspace.export` row of the Team audit record
([team-audit.md](team-audit.md)); when it cannot be opened there is no file
(`503 audit_unavailable`).

## Team status

What the Team's Leader says of the Team, every two weeks or so, beside what
core counts: `status` `on_track` (Yolunda), `at_risk` (Riskli) or
`off_track` (Yolunda değil) with a `note` of at most 2 000 characters.
`internal/workspace/status.go`.

`POST /v1/workspaces/{groupId}/status-updates` writes one in the Season of
now, for the managers of the whole Team (its Leaders, ADMIN, YK). An update
is never changed or deleted; a newer one follows it. `GET` answers them
newest first, at most 100, to the same people and to Privileged readers. A
Sub-team's Leader and a member reach neither: a note may speak of people.
`author` is `null` once the writer's account is being erased or is erased
(the panel shows "Silinmiş kullanıcı").

```
POST /v1/workspaces/7d1c…/status-updates {"status": "at_risk", "note": "Vize haftası; iki kişi ayrıldı"}
→ 201 {"id": "…", "seasonId": "…", "status": "at_risk", "note": "Vize haftası; iki kişi ayrıldı",
       "author": {"userId": "…", "firstName": "Ayşe", "lastName": "Y"}, "writtenAt": "2026-12-01T09:00:00Z"}
```

## Alerts

Six stated rules, no score and no weights, counted when they are read
(`internal/workspace/alerts.go`; the thresholds are constants there). They
speak of now, whatever period the report or the overview is of, and come in
this order:

| `code` | When | `value`, `threshold` | `since` |
|---|---|---|---|
| `no_recent_meeting` | the last meeting held (its attendance was opened; not cancelled, not archived) started 21 days ago or more, or there is none | whole days (`null` for none), 21 | that meeting's start |
| `low_attendance` | the rate of the last four weeks, as the report counts it, is under 60 % | the rate, 0.6 | `null` |
| `attendance_drop` | that rate is 15 points or more under the four weeks' before | how far it fell (0.2: twenty points), 0.15 | `null` |
| `low_on_time` | under 50 % of the assignments whose due (the person's own) fell in the last four weeks were submitted on time | the rate, 0.5 | `null` |
| `no_leader` | nobody in the Team's own Leader groups serves: each who is there has a disabled account, or a [management membership term](management-membership-terms.md) that is over; a person without a term serves | `null`, `null` | the latest end of those terms |
| `no_status` | the last status update is 30 days old or more, or there is none | whole days (`null` for none), 30 | that update |

A rate with nothing to divide by raises nothing: a Team without a closed
meeting in four weeks has `no_recent_meeting`, not a low rate.

## Club overview

`GET /v1/club/workspaces?season=&weeks=&area=` puts every open Team side by
side (`internal/workspace/club.go`). **Who.** Privileged and Privileged
readers (ADMIN, YK, DK). A Leader is 403: another Team's numbers are not
theirs; their own report has the nameless `clubAverage`.

`season` is an id (none: the Season of now, with `period.noSeason` as in the
report); `weeks` the length of the weekly series, 1 to 53, 12 unless given;
`area` an area's Group id (`400 area_invalid` when it is none). In the pilot
the overview has the pilot's Teams alone.

| Field | Is |
|---|---|
| `teams[]` | a line per Team, the ones with the most alerts first, then by name: `area`; `members` (`total`, and `active` as the report counts it); the period's `meetings`, `attendance` (with `recent`, `previous`, `change`) and `tasks`, the same numbers as the Team's own report; `attendance.weeks` the same weeks for every Team, up to the one the period closes in, a week without a meeting with a `null` `rate`: the Team × week heat map; `lastMeetingAt`, `status` (the last update, `null` for none) and `alerts`. Members, the last meeting, the status and the alerts are now's in every period |
| `club` | every open Team together, whatever `area` is: `teams` (`total`; `active`, that held a meeting in the last 21 days; `previouslyActive`, in the 21 before; `alerted`), `members` (a person of two Teams once), `meetings`, `attendance`, `tasks`. A rate is over all the rows, not the mean of the Teams' rates, so a Team of three does not weigh as one of thirty |
| `areas` | the areas with an open Team, for the filter |

```
GET /v1/club/workspaces?weeks=12
→ {"period": {"seasonId": "…", "asOf": "2026-12-01T09:00:00Z", "noSeason": false, …},
   "areas": [{"id": "…", "code": "ARGE", …}],
   "club": {"teams": {"total": 14, "active": 11, "previouslyActive": 12, "alerted": 4}, "members": {"total": 180, "active": 131},
            "meetings": 96, "attendance": {…, "rate": 0.78, "weeks": […]}, "tasks": {…}},
   "teams": [{"team": {"code": "AIRLAB", …}, "area": {"code": "ARGE", …}, "members": {"total": 12, "active": 9}, "meetings": 8,
              "attendance": {…, "weeks": [{"week": "2026-11-23", "meetings": 1, "rate": 0.5, …}]}, "tasks": {…},
              "lastMeetingAt": "2026-11-24T15:00:00Z", "status": {"status": "at_risk", …},
              "alerts": [{"code": "low_attendance", "value": 0.55, "threshold": 0.6, "since": null}]}]}
```

`GET /v1/club/workspaces.csv`, with the same query, is the same lines and
the club's as a file, with no column of people's names (a status note is as
its writer wrote it), written as the report's files are. Each download is a
`workspace.export` row of the Team audit record on `/UYELER`
(`503 audit_unavailable`: no file).

**Cost.** The database is read in a number of statements that does not grow
with the Teams (a test counts them). Keycloak gives a Team's people Group by
Group: eight Teams at a time, each answer kept a minute. The whole answer
has 15 seconds; past them, in the middle of a Keycloak read too, it is
`503 club_overview_timeout` with `Retry-After: 30`, and a Team that cannot
be read fails it (`503 directory_unavailable`) rather than going missing.

## Work notifications

What the rest of the workspace tells its people, through SkyNotify
(`POST /v1/notifications`, inbox and e-mail) beside the
[tasks' own notices](#task-notifications). Each stream has its own setting,
`off` when unset; any other value stops startup, and one that is on takes
effect only while `TEAM_WORKSPACE` is on or pilot.

| Setting | Type | Who | When |
|---|---|---|---|
| `TEAM_MEETING_NOTIFICATION` | `team.meeting.reminder` | the people the meeting expects, except who gave an [absence notice](#attendance) | an hour before it starts |
| | `team.meeting.changed` | the people the meeting expects, except who changed it | the meeting is called off, or its start or place changes, once it starts within 24 hours or its people were told of it |
| `TEAM_MINUTES_NOTIFICATION` | `team.meeting.minutes_published` | the people the meeting expected, except who published | the minutes are published; a correction tells nobody |
| `TEAM_TASK_DUE_NOTIFICATION` | `team.task.due_soon` | whoever still owes the task (`assigned` or `returned`, in its scope) | 24 hours before their own due |
| | `team.task.changed` | whoever still owes the task and whose own due moved | the task's due, their own or the bulk extension changed it |
| `TEAM_POLL_NOTIFICATION` | `team.poll.opened` | who may vote, except who opened it | the poll is opened |
| | `team.poll.closing` | everybody who may vote | 24 hours before it closes |
| `TEAM_NOTICE_NOTIFICATION` | `team.notice.posted` | the notice's scope, except who wrote it (needs `TEAM_NOTICES=on`) | a notice is written; an edit tells nobody |
| `TEAM_DIGEST_NOTIFICATION` | `team.leader.weekly_digest` | the top Team's Leaders | Monday at 09:00 in Istanbul, of the week that ended; not when every number is 0 and there is no alert |
| `TEAM_STATUS_NOTIFICATION` | `team.status.reminder` | the top Team's Leaders | the last [status update](#team-status) is 14 days old, or there is none; at most once in 14 days, from 10:00 to 18:00 in Istanbul |

- **Once.** A notice of something written is queued in its transaction, two
  minutes ahead. One due at a time is a row of `team_work_notices`, one for
  a thing and its time (the meeting's start, the poll's close, the person's
  due, the week, the day), written with its [`mail_outbox`](mail-outbox.md)
  row by a job that runs every minute: a job run twice, on two cores or
  after a stop, tells nobody twice. A start, close or due that moves is
  another time, told again at its own hour.
- **While core is replaced.** The core with a switch just turned on, or a
  Team just added to the pilot, runs beside the one it replaces, which does
  not tell it and still works the outbox. The Leaders' two go two minutes
  after they are queued, and a core that does not tell a notice due at a time
  leaves it to the other until it is ten minutes old: longer than an update
  takes ([health-and-shutdown.md](health-and-shutdown.md)). Then it settles
  it `skipped` and forgets it, so that week or day does not count as told.
- **Only what is still ahead.** The job queues a notice up to six hours
  before its time. A meeting made within the hour before it starts, a poll
  shorter than a day, and a due that was pulled in, assigned or returned
  within its last 24 hours have no reminder: the notice of the change itself
  names the time. A core away for less than six hours misses none.
- **As it stands when it goes.** Who it goes to and everything it says are
  read when it is sent, in the Team wherever it was moved: a meeting called
  off, archived or begun, a poll closed or archived, a notice archived, a
  task handed in, excused or archived is told to nobody. An account being
  erased is told nothing. Keycloak or SkyNotify not answering is tried again
  under the same key.
- **One notice a change.** While the notice that a task was assigned, or
  returned, to the person still waits, a moved due has none of its own: that
  one names the new due. A due moved twice is told once, one put back not at
  all; a return with a new due is told by `team.task.returned` alone.
- **A meeting changed.** `Change` is `cancelled`, `moved` or `restored` (on
  again, after they were told it was off). The notice says what holds when it
  goes, against what its people knew before the first change that waits:
  called off and on again within two minutes tells nobody, two changes are
  one notice. Further ahead than 24 hours nobody is told, the reminder at the
  new time being enough, unless they were told of the meeting already, by the
  reminder or by an earlier change. Who gave an absence notice is told too:
  the time may have been their reason. A title, an agenda, a length or an
  address that changes, and a meeting that had ended, tell nobody. A series'
  edit or end counts for the meetings it moves or takes away; one taken away
  that its people heard of is archived rather than deleted, and comes back as
  itself if its day is planned again.
- **Nobody learns who has not voted.** `team.poll.closing` goes to those who
  voted too: the list of who a mail went to is kept, and would be the list of
  who did not vote.
- **What goes.** `TeamName`, `TeamId` and the type's own, every one of them
  always (`""` when unknown): `MeetingTitle`, `MeetingId`, `StartsAt`, and
  in the reminder and a change `Venue` and `Online` (whether there is an
  address), in a change `Change`, `OldStartsAt` and `OldVenue` (`""` for what
  did not change; called off, `StartsAt` and `Venue` are the ones people
  knew; on again, the old ones are those the cancellation named);
  `TaskTitle`, `TeamTaskId`, `DueAt`; `PollTitle`, `PollId`, `ClosesAt`;
  nothing of a notice. The digest's `WeekStart`, `WeekEnd`, `MeetingCount`,
  `AttendanceRate` (whole percent as text, `""` without one),
  `MissingCount`, `AttentionCount` and `Alerts` (`[{"Code": …}]`) are the
  [report's](#report): the closed meetings that started in the week and
  their attendance, the assignments due in it and missing, the members who
  need attention and the [alerts](#alerts) as of now. The status reminder's
  is `LastStatusAt`. Times are Istanbul's (`31.12.2026 23:59`, a day
  `31.12.2026`). `source` is `team_meeting`, `team_task`, `team_poll`,
  `team_notice` or `team` with its id; the inbox item goes at the meeting's
  end, the due or the poll's close. No person's name, no address of a
  meeting, no text of a notice, minutes, a poll or a status update.
- **E-mail** follows the person's choice for the Team, as the
  [tasks' notices](#task-notifications) do.
- `/v1/metrics`: `skylab_team_work_notices_on{type}` (which types are on),
  `skylab_team_work_notices_last_success_timestamp_seconds` and
  `skylab_team_work_notices_last_run_failed` (the job's runs, every minute)
  and `skylab_team_work_notices_overdue` (notices more than 15 minutes late).

**Seed the types first, then turn the stream on**, once the panel page they
link to is out too. SkyNotify answers a type it does not know with `422
notification.type_unknown`, which is not a refusal for good: the notice waits
and is tried again for a day. Seeded within that day, everything that piled
up goes at once; later, it is given up. What was written before the switch is
not told; `TEAM_STATUS_NOTIFICATION` reminds every Team without a fresh
update the same day. Off again, nothing is queued and what still waits is
settled `skipped`.

## Routes

Every route needs a person's token; all answers are `no-store` JSON, errors
RFC 9457 problems (`code` where named). Keycloak that cannot be read is
`503 directory_unavailable` with `Retry-After: 30`, never a decision.

| Route | Who |
|---|---|
| `GET /v1/users/me/work` | everyone (off: 404) |
| `GET /v1/workspaces/{groupId}` | readers of the workspace |
| `GET /v1/workspaces/{groupId}/meeting-series?archived=true` | readers; each series its scope's |
| `POST /v1/workspaces/{groupId}/meeting-series` | managers of the scope given |
| `PATCH /v1/workspaces/{groupId}/meeting-series/{id}` | managers of the old and the new scope |
| `DELETE /v1/workspaces/{groupId}/meeting-series/{id}` | managers of its scope |
| `GET /v1/workspaces/{groupId}/meetings?from=&to=&status=&season=&series=&scope=&archived=` | readers; each meeting its scope's |
| `POST /v1/workspaces/{groupId}/meetings` | managers of the scope given |
| `GET /v1/workspaces/{groupId}/meetings/{id}` | readers of its scope |
| `PATCH /v1/workspaces/{groupId}/meetings/{id}` | managers of its scope (and of the new one) |
| `POST /v1/workspaces/{groupId}/meetings/{id}/cancel`, `/restore` | managers of its scope |
| `POST /v1/workspaces/check-in` | any person (their Teams, then the scope) |
| `POST /v1/workspaces/{groupId}/meetings/{id}/open`, `/close` | managers of its scope |
| `GET /v1/workspaces/{groupId}/meetings/{id}/code` | managers of its scope |
| `GET /v1/workspaces/{groupId}/meetings/{id}/attendance` | readers (rows: managers and Privileged readers) |
| `GET /v1/workspaces/{groupId}/meetings/{id}/attendance/changes` | managers and Privileged readers |
| `PUT /v1/workspaces/{groupId}/meetings/{id}/attendance/{userId}` | managers of its scope |
| `PUT`, `DELETE /v1/workspaces/{groupId}/meetings/{id}/absence-notice` | the person, in its scope |
| `GET /v1/workspaces/{groupId}/meetings/{id}/minutes` | published: readers of its scope; else its managers |
| `PUT /v1/workspaces/{groupId}/meetings/{id}/minutes`, `POST …/minutes/publish`, `POST …/minutes/action-items` | managers of its scope |
| `GET /v1/workspaces/{groupId}/minutes?q=&season=` | readers; each as its minutes |
| `GET /v1/workspaces/{groupId}/tasks?status=&season=&scope=&archived=` | readers; each task as [Tasks](#tasks) says |
| `POST /v1/workspaces/{groupId}/tasks` | managers of the scope given |
| `GET /v1/workspaces/{groupId}/tasks/{id}` | its readers |
| `PATCH /v1/workspaces/{groupId}/tasks/{id}` | managers of its scope (and of the new one) |
| `POST /v1/workspaces/{groupId}/tasks/{id}/publish`, `/archive`, `/restore`, `/extensions` | managers of its scope |
| `POST /v1/workspaces/{groupId}/tasks/{id}/submission` | the person, with an assignment |
| `GET /v1/workspaces/{groupId}/tasks/{id}/assignments` | managers, a Sub-team's Leader (their people), Privileged readers |
| `GET /v1/workspaces/{groupId}/tasks/{id}/assignments/{userId}` | the person, their reviewers, Privileged readers |
| `PATCH /v1/workspaces/{groupId}/tasks/{id}/assignments/{userId}`, `POST …/review` | their reviewers |
| `GET`, `POST /v1/workspaces/{groupId}/tasks/{id}/assignments/{userId}/comments` | the person and their reviewers (read: Privileged readers too) |
| `POST /v1/workspaces/{groupId}/tasks/{id}/assignments/{userId}/files/{mediaId}/link` | the person, their reviewers, Privileged readers |
| `GET /v1/workspaces/{groupId}/courses?archived=` | readers; each course its scope's |
| `POST /v1/workspaces/{groupId}/courses` | managers of the scope given |
| `PATCH /v1/workspaces/{groupId}/courses/{id}`, `POST …/modules` | managers of its scope (and of the new one) |
| `GET /v1/workspaces/{groupId}/courses/{id}/progress?scope=` | managers of its scope, a Sub-team's Leader (their people), Privileged readers |
| `PATCH /v1/workspaces/{groupId}/modules/{id}` | managers of its course's scope |
| `PUT`, `DELETE /v1/workspaces/{groupId}/modules/{id}/progress` | the person, in the course's scope |
| `GET /v1/workspaces/{groupId}/resources?q=&tag=&module=&kind=&archived=` | readers; each resource its scope's |
| `POST /v1/workspaces/{groupId}/resources` | managers of the scope given; with `memberResources` the people in it |
| `GET /v1/workspaces/{groupId}/resources/{id}`, `POST …/link` | readers of its scope |
| `PATCH`, `DELETE /v1/workspaces/{groupId}/resources/{id}` | managers of its scope; with `memberResources` who added it |
| `GET /v1/workspaces/{groupId}/polls?status=&season=&scope=&archived=` | readers; each poll its scope's |
| `POST /v1/workspaces/{groupId}/polls` | managers of the scope given |
| `GET /v1/workspaces/{groupId}/polls/{id}` | readers of its scope |
| `PATCH /v1/workspaces/{groupId}/polls/{id}`, `POST …/close`, `/archive`, `/restore` | managers of its scope |
| `PUT /v1/workspaces/{groupId}/polls/{id}/vote` | the person, in its scope |
| `POST /v1/workspaces/{groupId}/polls/{id}/options` | managers of its scope; with `membersMayAdd` the people in it |
| `DELETE /v1/workspaces/{groupId}/polls/{id}/options/{optionId}`, `POST …/to-task` | managers of its scope |
| `GET /v1/workspaces/{groupId}/notices?archived=` | readers; each notice its scope's ([Notices](#notices)) |
| `POST /v1/workspaces/{groupId}/notices` | managers of the scope given |
| `PATCH`, `DELETE /v1/workspaces/{groupId}/notices/{id}` | managers of its scope (and of the new one) |
| `GET /v1/workspaces/{groupId}/report?season=&from=&to=&scope=` | managers of the scope, Privileged readers ([Report](#report)) |
| `GET /v1/workspaces/{groupId}/members/{userId}/progress?season=&from=&to=` | the person, their Leaders, Privileged readers |
| `GET /v1/workspaces/{groupId}/exports/{attendance\|tasks}.{csv\|xlsx}?season=&from=&to=&scope=` | as the report |
| `GET /v1/workspaces/{groupId}/status-updates` | managers of the whole Team, Privileged readers ([Team status](#team-status)) |
| `POST /v1/workspaces/{groupId}/status-updates` | managers of the whole Team |
| `GET /v1/club/workspaces?season=&weeks=&area=`, `GET /v1/club/workspaces.csv?season=&weeks=&area=` | Privileged and Privileged readers ([Club overview](#club-overview)) |

`from` and `to` are RFC 3339 times (a meeting ending after `from`, starting
before `to`); `status` a comma-separated list; `scope` a Group id (the
Team's own id: the whole-Team meetings). Unknown body fields are `400`.

### The summary

```
GET /v1/workspaces/7d1c…
→ {"team": {"id": "7d1c…", "code": "AIRLAB", "path": "/UYELER/ARGE/AIRLAB", "displayName": {"tr": "AIR LAB"}},
   "role": "subteam_leader",
   "can": {"read": true, "manage": false, "manageSome": true},
   "subTeams": [{"id": "1a2b…", "code": "CV", "path": "/UYELER/ARGE/AIRLAB/CV", "displayName": {"tr": "CV"}, "canManage": true}],
   "settings": {"lateAfterMinutes": 10, "absenceNoticeExcused": true, "memberResources": true}}
```

`role` is `leader` (manages the whole Team), `privileged` (ADMIN, YK),
`subteam_leader` (manages a Sub-team), `member` or `reader` (DK and
`global:read`, when no member). `can.manage` is the whole Team's;
`subTeams[].canManage` each Sub-team's: the scope picker offers those.

### A series

```
POST /v1/workspaces/7d1c…/meeting-series
{"title": "Haftalık toplantı", "weekday": 2, "startTime": "18:00", "durationMinutes": 90,
 "location": "B-201", "onlineUrl": "https://meet.example/abc", "startsOn": "2026-12-01", "scope": []}
→ 201 {"id": "…", "teamId": "7d1c…", "title": "Haftalık toplantı", "weekday": 2, "startTime": "18:00",
       "durationMinutes": 90, "location": "B-201", "onlineUrl": "https://meet.example/abc",
       "startsOn": "2026-12-01", "endsOn": null, "leadersIncluded": true, "scope": [],
       "createdBy": "…", "createdAt": "…", "updatedAt": "…"}
```

`PATCH` takes any of the same fields; `"endsOn": ""` clears the end.

### A meeting

```
POST /v1/workspaces/7d1c…/meetings
{"title": "CV okuma grubu", "startsAt": "2026-12-03T15:00:00Z", "durationMinutes": 60, "scope": ["1a2b…"]}
→ 201 {"id": "…", "teamId": "7d1c…", "seriesId": null, "seasonId": "…", "title": "CV okuma grubu",
       "startsAt": "2026-12-03T15:00:00Z", "endsAt": "2026-12-03T16:00:00Z", "durationMinutes": 60,
       "location": "", "onlineUrl": "", "agenda": "", "status": "scheduled", "lateAfterMinutes": 10,
       "leadersIncluded": true, "detached": false, "scope": ["1a2b…"],
       "createdBy": "…", "createdAt": "…", "updatedAt": "…",
       "can": {"manage": true, "self": false}}
```

`can.manage`: the caller manages it; `can.self`: the caller is in its scope
(their own check-in and absence notice); `mine`: their own attendance
([Attendance](#attendance)), `null` outside its scope.

### Check-in

```
POST /v1/workspaces/check-in
{"code": "482913"}
→ 200 {"meeting": {"id": "…", "title": "Haftalık toplantı", "startsAt": "…", "endsAt": "…",
                   "team": {"id": "7d1c…", "code": "AIRLAB", "path": "…", "displayName": {"tr": "AIR LAB"}}},
       "status": "late", "markedAt": "2026-12-01T15:12:40Z", "already": false}
→ 422 {"type": "about:blank", "title": "Unprocessable Entity", "status": 422, "code": "code_expired", "detail": "…", "instance": "/v1/workspaces/check-in"}
```

### İşlerim

```
GET /v1/users/me/work
→ {"teams": [{"id": "7d1c…", "code": "AIRLAB", "path": "…", "displayName": {"tr": "AIR LAB"}, "role": "member"}],
   "meetings": [{…a meeting as above…, "mine": {"status": "pending", "notice": null, "awaitingCode": true},
                 "team": {"id": "7d1c…", "code": "AIRLAB", "path": "…", "displayName": {…}}}],
   "attendanceRates": [{"teamId": "7d1c…", "seasonId": "…", "present": 7, "late": 2, "excused": 1, "absent": 1, "rate": 0.818, "current": true}],
   "tasks": [{…an open assignment, [Task requests](#task-requests)…}],
   "polls": [{"id": "…", "title": "Sıradaki proje", "kind": "ideas", "closesAt": "…", "voted": false, "team": {…}}],
   "notices": [{…a [notice](#notices)…, "team": {…}}]}
```

`teams` are the open workspaces of the Teams the person is in or leads,
read from Keycloak now (`identity.TeamDelegation.PersonTeams`), with their
role there; `meetings` the scheduled and open meetings of today (Istanbul)
and the next 14 days whose scope they read, by start; `notices` the
[notices](#notices) they read that are pinned now or written in the last 14
days, the pinned ones first, then the newest, ten at most.

## Capabilities

`GET /v1/users/me/capabilities` carries `workspace`:

```json
{"mode": "pilot",
 "teams": [{"id": "7d1c…", "code": "AIRLAB", "path": "/UYELER/ARGE/AIRLAB", "displayName": {"tr": "AIR LAB"}, "role": "leader"}],
 "clubOverview": false}
```

`teams` as in "İşlerim" (`[]` off, for a service account, and when
Keycloak cannot be read: logged as `{"event":"workspace_teams",…}`);
`clubOverview` is the Privileged read decision (ADMIN, YK, DK). ADMIN and
YK are no Team's members by being Privileged: they reach a Team's workspace
from the club overview, as before from Gruplar. `clubOverview` was true
before core served the overview; `features.clubOverview` beside it says
whether `GET /v1/club/workspaces` is there (false with the workspace off).

## Data

Migration `20261201120000_team_workspace_meetings`: `team_meeting_series`,
`team_meeting_series_scope`, `team_meetings` (one per series and day,
`team_meetings_occurrence_idx`), `team_meeting_scope`. Migration
`20261201130000_team_meeting_attendance`: the meeting's `opened_at`,
`opened_by`, `closed_at`, `closed_by` and `code_secret`;
`team_meeting_attendance` (one named row per person and meeting,
`team_meeting_attendance_person_idx`; rows without a person are counts),
`team_meeting_attendance_changes`, `team_absence_notices`,
`team_checkin_failures`. Ids only: who created, changed, cancelled,
archived, opened, closed or marked is an account id. Each down refuses
while its records are kept; a code rollback needs no down (the release
before neither reads nor writes these tables and columns).

The code secret is a column of its meeting, not encrypted: whoever reads
the database can write attendance rows directly, so encrypting the secret
would guard nothing they could not do anyway.

Migration `20261202120000_team_tasks`: `team_tasks` (a draft or
published; `source_meeting_id` the meeting an action item came from;
`module_id` the course module it belongs to),
`team_task_scope`, `team_task_people` (named people),
`team_task_assignments` (one named row per person and task,
`team_task_assignments_person_idx`; rows without a person are counts),
`team_task_submissions` (versions), `team_task_submission_files` (its
statement triggers write each file's Media attachment, role
`team_submission`, owner `team_task_submission`), `team_task_comments`
(the conversation, reviews among it); the Media role tables learn
`team_submission`. The down refuses while a task is kept and takes back
only its own role rows.

Migration `20261222120000_team_task_notices` lets `mail_outbox` take
`task_assigned` and `task_reviewed` (the assignment's id, nothing else) and
`communication_preferences` the kind `calisma`; `20261222121000` validates
both checks. The down refuses while a notice waits or a person has such a
choice; a code rollback needs no down.

Migration `20261222180000_team_meeting_minutes`: `team_meeting_minutes`, one
row per meeting, and `team_action_item_requests`, the digests of the
`Idempotency-Key` and the body an action item was made with. The down refuses while
minutes are kept; a code rollback needs no down. `20261222181000` adds
`person_removed_at` to `team_meeting_attendance` and `team_task_assignments`:
when the retention sweep took the person off the row.

Migration `20261222190000_team_polls`: `team_polls`, `team_poll_scope`,
`team_poll_options`, `team_poll_votes` (who gave which vote: read only to
count and to show a person their own) and `team_poll_option_totals` (the
counts, written in the transaction of the close, with `team_polls.voters`).
The down refuses while a poll is kept; a code rollback needs no down.

Migration `20261223150000_team_learning`: `team_courses`,
`team_course_scope`, `team_course_modules`, `team_module_progress` (one named
row per person and module, `team_module_progress_person_idx`; rows without a
person are counts), `team_resources` (its statement triggers write the
file's Media attachment, role and owner `team_resource`) and
`team_resource_scope`; the Media role tables learn `team_resource`. The down
refuses while a course or a resource is kept; a code rollback needs no down.

Migration `20261223220000_team_status_updates`: `team_status_updates`, one
row per update, the writer an account id. The down refuses while an update
is kept; a code rollback needs no down.

Migration `20261224010000_workspace_notices`: `team_notices` and
`team_notice_scope`; who wrote, changed and archived one is an account id.
The down refuses while a notice is kept; a code rollback needs no down.

Migration `20261224011000_team_work_notices`: `team_work_notices`, the
[work notifications](#work-notifications) due at a time and the dues that
moved (what it is about and a time, no person), and the nine kinds of
`mail_outbox`; `20261224012000` validates its check. The down refuses while
such a notice waits; a code rollback needs no down.

Migration `20261224013000_team_meeting_changed`: the kind
`team_meeting_changed`, and on `team_work_notices` the place and whether the
meeting was off, as its people knew them; `20261224014000` validates the
outbox's check. The down refuses while such a notice waits; a code rollback
needs no down.

## Retention and erasure

The retention sweep ([retention-sweep.md](retention-sweep.md), dry run
first as every rule): `team_absence_notes` (an absence notice 30 days after
its meeting), `team_attendance_changes_age` (a manager's change a year on),
`team_attendance_people` (a person's attendance row loses the person once
two Seasons after the meeting's have ended; the row stays as a count),
`team_checkin_failures_age` (a wrong code a day on, the switch aside),
`team_action_item_requests_age` (what tells a repeated action item request,
30 days on; the task stays).
Account erasure (`anonymize_core`): the person's absence notices and wrong
code records go; their attendance rows and the changes about them stay
without them; every row they created, changed, cancelled, archived,
opened, closed or marked forgets them (the panel shows "Silinmiş
kullanıcı").

Tasks (rule set v17): `team_task_files` and `team_task_submission_content`
(a submission's files, links and text a year after the task's Season
ended, or its due without a Season; a Season with no end date keeps them
while it runs, and until the later of its archiving and the task's due;
the version, its time and lateness stay; a file's Media is detached and purged 30 days later),
`team_task_people` (an assignment loses its person, reviewer and writer
once two Seasons after the task's have ended; status and score stay as
counts), `team_task_comments` and `team_task_named_people` (the
conversations and the named people, at the same time). Account erasure:
the person's submissions (their files' links with them: the Media are
detached, and `erase_profile_media` purges their own uploads at once,
`team_submission` being personal), the conversations under their
assignments, every entry they wrote elsewhere and their naming in tasks
go; their assignments stay as counts without them; every task and
assignment they created, changed, reviewed or archived forgets them.

A row without its person says why, wherever a list names people
(attendance, assignments, the minutes): `erased` is an erased account
("Silinmiş kullanıcı"), `removed` a record past the time it names a person.

Minutes stay with their meeting as the Team's record; no sweep rule empties
them. Account erasure: they forget the person as who wrote, changed,
published, corrected or chaired them (a chair is then not shown), the digests
of their requests go, and the free text rule applies
([account-erasure-command.md](account-erasure-command.md) §8): notes, or a
decision, that hold the person's address or full name are deleted whole, the
case and the Turkish letters aside; a name of one word is not looked for.
The `version` is raised, so an editor still open cannot write the text back.

Polls (rule set v22): `team_poll_votes` (who gave which vote, 30 days after
the close); the poll, its options and counts stay as the Team's record.
Account erasure: the person's votes go, and with them their part in the
counts of a poll still open; a closed poll keeps its counts, which name
nobody. The polls and options they wrote, changed, closed or archived forget
them. The free text rule applies as to the minutes: a poll's description or
outcome, or an option's description or link, that holds the person's address
or full name is deleted whole; a title, which cannot be empty, becomes
`[silindi]`.

Courses and resources (rule set v23): `team_resource_files` (a resource's
file a year after its Season ended, as a submission's, or a year after it
was added without one; the resource stays with `fileRemoved`, and the Media is purged 30 days
later) and `team_module_progress_people` (a completion loses its person once
two Seasons that began after it have ended; the row stays as a count).
Account erasure: the person's completions go; the courses, modules and
resources they wrote stay without them, a file they uploaded too, being the
Team's teaching material; the free text rule applies to the titles,
summaries, addresses, notes and tags, and to the name of a resource's file
(which is emptied, the file staying).

Status updates (rule set v28): `team_status_updates_age` deletes an update
three years after it was written. Account erasure: the updates the person
wrote stay without them; a note that holds one of their addresses or their
full name is emptied whole, whoever wrote it
([account-erasure-command.md](account-erasure-command.md), "Free text and
rendered bodies").

Notices (rule set v30): `team_notices_archived` deletes a notice a year
after its archive; one nobody archives stays. Account erasure: the notices
the person wrote, changed or archived stay without them, being the Team's;
one whose text holds their address or full name becomes `[silindi]`.

`team_work_notices` holds ids and times, and of a meeting that changed the
place it had; the workspace job deletes a row 60 days after it was made, the
switch aside.

The rule is not applied to the texts of the series, the meetings (title,
place, agenda) and the tasks (title, description): one that names a person
stays until its writers change it.

## Industry practice

Matches: Moodle Attendance's sessions made from a weekly pattern in the
course's time zone, one session changed on its own; Google Calendar's and
Outlook's "this and following events" for a series edit, which leaves past
and individually changed occurrences alone; Microsoft Teams' class teams
with channels (our Sub-teams as scopes) and owners who manage them.
Deviations: a series makes eight weeks ahead, not to its end (a Season's end
moves); a series edit does not ask "only this one or all": a single meeting
is edited on its own, the series edits the ones to come; no recurrence
other than weekly (no RRULE).

Attendance matches Moodle Attendance's four statuses (Present, Late,
Excused, Absent), its rotating QR/password for students' self-marking, the
teacher's marks and unmarked students set at the session's end; Microsoft
Authenticator's and Google's TOTP (RFC 6238) for a short code from a
secret and the time, with the slot before accepted for drift. Deviations:
no status weights (Moodle 2/1/1/0): one plain rate; an absence notice
before the meeting, which the LMSs do not have; a self check-in is never
overwritten by itself, and a manager's change is kept with its old value;
no duration (Teams' meeting report measures it); a person's wrong codes are
limited (five in ten minutes), which Moodle leaves to the password; the
limit is kept in Postgres, not Redis (core's only Redis is the access
gate's, which may be off).

Tasks match Google Classroom's and Microsoft Teams for Education's
assignments: each student's own work and status, a due from which
"missing" and "turned in late" are read (never stored), a return for
revision and an optional grade out of a maximum, private comments between
the student and the teacher, drafts published later, students who join
the class before the due getting it; Canvas' and Moodle's per-student due
("extension") and an optional close after which nothing is accepted
(Teams' "close date"). Deviations: one kind of submission per task, a text
note beside it; a person's extension moves their close too (Canvas'
per-student "until"); every submission is a new version, none withdrawn
(no "unsubmit"); no rubric, no late penalty, no group submission; the
reviewer may be a Sub-team's Leader for their Sub-team's people; files
are scanned and opened through five-minute links, each logged.

Task notifications match Classroom's and Teams' (work assigned, returned
and reviewed, to the student, e-mail with a switch of its own).
Deviations: two minutes' wait, so a change of mind tells nobody; the
notice says neither the score nor the comment, only that they are there.

Minutes match Microsoft Teams' and Loop's meeting notes: an agenda, notes
and follow-up tasks each with a person and a due that become real tasks
(Planner), attendance taken from the meeting; and optimistic concurrency by
version (HTTP's `If-Match`, here a body field, since the panel sends JSON
only), a repeated request answered once (`Idempotency-Key`, as in Stripe's
API and the IETF draft). Deviations: the notes are a draft of the managers
until published (Loop's are everyone's to edit at once); no live co-editing; no version
history, only who corrected the published text last; the text is Markdown,
not rich text.

Polls match Microsoft Forms' and Teams' polls: one or several choices,
results shared at once or kept, an end date, votes changed while open, an
anonymous mode in which nobody reads who voted; and idea boards that take
votes for and against (as Google Moderator did) and turn an idea into work.
Deviations: votes are always secret, with no named mode; hidden results are
hidden from the poll's owner too; a closed poll does not reopen; the weights are the Team's own habit, not a known scoring.

Notices match Google Classroom's announcements and Microsoft Teams' channel
announcements: a teacher's or an owner's short post to the class or one
channel, on top of the page while pinned. Deviations: no comments and no
reactions under one; a pin ends on its own.

The report matches Canvas' and Moodle's course analytics and Microsoft
Teams' Insights: attendance and on-time submission per student and over
time, a student's own page, a list of those who fall behind, a CSV and
Excel download. Deviations: a fixed, stated rule for who needs attention
(three absences in a row, two missing tasks in four weeks), no risk score
and no prediction; no reading time, last visit or page views (nothing about
a person that they did not do as part of the Team's work); each download is
recorded.

Learning matches Moodle's activity completion (by the learner's own mark or
by a condition, here one accepted task), Canvas' modules in an order the
teacher moves, and both products' completion report per learner and activity;
the library matches Google Classroom's "Classwork" materials and Moodle's
file, URL and page resources. Deviations: no prerequisites and no lock
before a day (Canvas and Moodle have both, optional); no quiz; no
certificate from a finished course; a member adds to the library unless the
Team turns it off (Microsoft Teams' channel files do that, Classroom does
not); a file is replaced by adding another, without versions.

The Team status matches the status updates of Asana and Atlassian Goals and
Projects: on track, at risk or off track with a note, kept as a history. The
alerts are plain rules over the Team's own records with their thresholds
shown, as an LMS's activity reports; there is no health score, because its
weights would hide why. Deviations: the thresholds are the club's and are
constants, not settings; the overview is counted at each read, not kept in a
warehouse.
