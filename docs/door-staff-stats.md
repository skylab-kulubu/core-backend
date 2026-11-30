# Door staff statistics

`GET /v1/events/{eventId}/door-staff/stats`: who wrote what at an Event's
door. For the Event's organizers and YK after (or during) an Event: how
many people each door staff let in, how, when, and what they took back.
The same counts download as the attendee export's `door_staff` report
([attendee-export.md](attendee-export.md)).

## Who

- A reader of the Event's Tickets (`ticket.read`: the Privileged and the
  Privileged readers, DK among them; in each organizer team a Leader, who
  may edit the Event, or a member with the `certificate:issue` role; a
  Co-organizer person), as the attendee export: every row, and `others`.
- Who may only take check-ins at its door (its door staff, team door
  scan): their own row alone (`scope: "self"`, `others: null`). The door
  staff already read the door's counts and lists
  ([venue-entry.md](venue-entry.md)); another person's work is the
  organizers'.
- Anyone else `403`; a draft the caller may not see `404`.

## Answer

```json
{
  "scope": "all",
  "staff": [{
    "userId": "…", "name": "Elif Kaya",
    "people": {"scan": 58, "desk": 3, "walkIn": 12, "total": 73},
    "entries": {"scan": 60, "desk": 4, "walkIn": 12, "total": 76},
    "checkIns": {"scan": 0, "desk": 3, "total": 3},
    "walkIns": 12, "undone": 1, "undid": 0,
    "firstAt": "2026-11-27T16:02:00Z", "lastAt": "2026-11-27T21:40:00Z",
    "hours": [{"hour": "2026-11-27T19:00:00+03:00", "count": 31}]
  }],
  "others": {"selfEntries": 20, "selfCheckIns": 0, "unattributedEntries": 0, "unattributedCheckIns": 5}
}
```

- A row is a person named as the writer of a mark (a Venue entry or a
  Session Check-in, `by_user_id`), of a Walk-in (the Team audit record's
  `ticket.walk_in` rows that wrote a Ticket) or of a mark taken back.
  `name` is the account's first and last name, never an e-mail;
  "Silinmiş kullanıcı" for an erased account, `""` for an account without
  a name. Rows are ordered by `people.total`, most first.
- `people`: the people the person let in, each once (below), by how.
- `entries` and `checkIns` count what stands: a mark taken back is not in
  them. `entries.walkIn` is the entries written with a Walk-in (venue
  Entry mode); `walkIns` the Tickets the person wrote at the door, in
  either mode.
- `undone`: the person's marks the door took back; `undid`: the marks the
  person took back (`door_undos`, kept since migration `20261128120000`
  went live).
- `firstAt`, `lastAt`: the first and last of the person's marks and
  Walk-ins, by when the door took them (an offline scan's `scannedAt`).
- `hours`: the person's `people` by Istanbul hour (each at the moment it
  was first theirs), `hour` its start, in order; hours without one are
  left out. They add up to `people.total`.
- `others`: the marks no door staff is named on: the people's own
  (`selfEntries`: entries written by an attendance QR Check-in;
  `selfCheckIns`: the attendance QR, `check-in/me`, `check-in/guest`), and
  the door's whose writer is not known (`unattributed…`: a Check-in written
  before core kept its writer, an erased account, a service).

## People, not marks

The door counts people: a person let in is one, however many marks it
wrote. In the per-Session Entry mode a scan writes the Session's Check-in
and, the first time that day, the day's Venue entry; in the venue mode a
Walk-in writes its Ticket and the day's entry. `people` counts Tickets,
each once per door staff:

- a Ticket with a standing Venue entry the person wrote (not the people's
  own, `attendance`), by the source of their first one: `scan`, `desk`, or
  `walkIn` for a Walk-in's entry;
- a Ticket the person wrote with a Walk-in that has no standing entry by
  any door staff (the per-Session mode's, or one taken back and not
  written again), as `walkIn`.

Whoever wrote a Ticket's entry let the person in: a Walk-in another door
staff then checked in is theirs, and a Walk-in whose entry was taken back
and written again by its writer is still one person. A Ticket with entries
by two door staff (two days) is one person for each. Check-ins are
attendance, in `checkIns` apart. The panel's table and chart and the
export's Kişi column read `people`.

## Before migration `20261128120000` went live

A Venue entry has always named its door staff. A Session Check-in did not
until migration `20261128120000`: an older one is counted by the Venue
entry it wrote in the same statement (an attendance QR's is the person's
own, a desk's is its door staff's); the others (a scan's, a second
Session's the same day) are `unattributedCheckIns`. Nothing is written
into the old rows. Marks taken back before then were deleted, so `undone`
and `undid` start when the migration went live.

## Not counted

A mark taken back is counted only in `undone` and `undid`. A failed scan or
a refused Walk-in writes nothing and is not counted (the door's metrics
count those, without names).
