# Personal problem reports

`PROBLEM_REPORTS` defaults to `off`. With the switch off, Core registers
neither route. Core validates the embedded
[app register](../config/problem-report-apps.json) at startup in both modes.
It resolves the configured team in the current directory on submission.
For `skyapp` this is `/UYELER/ARGE/MOBILAB`.

Both routes use the signed-in person's bearer token. A service account
gets `403`. The reporter always comes from the session. A query parameter,
a role or a team membership cannot select another person's reports. Both
the receipt and the list carry `Cache-Control: no-store`.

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
[problem codes](problem-codes.md#personal-problem-reports).

## Read my reports

`GET /v1/problem-reports/me` returns `200` with a JSON array ordered by
`createdAt` descending, then `id` descending. The empty list is `[]`.
Each entry contains `id`, `app`, `kind`, `description`, `context`, `status`,
`answer`, `createdAt` and `updatedAt`. Until a reply exists, `answer` is
`null`. Reporter, team and responder identifiers and the key digest stay
out of both responses.
