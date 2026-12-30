# Account security notices

A person is told when their password, a passkey, an authenticator app or an
e-mail address changes, whether they changed it or an administrator did, and when
a sign-in account is linked or removed, by them or by an administrator. The
notice is a Notification of SkyNotify's, so it comes by e-mail and lands in the
inbox (Hesap Merkezi "Bildirimlerim", sky-app). It is the only sign of a change
the person did not make, so neither can be turned off.

Off until `SECURITY_NOTIFICATION=on`. Unset or `off`, no change is told; another
value stops core. Code: `internal/securitynotice`.

## What is told

Two types of SkyNotify's, whose keys are also their e-mail templates':

- `account.security-alert` goes to the person, by e-mail to their Primary
  e-mail and to the inbox. `EventTitle` is one of the template's twelve titles,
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
| a sign-in account of an identity provider (Microsoft) linked, removed by the person | Giriş hesabı bağlandı, Giriş hesabı kaldırıldı | `FEDERATED_IDENTITY_LINK`, `REMOVE_FEDERATED_IDENTITY` |
| the Personal e-mail added, changed, removed | Kişisel e-postan eklendi, değişti, kaldırıldı | the comparison below |
| the Primary e-mail changed | Birincil e-postan değişti; the old address too | the comparison below |
| an administrator's change on the person card | Bir yönetici hesabını değiştirdi; the old address too when the Primary e-mail changed | core's own write |
| a password set, a credential removed or a sign-in account linked or removed by an administrator in Keycloak's console | Bir yönetici hesabını değiştirdi | Keycloak's admin event |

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

**Sign-in account events** are handled the same way. `FEDERATED_IDENTITY_LINK`
is a link to an account that already existed, at a first Microsoft sign-in or
from Hesap Merkezi. A first sign-in that opens a new account is a `REGISTER`
alone, and one that signs in with a linked account makes neither, so neither is
told. The event does not say which provider's account it is. An administrator's
removal on the person card is told as theirs, by core's own write, and what they
link or remove in Keycloak's console by its admin event (below).

**The addresses are compared.** Keycloak's events say that an e-mail changed,
not what it was. The user sync ([user-sync.md](user-sync.md)) compares, as a step
of every pass and under its lock, every account's Primary and Personal e-mail
with the ones `account_security_addresses` holds and tells the difference.
`UPDATE_EMAIL`, `UPDATE_PROFILE` and an admin's `USER UPDATE` wake the sync, so
this takes seconds, and a change made in the Keycloak console is found too. A
repeated or lost event changes nothing. The Primary and the Personal e-mail
changed together are one notice.

`users.email` does not do instead: the same pass and a person's next token
overwrite it before the comparison, and the old address would then never be told.

**An administrator's write** queues its notice after Keycloak took it. The
database failing there does not undo the change: it is counted (`not_queued`)
and logged. A write of the addresses first holds the person's row for two
minutes, and records the addresses it changed with the notice, so the comparison
does not tell the same change again. If core stops in between, the hold runs out
and the comparison tells it as the person's own.

The person may have changed an address themselves just before, unseen by the
comparison yet. If the administrator changed the Primary e-mail, both old
addresses are told: the one Keycloak held and the one core had recorded. An
address the administrator left alone stays as recorded, and the comparison tells
the person's change of it.

**A change in Keycloak's console** is an admin event, which Keycloak does not
publish. The console audit ([console-audit.md](console-audit.md)) reads it back
within its interval (a minute): a `USER` `ACTION` on
`users/{id}/reset-password`, or on `users/{id}/credentials/{credential}` for one
removed, or a `USER` `UPDATE` of `users/{id}` that set the password
([console-audit.md](console-audit.md#an-accounts-update)). It also finds what a script or another service did through Keycloak's
Admin REST API. core's own writes are left out there, by their author.

A sign-in account linked or removed there is a `USER` `CREATE` or `DELETE` on
`users/{id}/federated-identity/{provider}`, told without naming the provider. One
linked within 15 minutes of the account's opening belongs to the sign-up and is not
told, as at a first sign-in.

- The event names the type of the removed credential since Keycloak 26.7. Without
  it, or for one core has no word for (recovery codes), the person is told that one
  of their ways to sign in was removed, and not which.
- An event is told once: its id goes into `consumed_events` with the notice, so a
  restart or a second core that reads it again tells nothing.
- Nothing from before the notices were turned on is told, nor from while they were
  off, however long the console audit has been on
  (`console_audit_cursor.accounts_since`). It is the console audit that notes that
  they are off: with `KEYCLOAK_CONSOLE_AUDIT` turned off alone, or both at once,
  what the last 24 hours brought is told once they are on again. For it not to be,
  turn `SECURITY_NOTIFICATION` off first and leave `KEYCLOAK_CONSOLE_AUDIT` on for
  at least one more pass.
- One password set is one notice: the person's own change is told as theirs, and not
  again for an update of the account at the same moment.
- core reads the event's path, author and that type. The new password is not in
  the event; neither the key's name nor the person's data in it is read, and no log
  line or record names the person.

Nothing else is told from there. The comparison above finds an address.

## What is not told

Counted in `skylab_security_notices_not_told_total`:

| `reason` | |
| --- | --- |
| `other_credential` | recovery codes, or a type core does not know |
| `too_old` | an event of either kind more than 24 hours old, or an address found after a day without a whole comparison (`SECURITY_NOTIFICATION` was off, core or the sync was down) |
| `sign_up` | within 15 minutes of the account's opening: the sign-up sets its own password and address |
| `disabled` | the Primary e-mail of a disabled account, not changed through core: the person is not told, the address it was still is. Its Personal e-mail is not recorded while it is disabled, so the person is told of that change once the account is open again |
| `no_account` | nobody in Keycloak, a service account, or an account being erased |
| `mass_change` | more than 50 people's addresses at once: a change of the realm, not of their accounts. Core records them, does not tell the people and logs a warning. Their old addresses are still told (below) |
| `previous_address_unknown`, `previous_address_shared` | the person is told, the old address is not: core has none, or it is on the club's domain, whose mailbox is shared |
| `not_queued` | an administrator's change the database did not take the notice of |

A person whose addresses core has not recorded yet is recorded and not told, so
the first comparison is silent.

**Many changes at once** would otherwise be a way to hide one: whoever takes an
account over changes fifty of their own in the same minute. So the old addresses
are told past the limit too, at most 200 in one comparison, those of the accounts
opened first: accounts made to hide a change are newer than the one it hides.
The limit keeps a change of the realm from mailing everybody. Before a planned
one turn the setting off, and empty the table before turning it on again
([below](#turning-it-on)).

A script that removes the credentials of many people is told to each of them.
Turn the setting off before a planned one and on again after the console audit's
next pass; what it did in between is not told.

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
  account ID and the Personal one, and when. One row per active account. The
  digest has no secret in it, so a guessed address can be checked against it: it
  is personal data like the address itself.
- `account_security_comparison`: when a comparison last ended.
- `consumed_events`, consumer `core.console-audit`: the ids of the admin events
  told, for 30 days. No personal data.

Account erasure deletes the person's rows of the first two in its own
transaction, and no write puts one back. A core older than these tables erases
without them: the hourly purge of the next one deletes the addresses of every
account that is no longer active, also when the setting is off.

## Metrics

On `/v1/metrics`, every series from the start and no label naming a person:

- `skylab_security_notices_total{type,result}`: `type` is one of the two types,
  `result` is `queued`, `sent` (SkyNotify accepted it, not that the mail
  arrived), `skipped` (nobody to send to) or `failed` (one try, which is made
  again).
- `skylab_security_notices_not_told_total{reason}`: the table above.
- `skylab_security_notices_enabled`: whether changes are told.
- `skylab_security_notices_last_comparison_timestamp_seconds`: when the last
  whole comparison of the addresses ended, also one of an earlier core. 0 from a
  start until the first comparison begins, and while the setting is off.
- `skylab_security_notices_comparison_failures_total`: comparisons that Keycloak
  or the database stopped; the log has a warning for each.
- `skylab_outbox_*{outbox="mail_outbox"}`: the backlog and what was given up
  ([outbox-metrics.md](outbox-metrics.md)).

### Alarms

Each core has its own series, and one core at a time compares: take the largest
value of the two gauges, and the sum of a counter's increases. While
`skylab_security_notices_enabled` is 1:

- any `increase(skylab_security_notices_not_told_total{reason="mass_change"}[1h]) > 0`:
  the addresses of more than 50 people changed at once and they were not told,
  only up to 200 old addresses. Find who changed them.
- any `increase(skylab_security_notices_not_told_total{reason="not_queued"}[1h]) > 0`:
  an administrator changed an account and the person was not told, because the
  database did not take the notice. The log has an error for each.
- `time() - skylab_security_notices_last_comparison_timestamp_seconds > 3600` for
  ten minutes (the 0 after a start passes in less): changed addresses are not
  being found, and what is found after 24 hours is not told. The comparison runs
  every `USER_SYNC_INTERVAL` (5 minutes). With `comparison_failures_total` rising
  it is the comparison that fails, else the user sync does not get to it
  ([user-sync.md](user-sync.md)).

`skylab_security_notices_enabled` 0 or missing with `SECURITY_NOTIFICATION=on`
means Keycloak or SkyNotify is not configured; the startup log says which.

## Turning it on

1. SkyNotify's two types and templates are seeded.
2. Core is released with the setting off. Its migrations come with it.
3. `core.keycloak` is bound to `KK.EVENT.CLIENT.<realm>.SUCCESS.*.UPDATE_CREDENTIAL`
   and `KK.EVENT.CLIENT.<realm>.SUCCESS.*.REMOVE_CREDENTIAL`, before the Keycloak
   whose provider publishes them (3.7.0) is released, and the same way to
   `….FEDERATED_IDENTITY_LINK` and `….REMOVE_FEDERATED_IDENTITY` before 3.8.0.
   While the setting is off core acks them.
4. `KEYCLOAK_CONSOLE_AUDIT=on` for the changes in Keycloak's console, and the
   club's realm keeping its admin events (`adminEventsEnabled`; Realm settings >
   Events > Admin events settings). Check both before turning this on.
5. `SECURITY_NOTIFICATION=on`, with `EVENTS_ENABLED=true` and the user sync on.
   The startup log says when one of these or the console audit is missing. The
   first pass records the addresses and tells nobody.

Turning it off stops new notices; the queued ones still go. Before an older
image, wait for `skylab_outbox_pending{outbox="mail_outbox"}` to reach 0: an
older core leaves the rows waiting, and the down migration refuses while one
does. A core that has the notices but not the sign-in account ones settles a
waiting one of theirs without sending it.

Off, `account_security_addresses` keeps its rows and nothing updates them: back
on within a day, the first comparison still tells what changed in between. To
leave it off, empty the table once core runs with the setting off:

```sql
DELETE FROM account_security_addresses;
```

Turned on again, core records everybody anew and tells nobody of the first
comparison. What happened in Keycloak's console while it was off is not told
either way.
