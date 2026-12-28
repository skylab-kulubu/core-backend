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
before sending. Omit `mediaIds` or send an empty array unless
[screenshots](#screenshots) are on. Core does not copy the person's e-mail address, Sky number,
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

## Screenshots

`PROBLEM_REPORT_IMAGES` defaults to `off` and takes effect only with
`PROBLEM_REPORTS` on. With it off, every route and answer is the same as
without screenshots: the routes below are absent, `mediaIds` must be empty
and the `problem_report_image` upload purpose reads as unknown
(`400 purpose_unknown`). With it on, core serves the routes below only while
[private Media](media-lifecycle.md#private-media) and the
[malware scanner](media-lifecycle.md#malware-scan) are both configured.
Otherwise an upload is refused with `422 private_media_disabled` (private
Media is off) or `422 purpose_not_available` (no scanner) before anything
about the person is checked, a report with `mediaIds` gets `400`, and
reports without screenshots keep working. Core logs at startup which of the
two is missing.

A report takes up to three screenshots, in the order the person chose.

1. Upload each one with `POST /v1/media` as `multipart/form-data`: the
   `file`, `purpose` set to `problem_report_image` and `app` set to the
   report's app (`skyapp`). Send each field once, in the body only. A
   purpose in the query string, a second `purpose` field or one in other
   letter case is refused with `400 invalid_body` and nothing is stored, so
   a screenshot never becomes a public upload by mistake. PNG and JPEG up
   to 10 MiB are accepted. Core re-encodes the image, which drops location
   and device metadata, scales it to at most 2560 pixels on the longer side
   and replaces the file name. It keeps it encrypted and private, and scans
   it for malware. The `201` answer carries the Media `id`. One person may
   upload 30 screenshots in a rolling 24 hours on each server instance,
   besides the [general upload budget](media-lifecycle.md#upload-limits);
   beyond that the answer is `429 media_rate_limited` with `Retry-After`.
2. Poll `GET /v1/problem-reports/images/{mediaId}/status` until it answers
   `{"status":"ready"}`, at most every three seconds for each screenshot.
   Each answer reads the person from Keycloak, so one person may ask 60
   times a minute on each server instance; beyond that the answer is
   `429 problem_report_image_status_rate_limited` with `Retry-After` and
   `retryAfterSeconds`. `scanning` means the scan is running and `failed`
   that the scan rejected the file, which is deleted. Only the uploader gets
   an answer, and only before the screenshot is added to a report. Anyone
   else, and any screenshot that is added, expired or unknown, gets `404`.
3. Send the ready IDs in `mediaIds` with the report. Each must be the
   person's own, clean, not yet in a report and uploaded less than 24 hours
   ago. Otherwise the whole request gets `400 problem_report_invalid` with
   `fields: ["mediaIds"]` and no report is written. A retry with the same
   `Idempotency-Key` must repeat the same IDs in the same order.

A screenshot left out of a report expires 24 hours after its upload.

To show a report's screenshots, anyone who can read the report (the reporter,
the selected team scope, YK, ADMIN and DK) calls
`POST /v1/problem-reports/{reportId}/images/links` without a body. The
`201` answer lists `{"url","expiresAt"}` in the report's order and `[]` for a
report without screenshots. Each link is issued for the caller only and
expires after five minutes. Open it with `GET` and the same person's bearer
token. Core checks access to the report again on each open: once the team
setting returns from `members` to `leaders`, or the person leaves the team,
an unexpired link stops working too. The image is always a download
(`Content-Disposition: attachment`) and each open is written to the private
Media access log. Responses carry `Cache-Control: private, no-store` and
`Referrer-Policy: no-referrer`, and the link's token is removed from the
request before it is logged. General Media routes never show a screenshot.

Deleting a report detaches its screenshots and expires them at once. See
[data lifecycle](data-lifecycle.md) for retention and account erasure.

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


## Team notices

`PROBLEM_REPORT_TEAM_NOTICES` defaults to `off` and needs
`PROBLEM_REPORTS=on`. Off, a new report writes nothing beyond itself and
nothing is sent. On, each new report counts toward a notice
(`app.problem-reported`) for the direct leaders (`LIDERLER`) of the team
that owns the app. Coordinators, the team's other members and the
`problemReportAccess` setting never add recipients: reading reports and
being told about them are separate.

- The first report after a quiet hour is due at once. Reports after that
  join one waiting notice, due an hour after the previous notice was first
  tried. An app and its team get at most one notice an hour.
- The first try freezes the count and records the leaders read then. A
  retry goes only to those of them who still lead the team. A notice with
  no leader left is settled as skipped.
- The notice carries `AppName`, `Count` and `PanelUrl` only: no report
  text, no reporter, no report ID. It goes by e-mail and inbox. Load the
  template `app.problem-reported` into SkyNotify before turning the switch
  on: while SkyNotify does not know the type, core tries for 24 hours and
  then drops the notice, with a `WARN mail outbox` line and a count on
  `skylab_outbox_given_up_total{outbox="mail_outbox",reason="expired"}`.
- A retried report (`Idempotency-Key`), a refused one and a rate-limited
  one count nothing.

`PanelUrl` is `PANEL_URL` followed by `/problem-reports`
(`problemreport.TeamNoticePanelPath`), the panel's list of reports with the
open ones shown. A notice names no report, so the link opens the list and
not one report. Release that page before turning the switch on: a panel
without it answers 404. SkyNotify's inbox link for `app.problem-reported`
must name the same path.

An app without a name in `problemreport.appNames` keeps the switch from
turning on, as it does for answers.

Notices go through the [mail outbox](mail-outbox.md#team-notices). Turning
the switch off stops new notices. A waiting one is sent once a core with
the switch on runs again, or expires 48 hours after its first report.
