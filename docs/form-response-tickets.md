# Form response tickets

**Core writes the Ticket an answer to an Event's form earns; the forms service
only reports its answers.** Forms knows nothing about Events. It reports every
answer to every form, and core decides from its own Events which answers are
applications.

An Event lists a form through `formUrl` or one of its `extraFormUrls`: the
form is the first UUID path segment of the address (`event.FormIDFromURL`),
with or without an alias. An Event's feedback form (`feedbackFormUrl`) is
not listed: its answers write no Ticket ([event-feedback.md](event-feedback.md)).
Archived Events list nothing. A form is listed by one current Event only, a
draft or an ended one too: binding it to a second is `409 form_in_use`
([ADR 0069](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0069-feedback-forms-write-no-tickets-and-go-to-checked-in-attendees.md); [event-feedback.md](event-feedback.md#one-place-per-form)).
A form two Events listed before that rule stays on both until one lets it
go; its answers write the Tickets of those of them still open (below).

Forms' `core.forms` events (`forms.response.created` and
`forms.response.status_changed`, with `EVENTS_FORMS_ENABLED=true`;
[integration-events.md](integration-events.md#coreforms-forms-events))
bring its answers. They carry no guest's name or e-mail (core reads them
from Forms) and the invite code as the `davet` hidden field. The pull from
Forms' list (the daily catch-up, [form-pulls.md](form-pulls.md)) takes the
same rule. With `EVENTS_FORMS_ENABLED=true` every way in also keeps the
answers that earn no Ticket now as Unticketed respondents (pending in Forms,
or the Event's "Otomatik bilet gönder" off), for the organizer to send
([form-respondents.md](form-respondents.md)); off, the rule alone, as below.
All end in `ticket.Service.RecordFormResponse`; what this page says of an
answer holds for each. An accepted answer that names nobody (no `userId`,
no guest) to a form an Event maps gets the guest its mapped answers give
([form-mappings.md](form-mappings.md)).

An answer, as the rule reads it (`ticket.FormResponse`):

| Field | Meaning |
|---|---|
| `responseId` | the answer's id in Forms |
| `status` | `pending` (waits for review), `accepted` (needs no review, or approved), `declined` |
| `userId` | the person who answered signed in; wins over the guest |
| guest | `{ firstName, lastName, email }` a guest typed into the form's identity fields, read from Forms; a guest without an e-mail counts as no respondent |
| invite | optional: the feedback invite's code the answer came with (the `?davet=` of the mail's link), for a feedback form only; an unknown one, another form's, or one longer than 64 characters is ignored; never logged ([event-feedback.md](event-feedback.md)) |
| `submittedAt` | optional: the moment Forms first took the answer; judged against the Event's registration closure, see below. A time later than core's now counts as now |

A pending answer is not read further; a declined one only cancels what the
same answer earned (below). Core neither stores nor logs an answer that no
Event lists: it writes nothing for it, and the answer's log line (below)
carries only ids, the status and the outcome, never who answered.

## Registering directly on an Event with a form

A form does not close the Event's other ways in: no way to register looks
at `formUrl`, `extraFormUrls` or `externalRegistrationUrl`. Core reads them
to tie Forms' answers to the Event (the forms), to show someone without a
Ticket at the guest self check-in where to register
(`externalRegistrationUrl`, else `formUrl`,
[guest-self-check-in.md](guest-self-check-in.md)) and to say on the
dashboard whether the Event has a form, or lacks any of them.

- **Member apply** (`POST /v1/events/{eventId}/applications/me`, the app's
  "Katıl") writes the Ticket at once on an Event with a form too, by the
  same rules as on any Event: published, applying open (`registrationOpen`),
  room left or the waitlist. No answer is asked for and none is waited
  for: the form's review does not stand in its way.
- That Ticket has no answer (`formsStatus` none). An accepted answer the
  same person sends **signed in** finds it already there and writes
  nothing: it does not take the Ticket over, so a decline afterwards does
  not mark it, and the person holds one Ticket.
- An answer sent **as a guest** is another holder to core: it looks for a
  guest Ticket under the e-mail typed, not for the member's. A member who
  registered with "Katıl" and then fills the form without signing in gets a
  second, guest Ticket, and takes a second place.
- The panel's "Katılımcı ekle" and the operators' Guest apply do the same.
- Applying closed by its organizer, by hand or by the deadline, stops
  Member apply at once. Of the form's answers it stops those sent after the
  closure: an answer sent in time and accepted later still earns its
  Ticket, as does one that does not say when it was sent (below;
  [event-registration-closure.md](event-registration-closure.md)).

So a client shows one way in, the first of these the Event has:

1. `externalRegistrationUrl` set: that link
   ([attendee-import.md](attendee-import.md)).
2. Else `formUrl` set: the form.
3. Both empty: "Katıl". `extraFormUrls` alone do not hide it.

The Event answer has no field that turns Member apply off.

## Deprecated: the HTTP report

`POST /v1/forms/{formId}/responses` was Forms' first way in
(`CoreResponseFeed`). **Deprecated:** it is removed after Forms stops
sending it. Until then
core checks the caller as before and answers `204`; it never reads, keeps or
logs the request, and writes no Ticket. The events above carry the same
answers.

| Answer | Meaning for Forms |
|---|---|
| `204` | taken; stop sending the report. Whatever the form id and body hold |
| `401` | no valid token |
| `403` | the token is not the forms service account's (`MEDIA_SERVICE_CLIENTS` maps its client to the `forms` product) with the `core` client role `ticket:forms`; no person may call it, whatever roles they hold |

## What a report writes

A report to a feedback form writes no Ticket (checked before anything
else, after the status is read). Otherwise only an `accepted` answer writes,
on every current Event that lists the form
and is neither cancelled nor ended. When every such Event is cancelled, nothing is written
and the outcome is `event_cancelled` (checked first); when every one left
has ended, `event_ended`.

**An ended Event takes no new application** ([ADR 0069](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0069-feedback-forms-write-no-tickets-and-go-to-checked-in-attendees.md)). Ended is the Event's end (`endDate`, else a day after
`startDate`) at the moment core reads the report: an answer approved after
the Event ended earns no Ticket, since the door and the certificates need a
Check-in by then. The organizer adds a late person from the panel. An Event
without dates never ends. Feedback forms, answered after the Event, are
apart and write no Ticket anyway.

**Closing applying does not refuse a report**. An answer
sent in time and approved after the organizer closed applying, or reported
late by Forms, still earns its Ticket, as an approved application does on
Luma or Eventbrite. Only a report that says when the answer was sent, with
the optional `submittedAt` (above), is judged by it: an Event whose
organizer had closed applying by then, by hand (`registrationClosedAt`) or by
its deadline (`registrationClosesAt`), gets no Ticket, and when no Event is
left the outcome is `registration_closed`. A
draft takes a form's answers as a published one does, although
`registrationOpen` is `false` for it; an ended Event takes none (above).

| Answer from | Ticket |
|---|---|
| a person signed in (`userId`) | REGISTERED, as `POST /v1/events/{id}/applications/users/{userId}` writes it |
| a guest (`guest`) | GUEST under the e-mail, as Guest apply writes it for an untrusted caller |
| neither, or a guest without an e-mail | none (`no_respondent`) |

A report carries what an anonymous form filler typed, so like the forms hop it
replaces it fills only a detail the guest Ticket lacks and never renames a
guest; an operator corrects names from the Event hub.

A pending answer writes nothing until Forms reports it accepted, so a form
that needs review tickets on approval. A declined answer writes nothing and
**cancels nothing** (before that change a decline
cancelled the Ticket): it marks the Tickets **the same answer** earned, and
the panel shows "Forms'ta reddedildi" with a one-click cancel (the
operator's cancellation, [ticket-cancellation.md](ticket-cancellation.md)).

- A Ticket keeps the answer that wrote or reopened it
  (`tickets.form_response_id`, Forms' `responseId`; migration
  `20261124130000`). A Ticket written another way (sky-app, the panel, Guest
  apply) has none, and an accepted answer that finds a Ticket already there
  does not claim it. A Ticket reopened another way (the panel's restore,
  registering again) loses it. Tickets written before the column have none
  and are never marked.
- Core keeps the form of the Ticket's answer and where Forms has it
  (`form_response_form_id`, `form_response_status`: `accepted`, `pending`,
  `declined`; migration `20261127110000`). An accepted answer that finds the
  Ticket takes it over (`form_response_id` becomes the new answer, the mark
  is cleared) only when it is of **the same form**, by **the same holder**
  (the signed-in owner; a guest Ticket for a guest's answer), and the
  Ticket's answer is **no longer accepted** (declined, a correction asked,
  pending again). So when Forms asks for a correction (`Returned`, sent as
  `declined` today, `CoreResponseFeed.cs`) and the corrected answer is
  approved, the Ticket follows the corrected answer and loses its mark. An
  extra form's answer never takes over the application's Ticket (the
  application's decline still marks it, the extra form's does not), and
  someone typing the holder's e-mail into the form while the holder's
  answer stands gets nothing of the Ticket. The Ticket's own answer
  accepted again clears its mark. A Ticket whose answer was kept before the
  migration (no form) is not taken over until its answer's decline names
  the form (the decline fills it in).
- Known limit: when the corrected answer's acceptance (R2) is handled
  before the first answer's decline (R1), R2 does not take the Ticket over
  (R1 still stands then), and R1's decline arriving afterwards marks the
  Ticket. Forms sends `Returned` before the person can answer again, so
  this needs reports out of order (a retry); the mark is a warning the
  organizer clears by hand, never a cancellation.
- A `pending` report of the Ticket's answer (Forms' review opened again)
  sets it `pending` and clears the mark; nothing else changes.
- `declined` marks, on the Events that list the form and have not ended,
  each active or waitlisted Ticket whose answer is the report's, with a
  check-in too: `formsRejectedAt` (migration `20261127110000`), in every
  Ticket answer the panel reads (the Event's Tickets). No status change, no
  mail from core (Forms sends its own). The log's `outcome` is
  `forms_rejected`, else `not_accepted`.
- A later `accepted` report of the same answer clears the mark.
- Ticket answers carry `formsStatus` (`accepted`, `pending`, `declined`;
  none for a Ticket no answer wrote), read from `form_response_status`, for
  the panel's badge ([form-respondents.md](form-respondents.md#the-tickets-forms-status)).
- A Ticket Forms' decline cancelled before the 2026-11-25 change (`cancelledBy: form`) is
  reopened by its answer's acceptance, as below.
- Account erasure clears `form_response_id` with the person's other data;
  the mark is a time only.

An operator cancels a Ticket
from the panel ([ticket-cancellation.md](ticket-cancellation.md)). **A report
(HTTP or a `core.forms` event) reopens only a Ticket Forms' own decline
cancelled** (`cancelledBy: form`), with a new link and QR, counted in
`ticketsWritten`: the holder's own cancellation and an operator's stand,
and an accepted report finds such a Ticket as one already there, writing
nothing and mailing nobody (the holder registering again from the app, or
the panel's restore, still reopens it). A
person core cannot find, or whose account is blocked or no longer active in
core, gets no Ticket.

Answers are safe to repeat: a second one finds the Tickets already there.
A guest whose address account erasure removed
([account-erasure-command.md §10](account-erasure-command.md#10-forms))
counts as no respondent, and nothing is written.

## Log

Core writes one JSON line per answer it reads (`"event":"form_response"`,
[integration-events.md](integration-events.md)): `via` (`event` or a pull),
`form_id`, `response_id`, `status`, `outcome`, `tickets_written` (new
Tickets only) and `listing_events`: how many current Events list the form,
whatever their status (`0` when the answer ended before they were read).
More than one is a form shared before the one-place rule; such a form is
left as it is and the line is how it shows. The deprecated HTTP report
writes no line.
`outcome` is `recorded`, `not_accepted`, `forms_rejected`, `respondent_kept` ([form-respondents.md](form-respondents.md)), `cancelled` (before the 2026-11-25 change), `no_respondent`, `not_listed`,
`event_cancelled`, `event_ended`, `registration_closed`, `waitlisted`, `event_full`, `person_unavailable`, `invalid` or `failed`. The line never carries the
`userId`, a name or an e-mail.

## Setup

Keycloak (e-skylab-keycloak): the `core` client role `ticket:forms`, granted
to the forms service account only, is now read only by the deprecated HTTP
report; it goes with the route. The events need no token: only Forms'
RabbitMQ user may publish on `forms.events` ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)).
