# Team workspace

A Team's own working place in the panel ("Ekibim", "Benim işlerim"; e-skylab
ADR 0096): its meeting series and meetings, and (next) their attendance,
tasks, polls and reports. **A team meeting is no Event**: nothing here
refers to the Event, Session, Ticket, Check-in, door or certificate tables,
and no Event reader sees a team meeting. Code: `internal/workspace`, the
Keycloak reads in `internal/identity/workspace.go`, the routes in
`internal/handlers/workspaces.go`.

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
none is the whole Team. A Leader group, an area, another Team's Group or a
Group named twice is no scope (`400 scope_invalid`); at most 20 Groups. The
Team's own id in a scope means the whole Team.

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
next). Area Leaders get nothing new (ADR 0096 karar 11). A record whose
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

Read from the Team's Group attributes ([team-delegation.md](team-delegation.md#team-settings)):

| Attribute | Setting | Default |
|---|---|---|
| `team_meeting_late_minutes` | minutes after a meeting's start past which a check-in is Late (0–240) | 10 |
| `team_absence_notice_excused` | `false` turns off counting an absence notice as Excused at the close | on |

A meeting copies the late setting when it is made.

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
  series made them: those scheduled, not yet begun and not changed on their
  own are taken away and made again from the new fields. A meeting held,
  begun, moved, edited or cancelled on its own stays (ADR 0096 karar 3).
- **Archiving** (`DELETE`) stops it: its meetings to come that nobody
  changed on their own are archived with it; what was held stays.

## Meetings

A meeting of a series, or one on its own (`POST …/meetings`). Fields:
`title` (1–120), `startsAt`, `endsAt` or `durationMinutes` (5–720 minutes),
`location`, `onlineUrl`, `agenda` (Markdown text the panel renders without
HTML, ≤ 10 000), `leadersIncluded`, `scope`. Its **Season** is the one its
start falls in (its last day included), else the one active Season, else
none. `status` is `scheduled`, `open`, `closed` (attendance, next) or
`cancelled`.

- `PATCH` changes a meeting before its close; its time, scope and
  `leadersIncluded` only while it is `scheduled`. A closed or cancelled one
  is `409 meeting_not_editable`. A meeting of a series changed this way is
  `detached`: its series' changes no longer reach it.
- `POST …/cancel` cancels a scheduled one (`409 meeting_not_scheduled`
  otherwise); `POST …/restore` takes it back (`409 meeting_not_cancelled`
  when it is not cancelled). A cancelled day of a series is never made
  again.
- Meetings are never deleted; a series' archive archives its meetings to
  come.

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
(their own check-in and absence notice, next).

### Benim işlerim

```
GET /v1/users/me/work
→ {"teams": [{"id": "7d1c…", "code": "AIRLAB", "path": "…", "displayName": {"tr": "AIR LAB"}, "role": "member"}],
   "meetings": [{…a meeting as above…, "team": {"id": "7d1c…", "code": "AIRLAB", "path": "…", "displayName": {…}}}]}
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

`teams` as in "Benim işlerim" (`[]` off, for a service account, and when
Keycloak cannot be read: logged as `{"event":"workspace_teams",…}`);
`clubOverview` is the Privileged read decision (ADMIN, YK, DK). ADMIN and
YK are no Team's members by being Privileged: they reach a Team's workspace
from the club overview, as before from Gruplar.

## Data

Migration `20261201120000_team_workspace_meetings`: `team_meeting_series`,
`team_meeting_series_scope`, `team_meetings` (one per series and day,
`team_meetings_occurrence_idx`), `team_meeting_scope`. Ids only: who
created, changed, cancelled or archived a row is an account id. Its down
refuses while a series or a meeting is kept; a code rollback needs no down
(the release before neither reads nor writes these tables). Account erasure
(`anonymize_core`) empties every row's `created_by`, `updated_by`,
`cancelled_by` and `archived_by` of the person (the panel shows "Silinmiş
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
