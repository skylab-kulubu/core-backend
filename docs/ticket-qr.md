# The Ticket QR

A Ticket's QR is signed and checked at the door ([ADR 0082](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0082-the-ticket-qr-is-signed-and-static-the-ticket-page-is-a-link-and-core-renders-the-pdf.md), [ADR 0022](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0022-door-qr-on-device-verify-online-settle.md)). Every
Ticket, a member's and a guest's, has a Ticket QR: a signed, static code the
door scans with the same camera and on the same route as the SkyPass QR. The
mail, the PDF, the ticket page and sky-app show the same code. Staff scan
it; the holder never scans it. This page is the contract the scanner
(sky-app, Mobile Lab) builds on.

## The code

```text
header  {"alg":"ES256","kid":"tk-e1","typ":"JWT"}   (tk-e2, … after a key rotation)
payload {"sub":"<ticket id>","evt":"<event id>","qv":<QR version>,"exp":<unix seconds>}
```

- **No personal data:** two ids and two numbers. About 300 characters, QR
  version 12–13 at error correction M: readable on a phone and at 3 cm on
  paper.
- **Static.** It is signed deterministically (RFC 6979): the same Ticket,
  QR version and Event dates always give the same string, wherever it is
  shown. It changes when the panel renews the link (`qv` + 1) or
  the Event's dates change (`exp`). Core never stores it; it is signed when
  shown.
- **`exp`:** a day after the Event ends (its end date, else a day after its
  start: [ADR 0066](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0066-event-status-is-stored-and-copies-start-as-drafts.md)). An Event with no date never ends; its codes expire a
  year after the Ticket was written.
- **Key.** ES256 (P-256), derived from the SkyPass signing key with
  HKDF-SHA256 (RFC 5869, info `skylab ticket-qr es256 v1`, 40 bytes reduced
  to a scalar): no new secret, and the SkyPass key itself never signs a
  Ticket QR, nor the Ticket QR key a SkyPass QR. It is `internal/ticketqr`.

## Keys: `GET /v1/skypass/jwks` (also `GET /v1/door/jwks`)

One JWKS, no sign-in, both names the same: SkyPass's key (`sp-e1`) and the
Ticket QR's (`tk-e1`; after a rotation of the SkyPass key `tk-e2` and, for a
window, the previous `tk-e1`, below). A scanner that verifies on the device
picks the key by the token's `kid`.

## At the door: `POST /v1/sessions/{sessionId}/check-in/scan`

The body is `{"token": "<what the QR says>"}`, as before.
`POST /v1/sessions/{sessionId}/check-in/skypass` is the same route under its
old name and stays: the sky-app in the stores calls it.

Core reads the token's header: a `kid` with the `tk-` prefix is a Ticket QR; anything else
goes where it went before (a SkyPass QR, a Wallet code, Google's `SPW1:…` or Apple's `aw-…`, or
`{"uid"}` for a Student card).

The order, as for SkyPass:

1. No such Session: `404`. The scanner may not take check-ins at this
   Event's door (door staff, the owning team's leaders, Privileged, team
   door scan): `403`. A draft or cancelled Event: `403 session_closed`,
   and over a day after the end too for who works the door alone
   ([The door's end](#the-doors-end)).
   All before the code is read, so a refusal says nothing about the holder.
2. The signature, with the Ticket QR key: any failure is `401
   ticket_qr_invalid` (another key, the SkyPass key, a changed body).
3. `evt` must be the Session's Event, and the Ticket must be there with its
   holder (an erased person's Ticket is not): otherwise `404`.
4. The expiry, **by the Event's dates now**, not by the code's `exp`: an
   Event moved later keeps the codes already sent working; an Event moved
   earlier ends them earlier. Past it: `401 ticket_qr_expired`, for who
   still gets past step 1 then.
5. `qv` must be the Ticket's QR version: otherwise `410
   ticket_qr_superseded`.
6. The Ticket must be active: a cancelled one is `409 ticket_cancelled`, one
   on the waiting list `409 ticket_waitlisted`; nothing is written.
7. The check-in: Ticket × Session, the same row a SkyPass scan, the
   Session QR or the desk writes. `201` with the check-in (`id`, `ticketId`,
   `sessionId`, `eventDayId`, `createdAt`, as SkyPass's, and `kind`);
   already in: `409 already_checked_in`. The Event's entry mode decides what the scan writes
   ([venue-entry.md](venue-entry.md)): `per_session` writes the Check-in
   and the day's Venue entry if there is none (`kind: "check_in"`);
   `venue` writes the day's Venue entry alone (`kind: "entry"`, `id` is the
   entry's) and a second scan that day is `409 already_entered`.

| Status | `code` | Meaning | What the scanner should show |
|---|---|---|---|
| 201 | | checked in (`kind: "check_in"`) or, in the venue mode, entered today (`kind: "entry"`) | "Giriş alındı" and the name (from `/check-ins`) |
| 409 | `already_checked_in`; `already_entered` in the venue mode | this Ticket is already in for this Session (venue: today) | "Zaten giriş yapmış" |
| 409 | `ticket_cancelled` | the Ticket is cancelled | "Bilet iptal edilmiş"; sky-app shows "Zaten giriş yapmış" for every 409 today |
| 409 | `ticket_waitlisted` | the Ticket is on the waiting list | "Bekleme listesinde"; sky-app shows "Zaten giriş yapmış" for every 409 today |
| 404 | | another Event's Ticket, or none | "Bu etkinliğe kaydı yok" |
| 401 | `ticket_qr_invalid`, `ticket_qr_expired` | not core's code, or past its Event | "Kodun süresi dolmuş" |
| 410 | `ticket_qr_superseded` | the link was renewed; `detail`: "Bu bilet yenilenmiş; kişiden son postadaki bileti açmasını iste." | `detail`; sky-app shows its general error message today |
| 403 | `session_closed` | draft or cancelled Event, or one that ended over a day ago, as did the Session (`reason`: `event_not_published`, `event_cancelled`, `event_ended`) | as today |
| 403 | | this scanner may not take check-ins here | as today |

**Today's sky-app already sends the code; the 409 texts need a change (see b).** Its scanner sends a code only when
`DoorService.isSkyPassToken` says yes: three parts, `alg` ES256 and a
non-empty `sub`. A Ticket QR is one (a Go test mirrors the rule).

**Asked of the scanner, not urgent**:

- (a) "Tanınmayan kod" instead of "SkyPass kodu değil".
- (b) For `410 ticket_qr_superseded`: show `detail`. A `409` has more than
  one meaning: choose the text by `code`.
- (c) On-device verification and Queued check-in ([ADR 0022](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0022-door-qr-on-device-verify-online-settle.md)): the key from
  the JWKS by `kid`; for a `tk-*` kid, `evt` must be the selected Event and
  `exp` in the future. Offline, `exp` is all the device has: a code sent
  before the Event moved later may be refused offline; online core takes
  it. The queued scans go to core later with `scannedAt`
  ([offline-door.md](offline-door.md)).
- (d) The member's own Ticket QR in the app, from `/v1/tickets/me`
  (`qrToken`).

## The desk: `POST /v1/sessions/{sessionId}/check-in/resolve`

`{"query": …}` tries the Ticket's **code** first, read as a person types or
says it (`k7m2 qx9f`, `K7M2-QX9F` and `K7M2QX9F` are one code; `O` is `0`,
`I` and `L` are `1`), then the name and the e-mail. The name is read with
the Turkish letters folded (`ayse yilmaz` is `Ayşe Yılmaz`), as in the
[people search](user-accounts.md#the-people-search); an e-mail is read as it is written. A
name two people share is `409`: the desk picks one of them. A code no
Ticket of the Event has falls through to them. `GET
/v1/events/{id}/door-attendees?q=` finds the Ticket of a code alone. A code
is not a credential: it never writes a check-in by itself, only staff at the
desk do.

## The door's end

A Session's door closes a day after both the Event and the Session have
ended, by their dates now. The Event's end is its end date, else a day after
its start (an Event without dates has no end); the Session's is its end time,
else its day's end. A Session with neither ends a day after its start, else
after its day's. The later one counts: a postponed Event's door stays open
while a Session still has its old date, and an Event with no end date keeps
the door of a Session on its third day. The attendee search goes by the last
Session that is not cancelled.

From then on, who works the door alone (door staff, the owning team's
members through its door scan, the `ticket:validate` role) gets `403
session_closed` with `reason: "event_ended"` from every route of the
Session's door: the scan, the resolve, the check-in and its taking back,
the Session QR and the Session's check-in list. `GET
/v1/events/{id}/door-attendees` names the Event, so it answers as the
Event's door does: `403 event_closed` with the same `reason`. Nothing is
written.

Who runs the Event still corrects its attendance afterwards: its organizer
teams' Leaders, a Co-organizer person, whoever edits the Event or gives out
its Tickets, ADMIN and YK. A scan the door sends later is judged at the
moment it was taken ([offline-door.md](offline-door.md)).

## Taking a check-in back: `DELETE /v1/tickets/{ticketId}/sessions/{sessionId}/check-in`

The desk corrects a check-in written on the wrong Ticket. Who may take
check-ins at the Event's door may take one back (door staff of the Event,
who manages it, the owning team's members when its door scan is on), while
the door takes check-ins: a cancelled Event or a draft is refused as the
check-in is (`403 session_closed`; a draft is `404` to who may not see it),
and over a day after the end only who runs the Event takes one back
([The door's end](#the-doors-end)).
`204` with no body when the check-in is gone; `404` when the Ticket has none
at the Session, or no such Ticket or Session; `400` for a Session of another
Event; `403` for anyone else. The row is deleted: the Session's
`GET /v1/sessions/{id}/check-ins` and every count read from check-ins drop
at once, and the Ticket can be checked in again. Nothing is derived on the
Ticket itself. A certificate already issued and a feedback invitation
already sent stay. Core logs one line,
`{"event":"ticket_checkin_undo","actorId":…,"eventId":…,"ticketId":…,"sessionId":…}`
(ids only).

The door holds the check-in's own id, not its Ticket's (the `id` of
`GET /v1/sessions/{id}/check-ins` items and of the resolve and scan
answers): `DELETE /v1/sessions/{sessionId}/check-ins/{checkInId}` takes it
back by that id with the same rules, answers and log line; a check-in of
another Session is `404`.

## Forwarded codes

A static code can be photographed and forwarded. What bounds it:

- One check-in per Ticket and Session: the first scan wins, the second is
  `409`.
- The scanner shows the name of who checked in; staff compare.
- The panel renews the link: a new `qv`, the old code `410`
  online.
- Offline (Queued check-in), a renewed code can still pass until the
  scanner syncs: the accepted cost of [ADR 0022](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0022-door-qr-on-device-verify-online-settle.md)'s fail-open door.

## Key rotation

The Ticket QR key follows the SkyPass key: rotating `SKYPASS_EC_PRIVATE_KEY`
(the platform hub's `skypass-anahtar-dondurme-wizard.sh`) changes it, and
every Ticket QR already mailed or printed stops verifying. The ticket page,
the mail's QR image (fetched when the mail is opened) and the app sign with
the new key at once; a PDF saved before does not.
A pass in Apple Wallet follows the SkyPass key too: its holder adds it again
([skypass-apple-wallet.md](skypass-apple-wallet.md#ending-a-pass)).

A rotation gives the new key the **next kid** ([ADR 0082](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0082-the-ticket-qr-is-signed-and-static-the-ticket-page-is-a-link-and-core-renders-the-pdf.md)): `tk-e1` is the
first, the new one `tk-e2`, and so on, never back. Before rotating, copy the
current `tk-…` entry of the JWKS; with the new SkyPass key set:

| Variable | Value |
|---|---|
| `TICKET_QR_KID` | the new kid, `tk-e2` after the first rotation (default `tk-e1`); it stays after the window |
| `TICKET_QR_PREVIOUS_JWK` | the copied entry, one JSON object with its own kid (a public key, not a secret; an OpenBao reference in deployments, [ADR 0049](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0049-secrets-live-in-openbao-and-services-hold-references.md)) |
| `TICKET_QR_PREVIOUS_UNTIL` | when it stops (RFC 3339): the latest expiry of the codes it signed (the last Event's end plus a day; for an Event with no date, a year from its Ticket), at most 366 days ahead |

Until then core takes a code signed with either key, each under its own kid,
and the JWKS publishes both; after it, only the new one, and the two
`PREVIOUS` values can go (`TICKET_QR_KID` stays). A kid picks its key: a
code under the old kid signed with the new key is refused, and so is any
other kid. Unset: `tk-e1`, no previous key. A kid that is not `tk-e<n>`, a
previous key under the current kid, one `PREVIOUS` value without the other,
a value that does not parse or a window over 366 days: core does not start.
A scanner that verifies on the device takes every `tk-*` key of the JWKS
and picks by kid.

**A rotation for a leaked key** gives the new kid and sets no previous key:
the old key could sign anything. Holders then open their ticket page (or
the panel resends the ticket) for a new code.

## Metrics

`skylab_door_scans_total{credential="ticket_qr",outcome=…}` on `/v1/metrics`:
`checked_in`, `already`, `not_found`, `invalid`, `expired`, `superseded`,
`session_closed`, `forbidden`, `failed` (`checked_in` counts a Venue entry
the scan wrote too). `skylab_venue_entries_total{source=…}` counts the
Venue entries written: `scan`, `desk`, `attendance`. No ids, no names.

## Industry practice

Matches: a static code per ticket, first scan wins (Eventbrite); a signed
code verified offline with published keys (EU Digital COVID Certificate,
COSE_Sign1 ES256). Deviation: no rotating code (Ticketmaster SafeTix,
Google Wallet `rotatingBarcode`): the ticket has to go on a PDF and on
paper, the club's Events are free, and the door is fail-open ([ADR 0022](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0022-door-qr-on-device-verify-online-settle.md)).
