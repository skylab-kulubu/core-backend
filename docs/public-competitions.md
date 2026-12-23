# Public competition results

The club's sites read published results here without a sign-in. The
organizers' side, publishing and hiding a name included, is
[competitions.md](competitions.md) ("Result publication").

| Read | What |
|---|---|
| `GET /v1/public/competitions` | the Competitions with a public result, the latest published first, a page at a time |
| `GET /v1/public/competitions/{slug}` | one of them with its rows |
| `GET /v1/public/series/{slug}` | a [Series](#series): its periods and Seasons |
| `GET /v1/public/series/{slug}/leaderboard` | the Series' table of a period or a Season |
| `GET /v1/public/series/{slug}/competitions` | the published results of a period |

## The switch

`PUBLIC_COMPETITIONS` is `off` unless set: every read answers `404`, and core
keeps nothing in memory for them. **Turn it `on` only once the club's published
privacy notice says that a competition's result page shows an entrant's name,
place and score, in a contest of questions which ones were solved and the
penalty time, and a Series' table their total.** Every published result whose
`publicResults` is on (the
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
{ "rank": 1, "displayName": "Ayşe Işık", "score": 50.5, "awards": ["Birincilik"] }
```

| Field | |
|---|---|
| `rank` | the place; equal ones share it |
| `displayName` | the name as it was when the version was published; `Silinmiş kullanıcı` once the account is deleted or its deletion is asked for, `Gizli yarışmacı` once the person objected, in this result or in its whole Series ([competitions.md](competitions.md) "A hidden name"): the answer does not say which, nor why. The place and score stay, with `solved` and the penalty time; `items` go with the name. |
| `score` | the points, penalties and bonuses in them |
| `awards` | the names of the awards won, as they were when the version was published; empty without one |
| `teamName` | the team's, absent for a person and once the team's name is hidden |
| `members` | the names of who was in the team, each as `displayName`, hidden in the Series included; absent for a person |
| `solved` | how many questions were solved |
| `penaltyTime` | in minutes, what puts the lower one ahead when the scores are equal (`icpc`) |
| `penaltySeconds` | the same in seconds (`atcoder`); a row has one of the two at most |
| `items` | the questions, `{ "key": "A", "solved": true }` each: the same ones in the same order on every row that has them. Absent on a row whose name is gone: whoever alone solved a question would be known by it |

A team's row shows its name and every member's. The notice people read before
they enter a team Competition says so.

`solved`, the penalty time and `items` are there only in a Competition scored by
questions ([competitions.md](competitions.md) "Questions and verdicts"), and the
penalty time only when its rules have one:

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

## Series

A Series ([competitions.md](competitions.md) "Series") is read by its `slug`
once an organizer made it `public`, and while it is not archived. Anything
else is `404 not_found`, the same as a slug nobody has.

**Its table and lists hold only the results that are public by themselves**
("What is public"). A round whose `publicResults` is off, archived or of a
cancelled Event adds nothing to a total, to `rounds` or to a place. So the
table may differ from the organizers', which counts the rounds they keep
inside too.

### `GET /v1/public/series/{slug}`

```json
{
  "name": "AGC",
  "ownerTeam": { "code": "AGC", "displayName": "AGC" },
  "periods": [
    { "slug": "2026-guz", "name": "2026 Güz", "startsOn": "2026-09-15", "endsOn": "2027-01-31" }
  ],
  "seasons": [{ "id": "7a0c6a52-5d0c-4c39-9d0a-0b6f5f0f7d11", "name": "2026-2027" }],
  "currentPeriod": "2026-guz"
}
```

- `periods` come earliest first and share no day. `currentPeriod` is the
  `slug` of the one today is in (in Istanbul), else of the last one that ended;
  `null` when none has begun.
- `seasons` are the Events' Seasons, only those with a public result and not
  archived.

### `GET /v1/public/series/{slug}/leaderboard`

`?period=<slug>` or `?season=<id>`; both together, or a `season` that is not a
UUID, is `400 invalid_query`. Without either: the current period, or all the
results while no period has begun. An unknown period is
`404 period_not_found`; an unknown Season is an empty table.

```json
{
  "period": { "slug": "2026-guz", "name": "2026 Güz", "startsOn": "2026-09-15", "endsOn": "2027-01-31" },
  "seasonId": null,
  "rows": [
    { "rank": 1, "displayName": "Ayşe Işık", "total": 140.5, "rounds": 3 },
    { "rank": 2, "displayName": "Gizli yarışmacı", "total": 40, "rounds": 1 }
  ]
}
```

- `period` and `seasonId` say what the table is of.
- `total` is computed the way the Series is set to; `rounds` is how many public
  rounds the person was in.
- `displayName` follows the rules above. Someone whose name is hidden in the
  Series is one row with their own total; two such people are two rows. A name
  taken off one result alone, or gone with its account, matches nobody, so
  each such round is a row of its own.

### `GET /v1/public/series/{slug}/competitions`

`?period=<slug>`, by default the same period as the table's. The earliest Event
comes first, one without a date last; `slug` opens the result
(`GET /v1/public/competitions/{slug}`). A period has a round a week, so there
are no pages.

```json
{
  "period": { "slug": "2026-guz", "name": "2026 Güz", "startsOn": "2026-09-15", "endsOn": "2027-01-31" },
  "items": [
    { "slug": "agc-hafta-1-1f9c2e", "name": "AGC Hafta 1", "event": { "startsAt": "2026-10-01T15:00:00Z" } }
  ]
}
```

### The AGC site's table

The AGC site is a page in the browser, so it reads core with a plain `fetch`;
its origin has to be in the edge's CORS list. One read shows the current
term, another fills a period picker:

```ts
const base = "https://api.yildizskylab.com/v1/public/series/agc";

// null: nothing to show (switched off, not public, archived).
async function read(path = "") {
  const res = await fetch(base + path);
  if (res.status === 404) return null;
  if (!res.ok) throw new Error(`core answered ${res.status}`);
  return res.json();
}

const [series, table] = await Promise.all([read(), read("/leaderboard")]);
if (series && table) {
  showPicker(series.periods, series.currentPeriod);
  showTable(table.period, table.rows);
}

// The visitor picks another period; it may be gone since.
const picked = await read(`/leaderboard?period=${encodeURIComponent(slug)}`);
if (picked) showTable(picked.period, picked.rows);
```

On `null` leave the section out; on an error say that the table cannot be
read now.

## The slug

core makes it with the Competition: the name in plain letters and six random
characters. Until the first publication a new name makes a new slug, and an
organizer may give one of their own (`PATCH /v1/competitions/{id}` with
`slug`; [competitions.md](competitions.md)), which a new name then keeps.
After it the slug never changes: `409 slug_fixed`.

## Cache

- core keeps an answer in its memory for 60 seconds
  (`PUBLIC_COMPETITIONS_CACHE_TTL`, 1s to 10m) and at most 256 of them. A
  publication, a name hidden or shown again, an edited, cancelled, archived or restored
  Competition, a change of a Series or of its Competitions and a deleted
  account drop them all at once. A change of the
  Event or of a Season, an account whose deletion was just asked for, and a guest's name
  erased by the retention sweep show within that time.
- `Cache-Control: public, max-age=60, stale-while-revalidate=300`: a cache that
  keeps to it answers with a copy up to six minutes old, a name just hidden
  included, on top of core's own minute. Each cache on the way adds its own,
  and a site that keeps the answer itself is not bound by it: see **Reading it
  from a site**. A `404` carries no `Cache-Control`.
- A weak `ETag` over the whole answer; `If-None-Match` answers `304` until a
  new version or a gone name changes it.

## Limits

120 requests a minute per client address for all these reads together, then `429`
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
