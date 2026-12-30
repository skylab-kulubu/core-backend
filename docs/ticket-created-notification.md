# The new Ticket's Notification (`event.ticket-created`)

iletişim-servisi 06; [ADR 0070](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0070-communication-is-one-service-core-says-what-and-to-whom-the-service-picks-the-channel.md) (core says what happened and to whom, SkyNotify
says by which channel and with which text). A person whose Ticket was just
written is told that it is there: by the in-app inbox and by e-mail, as
SkyNotify's Notification type `event.ticket-created` says. Until this release
no ticket mail went at all; it is off until `TICKET_CREATED_NOTIFICATION=on`.

## When

| Write | Told |
|---|---|
| Member apply (`POST /v1/events/{id}/applications/me`) | the person, by subject |
| Apply-for-other from the panel | the person added, by subject |
| Guest apply (the panel's "Katılımcı ekle") | the guest, by address |
| Walk-in at the door ([walk-in.md](walk-in.md)) | the guest, by address |
| Guest apply that finds the Ticket already there, a Ticket updated | nobody: no new Ticket |
| A Ticket written on a full Event's waiting list | not this mail: "Bekleme listesindesin" while `TICKET_STATUS_MAIL` is on ([event-capacity.md](event-capacity.md)) |
| A Ticket promoted off the waiting list | "Yer açıldı" (`event.waitlist-promoted`) while `TICKET_STATUS_MAIL` is on; else this mail, under the next resend number |

Only a Ticket of a **published** Event that is **not over** is told of, when
the worker sends it: a draft's Tickets (speakers, the team and guests,
added from the panel, or applications from a form linked to the draft), a cancelled or
archived Event's and a past Event's (over at its end date, else a day after
its start, as everywhere in core: an Event without an end date is over too)
are dropped. A draft's Tickets are told of later only if the organizer asks
when publishing it (below). A Walk-in at the door
([walk-in.md](walk-in.md)) writes a guest Ticket and is told as Guest apply
is: the person needs the Ticket for the Sessions' attendance QR and their
certificate ([ADR 0093](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0093-door-staff-register-a-walk-in-at-the-door-and-the-ticket-mail-goes.md)).

## Publishing a draft

The worker drops a draft's row at its first pass, so a Ticket written while
the Event was a draft would never be told of. The publish dialog asks:
`POST /v1/events/{id}/publish` with
`{"notifyTicketHolders": true}` queues a `ticket_notifications` row for each
of the Event's Tickets in the transaction that publishes it (a row still
queued stays as it is; [event-drafts.md](event-drafts.md#publish-and-unpublish)).
The panel shows the box checked, with how many people and who; speakers and
the team get the mail too, which says what is true: they have a Ticket.

- Only while `TICKET_CREATED_NOTIFICATION=on`: off, the publication queues
  nothing, whatever the body says. The panel shows the box either way (it
  does not read the switch; production has it on), so with the switch off a
  checked box sends nothing.
- Only when the call publishes the draft. An Event already published, or a
  call without the field (sky-app, an older panel), queues nothing.
- The worker then sends these rows as any other: a Ticket whose Event ended
  meanwhile, or a person erased since, gets nothing.
- The publication logs one line of the count, naming nobody:
  `event <id>: published, 3 ticket notifications queued`.

## How

```text
Ticket insert ──(same statement)──▶ ticket_notifications ──▶ worker ──▶ SkyNotify
```

- While `TICKET_CREATED_NOTIFICATION=on` (and SkyNotify is configured), the
  Ticket's `INSERT` writes a `ticket_notifications` row in the same statement:
  neither exists without the other. Off, nothing is queued, so turning it on
  later tells none of the Tickets written meanwhile.
- The row holds the Ticket's id alone. The worker reads the Ticket, its
  Event and its holder when it sends, so a person erased or disabled
  meanwhile gets nothing.
- A registered holder is a Notification to their subject:

  ```http
  POST /v1/notifications
  Idempotency-Key: core:event.ticket-created:<ticketId>:v1

  {"type": "event.ticket-created",
   "recipients": [{"sub": "<ownerId>", "allowed_channels": ["email", "push"]}],
   "variables": {"EventId": "…", "EventName": "…", "EventDate": "10.11.2026 18:30", "Venue": "…", "OwnerTeam": "WEBLAB",
                 "TicketUrl": "https://yildizskylab.com/bilet/<key>", "TicketQrUrl": "https://api.yildizskylab.com/v1/public/tickets/<key>/qr.png", "TicketCode": "K7M2-QX9F"},
   "source": {"kind": "ticket", "ref": "<ticketId>"},
   "expires_at": "<the Event's end>"}
  ```

  SkyNotify reads the address from Keycloak. E-mail is required.
  [`event:updates`](communication-preferences.md#event-notifications) determines
  whether the list includes `push`. `expires_at` takes the inbox item away when the Event
  ends; an Event without an end leaves it at SkyNotify's 90 days.
- A guest has no subject SkyNotify could take (`recipients[].sub` is required),
  so the guest gets the type's e-mail template alone, by address:
  `POST /v1/mail_tasks/single` with `template_key: event.ticket-created`, the
  same variables and the guest's name. No inbox item.
- `OwnerTeam` is the template's "Düzenleyen" row: the organizer as the club
  shows it, "SKY LAB: Bilgisayar Bilimleri Kulübü" for
  an Event of YK, DK or ADMIN or of no Owner team, else the Owner team's
  code and Turkish name, "WEBLAB · Web Geliştirme" (`internal/organizer`). The variable keeps its name, so SkyNotify's
  template needs no change.
- `EventDate` is the start in Europe/Istanbul, empty without one: every
  variable is always sent, since SkyNotify renders the inbox text with
  `missingkey=error`. `EventId` fills the inbox
  item's link (`/events/{{.EventId}}` in SkyNotify's type text).
- **The Ticket's own three** ([ADR 0082](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0082-the-ticket-qr-is-signed-and-static-the-ticket-page-is-a-link-and-core-renders-the-pdf.md)), while
  `TICKET_PAGE_URL` is set ([ticket-page.md](ticket-page.md)), to a member
  and a guest alike:
  - `TicketUrl`: the Ticket's page, the "Biletini aç" button. The link is a
    bearer key: a sensitive variable in the template.
  - `TicketQrUrl`: the Ticket QR as a remote PNG on `PUBLIC_API_ORIGIN`
    (`/v1/public/tickets/<key>/qr.png`), signed when the mail is opened.
    Empty when `PUBLIC_API_ORIGIN` is unset. No base64 or CID image: Gmail
    shows a remote image through its proxy, classic Outlook shows none and
    the button and the code do the work.
  - `TicketCode`: the code as text, `XXXX-XXXX`.

- **The organizer's announcement**: `TicketNote`, `TicketNoteParts`,
  `TicketNoteLink` and `TicketNoteWhatsApp`, always, `""` and `[]` for none
  ([ticket-note.md](ticket-note.md)).
- **The place's directions**: `MapUrl`, always, the reminder's (the
  ticket page's `directionsUrl`): the "Yer" row and the "Yol tarifi" button
  open it. `""` for a place with neither a point nor an address.

  Unset, the five of before go, as before. `EventUrl` is never sent: the
  site has no Event page. The Idempotency-Key stays `:v1`: the three are the
  same Notification's content, not another Notification. The template shows
  each row only when its variable is set, so it can go out before or after
  core; once core sends them, `TicketUrl` and `TicketCode` become the
  contract's required variables (CONTEXT, Required variable).

## The PDF ticket with the mail (`TICKET_PDF_ATTACHMENT`)

The ticket may go with its mail as a PDF ([ADR 0082](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0082-the-ticket-qr-is-signed-and-static-the-ticket-page-is-a-link-and-core-renders-the-pdf.md); SkyNotify README "Posta eki",
skynotify-backend #136). While `TICKET_PDF_ATTACHMENT=on` the worker draws
the Ticket's PDF ([ticket-page.md](ticket-page.md), the one
`GET /v1/public/tickets/<key>/pdf` gives) just before each send, and it goes
with the e-mail as a Mail attachment, to a member and a guest alike:

```json
"attachments": [{"filename": "bilet-kodlama-gecesi.pdf", "content_type": "application/pdf", "content_base64": "JVBERi0x…"}]
```

- In the member's `POST /v1/notifications` (one recipient, as always) and
  in the guest's `POST /v1/mail_tasks/single`. Only the e-mail carries it;
  the inbox item does not.
- The file name is the ticket page's: `bilet-<the Event's name in ASCII,
  Turkish letters as their Latin ones>.pdf` (`ticketpage.FileName`), never
  the holder's name.
- **Gotenberg failing or slower than 2 minutes:** the mail goes **without**
  the PDF; its link, QR and code are in it anyway. The rest of that pass
  sends without the PDF too, so a Gotenberg down holds no mail; the next
  pass (10 seconds later) tries Gotenberg again. The PDF waits for one of
  the ticket page's two render slots for at most 20 seconds, like the
  public route.
- **Over 2 MB** (SkyNotify's bound; the PDF is made to stay under 512 KB): the
  mail goes without it and the log has one line naming the Event, never
  the holder: `ticket notification: the PDF of event <id> is 2100 KB, over
  SkyNotify's 2048 KB; the mail goes without it`.
- **SkyNotify refusing the body with the file** (a permanent refusal such as
  `400 attachment.*`): the same mail goes again at once without it, under the same
  key (a refused request leaves no key at SkyNotify).
- Each of these counts in the pass's line as `pdf_skipped`.
- **Retries:** a retry draws the PDF again (its bytes differ: the time it
  was drawn) under the **same** Idempotency-Key. The file is not part of
  SkyNotify's request digest, so the retry is SkyNotify's replay and the file
  of the first try is the one that goes.
- **The lease:** with the PDF on, a pass holds its rows for 5 minutes
  instead of 2 and starts a row only while 2 minutes (the PDF) and one more
  (the send) are left of it; the rows not started wait for the lease to run
  out and are taken again, by this core or another. No other core takes a
  row this one is still sending.
- **"Bileti gönder" / "Bileti yeniden gönder"** (`POST
  /v1/tickets/{id}/notification`) and "Bağlantıyı yenile" queue the row
  again ([ticket-resend.md](ticket-resend.md)): the same worker sends it, so
  it carries the PDF too, under its `…:r<n>` key.
- **Keeping:** core keeps no PDF; SkyNotify keeps the file only until the
  mail's outcome is written (its README, "Posta eki").

Turning it on: SkyNotify with attachment support in production (#136, the
23 November 2026 release), Gotenberg reachable (`GOTENBERG_URL`), then
`TICKET_PDF_ATTACHMENT=on` in core's environment (Dokploy, not a secret)
and a redeploy. The startup line then ends `…, PDF attachment on` (`…, PDF
attachment off` while it is off; `TICKET_PDF_ATTACHMENT is on but there is
no Gotenberg` without a renderer). The first week after, look at the bounce
count of the ticket mail ([ADR 0073](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0073-skymail-reads-bounces-from-its-own-sender-mailboxes-and-one-permanent-failure-suppresses.md) report).

Rollback: `TICKET_PDF_ATTACHMENT=off` (or unset) and a redeploy: the mail
goes without the file, as before. Nothing is stored, nothing to migrate; the
previous image ignores the switch.

## Sending it again

The panel sends a Ticket's mail again ("Bileti yeniden gönder", and with
"Bağlantıyı yenile"; [ticket-resend.md](ticket-resend.md)): the queue's row
then carries the resend's number `n` and goes under
`core:event.ticket-created:<ticketId>:r<n>`, its own key. The first mail's
key stays `…:v1`.

## Retries

- The same key and body give SkyNotify's `Idempotent-Replayed`. A changed
  preference can yield `422 notification.idempotency_key_reused`. The earlier
  request counts as sent and the worker skips the retry without the PDF.
- A guest's mail goes to `/v1/mail_tasks/single` under the same key, which
  names the Ticket and never the address. SkyNotify keeps it for 72 hours, so
  a mail that went out and got no answer (a timeout, a dropped connection) is
  tried again: SkyNotify answers it with the first answer and mails once.
  `422 mail_task.idempotency_key_reused` (the Event changed between the tries)
  counts as sent.
- Other `400` and `422` responses count as refused, except
  `notification.type_unknown`. Anything else (SkyNotify down, `401`,
  `403` before Keycloak gives core `skynotify:notifications:send`, `409` or
  `422 notification.type_unknown` before the type is seeded) is tried again, 30 seconds first, doubling to 30
  minutes, for a day. A row a day old is given up unsent, whether it failed
  until then or waited while the worker was off.
- Several cores share the queue: a claim skips the rows another holds, and
  a late write of a claim another core has taken again changes nothing.

Each pass that did something logs one line of counts, never a person:

```text
ticket notification: 3 sent, 1 dropped, 0 refused by SkyNotify, 0 given up, 0 tried again later, 0 pdf_skipped
```

## Erasure

Account erasure deletes the unsent rows of the person's Tickets and of their
addresses' guest Tickets ([account-lifecycle.md](account-lifecycle.md)); a row
also goes with its Ticket (`ON DELETE CASCADE`).

## Before turning it on

1. Keycloak: `core`'s service account holds `skynotify:notifications:send`
   (iletişim-servisi 04; e-skylab-keycloak).
2. SkyNotify: the type `event.ticket-created` is seeded with its inbox text
   (`PUT /v1/notification_types/event.ticket-created`, the skynotify-frontend
   Template seed) and the template is in use.
3. Tell the club: this is a new mail; Forms' own confirmation still goes for
   a form that writes a Ticket.
4. `TICKET_CREATED_NOTIFICATION=on`; the startup line reads
   `ticket notification: on (event.ticket-created), ticket page on` with
   `TICKET_PAGE_URL` set, `… no ticket page (TICKET_PAGE_URL unset)` without,
   each ending `, PDF attachment on` or `, PDF attachment off`
   (`TICKET_PDF_ATTACHMENT`, above).

Rollback: `TICKET_CREATED_NOTIFICATION=off` (or unset). The rows already
queued stay; turned on again within a day they are sent, later they are given
up unsent. The previous release reads and writes none of it, so the image can
go back too.

## Audience channels

`POST /v1/audiences/resolve` answers each recipient's `allowedChannels`
([news-audience.md](news-audience.md)), what SkyNotify passes on as
`allowed_channels`: `["email"]` for News.
