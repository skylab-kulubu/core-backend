# Certificate mail queue

The mail that follows an issued certificate (`core.certificate`) goes through core's durable queue, `certificate_mails` (migration `20261125101500`). Before it, the mail was posted once, inline, and lost when SkyNotify did not answer; nothing could send it again short of a reissue (a new serial).

The send time does not change: an automatically closed attendance (an hour after the last live Session, [certificate-rule.md](certificate-rule.md)) issues the certificates, and each issued certificate queues its mail.

An Award certificate's mail waits in the same queue, with a switch and a template of its own ([award-certificates.md](award-certificates.md#the-mail)).

## Queue

- **Issued.** The issuance job writes one `issued` row for the certificate before it completes the job. A job claimed again after a crash finds its certificate and writes the row again, which the unique index `certificate_mails_issued_key` turns into nothing: one issued mail per certificate.
- **A row holds ids** (certificate, Event, who asked for a resend), never an address or a name. The worker reads the certificate's recipient when it sends; a certificate erased meanwhile takes its rows with it (`ON DELETE CASCADE`), one with no address fails as `no_recipient`.
- **Worker** `certificate mail` (`certificate.MaintainMails`): every 5 seconds, up to 5 due rows per claim (`MailBatch`). A claim holds its rows for every mail at its longest (reading its PDF, at most 10 s, then a token request and two posts, 3 × 15 s each) plus a minute, and counts the try (`claimed_until`, `claim_token`); the first try's time is kept (`first_tried_at`). Before each send the worker renews that row's lease for one send; a row whose lease ran out meanwhile is skipped, not sent, and the next claim takes it. Each send runs under a 45-second deadline (the PDF's read has its own 10 seconds before it). Only the lease holder settles a row.
- **Idempotency.** Each row goes to SkyNotify's `POST /v1/mail_tasks/single` under `Idempotency-Key: core-certificate-mail:<row id>`, the same on every try: SkyNotify answers a repeat with its first answer (it keeps a key 72 hours), so a try that got no answer is tried again without mailing twice. The id fallback (a key SkyNotify does not know, `SKYNOTIFY_CERTIFICATE_TEMPLATE_ID` set) goes under `<key>:id`.
- **Outcome.**

| SkyNotify | Row |
| --- | --- |
| 2xx | `sent`, `sent_at` |
| 400, 422 (the body is refused) | `failed`, `skynotify_<status>` |
| no answer, 5xx, 401, 403, 404, 409, 429 | queued again after 1, 2, 4 … 60 minutes, then hourly; `failed` once the next try would fall more than 24 hours after the first (`MailRetryWindow`), `skynotify_unreachable` or `skynotify_<status>` |
| first tried more than 48 hours ago (`MailKeyLimit`; a worker stopped for days) | `failed`, `expired`, not sent: SkyNotify keeps a key 72 hours, a later try could mail twice |
| no `SKYNOTIFY_URL`, no template | `failed`, `mail_unconfigured` |
| the certificate was revoked meanwhile | `cancelled`, `revoked` (nothing is sent) |

## To the inbox

With `CERTIFICATE_NOTIFICATION=on` the certificate mail of an account goes as a Notification ([ADR 0070](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0070-communication-is-one-service-core-says-what-and-to-whom-the-service-picks-the-channel.md); SkyNotify `docs/notifications.md`): the same mail, its PDF included, and an item in the person's inbox (Hesap Merkezi "Bildirimlerim", sky-app). Unset or `off`, every mail goes by address, as above; another value stops core.

```http
POST /v1/notifications
Idempotency-Key: core-certificate-mail:<certificate_mails.id>

{"type": "core.certificate",
 "recipients": [{"sub": "<the certificate's owner>", "email": "<the certificate's address>", "name": "<its name>"}],
 "variables": {"FirstName": "Ada", "EventName": "ARTLAB", "VerifyURL": "https://skyl.app/c/<serial>", "Serial": "<serial>", "OwnerTeam": "…", "CoOrganizers": "…", "Theme": "…", "EventBannerUrl": "…"},
 "source": {"kind": "certificate", "ref": "<certificate id>"},
 "attachments": [{"filename": "SKY-LAB-sertifika-<serial>.pdf", "content_type": "application/pdf", "content_base64": "…"}]}
```

- **The type is the template's key** (`SKYNOTIFY_CERTIFICATE_TEMPLATE_KEY`). SkyNotify's type is required, so no `allowed_channels` goes, unless [phone notifications](communication-preferences.md#phone-notifications) are on. The variables are the mail's; the inbox text is the type's, and names the Event, not the person or the serial. Its link opens the certificate's public page. A template addressed by id alone (an empty key) stays a mail by address, and there is no `:id` fallback here.
- **Whom.** The owner of the certificate, when its Ticket is an account's. A guest's Ticket, also one linked to an account later ([guest-account-links.md](guest-account-links.md)), stays a mail to the address the guest gave.
- **A mail keeps its way.** The first claim decides it (`via_notification`) and every later try goes the same way under the same key: SkyNotify keeps the keys of the two endpoints apart, so a try on the other one could mail twice. A mail tried before the switch turned ends the way it began; one not tried yet goes the new way. SkyNotify's `422 notification.idempotency_key_reused` (an earlier try was taken, something the mail is made of changed since) counts as `sent`.
- **Resend.** For one certificate it is a new Notification: mail and inbox again. For an Event (`all`, `failed`) whoever has an item already (a `sent` Notification of the certificate) gets the mail alone. A reissued certificate is a new one, with an item of its own.
- **Revoked meanwhile:** `cancelled`, as above; nothing reaches the inbox.
  A revocation has a notice of its own ([record-notices.md](record-notices.md#revoked-certificates)).
- **Turning it on:** seed the type `core.certificate` first (skynotify-frontend). Until SkyNotify knows the type or its text (`422 notification.type_unknown`, `409`) the row waits, its mail too, within `MailRetryWindow`; "yeniden gönder" with scope `failed` takes one given up. Nothing is sent for certificates already mailed.
- **Turning it off** is the way back: a row that waits for the type then goes by address (SkyNotify holds nothing under its key); one whose answer was lost still ends as a Notification.

## PDF

`CERTIFICATE_PDF_ATTACHMENT=on` (unset or `off`: off, the mail as before) sends the certificate's PDF with its mail, the queued `issued` mail and every resend alike, the way `TICKET_PDF_ATTACHMENT` sends the Ticket's (SkyNotify README "Posta eki", [ADR 0082](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0082-the-ticket-qr-is-signed-and-static-the-ticket-page-is-a-link-and-core-renders-the-pdf.md)).

- **The file** is the issued PDF itself, read before each send the way `GET /v1/certificates/verify/{serial}/pdf` reads it (a fresh row; the artifact store's `certificates/<serial>.pdf`, or the row's own PDF for a certificate issued before the store), under 10 seconds (`MailPDFTimeout`). A certificate revoked between the claim and the send has no PDF any more (`read_failed`): that mail goes without the file. It goes as `SKY-LAB-sertifika-<serial>.pdf`, `application/pdf`: ASCII letters, digits and `-`, never the person's name.
- **Retries** read the same bytes again and post them under the same Idempotency-Key. SkyNotify keeps attachments out of the key's digest, so a try with the file and one without are the same mail: no `422`, no second mail.
- **Bounds.** SkyNotify takes at most 2 files, 2 MB decoded together (`mail.MaxAttachmentBytes`; 512 KB until skynotify-backend #155, which most PDFs with a background image ran over); base64 makes that about 2.8 MB of the request, under Graph `sendMail`'s 4 MB. A template with a very large background image can still draw a PDF over it; that mail goes without the file (below). SkyNotify is released first: a core that sends a file SkyNotify still refuses (`400 attachment.too_large`) posts the mail again without it.
- **Never a lost mail.** The mail goes without the file, with its verify link (`VerifyURL`, where the PDF is downloaded), and its outcome is what SkyNotify says to it, when: the PDF is over 2 MB (`too_large`), it cannot be read in time (`read_failed`), or SkyNotify refuses the file (`400 attachment.*`, `refused`; it is posted again at once without the file, under the same key, which a refused request leaves free). Any other refusal (`400`, `422` with another code) settles the mail as before. Each writes a `WARN certificate mail <row id>` line and counts `core_certificate_mail_pdf_skipped_total{reason="…"}`; a sent file counts `core_certificate_mail_pdf_attached_total` (`/v1/metrics`).
- **Off,** or a Mailer that takes no files, the body is what it was: no `attachments` field.

## Resend

For whoever may issue the Event's certificates (`certificate:issue`; else `403`):

- `POST /v1/certificates/{serial}/mail/resend`: one certificate, whatever its last mail did. `409` for a revoked certificate.
  - **`Idempotency-Key`** (optional, at most 128 characters; longer is `400` `request_key_too_long`): the same key for the same certificate answers as the first time, with `"replayed": true`, and queues nothing, also after the first mail went out. Only its SHA-256 is kept.
  - **`429`** `certificate_resend_rate_limited`: the certificate was sent again three times in the last hour, or six in the last 24 hours, a Ticket's limits ([ticket-resend.md](ticket-resend.md)), with a key or without. `Retry-After` is the seconds until one may go: both windows slide, and with both full it is the longer wait. Only a resend of this route that queued a mail counts: not a repeated request, one that found a mail waiting (it is still answered `alreadyQueued`), nor an Event-wide resend.
  - `certificate_mail_resends` keeps each one: the certificate, when, whether it queued a mail and the key's digest. No person; the row goes with its certificate.
- `POST /v1/events/{id}/certificates/mail/resend` with `{"scope": "failed"}` (the active certificates whose latest mail failed) or `{"scope": "all"}` (every active certificate with an address). Another scope is `400`. The rows are written in one `INSERT … SELECT … ON CONFLICT DO NOTHING`. `all` runs at most once per 10 minutes for an Event (`certificate_mail_resend_all`, moved in the same transaction): a second one within it is `429` `resend_too_soon`. `failed` has no cooldown; the queue's unique index keeps them from doubling a waiting mail.

Both write `resend` rows (`requested_by` is who asked, `resend_scope` `one`, `failed` or `all`) and answer `202` with `{"queued": n, "alreadyQueued": m}`: a certificate whose mail is waiting is not queued twice (`certificate_mails_pending_key`), so pressing twice sends once. A resend is a new row with a new key: SkyNotify sends it even when an earlier mail went out. A certificate issued before the queue has no row; `failed` does not take it, `all` does.

## What the panel reads

- `GET /v1/events/{id}/certificates/attendance`: an active certificate carries `mail` (its latest row): `status` (`queued`, `sent`, `failed`, `cancelled`), `attempts`, `errorCode`, `sentAt`, `updatedAt`. No `mail` for one issued before the queue.
- `GET /v1/events/{id}/certificates`: each certificate carries the same `mail`.
- `GET /v1/events/{id}/certificates/summary`: `mailQueuedCount` and `mailFailedCount`, over the active certificates.

## Without the queue

`certificate.NewService` (the synchronous embedders' contract) and any Mailer that is not a `certificate.CertificateMailer` send the mail inline as before; resend answers `400` there. With the queue, the immediate issuance writes the certificate and its issued mail in one transaction (`PostgresStore.CreateWithMail`): a certificate never exists without its mail queued, and a queue that cannot be written fails the issuance, which is tried again. Nothing is sent inline as a fallback (sector alignment audit 2026-12, M10).

## Release

`certificate_mail_resends` (migration `20261226330000`) is new; the release before does not read it, so what it resends counts against no limit. Its down migration forgets the keys and the counts.

`via_notification` (migration `20261222100000`) is added with `false`; the release before leaves it alone. Rolling core back to that release while a Notification whose answer was lost waits sends it by address, a second time: turn the switch off first and let `skylab_outbox_pending{outbox="certificate_mails"}` reach 0.

The release before this one reads and writes none of the table. Certificates issued before it have no row. Rolling back drops the table (the down migration): mails waiting in it are not sent.
