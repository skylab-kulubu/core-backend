# Public Event reads: the past list and the calendar feed

The club site's Etkinlikler page and the teams' sites read the Events here
without a sign-in.

Two reads, both answering what anyone may see and the **same to anyone**,
signed in or out (the public view: what `GET /v1/events` answers signed out):

| Read | What |
|---|---|
| `GET /v1/events?period=past` | the Events that have ended, newest first, a page at a time |
| `GET /v1/public/events.ics` | the Events not ended and those ended in the last 90 days, as an iCalendar feed (RFC 5545) to subscribe to |

The coming Events stay where they were: `GET /v1/events` signed out (the
active ones, oldest first, no paging), which this page does not change.

## Which Events

| Event | Past list | Feed |
|---|---|---|
| published, ended | yes | when it ended in the last 90 days |
| published, not ended (coming or running) | no | yes |
| cancelled | yes, ended, with `status: "cancelled"` | yes, `STATUS:CANCELLED` |
| a draft | never | never |
| deleted (archived) | never | never |
| undated (no start, no end: it never ends) | never | never |
| no start, an end | yes, ordered by its end | no (a calendar entry needs a start) |

"Ended" is core's one rule (`EndsAt`, [ADR 0066](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0066-event-status-is-stored-and-copies-start-as-drafts.md)): the end date, or a day after
the start when there is no end. Nothing is stored for it.

A cancelled Event is not hidden: the site shows it with "İptal edildi" and its
`cancelReason`, and a structured-data page says so with schema.org
`eventStatus` `EventCancelled` (a published one `EventScheduled`), the way
Google reads a cancelled event. Undoing a cancellation (`POST …/uncancel`)
makes it published again in both reads.

## `GET /v1/events?period=past`

Query (each optional):

| Parameter | |
|---|---|
| `team` | a Team code: the Events whose Owner team it is or that name it as a Co-organizer shown outside the panel (`visibility: co_organizer`), as `?team=` of the list ([co-organizers.md](co-organizers.md)). A helper team matches nothing. An unknown code is an empty page, not `404`. |
| `season` | a Season's id (`GET /v1/seasons`): its Events. An id no Season has is an empty page. |
| `limit` | 1–50, 20 by default; more is 50. |
| `before` | the `next` of the page before; none for the first page. |

`400 event_list_filter_invalid`: a `period` other than `past`; with
`period=past`, any of the panel's filters (`ownerTeam`, `managed=true`,
`drafts=include`, `active=true`, a `lifecycle` other than `current`); a
`season` that is not an id; a `before` no page gave out; a `limit` below 1 or
not a number.

Answer `200`:

```json
{
  "items": [ { "id": "…", "name": "…", "status": "published", … } ],
  "next": "MTc2NDU4…"
}
```

- `items`: newest first, by start (by end for an Event without a start), then
  by id. Each item is the Event as the signed-out list answers it (below).
- `next`: the cursor of the next page, `null` on the last. It is opaque: pass
  it back as `before`. A cursor stays valid while the Events change: an Event
  added or removed meanwhile does not repeat or skip the others.

## `GET /v1/public/events.ics`

Query: `team` and `season`, as above (an unknown team or Season is a calendar
without Events; a `season` that is not an id `400`). The address to subscribe
to: `https://api.yildizskylab.com/v1/public/events.ics`, a team's
`…/events.ics?team=WEBLAB`.

`Content-Type: text/calendar; charset=utf-8`. The calendar:

- `VERSION:2.0`, `PRODID:-//SKY LAB//core-backend//TR`, `NAME` and
  `X-WR-CALNAME` "SKY LAB Etkinlikleri"; for `?team=` the team as the site
  names it ("WEBLAB · Web Geliştirme Etkinlikleri") when core knows the code
  (it has a Turkish name, or an Event of the feed names it outside the panel),
  else the club's name: the query string is never written into the feed. YK,
  DK and ADMIN are the club. `REFRESH-INTERVAL` and `X-PUBLISHED-TTL` one
  hour.
- One `VTIMEZONE` `Europe/Istanbul` (+03:00 all year, as since 7 September
  2016). The times are Istanbul's local times with `TZID=Europe/Istanbul`; a
  time Go's zone data placed at another offset (a rule change) would be
  written in UTC instead, so it is never wrong.
- One `VEVENT` per Event that has a start, by start. At most 1000 Events
  (`CalendarMax`): beyond it the coming and running ones stay (the nearest
  first) and the ended ones go (the oldest first).

| Property | From |
|---|---|
| `UID` | `{id}@yildizskylab.com`: stable, so a client updates the entry it has |
| `DTSTAMP`, `LAST-MODIFIED` | when the Event last changed (UTC); without a `METHOD`, `DTSTAMP` is that (RFC 5545 3.8.7.2), so the feed is the same bytes until an Event changes |
| `CREATED` | when it was created |
| `DTSTART`, `DTEND` | its start and end; no `DTEND` when it has no end (the entry ends at its start: core's "a day after its start" only says when it is over) |
| `SUMMARY` | its name; "İPTAL: {name}" when cancelled (not every client shows `STATUS:CANCELLED`) |
| `DESCRIPTION` | "İptal edildi: {reason}" when cancelled, its description, then "Düzenleyen: {organizer}" and "Ortak düzenleyen: {Co-organizer teams}" as the site names them |
| `LOCATION`, `GEO` | the place's name and address; its point when it has one |
| `STATUS` | `CONFIRMED`, or `CANCELLED` |

No `ORGANIZER`, `ATTENDEE` or contact: the feed names no person. No `URL` yet:
it comes when the site's Event page has its address.

The sample `internal/event/testdata/public-events.ics` is a feed of four
Events (one cancelled, one without an end, one without a start, left out);
`TestCalendarFeed` checks the feed against it and reads it with the strict
reader in `internal/ical/icaltest` (CRLF, 75-octet folding, the content line
grammar, `UID`/`DTSTAMP`/`DTSTART`, `TZID`s defined, TEXT escapes).

## An Event in the public view

Each past item is the Event's JSON as `GET /v1/events` answers it signed out.
What a site reads:

| Field | |
|---|---|
| `id`, `name`, `description` | |
| `status` | `published` or `cancelled`; `cancelledAt`, `cancelReason` when cancelled |
| `startDate`, `endDate` | RFC 3339, UTC; either may be missing |
| `location`, `locationAddress`, `locationLat`, `locationLng`, `mapImageUrl` (+ `mapAttribution`, `mapAttributionUrl`) | the place ([event-location.md](event-location.md), [event-map.md](event-map.md)) |
| `coverImageUrl`, `coverImageSizes`, `coverColors` | the cover; `images` the gallery ([media-lifecycle.md](media-lifecycle.md)) |
| `ownerTeam`, `organizerName` | the Owner team's code and who organizes it as the site says it: the club's name for YK, DK, ADMIN and none, else "WEBLAB · Web Geliştirme" |
| `coOrganizerTeams`, `coOrganizerNames` | the Co-organizer teams shown outside the panel, never a helper team |
| `seasonId` | its Season |
| `fileCount`, `videoCount` | how many files and videos its detail (`GET /v1/events/{id}`) lists |

Never in it, as in every signed-out answer: a person (door staff, the
Co-organizer people, who published or cancelled it), a helper team, the
attendee and ticket notes, the Ticket counts, `viewer`. The tests
(`TestPastEventsList`, `TestPublicEventsCalendar`) write an Event that has all
of them and look for each in both answers.

## Caching and budget

- `Cache-Control: public, max-age=300` and an `ETag` on both; a request with
  `If-None-Match` gets `304` while nothing changed. A site keeps an answer
  five minutes (Next.js `revalidate: 300`).
- A budget per client address: 120 requests a minute for the past list and
  120 for the feed (`429` beyond), as the other public routes
  ([client-ip-trust.md](client-ip-trust.md)). The panel's and the apps' lists
  on `GET /v1/events` (any other query) have none, as before.

## Code

`internal/event/public_list.go` (queries, cursor, service),
`public_list_postgres.go` (SQL), `calendar.go` (the feed),
`internal/ical` (content lines), `internal/handlers/public_events.go`
(routes). No migration: the reads use the columns and indexes there are.
