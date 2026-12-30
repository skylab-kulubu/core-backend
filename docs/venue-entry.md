# Venue entry and the door's mode

CONTEXT: "Entry mode",
"Venue entry".

A **Venue entry** is a Ticket entering the venue on a day: one a Ticket a
day. A **Check-in** is attendance at a Session. They are separate: on an
Event with a live Session a Venue entry is never counted for a certificate
(the certificate rule reads Check-ins alone), and a Check-in never needs a
Venue entry first. On an Event with no live Session the Venue entry is the
only attendance there is, and the certificate rule counts it
([certificate-rule.md](certificate-rule.md), "An Event with no Session").
The Event's feedback form goes by the same measure
([event-feedback.md](event-feedback.md)), and so does the refusal to cancel
a Ticket that attended ([ticket-cancellation.md](ticket-cancellation.md)).
In core the measure is `event.VenueAttendedSQL`.

## The door's mode: `entryMode`

`events.entry_mode` is what a door scan writes:

| `entryMode` | `effectiveEntryMode` | A scan at a Session's door writes |
|---|---|---|
| `null` (automatic, every Event before this) | `venue` without a live Session, else `per_session` | as the effective mode |
| `"per_session"` | `per_session` with a live Session, else `venue` | the Check-in to that Session, and the day's Venue entry if none yet |
| `"venue"` | `venue` | the day's Venue entry alone; the Sessions take their attendance by the attendance QR (or a scan that asks for it, below) |

A live Session is one that is not archived or cancelled, on a day that is
not archived. An Event with none can only work as `venue`: its door is the
Event's (below).

- The Event's answer carries both: `entryMode` (stored; `null` is
  automatic) and `effectiveEntryMode` (now). The public `Resource` and the
  door's Event list carry `effectiveEntryMode`.
- `POST /v1/events` and `PUT`/`PATCH /v1/events/{id}` take `entryMode`:
  `"per_session"`, `"venue"`, or `null` back to automatic. A body without
  it keeps it. Anything else is `400`.
- A copy keeps it (it is how the Event is run).

## The day

`entry_date` is a Europe/Istanbul calendar day: the **venue day**. A night
that runs past midnight (GECEKODU, 19:00 → 07:00) is one venue day, so a
person scanned at 20:00 and again at 01:00 has one entry (the second is
`409 already_entered`).

- At the Event's door (and the day's list without `date`): the EventDay
  whose window holds the moment of the scan (its start up to its end, or
  24 hours from its start without an end) gives its start day and
  `event_day_id`. With no such EventDay, an Event that lasts 24 hours or
  less (one with no end counts as 24 hours) gives its start day. Otherwise
  the scan's calendar day: on an Event of several days, a scan between two
  EventDays' windows has no `event_day_id`.
- With a Session Check-in, or a scan at a Session's door: the Check-in's
  EventDay's start day, `event_day_id` that EventDay. An EventDay with no
  start falls back to the rule above at the Session's start (the moment of
  the write without one).

So the door at 01:00 and the 02:00 Session's attendance QR write one entry,
the night's. The summary counts by the stored day: a night is one row.

## Who writes what

| Way in | `per_session` | `venue` |
|---|---|---|
| Door scan at a Session, `POST /v1/sessions/{id}/check-in/scan` (and `/skypass`): Ticket QR, SkyPass, Wallet, card | Check-in + the day's entry if none (`scan`) | the day's entry alone (`scan`), `201 {…, "kind":"entry"}`; a second that day `409 already_entered` |
| The same scan with `"checkIn": true` (the panel's door at a Session its staff chose) | as without it | Check-in + the day's entry if none (`scan`), `201 {…, "kind":"check_in"}`; the Session again `409 already_checked_in` |
| Event door scan, `POST /v1/events/{id}/entries/scan` | the day's entry (`scan`) | the same |
| Attendance QR, `check-in/me`, `check-in/guest` | Check-in + the day's entry if none (`attendance`) | the same |
| Session desk, `check-in/resolve`, and `POST /v1/tickets/{t}/sessions/{s}/check-in` | Check-in + the day's entry if none (`desk`) | the same |
| Event desk, `POST /v1/events/{id}/entries/resolve` | the day's entry (`desk`) | the same |
| Walk-in, `POST /v1/events/{id}/entries/walk-in` ([walk-in.md](walk-in.md)) | the Ticket alone | the Ticket and the day's entry (`walk_in`; `desk` for a Ticket it found) |

- Nobody is refused attendance for not having been scanned at the door:
  the Check-in writes the missing entry in the same statement.
- Only an `active` Ticket enters: a cancelled or waitlisted one gets
  neither a Check-in nor an entry (`409 ticket_cancelled` /
  `ticket_waitlisted`).
- `by_user_id` is the door staff who wrote it when that is an active
  account; a principal without one (a service) writes it with none.
  Account erasure clears it. The entry names no person: it lives as long as
  its Ticket ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md)) and an erased person's Ticket keeps its entries,
  anonymous.

## Who wrote it

A Check-in keeps, as its Venue entry does, how it was written and who
wrote it (migration `20261128120000`):

| `ticket_checkins.source` | Written by |
|---|---|
| `scan` | a staff scan at a Session's door (Ticket QR, SkyPass, Wallet, card; an offline scan sent later too) |
| `desk` | the Session desk (`check-in/resolve`, `POST /v1/tickets/{t}/sessions/{s}/check-in`) |
| `self` | the person: the attendance QR, `check-in/me`, `check-in/guest` |

- `ticket_checkins.by_user_id` is the door staff who wrote it when an
  active account (none for `self`), the same current-identity link as
  `venue_entries.by_user_id`: account erasure clears it.
- A Check-in written before the migration has neither (`NULL`); nothing
  is guessed into the rows. Its Venue entry, when the Check-in wrote one
  (`check_in_id`), still says `attendance` or `desk` and who.

## Taking back

What the door takes back is not destroyed (Deletion lifecycle): the row
leaves its table and goes to `door_undos` in the same transaction, as it
was (kind `check_in` or `entry`, the Ticket, the Event, the Session or the
day, its source, who wrote it and when) with `undone_at` and `undone_by`
(who took it back, when an active account). Every reader of the Check-ins
and the Venue entries (the door, the certificate rule, the reports, the
exports, the mails) reads only what stands, so the Ticket can be checked in
again the same day: that is a new row, and the one taken back stays in
`door_undos`. The door staff statistics count them. A taken-back row
lives as long as its Ticket and goes three years after `undone_at`
([retention-sweep.md](retention-sweep.md), `door_undos_age`); account
erasure clears its two people.

- **A Check-in** (`DELETE /v1/tickets/{t}/sessions/{s}/check-in`,
  `DELETE /v1/sessions/{s}/check-ins/{id}`): the entry that Check-in wrote
  (`attendance` or `desk`) goes, unless the Ticket has another Check-in that
  day, which then holds it (and takes it back when it is undone itself). A
  scanned entry (`scan`) stays.
- **A scan in the venue mode**: its answer's `id` is the entry's, and
  `DELETE /v1/sessions/{s}/check-ins/{id}` takes that entry back with the
  same rules, so the door's undo works in either mode.
- **An entry at the Event's desk**: `DELETE /v1/events/{id}/entries/{entryId}`,
  `204`; `404` when there is none (or it is another Event's). The day's
  Check-ins stay: attendance does not depend on the door.

## The Event's door (no Session picked)

For an Event without Sessions this is the only door; any Event has it.

| Route | Body / query | Answer |
|---|---|---|
| `POST /v1/events/{id}/entries/scan` | `{"token"}` (Ticket QR `tk-*`, SkyPass QR, Wallet `SPW1:…`) or `{"uid"}` (card) | `201 {"id","kind":"entry","entryDate","eventDayId"?,"source","name","createdAt"}` |
| `POST /v1/events/{id}/entries/resolve` | `{"query"}` (Ticket code `XXXX-XXXX`, name, e-mail) or `{"personId"}` | as scan, `source: "desk"` |
| `DELETE /v1/events/{id}/entries/{entryId}` | | `204` |
| `GET /v1/events/{id}/entries/summary` | | `{"days":[{"date","eventDayId"?,"total","bySource":{"scan","desk","attendance","walk_in"}}]}` |
| `GET /v1/events/{id}/entries?date=YYYY-MM-DD` | the venue day now falls on without `date` | `[{"id","kind","entryDate","eventDayId"?,"source","name","createdAt"}]`, newest first |

No answer carries the Ticket's id or an e-mail, as the door's other
answers. `attendance` in the summary is who came in without being scanned
at the door that day.

The order, as the Session door's, all before any code is read:

1. No such Event, or a draft the caller may not see: `404` (the list's
   `date` is read after the door's rule: a bad one is `400
   entry_date_invalid`). An archived Event is `404` to read (summary,
   list), as its Tickets are; to write it is step 2's `event_archived`.
2. To write: a draft, a cancelled or archived Event, or one that ended over
   a day ago (the Ticket QR's own window): `403 event_closed` with
   `reason` (`event_not_published`, `event_cancelled`, `event_archived`,
   `event_ended`).
3. To write, the caller must be able to take check-ins at the Event's door
   (door staff, the owning team's leaders, Privileged, team door scan):
   else `403`. To read (summary, list) who may read the Event's Tickets
   reads too (DK).

Then the code, with the Session scan's answers: `401 ticket_qr_invalid` /
`ticket_qr_expired`, `410 ticket_qr_superseded`, `410
skypass_apple_pass_revoked` for a revoked Apple Wallet pass, `404` for
another Event's Ticket or none. A second entry the same day is `409 already_entered` with
`name` (who is already in). The desk: `404` none, `409 ambiguous_match`
(title "Ambiguous Match") more than one, `400 door_query_required` for
neither `personId` nor `query`, `400 door_target_invalid` for a `personId`
that is not a UUID, `400 invalid_body` for a body that is not JSON
([problem-codes.md](problem-codes.md)).

Each entry and undo at the Event's door logs one line:
`{"event":"venue_entry","actorId":…,"eventId":…,"source":…}` and
`{"event":"venue_entry_undo","actorId":…,"eventId":…,"entryId":…}`; no
names.

A scan sent later by an offline door carries `scannedAt`: the venue day,
the Event's door window and the Ticket QR's expiry are read at it, and a
Ticket already in answers `200 {"duplicate": true, …}` instead of `409`
([offline-door.md](offline-door.md)).

## The Session's door activity

`GET /v1/sessions/{id}/check-ins` lists the Session's Check-ins
(`kind: "check_in"`). In the venue mode it lists the day's Venue entries
too (`kind: "entry"`, `sessionId` the Session asked for), newest first,
`total` counting both: the door shows who came in today.

`?kind=check_in` lists the Session's Check-ins alone in either mode, and
`total` counts them alone: the panel's door counts a Session's attendance
by it, apart from the day's entries (`GET /v1/events/{id}/entries`).
Another `kind` is `400 invalid_query` (`param: "kind"`). Without it the
answer is as above (sky-app reads it).

Who works the door alone reads it, and writes at the Session's door, until a
day after the Event and the Session have ended
([ticket-qr.md](ticket-qr.md#the-doors-end)). A Session with no end ends a
day after its start, else after its day's.

## sky-app

- Today's sky-app picks a Session and calls `check-in/scan`; nothing breaks.
  In the venue mode the answer is `201` with `kind: "entry"` (its fields
  are the same) and `409` for a second scan that day; its texts stay right.
- An Event without Sessions cannot be scanned by today's sky-app (it needs
  a Session): the Event's door routes above are the contract for a new
  version, which reads `effectiveEntryMode` from the door's Event list.

## Metrics

`skylab_venue_entries_total{source="scan"|"desk"|"attendance"}` on
`/v1/metrics`: entries written. No ids, no names.
