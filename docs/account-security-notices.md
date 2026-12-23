# Account security notices

A person is told when their password, a passkey, an authenticator app or an
e-mail address changes, whether they changed it or an administrator did. The
notice is a Notification of SkyNotify's, so it comes by e-mail and lands in the
inbox (Hesap Merkezi "Bildirimlerim", sky-app). It is the only sign of a change
the person did not make, so neither can be turned off.

Off until `SECURITY_NOTIFICATION=on`. Unset or `off`, no change is told; another
value stops core. Code: `internal/securitynotice`.

## What is told

Two types of SkyNotify's, whose keys are also their e-mail templates':

- `account.security-alert` goes to the person, by e-mail to their Primary
  e-mail and to the inbox. `EventTitle` is one of the template's ten titles,
  `EventDetail` one sentence, `OccurredAt` the time in Istanbul
  (`22.12.2026 16:20`).
- `account.primary-email-changed` goes to the address the Primary e-mail was,
  by e-mail alone, with `OldEmail` and `OccurredAt`. It does not say the new
  address.

No notice holds a password, an address (but the old one, to itself), a key's
name or an administrator's.

| Change | `EventTitle` | Found by |
| --- | --- | --- |
| a password set | Yeni parola belirlendi | Keycloak's `UPDATE_CREDENTIAL` |
| a passkey or security key added, removed | Geçiş anahtarı eklendi, Geçiş anahtarı kaldırıldı | `UPDATE_CREDENTIAL`, `REMOVE_CREDENTIAL` |
| an authenticator app added, removed | Doğrulama uygulaması eklendi, Doğrulama uygulaması kaldırıldı | the same |
| the Personal e-mail added, changed, removed | Kişisel e-postan eklendi, değişti, kaldırıldı | the comparison below |
| the Primary e-mail changed | Birincil e-postan değişti; the old address too | the comparison below |
| an administrator's change on the person card | Bir yönetici hesabını değiştirdi; the old address too when the Primary e-mail changed | core's own write |

The administrator's title is one constant, checked by a test: the template
words its advice by this title.

An administrator's changes ([user-accounts.md](user-accounts.md)) are a
temporary password, an e-mail address changed, vouched for or made the primary,
a password, authenticator app, passkey or security key removed, a linked
sign-in account removed, and the account closed or opened. The password and
verification mails, the lockout, the required actions and the name are not
told. One's own account is not changed there, so nothing is told twice.

## How a change is found

**Credential events.** The `core.keycloak` handler
([integration-events.md](integration-events.md)) queues the notice in the
event's transaction. `consumed_events` drops a repeat, so an event is told once.
Each credential is its own notice, however close together. Keycloak cannot be
read: the event is tried again.

**The addresses are compared.** Keycloak's events say that an e-mail changed,
not what it was. The user sync ([user-sync.md](user-sync.md)) compares, as a step
of every pass and under its lock, every account's Primary and Personal e-mail
with the ones `account_security_addresses` holds and tells the difference.
`UPDATE_EMAIL`, `UPDATE_PROFILE` and an admin's `USER UPDATE` wake the sync, so
this takes seconds, and a change made in the Keycloak console is found too. A
repeated or lost event changes nothing. The Primary and the Personal e-mail
changed together are one notice.

`users.email` does not do instead: a person's next token overwrites it, often
before the comparison, and the old address would then never be told.

**An administrator's write** queues its notice after Keycloak took it. The
database failing there does not undo the change: it is counted (`not_queued`)
and logged. A write of the addresses first holds the person's row for two
minutes, and records the new addresses with the notice, so the comparison does
not tell the same change again. If core stops in between, the hold runs out and
the comparison tells it as the person's own.

## What is not told

Counted in `skylab_security_notices_not_told_total`:

| `reason` | |
| --- | --- |
| `other_credential` | recovery codes, or a type core does not know |
| `too_old` | an event more than 24 hours old, or an address found after a day without a whole comparison (`SECURITY_NOTIFICATION` was off, core or the sync was down) |
| `sign_up` | within 15 minutes of the account's opening: the sign-up sets its own password and address |
| `disabled` | an address of a disabled account, not changed through core |
| `no_account` | nobody in Keycloak, a service account, or an account being erased |
| `mass_change` | more than 50 people's addresses at once: a change of the realm, not of their accounts. Core records them, tells nobody and logs a warning |
| `previous_address_unknown`, `previous_address_shared` | the person is told, the old address is not: core has none, or it is on the club's domain, whose mailbox is shared |
| `not_queued` | an administrator's change the database did not take the notice of |

A person whose addresses core has not recorded yet is recorded and not told, so
the first comparison is silent. Keycloak raises no event for a password or
credential an administrator changes in its console: those are not told.

## Sending

A notice is a `security_notice` row of the [mail outbox](mail-outbox.md#security-notices).
The worker reads the account when it sends. SkyNotify sends a disabled person no
Notification, so a closed account's notice goes as the same template's e-mail
alone (`/v1/mail_tasks/single`), to the Primary e-mail if it is verified. An
account erased, being erased or gone from Keycloak has nothing sent.

## Data

- `account_security_notices`: the account, the change's code, when, and the old
  address on the notice that goes to it. A row goes, address and all, once it is
  settled, at the next hourly purge.
- `account_security_addresses`: the Primary e-mail, a SHA-256 digest of the
  Personal one, and when. One row per active account.
- `account_security_comparison`: when a comparison last ended.

Account erasure deletes the person's rows of the first two in its own
transaction, and no write puts one back.

## Metrics

On `/v1/metrics`, every series from the start and no label naming a person:

- `skylab_security_notices_total{type,result}`: `type` is one of the two types,
  `result` is `queued`, `sent`, `skipped` (nobody to send to) or `failed` (one
  try, which is made again).
- `skylab_security_notices_not_told_total{reason}`: the table above.
- `skylab_outbox_*{outbox="mail_outbox"}`: the backlog and what was given up
  ([outbox-metrics.md](outbox-metrics.md)).

## Turning it on

1. SkyNotify's two types and templates are seeded.
2. Core is released with the setting off. Its migrations come with it.
3. `core.keycloak` is bound to `KK.EVENT.CLIENT.<realm>.SUCCESS.*.UPDATE_CREDENTIAL`
   and `KK.EVENT.CLIENT.<realm>.SUCCESS.*.REMOVE_CREDENTIAL`, before the Keycloak
   whose provider publishes them (3.7.0) is released. While the setting is off
   core acks them.
4. `SECURITY_NOTIFICATION=on`, with `EVENTS_ENABLED=true` and the user sync on.
   The startup log says when either is missing. The first pass records the
   addresses and tells nobody.

Turning it off stops new notices; the queued ones still go. Before an older
image, wait for `skylab_outbox_pending{outbox="mail_outbox"}` to reach 0: an
older core leaves the rows waiting, and the down migration refuses while one
does.
