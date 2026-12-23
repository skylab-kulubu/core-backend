# Mobile: a person's own competitions

What the mobile app reads to list the competitions a member is in. Who lists
what and why: [competitions.md](competitions.md) "A person's own list".

## Endpoint

`GET /v1/competitions/me`

- Needs the normal Bearer access token. No parameters, no paging.
- Answers a top-level JSON array. `[]` means the person is in no competition;
  a network or parsing failure is an error, not an empty list.
- `Cache-Control: no-store`.

```json
[
  {
    "competition": {"id": "6b0c…", "name": "AGC 7. Hafta", "status": "closed"},
    "event": {
      "id": "77d8…",
      "name": "AGC Buluşması",
      "startDate": "2026-12-10T15:00:00Z",
      "endDate": null
    },
    "entrant": {"id": "90ab…", "kind": "individual", "teamName": null},
    "result": null
  }
]
```

| Field | Meaning |
|---|---|
| `competition.status` | `open` (not started), `running`, `closed` (over) or `cancelled`. Show an unknown value as neutral |
| `event.startDate`, `event.endDate` | ISO 8601 with an offset, or `null` |
| `entrant.kind` | `individual` or `team`; `teamName` is `null` for an individual one |
| `result` | the person's place in the last published result, or `null`. See **The result** below |

Every key is always there. New keys may be added; ignore the ones you do not
know.

A row is one competition, so an Event with two competitions gives two rows
(`competition.id` is unique in the list). The Event that starts last comes
first, one without a date last.

## The result

`result` is `null` until the organizers publish the result, when the person
is not in it (no score, withdrawn or disqualified) and once the competition is
cancelled. Otherwise it is their place in the last published version:

```json
{"rank": 3, "score": "50.5", "entrants": 24, "version": 1, "publishedAt": "2026-12-11T09:00:00Z"}
```

`score` is a decimal as text. `entrants` is how many entrants the result
ranks. `version` grows when a published result is corrected. While `result` is
`null` say that there is no published result; never show a score from another
endpoint.

## Errors

| Status | When |
|---|---|
| `401` | no token or an expired one: the app's normal refresh flow |
| `403` | a service account's token; a person never gets it here |

## The old endpoint

`GET /v1/competitors/me` stays as it is. The two endpoints read different
records: a competition made in the admin panel today is only in the new list.
