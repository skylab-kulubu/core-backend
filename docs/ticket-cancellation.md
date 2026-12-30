# A Ticket's status and an operator's cancellation

A Ticket is never
deleted to cancel it: it gets a status. The holder's own cancellation
(below), the cancellation and waiting-list mails
([ticket-status-mail.md](ticket-status-mail.md)), the forms decline
([form-response-tickets.md](form-response-tickets.md)) and the waiting list
itself build on this.

## Status

| `status` | Meaning | Door, QR, PDF | Counted, told, certificate, competition |
|---|---|---|---|
| `active` | the Ticket as before | yes | yes |
| `waitlisted` | on the Event's waiting list (the waiting list writes it) | no (`409 ticket_waitlisted`; page QR/PDF `410`) | no |
| `cancelled` | cancelled | no (`409 ticket_cancelled`; page QR/PDF `410`) | no |

Columns (migration `20261124100000`, which gives up after a 5s
`lock_timeout` rather than queue Ticket reads behind a long one): `status` (default `active`; every
Ticket before the migration is active, and the release before writes active
Tickets on the new schema), `status_changed_at`, `waitlisted_at`,
`cancelled_at`, `cancelled_by` (`holder`, `operator`, `form`: Forms'
decline before 2026-11-25; a decline marks the Ticket since,
`formsRejectedAt`, [form-response-tickets.md](form-response-tickets.md)),
`cancel_reason` (at most 500 characters). A cancelled Ticket always has
`cancelled_at` and `cancelled_by`; any other has none of the three. Index
`(event_id, status)`.

Every answer that carries a Ticket carries `status`, and when cancelled
`cancelledAt`, `cancelledBy` and `cancelReason`.

## Who reads only active Tickets

Every reader that means "the Event's Tickets" or "has a Ticket" reads the
active ones (`status = 'active'`, not `<> 'cancelled'`, so the waiting list
stays out too):

- the Event's list (`GET /v1/events/{id}/tickets`, default), the holder's own
  list (`GET /v1/tickets/me`, default), the lookup (`GET /v1/tickets`) and
  "is this person registered" (`GET /v1/tickets/user/{userId}/event/{eventId}`:
  `404` for a cancelled or waitlisted Ticket, so sky-app, which shows
  "Kayıtlısın" on a `200`, offers to join again);
- the panel's resend and link renewal (`POST /v1/tickets/{id}/notification`,
  `/access-key/rotate`): `409 ticket_cancelled` (`ticket_waitlisted`), no
  audit row, no quota spent;
- unpublishing (`event_has_tickets` counts active Tickets only: an Event
  whose Tickets are all cancelled goes back to a draft);
- the door: the search lists no other; every way in (scan, SkyPass, me,
  resolve by name, e-mail, person or code, the guest's own check-in, the
  Ticket QR) finds the Ticket and refuses it with `409 ticket_cancelled` or
  `409 ticket_waitlisted`; the store itself writes a check-in only for an
  active Ticket;
- the mails: "Biletin hazır" (a queued one is dropped when the Ticket is
  cancelled, and the worker drops a Ticket that is no longer active), the
  publication's queue, the Event's cancellation and change mails, the
  feedback mails and their audience, the Event's SkyNotify list;
- certificates: the Event's attendance (`EventAttendance`, both queries, and
  the memory store's) that the list, eligibility, the attendance snapshot,
  the automatic finalization and the rescan read; the manual issue (with a
  justification too, `404`) and a queued job whose Ticket was cancelled
  since; Competition candidates and Entrants (a cancelled Ticket is no
  candidate and cannot be added);
- the dashboard's counts (applications per Event and per day).

Every status is seen by: erasure and retention (a cancelled Ticket is still
personal data; erasure also clears the operator's `cancel_reason`, which may
name the person), the single Ticket reads (`GET /v1/tickets/{id}`, the panel's
`?status=`), the ticket page (to say `ticket_cancelled`) and the
re-registration below. Check-in counts need no filter: a Ticket with a
check-in cannot be cancelled; nor, on an Event with no live Session, one
with a Venue entry. On an Event with a live Session a cancelled Ticket may
have a Venue entry: a reader of entries as attendance filters by status.

## Lists

- `GET /v1/events/{id}/tickets?status=active|waitlisted|cancelled|all`,
  default `active`; another value `400`.
- `GET /v1/tickets/me?include=waitlisted,cancelled`: the active Tickets and
  those of the statuses named; without `include` only the active ones, so an
  older sky-app sees no cancelled Ticket. An unknown status `400`. Only an
  active Ticket carries `qrToken`.

## `POST /v1/tickets/{id}/cancel`

Body (optional): `{"reason": "…", "notify": true}`; `reason` at most 500
characters (`400 cancel_reason_too_long` with `max` over), `notify` whether the holder is told (default
`false`).

- **Who:** the Ticket's holder (below), or exactly who may edit the Event:
  Privileged
  `event:manage` (ADMIN, YK), the owning team's Leaders (and those of a Team
  above it), and the members of a team whose members edit its Events by the
  Event policy (GECEKODU), on that team's Events only. DK reads only
  (`403`), as do door staff and `ticket:manage` alone. Someone else's Ticket
  is `404` to a caller who may not read it (an ordinary member, another
  team's people). A draft the caller may not see is `404`.
- **`200`** the Ticket, `status: "cancelled"`, `cancelledBy: "operator"`. A
  Ticket already cancelled answers `200` as it is (no second audit row).
- **`409 event_ended`** once the Event is over;
  **`409 ticket_checked_in`** for a Ticket that attended: one with a
  check-in (undo it first,
  `DELETE /v1/tickets/{id}/sessions/{sessionId}/check-in`), or, on an Event
  with no live Session, whose door writes no check-in, one with a Venue
  entry (undo it at the Event's door,
  `DELETE /v1/events/{id}/entries/{entryId}`). With a live Session a Venue
  entry is not attendance and stops nothing ([venue-entry.md](venue-entry.md));
  **`409 ticket_in_competition`** for a Ticket of a Competition's current
  Entrant ([ADR 0068](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0068-competitions-belong-to-an-event-and-score-through-strategies.md); a withdrawn or disqualified Entrant's Ticket may go).
- The Ticket's "Biletin hazır" mail still waiting is dropped. Its link and
  QR stay: the page says `ticket_cancelled`, QR and PDF answer `410`.
- The holder is told ("Biletin iptal edildi", `event.ticket-cancelled`,
  `CancelledBy=operator` with the reason) only when `notify` is `true` and
  `TICKET_STATUS_MAIL` is on ([ticket-status-mail.md](ticket-status-mail.md)).
- An active Ticket's place goes to the Event's waiting list in the same
  transaction: the longest waiting is promoted
  ([event-capacity.md](event-capacity.md)). Cancelling a waitlisted Ticket
  takes it off the list and frees no place.

## The holder's own cancellation

Since 2026-11-24, a
member cancels their own Ticket on the same route,
`POST /v1/tickets/{id}/cancel` (sky-app, Hesap Merkezi); a guest from the
ticket page with its key, `POST /v1/public/tickets/{key}/cancel`
([ticket-page.md](ticket-page.md)). The same rules on both:

- **Until when:** an active Ticket until the Event starts; a waitlisted one
  (leaving the list) until the Event ends; an Event with no date never
  starts. After that, or on a cancelled Event: **`409
  ticket_cancel_closed`**. The operator may still cancel until the end.
- **`409 ticket_checked_in`**, **`409 ticket_in_competition`** as for the
  operator.
- **`200`** the Ticket, `cancelledBy: "holder"` (the page answers
  `{"state":"ticket_cancelled"}` only). A Ticket already cancelled answers
  `200` as it is. The body is not read for the holder: no reason is kept,
  and the holder is always told ("Biletin iptal edildi",
  `CancelledBy=holder`) while `TICKET_STATUS_MAIL` is on.
- An active Ticket's place goes to the waiting list in the same
  transaction, as for the operator; leaving the list frees none.
- A holder who also edits the Event is the holder on their own Ticket.
- No Team audit row: the person acts on their own Ticket. The log line is
  `ticket_cancelled_by_holder` (the member's route: the request, the Ticket
  and the Event; the page's: the request only).
- `GET /v1/public/tickets/{key}` and each Ticket of `GET /v1/tickets/me`
  say `cancellable`, so the page, Hesap Merkezi and sky-app show the button
  only while it works: the rule above, and neither attendance (a check-in,
  or a Venue entry on an Event with no live Session) nor a current Entrant
  (read in one query for the whole list). No other answer carries it.
- The panel reads the same from `checkIns` and `venueAttended`: `true` on a
  Ticket of `GET /v1/events/{id}/tickets` and `GET /v1/tickets/{id}` whose
  Venue entry is its attendance, left out otherwise (the Event has a live
  Session, or the Ticket has no entry).

## `POST /v1/tickets/{id}/restore`

Same rights and `409 event_ended`. The Ticket is active again with a new
access key and the next QR version (the old link answers `404`, the old QR
`410`; the code stays), past the Event's capacity if it must (the answer
says `overCapacity: true`; [event-capacity.md](event-capacity.md)), and its
"Biletin hazır" mail is queued under the
next resend number (`…:r<n>`, [ticket-resend.md](ticket-resend.md); not
counted against the resend limits' purpose, though the row is in
`ticket_resends`) while `TICKET_CREATED_NOTIFICATION` is on. An active
Ticket answers `200` as it is; a waitlisted one is `409 ticket_waitlisted`.

## Registering again

Member apply, Apply-for-other, Guest apply and the forms report find a
cancelled Ticket of the same person and Event and reopen it, as a restore
does (new key and QR version, the mail again), under the Event's capacity
as a new registration: on a full Event it goes on the waiting list (or is
refused), from the panel past the capacity ([event-capacity.md](event-capacity.md)). Only an active (or
waitlisted) Ticket is "already there" (`409`, Guest apply's `existing`).
A guest Ticket reopened answers as written (`created`; the forms report
counts it). The forms report reopens only a Ticket Forms' own decline
cancelled (`cancelledBy: form`): a holder's or an operator's cancellation
stands against it, with no mail ([form-response-tickets.md](form-response-tickets.md)).

## Audit and logs

Both actions are Team audit rows (`ticket.cancel`, `ticket.restore`,
[team-audit.md](team-audit.md)), as the resend: the Event's team, the
Ticket's and the Event's ids, never the reason or a person. The basis is
`privileged`, else `leader` (through the nearest Team the caller leads),
else `event_editor` through the Event's team: a member who edits the Event
by the Event policy (GECEKODU). A row that
cannot be opened stops the action (`503`). The log line
(`ticket_cancelled`, `ticket_restored`) names the request, the Ticket and
the Event only.

## Rollback

Rolling back the code needs no down migration: the release before ignores
the columns (and reads a cancelled Ticket as an ordinary one until the new
release is back). The down migration drops the columns, so every cancelled
Ticket becomes an ordinary one; the audit action and basis checks stay
wide.
