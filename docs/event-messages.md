# Event messages

An organizer can write to the active Ticket holders of a published Event, its
waiting list, or both. The message must concern that Event and contain no
promotion. It needs no approval. Core waits one minute before delivery so an
organizer can take it back.

## Access

The routes require a person's bearer token. The panel uses
`viewer.can["event.message"]` on the Event. The team key of the same name on
`GET /v1/users/me/capabilities` cannot account for Co-organizers. The Event
decision includes editors through a team or a personal assignment, YK and
ADMIN according to the configured role mode. A door assignment grants no
access. Service accounts cannot use these routes. A privileged reader (DK)
may read all messages but cannot send or cancel, even through a team that
would otherwise let them edit the Event.

An archived Event or a draft the caller cannot see answers 404. An
authenticated person without the necessary permission gets 403. Responses
carry `Cache-Control: no-store`. Both POST routes limit the body to 16 KiB.
See [problem codes](problem-codes.md#event-messages).

## Queue and undo

`POST /v1/events/{eventId}/messages` accepts a JSON object.

```json
{
  "title": "Salon değişti",
  "body": "D-Blok B2'de buluşuyoruz.",
  "audience": ["active", "waitlisted"],
  "aboutThisEvent": true
}
```

The title is one line of up to 80 Unicode characters. The plain text body
can span lines and is at most 1000 characters. Both need visible text.
Include one or both audience values once each. The statement is mandatory.
Use each field once with its exact spelling. Unknown names, nulls and
values of the wrong type give `invalid_body`. The caller cannot select
channels or name recipients.

A successful request returns 201 with exactly these fields.

```json
{
  "id": "553c9633-b070-496a-9e5d-42b403b51296",
  "title": "Salon değişti",
  "body": "D-Blok B2'de buluşuyoruz.",
  "audience": ["active", "waitlisted"],
  "status": "queued",
  "sendsAt": "2026-12-19T15:01:00Z",
  "createdAt": "2026-12-19T15:00:00Z"
}
```

Use a fresh `Idempotency-Key` for each new message. Core trims it and
accepts up to 128 bytes, as for Ticket resend. A blank or missing key
disables replay. Core stores only its digest. Retrying with the same key,
Event and author after losing the response returns the same message with
its current status and no new write. Core checks permission before replay
and replays before checking content, Event status, quota and audience size.

The audience is empty when the worker would deliver to nobody right now.
The check applies the worker's own recipient rule, so Tickets the worker
skips do not count: a guest address held by two accounts or by a disabled
account, or a guest address already known from another Ticket of the
Event. It runs before the Event lock is taken and is not repeated under
it. When the verified address directory cannot be read, the request gets
503 with `Retry-After`.

An Event can have five submissions in a rolling 24 hours, excluding undone
messages. The submission window closes seven days after the Event ends.
`POST /v1/events/{eventId}/messages/{messageId}/cancel` takes no body and
returns 204 while the message is queued and the time is strictly before
`sendsAt`. A repeated cancellation returns 409. Both writes require a Team
audit row (`event.message.send` or `event.message.cancel`) without message
text.

## List

`GET /v1/events/{eventId}/messages` returns 200 and an `items` array, newest
first. No matching messages gives `{"items":[]}`.

- An organizer or privileged reader sees every status (`queued`, `sending`,
  `sent`, `cancelled`, `failed`). In addition to the creation fields each
  item has `createdBy` (id and name), `counts` (people, guests, emailOff)
  and, once sent, `sentAt`. An erased author has a null id and the name
  “Silinmiş kullanıcı”.
- A Ticket holder sees only `id`, `title`, `body` and `sentAt`. Core
  applies the worker's recipient rule to the current Tickets: the caller
  must be a recipient for the message's audience today. That includes a
  guest Ticket at another verified address of the caller's account, but
  not one at an address shared with another account, nor anything for a
  disabled account. A holder sees every sent message for that audience,
  including earlier ones. A message still sending, or failed after
  partial delivery, shows only if delivery reached one of the caller's
  Tickets, and then without `sentAt`. Cancelled Tickets do not count. An
  email address or a guest Ticket link alone grants no access. When the
  verified address directory cannot be read, the holder gets 503 with
  `Retry-After`.

## Delivery and switch

`EVENT_MESSAGES` defaults to `off`. The three routes are absent and the
capability is false. The expiry pass still marks unfinished rows failed two
hours after creation. No work is claimed while off. Turning it back on
within that window can resume pending deliveries.

Before enabling delivery, install the `event.message` templates in SkyNotify,
apply the database migrations and configure SkyNotify, the verified address
directory, communication preferences, Account Center and the Ticket page.
An incomplete enabled configuration prevents startup. The worker reads
current Tickets, ownership and preferences. Members get the inbox message
and only the optional channels their preferences allow. Guests get mail
with their own Ticket link. A transient failure is retried from 30 seconds
with exponential backoff until the two-hour deadline. The worker stops with
the other background tasks. Every 15 seconds the worker takes due
messages one after another, up to 20, so messages due together do not
wait for another round. Logs contain aggregate counts only. See
[outbox metrics](outbox-metrics.md).
