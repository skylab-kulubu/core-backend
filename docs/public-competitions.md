# Public competition results

The club's sites read published results here without a sign-in. The
organizers' side, publishing and hiding a name included, is
[competitions.md](competitions.md) ("Result publication").

| Read | What |
|---|---|
| `GET /v1/public/competitions` | the Competitions with a public result, the latest published first, a page at a time |
| `GET /v1/public/competitions/{slug}` | one of them with its rows |

## The switch

`PUBLIC_COMPETITIONS` is `off` unless set: both reads answer `404`, and core
keeps nothing in memory for them. **Turn it `on` only once the club's published
privacy notice says that a competition's result page shows an entrant's name,
place and score.** Every published result whose `publicResults` is on (the
default) is then public at once, the ones published before included: look
through them first, and turn `publicResults` off on the ones that should stay
inside. Any other value stops startup. The `slug` of a Competition exists
either way.

## What is public

Only the last published version, and only when all of this holds:

- the Competition has one, its `publicResults` is on, it is not archived and
  not cancelled;
- its Event is published (neither a draft nor cancelled) and not archived.

Anything else is `404 not_found`, the same as a slug nobody has: the answer
does not tell which. A score written after the publication is not in the
answer until a new version is published.

The answers carry the fields below and no other. An account, Ticket, Entrant,
Event or Competition id, an e-mail, a school, a photo, who scored or published
and the reason of a correction are never in them.

## `GET /v1/public/competitions`

Query (each optional):

| Parameter | |
|---|---|
| `ownerTeam` | the code of the Event's Owner team. An unknown one is an empty page. |
| `eventId` | the Event. An unknown one is an empty page; not a UUID is `400`. |
| `series` | the Series. None exists yet, so any value is an empty page. |
| `limit` | 1 or more, 20 by default; more than 100 is 100. |
| `cursor` | `nextCursor` of the page before. |

`400 invalid_query` names the parameter it cannot take in `param`.

```json
{
  "items": [
    {
      "slug": "agc-hafta-1-1f9c2e",
      "name": "AGC Hafta 1",
      "event": { "name": "AGC Hafta 1", "startsAt": "2026-12-01T15:00:00Z" },
      "ownerTeam": { "code": "WEBLAB", "displayName": "WEBLAB · Web Geliştirme" },
      "publishedAt": "2026-12-01T18:30:00Z",
      "version": 1
    }
  ],
  "nextCursor": null
}
```

- `event.startsAt` is `null` for an Event without a date.
- `ownerTeam.displayName` is how the club names the organizer outside the
  panel: the club's name for its boards and for no team.
- `publishedAt` and `version` are the last version's. A corrected result moves
  to the front of the list.
- `nextCursor` is `null` on the last page. It is opaque.

## `GET /v1/public/competitions/{slug}`

The same fields and `rows`, in the order of the result:

```json
{ "rank": 1, "displayName": "Ayşe Işık", "score": 50.5, "awards": [] }
```

| Field | |
|---|---|
| `rank` | the place; equal ones share it |
| `displayName` | the name as it was when the version was published; `Silinmiş kullanıcı` once the account is deleted, `Gizli yarışmacı` once the person objected. The place and score stay. |
| `score` | the points, penalties and bonuses in them |
| `awards` | the names of the awards won; always empty for now |
| `teamName` | the team's, absent for a person |

## The slug

core makes it with the Competition: the name in plain letters and six random
characters. An organizer may change it (`PATCH /v1/competitions/{id}` with
`slug`; [competitions.md](competitions.md)) until the first publication, never
after: `409 slug_fixed`.

## Cache

- core keeps an answer in its memory for 60 seconds
  (`PUBLIC_COMPETITIONS_CACHE_TTL`, 1s to 10m) and at most 256 of them. A
  publication, a hidden name, an edited, cancelled, archived or restored
  Competition and a deleted account drop them all at once. A change of the
  Event, and a guest's name erased by the retention sweep, show within that
  time.
- `Cache-Control: public, max-age=60, stale-while-revalidate=300`: a cache in
  front may show an answer up to six minutes old, a name just hidden included.
- A weak `ETag` over the whole answer; `If-None-Match` answers `304` until a
  new version or a gone name changes it.

## Limits

120 requests a minute per client address for both reads together, then `429`
with `Retry-After`. The address is only counted in memory; it is neither
stored nor logged. An `Authorization` header is not read: the answer is the
same to anyone.

## Reading it from a site

On the server, so that visitors share one request a minute:

```ts
const res = await fetch(
  "https://api.yildizskylab.com/v1/public/competitions?ownerTeam=AGC",
  { next: { revalidate: 60 } },
);
```

A page that reads it in the browser needs its origin in the edge's CORS list;
core sends no CORS header.
