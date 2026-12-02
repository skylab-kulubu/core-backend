# Team workspace

A Team's own working place in the panel ("Ekibim", "İşlerim"; e-skylab
ADR 0096): its meeting series and meetings, and (next) their attendance,
tasks, polls and reports. **A team meeting is no Event**: nothing here
refers to the Event, Session, Ticket, Check-in, door or certificate tables,
and no Event reader sees a team meeting. Its attendance is its own
(`team_meeting_attendance`), not a Check-in. Code: `internal/workspace`, the
Keycloak reads in `internal/identity/workspace.go`, the routes in
`internal/handlers/workspaces.go`.

Contents: [switch](#switch-team_workspace) · [scopes](#a-workspace-and-its-scopes) ·
[who](#who) · [Team settings](#team-settings) · [series](#meeting-series) ·
[meetings](#meetings) · [attendance](#attendance) · [routes](#routes) ·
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

Order (ADR 0096 karar 17): sandbox, then production with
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
their absence notice). Area Leaders get nothing new (ADR 0096 karar 11). A record whose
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
  moved, edited or cancelled on its own stays (ADR 0096 karar 3). The job
  makes nothing from a series read before an edit or an archive that
  committed meanwhile: it looks at the series' `updated_at` under its lock.
- **Archiving** (`DELETE`) stops it: its meetings to come that nobody
  changed on their own are archived with it; what was held stays.

## Meetings

A meeting of a series, or one on its own (`POST …/meetings`). Fields:
`title` (1–120), `startsAt`, `endsAt` or `durationMinutes` (5–720 minutes),
`location`, `onlineUrl`, `agenda` (Markdown text the panel renders without
HTML, ≤ 10 000), `leadersIncluded`, `scope`. Its **Season** is the one its
start falls in (its last day included), else the one active Season, else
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

Four statuses (ADR 0096 karar 4): `present` (Var), `late` (Geç), `excused`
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
  | `409 ambiguous` + `options` | the code is open at two meetings of their scopes (one in a million): send again with `meetingId` | no |
  | `429 rate_limited` + `Retry-After`, `retryAfterSeconds` | five wrong codes in the last ten minutes (attempts sent at once included) | — |

- **Absence notice** (`PUT …/meetings/{id}/absence-notice` `{"note"}`,
  `DELETE` to take it back): the person themselves, in the scope, while the
  meeting is `scheduled` or `open`; a note of at most 200 characters, one
  line. There is no reason field: the panel says not to write health
  details there (KVKK; the status is only Mazeretli), and the note goes 30
  days after the meeting.
- **The list** (`GET …/meetings/{id}/attendance`): `counts` (`present`,
  `late`, `excused`, `absent`, `pending`, `notices`) for everyone who reads
  the meeting; `rows` (each person's `userId`, names, `status`, `source`,
  `markedAt`, `notice`) only for its managers and Privileged readers, `[]`
  when nobody is on it; a member gets `rows: null` and their own `mine`.
  While the attendance is not closed the people of the scope now without a
  row are `pending`. `notices` counts the notices of the people on the list
  only: one sent before the scope narrowed, by someone it no longer holds,
  is not counted (it stays until its 30 days, as any).
- **Marks** (`PUT …/meetings/{id}/attendance/{userId}` `{"status"}`, the
  meeting's managers; DK `403`): while open, for a person of the scope now
  or with a row; once closed, only for a person with a row
  (`409 not_expected` otherwise: who joined later is not expected). Each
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
   "attendanceRates": [{"teamId": "7d1c…", "seasonId": "…", "present": 7, "late": 2, "excused": 1, "absent": 1, "rate": 0.818, "current": true}]}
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
from the club overview, as before from Gruplar.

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
