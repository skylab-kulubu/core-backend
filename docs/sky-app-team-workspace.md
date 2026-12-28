# sky-app: the team workspace contract

What sky-app (Mobile Lab) calls to show a member their team work: "İşlerim",
the attendance code (typed or from the meeting's QR), the absence notice,
their tasks, a file upload and a submission, the conversation under it, a
read link to their own file, a poll with their vote, and the learning path with
their own progress ([ADR 0096](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0096-team-workspace-runs-team-meetings-tasks-and-reports-in-core-apart-from-events.md)). The rules behind
each answer are in [team-workspace.md](team-workspace.md); this page is the
same API seen from the app, with what the app needs to rely on. Contract
tests: `internal/httpx/workspace_sky_app_contract_test.go` and
`internal/handlers/workspace_contract_test.go` ([below](#contract-tests)).

Contents: [sign-in](#sign-in) · [conventions](#conventions) ·
[showing the feature](#showing-the-feature) · [İşlerim](#işlerim) ·
[check-in](#check-in) · [the QR link](#the-qr-link) ·
[absence notice](#absence-notice) · [tasks](#tasks) ·
[upload and submit](#upload-and-submit) · [conversation](#conversation) ·
[read link](#read-link) · [polls](#polls) ·
[learning path](#learning-path) · [later](#later) · [contract tests](#contract-tests)

## Sign-in

Every route takes the person's own Keycloak **access token** as
`Authorization: Bearer …`, the same token sky-app already sends core for
Events and Tickets: the public client `skyapp` (Authorization Code with
PKCE). Core checks the signature, `iss` (realm `e-skylab`, sandbox
`e-skylab-sandbox`), an `aud` that contains `core`, and `typ: Bearer`
([bearer-token-type.md](bearer-token-type.md)); a token that fails any of
them (expired, an ID token, a refresh token) is `401`, and so is a request
with no token at all: refresh and retry once.

Core reads nothing of the workspace from the token: who is in which Team is
read from Keycloak with core's own service account (kept a minute), so a
person in many Groups is fine and no Keycloak role is needed. A service
account's token is `403`.

**Open question (Keycloak):** `e-skylab-keycloak` codifies a fixed `core`
audience for `frontend-main`, `frontend-arge`, `skyforms` and
`account-center`, but not for `skyapp` (its fixed scopes give
`account-center`, `skynotify` and `skycms`). A `skyapp` token can carry
`aud core` only through Keycloak's audience resolve, that is, when it
carries a `core` client role (as the default role's composites may give);
the repository alone does not tell whether every member's does. If a plain
member's token lacks it, every route here is `401`. The fix would be a
default scope `skyapp-core-audience` with one Audience mapper
(`included.client.audience: core`), as `skyforms-core-audience`.

## Conventions

- **JSON** in and out; every successful answer is `Cache-Control: no-store`
  (and the `503` below). Unknown body fields are `400`.
- **Errors** are RFC 9457 problems (`application/problem+json`):
  `type`, `title`, `status`, `detail`, `instance`, and `code` where one is
  named. **Decide on `status` and `code`**; `title` and `detail` are English
  text for people and may change. Some carry more members
  (`retryAfterSeconds`, `options`, `allowedTypes`, `maxBytes`). Where a table
  shows "—", the `code` is the status's own (`bad_request`, `token_missing`,
  `token_invalid`, `forbidden`, `not_found`; docs/problem-codes.md) and says
  no more than the status: go by the status.
- **Times** are RFC 3339 strings. Core sends them in UTC with `Z` today, with
  or without fractional seconds (`2026-12-01T15:12:40Z`,
  `2026-12-01T15:12:40.123456Z`); parse the offset rather than assume `Z`.
  Show them in Europe/Istanbul: a meeting series is weekly in Istanbul time.
- **Ids** are UUID strings; the person's own id is the token's `sub`.
  A Team is named by its Keycloak Group id (`team.id`), never by its code.
- **Fields are added, never taken away silently.** A field the app does not
  know must be ignored. Renaming, removing or retyping a field named here is
  a breaking change that the contract tests catch.
- **No pagination.** Every list is answered whole: "İşlerim" is bounded by
  time (meetings of today and the next 14 days, open assignments due from 30
  days ago on), a Team's task list by its filters, a conversation by its
  assignment.
- **`503 directory_unavailable`** with `Retry-After: 30`: Keycloak could not
  be read; try again later, nothing was decided.
- **`404`** is also the answer for a record the person may not read: do not
  tell "not found" from "not yours".

## Showing the feature

`TEAM_WORKSPACE` is `off`, `pilot` (some Teams) or `on`
([team-workspace.md](team-workspace.md#switch-team_workspace)). The app asks
`GET /v1/users/me/capabilities` once after sign-in and on resume.
Production runs `off` today; the pilot will open with AIR LAB first, so the
app must ship with the feature hidden and show it only when this says so:

```
GET /v1/users/me/capabilities
→ 200 {…, "workspace": {"mode": "pilot",
        "teams": [{"id": "7d1c…", "code": "AIRLAB", "path": "/UYELER/ARGE/AIRLAB",
                   "displayName": {"tr": "AIR LAB"}, "role": "member"}],
        "clubOverview": false}}
```

- Show the team work entry only when `mode` is not `off` **and** `teams` is
  not empty. `teams` is `[]` (never `null`) when off, outside the pilot and
  when Keycloak could not be read.
- With `off`, every route on this page is `404`, `POST /v1/media` with
  `purpose=team_submission` is `403 purpose_forbidden`. A `404` from
  `GET /v1/users/me/work` therefore means "hide the feature", not an error.
- `role` is `member`, `subteam_leader` or `leader`: the app is the member's
  view; managing (opening attendance, reviewing) stays in the panel.

## İşlerim

```
GET /v1/users/me/work
→ 200 {"teams": [{"id": "7d1c…", "code": "AIRLAB", "path": "/UYELER/ARGE/AIRLAB", "displayName": {"tr": "AIR LAB"}, "role": "member"}],
       "meetings": [{"id": "…", "teamId": "7d1c…", "seriesId": "…", "seasonId": "…", "title": "Haftalık toplantı",
                     "startsAt": "2026-12-01T15:00:00Z", "endsAt": "2026-12-01T16:30:00Z", "durationMinutes": 90,
                     "location": "B-201", "onlineUrl": "", "agenda": "", "status": "open", "lateAfterMinutes": 10,
                     "leadersIncluded": true, "detached": false, "scope": [], "createdBy": "…",
                     "createdAt": "…", "updatedAt": "…", "can": {"manage": false, "self": true},
                     "mine": {"status": "pending", "notice": null, "awaitingCode": true},
                     "team": {"id": "7d1c…", "code": "AIRLAB", "path": "/UYELER/ARGE/AIRLAB", "displayName": {"tr": "AIR LAB"}}}],
       "attendanceRates": [{"teamId": "7d1c…", "seasonId": "…", "present": 7, "late": 2, "excused": 1, "absent": 1,
                            "rate": 0.818, "current": true}],
       "tasks": [{"id": "…", "title": "Hafta 3 ödevi", "dueAt": "2026-12-08T20:59:00Z", "closeAt": "2026-12-10T20:59:00Z",
                  "submissionType": "file", "maxScore": 10,
                  "team": {"id": "7d1c…", "code": "AIRLAB", "path": "/UYELER/ARGE/AIRLAB", "displayName": {"tr": "AIR LAB"}},
                  "assignment": {"id": "…", "taskId": "…", "userId": "…", "status": "assigned", "state": "assigned",
                                 "dueAt": "2026-12-08T20:59:00Z", "extendedDueAt": null, "closeAt": "2026-12-10T20:59:00Z",
                                 "outOfScope": false, "submittedAt": null, "late": false, "versions": 0, "score": null,
                                 "reviewedBy": null, "reviewedAt": null, "createdAt": "…", "updatedAt": "…",
                                 "canSubmit": true}}],
       "polls": [{"id": "…", "title": "Sıradaki proje", "kind": "ideas", "closesAt": "2026-12-08T18:00:00Z", "voted": false,
                  "team": {"id": "7d1c…", "code": "AIRLAB", "path": "/UYELER/ARGE/AIRLAB", "displayName": {"tr": "AIR LAB"}}}],
       "notices": [{"id": "…", "teamId": "7d1c…", "body": "Bu hafta toplantı **Zoom**'da.", "pinnedUntil": null, "pinned": false,
                    "scope": [], "author": {"userId": "…", "firstName": "Ayşe", "lastName": "Kaya"},
                    "createdAt": "…", "updatedAt": "…", "can": {"edit": false},
                    "team": {"id": "7d1c…", "code": "AIRLAB", "path": "/UYELER/ARGE/AIRLAB", "displayName": {"tr": "AIR LAB"}}}]}
```

- `meetings`: scheduled and open meetings of today (Istanbul) and the next
  14 days, by start. `status` is `scheduled`, `open`, `closed` or
  `cancelled` (only the first two appear here).
- `mine` is the person's own attendance: `status` (`pending` until they
  have a row, then `present`, `late`, `excused`, `absent`), `notice`
  (`{"note", "at"}` or `null`) and **`awaitingCode`**: the attendance is open
  and they have no row, so show the code field and the QR scanner. `source`
  and `markedAt` appear once they have a row. `mine` is `null` for a meeting
  outside their scope.
- `attendanceRates`: their own rate per Team and Season; `rate` is a number
  from 0 to 1 or `null` (nothing to divide); `current` marks today's Season.
  How it is counted: [team-workspace.md](team-workspace.md#attendance).
- `tasks`: their open assignments (`assigned`, `submitted`, `returned`) by
  their own due. `assignment.state` is what to show: `assigned` (Atandı),
  `missing` (Eksik), `submitted` (Teslim edildi), `late` (Geç), `returned`
  (Düzeltme istendi), `accepted` (Kabul edildi), `excused` (Muaf).
  `assignment.dueAt` and `closeAt` are the person's own (an extension moves
  them); `canSubmit` says whether a submission would be taken now, and when
  `false`, `submitRefusal` says why with the code the submission would
  answer (`task_not_open`, `assignment_excused`, `assignment_accepted`,
  `submission_closed`, `not_in_scope`). `submitRefusal` is absent when
  `canSubmit` is `true`.
- `notices`: the Team notices they read that are pinned now or two weeks old
  at most, the pinned ones first, ten at most; `[]` while core has them off
  ([team-workspace.md](team-workspace.md#notices)). Text (`body`) is Markdown.
- `polls`: the open polls they may vote in, the first to close first;
  `voted`: they have a vote in it ([Polls](#polls)).

## Check-in

```
POST /v1/workspaces/check-in
{"code": "482913", "via": "qr"}
→ 200 {"meeting": {"id": "…", "title": "Haftalık toplantı", "startsAt": "…", "endsAt": "…",
                   "team": {"id": "7d1c…", "code": "AIRLAB", "path": "…", "displayName": {"tr": "AIR LAB"}}},
       "status": "late", "markedAt": "2026-12-01T15:12:40Z", "already": false}
```

`code`: six digits (strip the space the panel shows, "482 913"); `via`:
`code` (typed) or `qr` (scanned), optional; `meetingId`: only to answer
`ambiguous`. A new check-in's `status` is `present` or `late`.
`already: true` means they had a row already and it was kept: their own
check-in, or a Leader's mark, so `status` may then be any of the four
(`present`, `late`, `excused`, `absent`). Show what it says ("Yoklaman
zaten alınmış: Mazeretli") rather than a plain success; a Leader's `excused`
or `absent` is changed only by the Leader.

| Status | `code` | Show | Then |
|---|---|---|---|
| 200 | — | `already: false`: "Yoklamaya katıldın" (`present`) / "Geç katıldın" (`late`); `already: true`: the kept `status`, whichever of the four | refresh İşlerim |
| 400 | `invalid_body`, `workspace_invalid` + `field` | an unknown body field; a `via` other than `code` or `qr` (an app bug, not the person's) | fix the request; not counted |
| 422 | `code_invalid` | the code is wrong | let them type again; it counts toward the limit |
| 422 | `code_expired` | the code has changed | ask for the code on the screen now; not counted |
| 409 | `meeting_closed` | the attendance is closed | — |
| 403 | `not_in_scope` | the meeting is not for them | — |
| 409 | `not_expected` | they are not expected (their account is being erased) | — |
| 409 | `ambiguous` + `options` | pick the meeting | send again with `meetingId` of the chosen option |
| 429 | `rate_limited` + `retryAfterSeconds` | too many wrong codes | disable the field for `retryAfterSeconds` (also `Retry-After`) |
| 404 | — | — | the workspace is off: hide the feature |

`options` of `ambiguous` are meetings as in the `200`'s `meeting`
(`id`, `title`, `startsAt`, `endsAt`, `team`). Never retry a refused code
on your own: a wrong code counts, five in ten minutes lock the person out for
the rest of the ten minutes.

## The QR link

The panel draws the QR of its own check-in page with the code, and nothing
else (no person, no meeting):

```
https://admin.yildizskylab.com/my-work/check-in?code=482913
https://sandbox-admin.yildizskylab.com/my-work/check-in?code=482913   (sandbox)
```

The code turns every 30 seconds; the current and the previous one are taken,
so a scan is good for 30 to 60 seconds, then `422 code_expired`.

Proposal for sky-app:

Not live yet: production runs `TEAM_WORKSPACE=off` and the panel's
`/my-work/check-in` page is not in production. The pilot will open with AIR
LAB first; until then the sandbox is where this can be tried. What follows
is how it will work.

1. **In-app scanner** (will need nothing from anyone else): when the
   scanned text is an `https` URL whose host is `admin.yildizskylab.com`
   (or `sandbox-admin.…` in the sandbox build) and whose path is
   `/my-work/check-in`, take `code` (six digits), and send
   `POST /v1/workspaces/check-in {"code", "via": "qr"}` at once: the scan is
   the person's intent. Anything else is not a check-in QR.
2. **Opened from outside** (the phone's camera, a shared link): make
   `https://admin.yildizskylab.com/my-work/check-in` a Universal Link (iOS)
   and an App Link (Android) of sky-app, so the system opens the app with the
   URL. Show the code and one "Katıldım" button before sending, as the panel
   does: a link can be opened by a preview without the person. This needs
   two sides:
   - **sky-app (Mobile Lab):** the domain in the app as well. Today the app
     claims only `app.yildizskylab.com` (iOS `applinks:app.yildizskylab.com`
     in `Runner.entitlements`, Android's `autoVerify` intent filter for that
     host). It would add `applinks:admin.yildizskylab.com` (and
     `sandbox-admin.…` for the sandbox build) and an Android intent filter
     for `https://admin.yildizskylab.com` with `pathPrefix="/my-work/check-in"`.
   - **The panel (core-frontend):** serve
     `/.well-known/apple-app-site-association` (sky-app's Team ID and bundle
     id, path `/my-work/check-in`) and `/.well-known/assetlinks.json`
     (package name and signing certificate SHA-256): Mobile Lab gives the
     ids, the panel's owner adds the files.

   Without the app, the same link will open the panel's page, which works
   on its own.
3. Do not put sky-app's custom scheme (`com.yildizskylab.app:`) in the
   QR: a person without the app could not open it.

## Absence notice

```
PUT /v1/workspaces/7d1c…/meetings/{meetingId}/absence-notice
{"note": "Sınav haftası"}
→ 200 {"note": "Sınav haftası", "at": "2026-12-01T08:40:00Z"}

DELETE /v1/workspaces/7d1c…/meetings/{meetingId}/absence-notice
→ 204
```

The person themselves, in the meeting's scope (`403` otherwise), while it is
`scheduled` or `open` (a `PUT` after the close or a cancel is
`409 meeting_not_editable`, a `DELETE` then `404`). One line of at most 200 characters (`400 workspace_invalid` longer); no reason field.
Tell the person not to write health details there: the status is only
Mazeretli and the note is deleted 30 days after the meeting. Sending again
replaces it.

## Tasks

The Team's id is `team.id` of the İşlerim task or of `teams`.

```
GET /v1/workspaces/7d1c…/tasks?status=published
→ 200 [{"id": "…", "teamId": "7d1c…", "seasonId": "…", "title": "Hafta 3 ödevi", "description": "CNN eğitimi; notebook ZIP içinde.",
        "dueAt": "2026-12-08T20:59:00Z", "closeAt": "2026-12-10T20:59:00Z", "submissionType": "file", "maxScore": 10,
        "leadersIncluded": false, "status": "published", "publishedAt": "…", "scope": [], "people": [],
        "createdBy": "…", "createdAt": "…", "updatedAt": "…",
        "can": {"manage": false, "review": false, "self": true, "readAssignments": false},
        "counts": {"assigned": 9, "missing": 0, "submitted": 3, "late": 0, "returned": 0, "accepted": 0, "excused": 0, "outOfScope": 0, "total": 12},
        "mine": {…their assignment, as in İşlerim, with canSubmit…}}]

GET /v1/workspaces/7d1c…/tasks/{taskId}
→ 200 {…the same task…}
```

A member reads published tasks of their scope (a task for named people only
when they are named); `mine` is `null` without an assignment. `description`
is Markdown: render it without HTML. Filters: `status`, `archived=true`
(archived tasks are left out otherwise); no paging.

Their own assignment with every version, newest first, is
`GET …/tasks/{taskId}/assignments/{userId}` with their own id:

```
GET /v1/workspaces/7d1c…/tasks/{taskId}/assignments/{sub}
→ 200 {…the assignment…, "firstName": "Ayşe", "lastName": "Y", "erased": false, "canReview": false,
       "canSubmit": true,
       "submissions": [{"id": "…", "version": 1, "kind": "file", "late": false, "submittedAt": "…", "contentRemoved": false,
                        "text": "Notebook ZIP içinde", "links": [],
                        "files": [{"mediaId": "9c3e…", "name": "odev.zip", "type": "application/zip", "size": 48213, "scan": "clean"}]}],
       "can": {"submit": true, "review": false, "comment": true}}
```

`contentRemoved: true`: the retention removed the version's files, links and
text a year after its Season; the version itself stays.

`removed: true` (beside `erased`, on an assignment and an attendance row) is
a record past the time it names a person: `userId` is `null` and the names
are empty. It is not a deleted account and not a person without a name: say
that the record no longer names a person.

## Upload and submit

A `file` task takes Media ids, so the file is uploaded first:

```
POST /v1/media
Content-Type: multipart/form-data   (purpose=team_submission, file=@odev.zip)
→ 201 {"id": "9c3e…", "name": "odev.zip", "type": "application/zip", "size": 48213,
       "purpose": "team_submission", "status": "scanning", "visibility": "private", …}
```

- At most **50 MiB**; PDF, JPEG, PNG, DOCX or ZIP, by content, not by name. A
  notebook (`.ipynb`) or a folder goes inside a ZIP. Check the size before
  sending: a request past the server's limit (50 MiB and 1 MiB for the form)
  is cut with a `413` that may carry no problem body.
- `413 media_too_large` (`maxBytes`), `415 media_type_not_allowed`
  (`allowedTypes`), `403 purpose_forbidden` (workspace off, a service
  account), `429 media_rate_limited` (`retryAfterSeconds`, `Retry-After`: the
  person's upload budget).
- The upload waits 24 hours for a submission; a file left out of the
  submission is gone after that. Nothing deletes it earlier: "removing" a
  wrong file is not sending it.

Then the submission, a new **version** each time (`201` with their
assignment, as above):

| `submissionType` | Body |
|---|---|
| `file` | `{"files": ["9c3e…", …], "text"?: "…"}`: 1–10 of their own uploads |
| `link` | `{"links": ["https://…", …], "text"?: "…"}`: 1–5 http(s) links, ≤ 500 characters each |
| `text` | `{"text": "…"}`: ≤ 10 000 characters |
| `none` | `{}` or `{"text": "…"}`: "Tamamladım" |

```
POST /v1/workspaces/7d1c…/tasks/{taskId}/submission
{"files": ["9c3e…"], "text": "Notebook ZIP içinde"}
→ 201 {…their assignment with "submissions": [{…, "files": [{…, "scan": "pending"}]}]…}
```

| Status | `code` | When |
|---|---|---|
| 400 | `workspace_invalid` + `field`, `invalid_body` | another kind's content or a limit broken (`field`: `files`, `links` or `text`); an unknown field |
| 422 | `file_invalid` | a file that is not their own `team_submission` upload, or already sent for another task (a later version of the same task may keep it) |
| 409 | `submission_closed` | past their own close |
| 409 | `assignment_accepted`, `assignment_excused` | accepted already, excused |
| 409 | `task_not_open` | archived |
| 403 | `not_in_scope` | no longer in the task's scope |
| 403 | `not_assigned` | no assignment (joined after the due) |
| 404 | — | no such task for them |

A file's `scan` is `pending` while the malware scan runs, then `clean` or
`rejected` (the file is deleted: upload a clean copy and send a new
version). Show `pending` files as waiting; there is no push when it ends:
read the assignment again.

## Conversation

```
GET /v1/workspaces/7d1c…/tasks/{taskId}/assignments/{sub}/comments
→ 200 [{"id": "…", "authorId": "…", "firstName": "Ali", "lastName": "K", "erased": false,
        "body": "Kayıp eğrisini de ekle", "decision": "return", "score": null, "createdAt": "…"}]

POST /v1/workspaces/7d1c…/tasks/{taskId}/assignments/{sub}/comments
{"body": "Eğriyi ekledim"}
→ 201 {…one entry…}
```

Oldest first. The person and their reviewers write (1–2 000 characters); a
review is an entry with `decision` (`accept` or `return`) and `score`.
`erased: true` is a deleted account: show "Silinmiş kullanıcı".
`409 task_not_open` on an archived task.

## Read link

The person opens their own file through a five-minute link:

```
POST /v1/workspaces/7d1c…/tasks/{taskId}/assignments/{sub}/files/{mediaId}/link
→ 201 {"url": "https://api.yildizskylab.com/v1/media/9c3e…/content?token=…", "expiresAt": "…"}
→ 409 {"code": "media_scanning", "retryAfterSeconds": 30, …}     (Retry-After: 30)
→ 410 {"code": "media_rejected", …}
```

Open `url` as it is, without the Bearer, within five minutes; ask for a new
one each time. Every link and every open is logged. `404` for a file that is
not one of their versions'.

## Polls

```
GET /v1/workspaces/7d1c…/polls/{pollId}
→ 200 {"id": "…", "title": "Sıradaki proje", "description": "", "kind": "ideas", "resultVisibility": "live",
       "closesAt": "2026-12-08T18:00:00Z", "status": "open", "closedAt": null, "outcome": "", "voters": 12, "resultsVisible": true,
       "options": [{"id": "…", "title": "Drone", "description": "", "link": "", "proposedBy": {"userId": "…", "firstName": "Ayşe", …},
                    "mine": 1, "result": {"support": 8, "neutral": 3, "against": 1, "score": 81}}],
       "can": {"vote": true, "addOption": true, …}, …}

PUT /v1/workspaces/7d1c…/polls/{pollId}/vote
{"optionId": "…", "value": 1}
→ 200 {…the poll…}
```

- `kind`: `ideas` (each option takes 1 support, 0 neutral or −1 against),
  `single` (one option, 1) or `multi` (any number, 1 each). `value: null`
  takes the vote back; on `single` a new vote takes the place of the one
  before.
- `mine` is their own vote, `null` without one and once the votes are deleted
  30 days after the close. Nothing says who voted or how: show no such
  thing. With few voters the counts may tell what somebody said.
- `resultsVisible` false: `result` is `null` until the poll closes; show only
  `voters`. `options` come in the order to show.
- `can.vote` false: show it without the buttons. `409 poll_closed`,
  `409 poll_archived`: read it again. `404 option_unknown`: the option was
  taken out. `can.addOption`: `POST …/options` with `title`
  (`description`, `link`); a member adds ten at most
  (`409 too_many_own_options`).

## Learning path

```
GET /v1/workspaces/7d1c…/courses
→ 200 [{"id": "c0a1…", "teamId": "7d1c…", "title": "Derin öğrenme", "summary": "On hafta", "scope": [], "completed": 1,
        "modules": [{"id": "d3f2…", "courseId": "c0a1…", "position": 1, "title": "Hafta 3: CNN", "summary": "", "startsOn": "2026-12-07",
                     "completion": "manual", "mine": {"completedAt": "2026-12-01T09:00:00Z", "source": "manual"}, …}],
        "can": {"manage": false, "complete": true}, …}]

PUT /v1/workspaces/7d1c…/modules/{moduleId}/progress       ("Tamamladım", no body)
→ 200 {…the module with "mine"…}

DELETE /v1/workspaces/7d1c…/modules/{moduleId}/progress    (takes it back)
→ 204
```

- Courses come oldest first, `modules` in the order to show; there is no
  route for one course. `summary` is Markdown. `startsOn` is the day the Team
  plans the module for, `YYYY-MM-DD` or `null`; it locks nothing.
- `mine` is the person's own completion, `null` until then; `completed` is
  how many of the course's modules they completed (of `modules.length`).
  Nobody else's progress is in the answer.
- `completion: "manual"`: show "Tamamladım" when `can.complete`. A second
  `PUT` keeps the first date, a `DELETE` with nothing to take back is `204`.
- `completion: "task"`: no button; it completes by itself once a task of the
  module is accepted, and is undone if that acceptance is. A task names its
  module in `moduleId` (`null` for none), in the list and alone. Marking one
  by hand is `409 module_by_task`, and so is taking back a `mine` whose
  `source` is `task`, whatever `completion` says by then.
- `403 not_in_scope`: they read the course but are not in its scope
  (`can.complete` false). `409 module_archived`, `409 course_archived`, and
  `404` for a module the person does not read: read the list again.

## Later

Not in core yet; the fields are not decided, so the app must not guess them:

- **Notifications**: the `team.*` kinds come to the
  SkyNotify inbox sky-app already reads; nothing new on core's side. The
  first three (`team.task.assigned`, `team.task.returned`,
  `team.task.reviewed`) go while core runs with `TEAM_TASK_NOTIFICATION=on`
  ([team-workspace.md](team-workspace.md#task-notifications)); the meetings',
  dues', polls', notices' and Leaders' each while their own setting is on
  ([team-workspace.md](team-workspace.md#work-notifications)).

This page and the contract tests grow with each of them.

## Contract tests

`internal/httpx/workspace_sky_app_contract_test.go` runs the routes above
through core's real router, authorization and PostgreSQL, as a member of a
pilot Team (`TestSkyAppContract`), and fixes:

- **Fields:** each field of the capabilities' `workspace`, İşlerim (its
  teams, meetings with `can`, `mine` and `team`, rates, tasks with their
  assignment, polls), a poll with its options, `mine` and `result`, a course
  with its modules and `mine`, a task's `moduleId`, the
  check-in, the absence notice, a task in the list and
  alone (`can`, `counts`, `mine`), the person's own assignment with its
  versions and files, the upload's `id`, `name`, `type`, `size`, `purpose`
  and `status`, the read link and a comment, by name and JSON type (a
  string, an RFC 3339 time, a UUID, a whole number, a boolean, an object,
  an array, or `null` where it says so). Extra fields pass: adding one is no
  break. `Cache-Control: no-store` on the successful answers.
- **Refusals, status and `code`:** `401` without a token or with a bad one,
  `403` for a service account; `400` for an unknown field, a `via` other
  than `code`/`qr`, a note too long, another kind's content; check-in
  `code_invalid`, `code_expired`, `not_in_scope` (when the two meetings'
  codes differ, as they do but once in a million), `rate_limited` with
  `retryAfterSeconds` and `Retry-After`, `not_expected`, `meeting_closed`;
  the notice's `meeting_not_editable`; the upload's
  `media_type_not_allowed` (`allowedTypes`); the vote's `field_invalid`
  and `poll_closed`; a module's `module_by_task` (marked by hand, and
  taken back once a task gave it) and `not_in_scope`; the submission's
  `file_invalid`, `assignment_accepted` (and `submitRefusal`),
  `submission_closed`, `not_assigned`, `task_not_open` (a comment too); the
  read link's `media_scanning` with `retryAfterSeconds` and `Retry-After`.
- **Off** (`TestSkyAppContractOff`): capabilities `mode: off` with
  `teams: []`, `404` on the routes, the upload `403 purpose_forbidden`.
- `TestWorkspaceRouteRefusalsStop`: `401` without a token on every route
  kind, `404` for a path id that is no UUID, before the body is read.

`ambiguous` cannot be reached through the API on purpose (a code collision
of one in a million), so `internal/handlers/workspace_contract_test.go`
fixes its `options` and the rate limit's rounding at the handler.

Named on this page but **not** fixed by these contract tests (read from
the code):
`assignment_excused`, a submission's `not_in_scope`, `module_archived`,
`course_archived`, `media_too_large`,
`media_rate_limited`, `media_rejected` and a file's `scan: rejected`,
`503 directory_unavailable`, the bare `413` past the body limit.

A change that breaks one of the tests is a change for Mobile Lab: update
this page and tell them.
