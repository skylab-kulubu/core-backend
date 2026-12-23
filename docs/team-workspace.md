# Team workspace

A Team's own working place in the panel ("Ekibim", "İşlerim"; e-skylab
[ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md)): its meeting series and meetings with their attendance, its
tasks with their submissions and reviews, its report and its status, the club's overview of every Team, and (next) polls. **A team meeting is no Event**: nothing here
refers to the Event, Session, Ticket, Check-in, door or certificate tables,
and no Event reader sees a team meeting. Its attendance is its own
(`team_meeting_attendance`), not a Check-in. Code: `internal/workspace`, the
Keycloak reads in `internal/identity/workspace.go`, the routes in
`internal/handlers/workspaces.go`. What sky-app calls, and the contract
tests that fix it: [sky-app-team-workspace.md](sky-app-team-workspace.md).

Contents: [switch](#switch-team_workspace) · [scopes](#a-workspace-and-its-scopes) ·
[who](#who) · [Team settings](#team-settings) · [series](#meeting-series) ·
[meetings](#meetings) · [attendance](#attendance) · [tasks](#tasks) · [report](#report) ·
[Team status](#team-status) · [alerts](#alerts) · [club overview](#club-overview) · [routes](#routes) ·
[capabilities](#capabilities) · [data](#data) ·
[retention and erasure](#retention-and-erasure) · [industry practice](#industry-practice)

## Switch: TEAM_WORKSPACE

`TEAM_WORKSPACE=off|pilot|on`, `off` when unset; any other value stops
startup.

- **off**: none of the routes below is served (404), and the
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
`{"meetingLateMinutes": 15, "absenceNoticeExcused": false}`
([team-delegation.md](team-delegation.md#team-settings); a Team audit
`group.attributes` row each):

| Attribute | Setting | Default |
|---|---|---|
| `team_meeting_late_minutes` | minutes after a meeting's start past which a check-in is Late (0–240) | 10 |
| `team_absence_notice_excused` | `false` turns off counting an absence notice as Excused at the close | on |

A meeting copies the late setting when it is made.

The two are a workspace's, so only a top Team whose workspace is open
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
  its absence notices; a new day is made at once. A meeting held, begun,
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
  nobody else expected. With `off` no job runs: such meetings close at its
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
the scope, at most 200; the task is then for them alone). A new task needs
`title`, `dueAt` and `submissionType`. Its **Season** is the one its due
falls in (else the one active Season, else none), set again when the due
moves. `status` is `draft` or `published`; `archivedAt` marks an archived
one.

- A **draft** changes any field (`PATCH`). Published, only `title`,
  `description`, `dueAt` and `closeAt` change; the type, score, Leaders,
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
| 400 | — | a field breaks its rule, an unknown field, another kind's content, a score without a maximum or above it |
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
  restored, an excuse taken back). Keycloak or SkyNotify not answering is
  tried again.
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
| `members.total`, `members.active` | the scope's people now (its Leaders too), and those of them who, in the 28 days before now, came to a meeting of the Team (Present or Late) or submitted a task of it. A vote does not count, neither in a person's `active` nor in the total: the report would tell who voted |
| `attendance` | the four statuses and `rate` = (Present + Late) / (Present + Late + Absent), `null` with nothing to divide by; `recent` the last four weeks, `previous` the four before, `change` the difference of their rates (`null` when either has none); `weeks` one entry per week from the first meeting's to the last's (`week` its Monday, Istanbul), `rate` `null` in a week without a meeting |
| `tasks` | the assignments: `onTime` and `late` (submitted, by the last version), `missing` (none by the person's due), `pending` (none yet), `excused`, `outOfScope` (the person left the task's scope; counted nowhere else); `rate` = onTime / (onTime + late + missing); `open` the tasks still waiting (not archived, due ahead); `items` each task's |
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
   "meetings": [{"id": "9f0e…", "title": "Haftalık toplantı", "startsAt": "…", "scope": [], "present": 9, …}],
   "people": [{"userId": "…", "firstName": "Ayşe", "lastName": "Y", "former": false, "active": true,
               "attendance": {"present": 5, …, "rate": 1, "recent": {…}, "previous": {…}, "change": 0},
               "meetings": {"9f0e…": "present"}, "tasks": {"onTime": 2, …}, "attention": []}],
   "alerts": null, "clubAverage": null}

GET /v1/workspaces/7d1c…/members/{userId}/progress
→ {"team": {…}, "period": {…}, "person": {"userId": "…", "firstName": "Ayşe", "lastName": "Y", "former": false, "active": true},
   "attendance": {…, "recent": {…}, "previous": {…}, "change": 0},
   "meetings": [{"id": "9f0e…", "title": "Haftalık toplantı", "startsAt": "…", "status": "present"}],
   "tasks": {"onTime": 2, …},
   "assignments": [{"taskId": "…", "title": "Hafta 3 ödevi", "maxScore": 10, "dueAt": "…", "state": "accepted", "late": false,
                    "submittedAt": "…", "score": 9, "outOfScope": false}]}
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
   "settings": {"lateAfterMinutes": 10, "absenceNoticeExcused": true}}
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
   "tasks": [{…an open assignment, [Task requests](#task-requests)…}]}
```

`teams` are the open workspaces of the Teams the person is in or leads,
read from Keycloak now (`identity.TeamDelegation.PersonTeams`), with their
role there; `meetings` the scheduled and open meetings of today (Istanbul)
and the next 14 days whose scope they read, by start.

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
published; `module_id` and `source_meeting_id` for later tickets),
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

Migration `20261223220000_team_status_updates`: `team_status_updates`, one
row per update, the writer an account id. The down refuses while an update
is kept; a code rollback needs no down.

## Retention and erasure

The retention sweep ([retention-sweep.md](retention-sweep.md), dry run
first as every rule): `team_absence_notes` (an absence notice 30 days after
its meeting), `team_attendance_changes_age` (a manager's change a year on),
`team_attendance_people` (a person's attendance row loses the person once
two Seasons after the meeting's have ended; the row stays as a count),
`team_checkin_failures_age` (a wrong code a day on, the switch aside).
Account erasure (`anonymize_core`): the person's absence notices and wrong
code records go; their attendance rows and the changes about them stay
without them; every row they created, changed, cancelled, archived,
opened, closed or marked forgets them (the panel shows "Silinmiş
kullanıcı").

Tasks (rule set v17): `team_task_files` and `team_task_submission_content`
(a submission's files, links and text a year after the task's Season
ended, or its due without a Season; the version, its time and lateness
stay; a file's Media is detached and purged 30 days later),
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

Status updates (rule set v28): `team_status_updates_age` deletes an update
three years after it was written. Account erasure: the updates the person
wrote stay without them; a note that holds one of their addresses or their
full name is emptied whole, whoever wrote it
([account-erasure-command.md](account-erasure-command.md), "Free text and
rendered bodies").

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

The report matches Canvas' and Moodle's course analytics and Microsoft
Teams' Insights: attendance and on-time submission per student and over
time, a student's own page, a list of those who fall behind, a CSV and
Excel download. Deviations: a fixed, stated rule for who needs attention
(three absences in a row, two missing tasks in four weeks), no risk score
and no prediction; no reading time, last visit or page views (nothing about
a person that they did not do as part of the Team's work); each download is
recorded.

The Team status matches the status updates of Asana and Atlassian Goals and
Projects: on track, at risk or off track with a note, kept as a history. The
alerts are plain rules over the Team's own records with their thresholds
shown, as an LMS's activity reports; there is no health score, because its
weights would hide why. Deviations: the thresholds are the club's and are
constants, not settings; the overview is counted at each read, not kept in a
warehouse.
