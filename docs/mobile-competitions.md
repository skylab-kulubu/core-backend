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
`null` say that there is no published result; the only other score to show is
the table's, below.

The first version may come with a notification, `competition.result-published`
([competitions.md](competitions.md#telling-the-competitors)): it says that the
result is out, not what it is. Read this list again when the person opens it.
A guest, who has no account, gets an e-mail instead.

## The table

`GET /v1/competitions/{id}/me/leaderboard`, `{id}` from `competition.id` above,
is the table of a competition the person is in, while the organizers show it to
them. Same token, `Cache-Control: no-store`.

```json
{
  "slug": "agc-hafta-7-1f9c2e",
  "name": "AGC 7. Hafta",
  "event": {"name": "AGC Buluşması", "startsAt": "2026-12-10T15:00:00Z"},
  "ownerTeam": {"code": "AGC", "displayName": "AGC"},
  "state": "live",
  "rows": [{"rank": 1, "displayName": "Ayşe Işık", "score": 50.5, "awards": []}]
}
```

`state`, `freezeAt`, `publishedAt`, `version`, `stage` and `rows` are as in
[public-competitions.md](public-competitions.md)
("`GET /v1/public/competitions/{slug}/leaderboard`"): `score` is a JSON number
here. In a competition with several stages the person may be missing from the
rows: they did not advance to the stage the table is of. Nothing marks the
person's own row. While `state` is `live` read it again
every ten seconds at most, and only while the screen is open.

`404` means there is no table to show: hidden, not started, or the person is
not in the competition (any more). It is no error; ask for it when the person
opens the competition, not for the whole list.

## Errors

| Status | When |
|---|---|
| `401` | no token or an expired one: the app's normal refresh flow |
| `403` | a service account's token; a person never gets it here |

## The old endpoint

`GET /v1/competitors/me` keeps its keys, types and order (the first entry
first) for the published versions of the app. It answers the person's entries
in the old record and, as entries of the same shape, their places in the last
published results:

| Key | From a published result |
|---|---|
| `id` | the entrant's id (`entrant.id` above) |
| `userId`, `eventId`, `event` | the person and the competition's Event, as before |
| `score` | the published score, a JSON number |
| `isWinner` | whether the place is 1; everyone who shares it is a winner |
| `createdAt`, `updatedAt` | when the person was entered, and when the version was published |

- An Event with two published competitions gives two entries.
- A competition without a published result, a cancelled or archived one, and a
  person who is not in the result, was withdrawn or disqualified give none. So
  `withdrawnAt` and `withdrawnBy` are never in this list, as before.
- Once an Event has a competition that left its draft and is not cancelled, its
  old entries are not shown, a result published or not. If every such
  competition is cancelled, the old entries are shown again.

A new version of the app reads `GET /v1/competitions/me` instead: the place,
the team and the competitions without a result are only there.
