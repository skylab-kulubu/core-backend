# Award certificates

An Award certificate is a [Certificate](certificate-rule.md) of an Award in a
Competition's published result ([competitions.md](competitions.md)), beside
the participation certificate of the same Ticket: one for each Award, to the
Ticket of the Entrant that got it, or of everyone the published version has in
the team, whoever joined or left it since. It is issued
by the same batches, jobs and mail queue as the participation ones, is
verified at the same address and is revoked and reissued the same way. The
Event's certificate rule and attendance have no part in it.

`certificates.kind` is `participation` or `award`. An Award certificate keeps
what it prints as it was issued: the Award's title, the place, the
Competition's name and the team's. The Event's certificate workspace (list,
summary, attendance, batches, mail resend) counts participation certificates
only.

## Issuing

| Request | Body | Answer |
|---|---|---|
| `POST /v1/competitions/{id}/results/{version}/certificates` | | `202` with what it did (`queued`, `pending`, `unchanged`, `revoked`, `withoutRecipient`, `revokedByHand`, `mailsQueued`) and a batch (`reason` `award`) for each Award |
| `GET /v1/competitions/{id}/certificates` | | the state: the last published version and the one the certificates stand on, each Award's template, the batches, the certificates with their mails |
| `GET /v1/competitions/{id}/awards/{awardId}/certificate-preview` | | the Award's certificate as a PDF with sample data |

Who may issue the Event's certificates may issue these; who may read them
reads the state. `{version}` is the last published one:

| Status | `code` | Meaning |
|---|---|---|
| 409 | `result_outdated` | A later version is published. Read the state again and issue that one. |
| 409 | `competition_status` | The Competition is cancelled. |
| 409 | `event_not_published`, `event_cancelled` | The Event issues no certificate. |
| 409 | `award_not_granted` | On `POST /v1/certificates/{serial}/reissue`: the last version does not give the Award to that Ticket. |
| 409 | `certificate_replaced` | On the same request with `unlessReplaced`: a later certificate was issued. |

The request is safe to repeat. It issues what is missing, tries the failed
jobs and the failed mails again and leaves the rest alone. The failed mail of
a certificate whose replacement waits is not sent again: the new certificate
brings its own. A member without an
active Ticket, a name or an address is counted in `withoutRecipient` and gets
one when it is asked for again later.

## Reissuing one

`POST /v1/certificates/{serial}/reissue` queues a new certificate for the
Ticket, an Award's or a participation one, and mails it. Its body is optional:

```json
{"unlessReplaced": true}
```

With it, the request holds only while `{serial}` is the last certificate of
its Ticket (and Award). It may be repeated after a lost answer, and of two
people who ask at once one is served; no second certificate or mail comes of
either.

| Answer | Meaning |
|---|---|
| `202` | Queued. |
| `409` without a `code` | A new one already waits in the queue. |
| `409` `certificate_replaced` | A later one was issued. Read the certificates again; asking for another means naming that one's serial. |

A client sends `unlessReplaced` with the serial it shows, always. After a lost
answer it repeats the same request and takes both 409s as done: the
certificate is being made, or it is there, and the list is read again.

Without the body the request is as it was: an Award certificate is refused
while one waits, a participation certificate never is, and a repeat after the
new one was issued issues another.

The serial takes the place of an `Idempotency-Key`: a key knows one person's
repeat, not that two people asked for the same certificate.

`POST /v1/certificate-batches/{id}/retry` queues a batch's failed jobs again,
but for these:

- a job whose certificate a person revoked since the batch was made, of any
  kind, is `cancelled`, as is a reissue or Award job whose certificate another
  request issued since. They no longer count as failed;
- a reissue or Award job whose replacement waits stays `failed`: that one may
  fail too.

With none to queue it is `409`, and what it cancelled stays cancelled. The
batch it answers tells how many wait (`queuedCount`).

Revoking a certificate cancels the job that waits to take its place, a reissue
too. A reissue asked for after the revocation brings the certificate back.

## A corrected result

Once the certificates of a Competition were asked for, they follow its
results: `certificate.MaintainAwards` looks every 15 seconds for a version
published since.

- A certificate whose Award's title, place, team name or holder's name changed
  is replaced: the new one is issued with a new serial and the old one is
  revoked in the same transaction, so there is always a valid one.
- One whose Award the version does not give is revoked.
- Any other is not touched, nor does a changed Competition name touch one.
- One a person revoked stays revoked, also when its replacement was already
  queued. A `reissue` asked for afterwards brings it back.

A cancelled Competition's result does not count, so a job still waiting when
the Competition is cancelled is cancelled too, and the certificates issued
before stand until they are revoked. When the Event was cancelled the job
waits, and goes on if the Event is brought back.

`competition_certificates` holds the version a Competition's certificates
stand on, and its row is the lock: of two core copies the second finds what
the first wrote. The older version's unfinished jobs are cancelled there. A
job writes its certificate, its mail and its own end in one transaction, only
while it holds its lease, so a copy that was slow writes nothing late.
`certificates_award_ticket_key` allows one active certificate of an Award to a
Ticket.

## The template

The first of these bindings whose published template prints the Award (has an
`awardTitle` layer) serves it:

1. the Award's (`PUT /v1/certificate-template-bindings` with `scope` `award`, `scopeKey` its id),
2. the Competition's (`scope` `competition`),
3. the Event's,
4. the Owner team's,
5. the club's.

Without one it is the club's own template for Awards, which core ships. A
template without the layer serves participation certificates alone and is
passed over; it cannot be bound to an Award or a Competition (400
`template_award_title_missing`). Who may bind the Event's template binds these
two, with the same choice of templates.

The layers are `awardTitle`, `competitionName`, `rank` (the place, "1.") and
`teamName` (empty for an individual). A participation certificate prints them
empty.

## The mail

`AWARD_CERTIFICATE_NOTIFICATION=on` sends an Award certificate's mail: an
account's as a Notification of the template's type, which lands in the inbox
too, a guest's by address. The template is SkyNotify's
`core.award-certificate` (`SKYNOTIFY_AWARD_CERTIFICATE_TEMPLATE_KEY`); it gets
the variables of the certificate mail and `AwardName` and `CompetitionName`.
Seed it before the switch is turned on.

Off, which is the default, the mails are queued and wait there with
`errorCode` `award_mail_off`; they go once the switch is on. The queue, its
keys and its retries are the certificate mail's
([certificate-mail.md](certificate-mail.md)): without the template in
SkyNotify a mail is tried for 24 hours and then is `failed`. The state shows
its `errorCode` all the while. A failed mail goes again when the certificates
are asked for again, or alone with
`POST /v1/certificates/{serial}/mail/resend`.

## Verification and the member's list

`GET /v1/public/certificates/{serial}` and `GET /v1/certificates/me` answer
`kind`, and for an Award certificate `award`: `title`, `competitionName` and a
team member's `teamName`. The place is not among them, and an Award
certificate has no `attendance`.

## Erasure and retention

They are the participation certificate's: an erased account's certificate
loses its owner and address and stays valid, a guest's address goes with the
Ticket's. An erased person is issued none after, and a corrected result leaves
theirs as it is.

## Migration and rollback

`20261224700000_certificate_awards` adds the columns, the table and the club's
template; `20261224700100_certificate_awards_validate` validates its checks.
The release before works on the new schema until the first Award certificate,
job or binding to an Award or a Competition exists. After that it would take
an Award's job for a participation one and could not list the bindings: ask
for the first certificates only once this release alone runs, and do not go
back afterwards. The down migration refuses while there is an Award
certificate.
