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
place and score, and in a contest of questions which ones were solved and the
penalty time.** Every published result whose `publicResults` is on (the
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

Of a contest of questions, the answer has no field for a single submission:
that a question was tried and not solved, how often, when, and the points it
gave. Some of it can still be worked out from the score and the penalty time:

- With one question solved, the penalty time is the time of its accepted
  submission and the cost of the rejected ones before it.
- Two versions whose penalty times differ tell how many rejected submissions
  were added or taken back between them.
- By the IOI rules, the score of a row without a solved question is what parts
  of questions gave.
- What the organizers' penalties and bonuses add up to is the score less the
  solved questions' points, for whoever knows those; by the ICPC rules it is
  `score` less `solved`. The reason is never in the answer.

## `GET /v1/public/competitions`

Query (each optional):

| Parameter | |
|---|---|
| `ownerTeam` | the code of the Event's Owner team. An unknown one, or one that is no text, is an empty page. |
| `eventId` | the Event. An unknown one is an empty page; not a UUID is `400`. |
| `series` | the `slug` of a Series that is public and not archived. Any other value is an empty page. |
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
| `displayName` | the name as it was when the version was published; `Silinmiş kullanıcı` once the account is deleted or its deletion is asked for, `Gizli yarışmacı` once the person objected. The place and score stay, with `solved` and the penalty time; `items` go with the name. |
| `score` | the points, penalties and bonuses in them |
| `awards` | the names of the awards won; always empty for now |
| `teamName` | the team's, absent for a person |
| `solved` | how many questions were solved |
| `penaltyTime` | in minutes, what puts the lower one ahead when the scores are equal (`icpc`) |
| `penaltySeconds` | the same in seconds (`atcoder`); a row has one of the two at most |
| `items` | the questions, `{ "key": "A", "solved": true }` each: the same ones in the same order on every row that has them. Absent on a row whose name is gone: whoever alone solved a question would be known by it |

The last four are there only in a Competition scored by questions
([competitions.md](competitions.md) "Questions and verdicts"), and the penalty
time only when its rules have one:

```json
{
  "rank": 2, "displayName": "Ayşe Işık", "score": 1, "awards": [],
  "solved": 1, "penaltyTime": 50,
  "items": [{ "key": "A", "solved": true }, { "key": "B", "solved": false }]
}
```

- They are the published version's, as the rest: a verdict written, a question
  added or a rule changed after it is not in them.
- By the ICPC rules `score` is `solved`, plus the organizers' bonuses, minus
  their penalties. By the others they are in `score` too.
- By the IOI rules a part of a question is in `score`, and the question is
  not `solved`.
- Equal scores with the same penalty time, or without one, may still have
  different ranks: whose last accepted submission came earlier is ahead, or
  whom an organizer's `tiebreak` put there. The answer does not say so. Show
  the rows in their order and the `rank` as it is.

## The slug

core makes it with the Competition: the name in plain letters and six random
characters. Until the first publication a new name makes a new slug, and an
organizer may give one of their own (`PATCH /v1/competitions/{id}` with
`slug`; [competitions.md](competitions.md)), which a new name then keeps.
After it the slug never changes: `409 slug_fixed`.

## Cache

- core keeps an answer in its memory for 60 seconds
  (`PUBLIC_COMPETITIONS_CACHE_TTL`, 1s to 10m) and at most 256 of them. A
  publication, a hidden name, an edited, cancelled, archived or restored
  Competition, a change of a Series or of its Competitions and a deleted
  account drop them all at once. A change of the
  Event, an account whose deletion was just asked for, and a guest's name
  erased by the retention sweep show within that time.
- `Cache-Control: public, max-age=60, stale-while-revalidate=300`: a cache that
  keeps to it answers with a copy up to six minutes old, a name just hidden
  included, on top of core's own minute. Each cache on the way adds its own,
  and a site that keeps the answer itself is not bound by it: see **Reading it
  from a site**. A `404` carries no `Cache-Control`.
- A weak `ETag` over the whole answer; `If-None-Match` answers `304` until a
  new version or a gone name changes it.

## Limits

120 requests a minute per client address for both reads together, then `429`
with `Retry-After`. The address is only counted in memory; it is neither
stored nor logged. An `Authorization` header is not read: the answer is the
same to anyone.

## Reading it from a site

On the server, so that visitors share one request a minute. **Keep the `404`
too, and never answer it with the copy from before**: it is how a result that
was withdrawn, archived or cancelled goes from the site. Next's
`fetch(url, { next: { revalidate: 60 } })` does the opposite: it stores only a
`200`, so after a `404` it goes on showing the old result, names included. Keep
the value instead, with the `404` as `null`:

```ts
import { unstable_cache } from "next/cache";
import { notFound } from "next/navigation";

const readResult = unstable_cache(
  async (slug: string) => {
    const res = await fetch(
      `https://api.yildizskylab.com/v1/public/competitions/${encodeURIComponent(slug)}`,
      { cache: "no-store" },
    );
    if (res.status === 404) return null;
    if (!res.ok) throw new Error(`core answered ${res.status}`);
    return res.json();
  },
  ["public-competition"],
  { revalidate: 60 },
);

const result = await readResult(slug);
if (!result) notFound();
```

- Any other failure is thrown, not returned: Next then keeps the last answer
  and asks again.
- Next answers the first request after the minute with the copy it has and
  reads the new one behind it. So a page nobody opened for a day shows its
  first visitor what it was a day ago, and the next one what it is. Where that
  is too long, read core on every request: its own memory is made
  for it, and one server is one client address of the limit above.

A page that reads it in the browser needs its origin in the edge's CORS list;
core sends no CORS header.
