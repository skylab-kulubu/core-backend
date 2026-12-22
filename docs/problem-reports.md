# Problem reports

`PROBLEM_REPORTS` defaults to `off`. With the switch off, Core registers
no report routes. Core validates the embedded
[app register](../config/problem-report-apps.json) at startup in both modes.
It resolves the configured team in the current directory on submission.
For `skyapp` this is `/UYELER/ARGE/MOBILAB`. Core reads that one Group by
its path, never the realm's whole Group tree. While the register names a
team, renaming or deleting it is refused with `409 code_in_use` and
`records` `problem_report_app`. Moving the team out of that path is not
refused: new reports then return `503` until the register changes.

All routes use the signed-in person's bearer token. A service account
gets `403`. The reporter on submission and the owner of the `/me` list
always come from the session, regardless of query parameters or roles.
Responses carry `Cache-Control: no-store`.

## Submit a report

`POST /v1/problem-reports` takes `application/json`, up to 256 KiB.
The body may contain only these fields. Names are case-sensitive and must
appear at most once, including inside `context`. Omit optional fields
instead of sending `null`.

```json
{
  "app": "skyapp",
  "kind": "bug",
  "description": "Etkinlikler sekmesi boş kalıyor.",
  "context": {
    "appVersion": "0.2.0+14",
    "platform": "ios",
    "osVersion": "18.6",
    "device": "iPhone15,3",
    "locale": "tr-TR",
    "screen": "/calendar"
  },
  "mediaIds": []
}
```

`kind` is `bug`, `suggestion` or `other`. The description must have
10–2,000 characters after trimming surrounding whitespace. Each optional
context field allows up to 100 characters. Show these details to the person
before sending. Omit `mediaIds` or send an empty array. Attachments are
unavailable. Core does not copy the person's e-mail address, Sky number,
IP address or User-Agent from the session or headers into the report.

A new report returns `201` with a receipt.

```json
{
  "id": "5d03876d-912f-4829-b586-04d67ac06289",
  "kind": "bug",
  "status": "open",
  "createdAt": "2026-01-01T12:34:56Z",
  "answer": null
}
```

Send an optional `Idempotency-Key` header of at most 128 bytes. Core stores
a digest of the trimmed key. While the report exists, a retry by the same
person with the same key and content returns `201` with the current receipt,
including any answer. This consumes no additional quota. Different content
with the same key returns `409`. A missing or blank key starts a new submission.

The limit is five new reports per person across all apps in a rolling
24-hour window. A `429` includes the remaining wait in seconds in both
`Retry-After` and `retryAfterSeconds`. See the
[problem codes](problem-codes.md#problem-reports).

## Read my reports

`GET /v1/problem-reports/me` returns `200` with a JSON array ordered by
`createdAt` descending, then `id` descending. The empty list is `[]`.
Each entry contains `id`, `app`, `kind`, `description`, `context`, `status`,
`answer`, `createdAt` and `updatedAt`. Until a reply exists, `answer` is
`null`. Reporter, team and responder identifiers and the key digest stay
out of both responses.

## Team access

With the switch on, `GET /v1/users/me/capabilities` includes two panel
hints in `can`. When the directory cannot be read both values are false.
With the switch off both keys are absent. ADMIN, YK, DK and people with no
membership in or below the owner team are answered from their current
memberships alone. Only members of the owner team cost the owner and team
reads.

| Current membership | `problemReport.read` | `problemReport.manage` |
|---|---|---|
| ADMIN or YK | true | true |
| DK, including a DK member on the owner team | true | false |
| Eligible member of an app's owner team | true | true |
| Other people, including reporters with personal access only | false | false |

The owner team's `problemReportAccess` setting defaults to `leaders`
(leaders and coordinators). Only `members` extends access to the whole
team. Core rechecks the person's active account and current memberships
on each team request. Changing the setting or removing a member takes
effect even with an old token or cursor. Team access applies only to the
configured app and its stored owner together. A new owner cannot inherit
an earlier team's reports. ADMIN and YK keep managing, and DK keeps
reading, every report of a configured app, whichever team owned it at
submission. Their list covers all of those reports.

## List and open reports

`GET /v1/problem-reports` lists accessible applications together. Use
`app` to select one, `status` for `open` or `closed` and `limit` for the
page size (1–100, default 50). Pass the previous `nextCursor` as `cursor`.
Send each parameter at most once. Open reports come first, followed by
closed ones. Each group is ordered by creation time and ID descending.
An empty page is `{"items":[],"nextCursor":""}`. An empty `nextCursor` marks
the end. Each item has `id`, `app`, `kind`, `preview` (the first 160 characters),
`appVersion`, `platform`, `status` and `createdAt`.

`GET /v1/problem-reports/{id}` returns the fields of a personal report.
For another person's report only authorized readers receive the detail,
including `reporter` with just `id` and `displayName`. Reporters can still
open their own report after a team change. Their response omits `reporter`
even if they can also read the team list.

## Answer, close or reopen a report

`PATCH /v1/problem-reports/{id}` checks `problemReport.manage` for this
record on every request. DK and people with only personal access get
`403`. Send `application/json` up to 1 MiB. Include the exact `updatedAt`
from the last detail, preserving fractional seconds, and at least one of
`status` or `answer`. Field names are case-sensitive and unique. Unknown
fields, `null` and blank answers return `400`.

```json
{
  "updatedAt": "2026-12-19T20:50:00.123456Z",
  "status": "open",
  "answer": "Sorunu yeniden inceliyoruz."
}
```

The example reopens a closed report and changes its answer in one request.
To change a closed report's answer, reopen it first or include
`"status":"open"` in that request. An open report can be answered and
closed together. Sending only `status` (`open` or `closed`) preserves the
answer. Surrounding whitespace is ignored when comparing answers.

A successful request returns `200` with the complete current detail.
An unchanged answer and status preserve `updatedAt`. An outdated revision
returns `409 problem_report_changed` even on a retry. Read the detail
again and review the current answer before resubmitting. Only a first
answer or a different answer queues a notice for the reporter. It carries
the answer as it stands when it is sent: an answer corrected before its
notice went is told once, with the latest text, and one corrected
afterwards is told again.

The notice, `app.problem-answered`, goes through the
[mail outbox](mail-outbox.md#problem-report-answers) and names the app the way
`problemreport.appNames` does. Each app in the register needs that name.
An app without one keeps answer delivery off at startup
(`problem reports: on (answer delivery OFF, …)`), and a test checks both
lists against each other.
