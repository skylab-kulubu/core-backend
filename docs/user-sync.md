# User sync

Core keeps a row per person (`users`, CONTEXT "User") with the person's Sky
number. Until this sync, the row was opened only when the person's own token
first reached core (JIT), or when an admin list or another core path happened
to touch them. A person who signed up in Keycloak and never called core (sign-up
by e-mail that returns to Forms or to the Account Center's home page) had no
row, no Sky number and no Welcome mail.

The user sync closes that gap the way a directory provisioning service does
(Microsoft Entra's provisioning cycle): it reads the source of truth, Keycloak,
on a schedule and brings core in line. JIT stays as it is.

## A pass

Every `USER_SYNC_INTERVAL` (5 minutes), and soon after a wake, one core replica:

1. takes the session advisory lock `core-backend user sync` without waiting. A
   replica that finds it taken skips the pass (`passes_total{result="locked"}`).
2. reads all of Keycloak's accounts (`GET /admin/realms/{realm}/users`, full
   form, since the School e-mail is an attribute; 100 a page, 200 ms between
   pages) before it writes anything: a page
   that fails stops the pass with nothing written. Service accounts
   (`service-account-*`) are left out and disabled accounts are left alone.
   Keycloak lists by username; the pass takes the people in the order Keycloak
   created them (`createdTimestamp`, an account without one first), so Sky
   numbers follow sign-up order. A first request (JIT) in between still takes
   the next number at once.
3. for a person core has no row for, or whose row has no Sky number, runs the
   same upsert as JIT (`user.Service.Ensure`): it opens the row from Keycloak's
   e-mail, names, School e-mail and username, assigns the next Sky number and writes it to
   Keycloak's `skyNumber` attribute. On a row that exists without a Sky number
   the upsert also takes Keycloak's e-mail, School e-mail and username over the
   row's (names stay), as JIT does with the token's. A person with a deletion request or a
   row that is being erased or is erased is not opened again (the upsert
   refuses). At most 100 such writes per pass, 50 ms apart.
4. brings an active row's e-mail, first name, last name and School e-mail to
   what Keycloak has: a blank is filled and a different value replaced. Keycloak
   owns all four, so what core mails, prints on a certificate or shows at the
   door follows a change made in the Account Center, by linking the YTÜ account
   or in Keycloak's console within one pass, whether or not the person opens an
   app. A value Keycloak has none of (empty, or only spaces) never replaces the
   row's. The first and last name go together: when Keycloak has one of them
   blank and the row does not, neither is written ("Ali Veli" with no last name
   over "Ali" "Veli" would read "Ali Veli Veli"). A row that is already the same is not written, and neither is one that
   is being erased or is erased. See [Which write wins](#which-write-wins).
5. sends the Welcome mail to a person who is owed one (below). At most 25 mails
   per pass.
6. with `SECURITY_NOTIFICATION=on`, compares every account's Primary and Personal
   e-mail with the recorded ones and tells the people whose changed
   ([account-security-notices.md](account-security-notices.md)). A failure there is
   logged, counted and left to the next pass.
7. while guest account links or the club memberships are on, reads the
   verified-address directory anew and links the guest Tickets and certificates
   of the addresses an account now holds verified ([guest-account-links.md](guest-account-links.md)),
   and with `CLUB_MEMBERSHIP=on` the club memberships recorded for them
   ([club-membership.md](club-membership.md#linking)).
   A failure there is logged and left to the next pass; the pass itself does
   not fail.

What a pass could not do (a Keycloak page that failed, a person whose row could
not be written, the per-pass limits) is the next pass's: nothing is lost by
stopping. A page read that fails stops the pass; a failure on one person is
counted and the pass goes on.

### Which write wins

Keycloak's value does. A name changed in the Account Center or on the panel's
person card is written to Keycloak first and to core right after it. A pass that
had read the person's page before that change would put the old name back, so the
pass takes the database's time before its first page and replaces no value in a
row written since then (`users.updated_at`): it counts the row as `deferred` and
the next pass, whose read is newer, decides. A first request (JIT) writes the
row too, so a person who is using an app at that very moment may wait one pass
longer. Blanks are filled either way.

Two writes that did not come from Keycloak do not last:

- a name written to core alone (`PATCH` or `PUT /v1/users/me` by hand) goes back
  to Keycloak's in the next pass;
- an access token issued before a change of e-mail still carries the old address,
  and JIT stores what the token says. The row can go back to the old address
  until that token expires (5 minutes); the next token or pass corrects it.

A changed address by itself mails nobody: the Welcome mail goes by its own mark
(below), and the notice of a changed address compares addresses recorded apart
from this row ([account-security-notices.md](account-security-notices.md)).

Account erasure reads the row's two addresses besides Keycloak's
([account-lifecycle.md](account-lifecycle.md)). An address the person replaced
with another in Keycloak is no longer among them after the next pass; it may be
someone else's by then, and core keeps no list of earlier addresses. An address
only removed there, with none in its place (a School e-mail, say), stays
in the row and so among them, since a blank replaces nothing. A row that is being erased
is not written, so what an erasure started with stays until it ends.

## The Welcome mail

The sync is the only sender of the Welcome mail. JIT, an admin's new user
(`POST /v1/users`) and, with `EVENTS_ENABLED=true`, Keycloak's events on
`core.keycloak` (a sign-up, a change of e-mail or profile, an admin's change
to a user; [integration-events.md](integration-events.md)) only wake it, so
the mail goes within seconds of a sign-up or a first request, and at worst at
the next tick. A wake never starts a pass sooner than
30 seconds after the previous one.

A person is owed the mail when all of these hold:

- the row is active and has an e-mail;
- the row's `welcome_sent_at` is empty;
- Keycloak created the account (`createdTimestamp`) on or after
  `WELCOME_MAIL_SINCE` (by default 2026-10-19 00:00 Istanbul, when sign-up by
  e-mail went live). An account Keycloak has no creation time for is older than
  that and is owed nothing.

Which path opened the row does not matter: the mark decides, so neither JIT nor
the admin list nor any other path can use up the mail.

The mail goes at least once and never twice: the sync posts it under its
try's `Idempotency-Key`, `core:welcome:<try id>:v1`, and marks the row
(`welcome_sent_at`) only after SkyNotify answered. The try id is random,
written with the first try (`welcome_try_id`) and the same on every try after
it; it is not the person's id, as SkyNotify's contract keeps people out of
keys (it keeps a key 72 hours as it is). Both its posts, the template key's and, after a 404, the template
id's, go under that one key: SkyNotify keeps a key only with a mail it took,
so the key belongs to the first try that went, whichever template it went by,
and a later try by the other template is another body under it, `422
mail_task.idempotency_key_reused`, read as sent. SkyNotify
answers a repeat of an accepted key with its first answer and queues nothing,
for 72 hours (`POST /v1/mail_tasks/single`), so a try after one that may have
gone (no answer, a crash before the mark) cannot send the mail again. The
pattern is the certificate mails' ([certificate-mail.md](certificate-mail.md))
and the transactional outbox's: the row is the outbox, the pass the relay,
the key SkyNotify's idempotent receiver.

Before the post the row notes its first try (`welcome_tried_at` and
`welcome_try_id`, migration `20261206090000`; one statement that also says
whether this try noted it).
After the post:

| Outcome (`mail.WelcomeOutcome`) | Meaning | The row |
| --- | --- | --- |
| `sent` | SkyNotify took the mail task (2xx), now or on an earlier try under the same key (its first answer again; `422 mail_task.idempotency_key_reused` when a name changed since that try) | marked |
| `refused` | SkyNotify refused the mail itself for good (400, 413, any other 422: an address or body it will not take) | marked: the mail was tried and warned about once; trying every pass would repeat the refusal |
| `deferred` | SkyNotify refused it for a reason about core's setup or its own state, which a fix can clear (401, 403: token, role or audience; 404: template not seeded; 409: template not publishable; 408, 429, 5xx; any other status) | not marked, the next pass sends again; a first try takes its note back |
| `not_sent` | nothing left core: no token, SkyNotify could not be connected to | not marked; a first try takes its note back |
| `unknown` | the request went out and no answer came: SkyNotify may have taken it | not marked, the note stays: the next pass sends again under the same key |
| `expired` | not a post: a try that may have reached SkyNotify is `mail.WelcomeKeyLimit` (48 hours) old, and SkyNotify keeps a key 72 hours; another try could mail twice | marked without a post |

`refused` and `expired` are give-ups the watchdog reads with every other
outbox's: `skylab_outbox_given_up_total{outbox="users",reason="refused|expired"}`,
and a try waiting for its answer is `skylab_outbox_pending{outbox="users"}`
and `skylab_outbox_oldest_pending_seconds{outbox="users"}` (from
`welcome_tried_at`; [outbox-metrics.md](outbox-metrics.md)).

A note is taken back only after a first try that surely left nothing at
SkyNotify, so a setup fixed days later still sends; once a try may have gone,
the 48 hours run from it. Every pass, right after it takes the lock and
before it reads Keycloak, ends as `expired` every unmarked row whose first
try is 48 hours old, whatever became of its person (disabled in Keycloak,
gone from it, being erased, no longer owed): the pass mails only the people
it reads, and such a row would otherwise wait for ever. The post has its own 20-second bound and does not
end with the pass: a shutdown during a post lets it finish instead of leaving
its outcome unknown, and marks the row after it. A pass stopped between the
note and the post takes the note back. Passes are one at a time (the lock
above); two that overlapped anyway would send under the same key.

When the migration `20261020180000` added the column it marked every row that
had an e-mail with its `created_at`: until then the Welcome mail went out when
such a row was opened. A row without an e-mail cannot have received one and
was left unmarked, so the sync sends it once Keycloak gives the address and the
account is recent enough. A row with an e-mail that was opened after
`WELCOME_MAIL_SINCE` by a path that sent no mail (the admin list, a ticket
application, a read link) counts as welcomed; nothing in core tells it apart.
SkyNotify does: the one-time operator step
`ops/wizards/core-welcome-isaret-duzelt-20261020.sh` (hub repository) takes
back the mark of such rows whose address has no `core.welcome` mail in
SkyNotify since the cutoff, and the sync then sends.

## Settings

| Variable | Default | Meaning |
| --- | --- | --- |
| `USER_SYNC_ENABLED` | `true` | `false` turns the sync off: no row is opened by it and no Welcome mail goes. Any other value stops core. Without Keycloak (`KEYCLOAK_URL` unset) it is off. |
| `USER_SYNC_INTERVAL` | `5m` | Time between passes, a Go duration from `1m` to `24h`. |
| `WELCOME_MAIL_SINCE` | `2026-10-19T00:00:00+03:00` | RFC 3339. Accounts Keycloak created before it get no Welcome mail. |

The Welcome mail also needs SkyNotify: `SKYNOTIFY_URL` (no default: unset, mail is off and every attempt logs `ERROR skynotify_url_missing`) and a
welcome template key or id ([skynotify-templates.md](skynotify-templates.md)).
Without them the sync still opens rows and assigns Sky numbers, marks nothing
and says so at startup.

Core's Keycloak client already holds what the sync needs: `view-users` for the
list and `manage-users` for the `skyNumber` attribute (both used by the admin
user list before).

## What it tells

One log line per pass that changed something, and one per failed pass. They
carry counts and a stage, never a person:

```json
{"event":"user_sync_pass","seen":312,"created":4,"sky_number_assigned":0,"profile_filled":1,"profile_updated":2,"email_updated":1,"name_updated":2,"welcome_sent":3,"welcome_refused":0,"welcome_deferred":0,"welcome_not_sent":0,"welcome_unknown":0,"welcome_expired":0,"deferred":0,"errors":0}
{"event":"user_sync_failed","level":"warn","stage":"keycloak","seen":0,"errors":0}
```

`profile_filled` counts the rows that had blanks filled and nothing replaced,
`profile_updated` those that had a value replaced; `email_updated` and
`name_updated` say how many of these had the e-mail and the first or last name
replaced (one row can be in both). The first pass of a core that begins to
follow Keycloak replaces every value that had drifted until then, so its count
can be large once.

Every Welcome mail that does not go leaves `skynotify_call_failed` with
`"kind":"welcome"` and a reason: `upstream_error` or `template_missing` with
SkyNotify's status, `token_unavailable`, `unreachable`, `no_answer`
([skynotify-templates.md](skynotify-templates.md#what-a-refused-call-writes)).

`/v1/metrics`:

- `skylab_user_sync_enabled`, `skylab_user_sync_welcome_enabled`
- `skylab_user_sync_passes_total{result="ok|locked|failed"}`
- `skylab_user_sync_accounts_total{change="created|sky_number_assigned|profile_filled|profile_updated"}`
- `skylab_user_sync_welcome_total{outcome="sent|refused|deferred|not_sent|unknown|expired"}`
- `skylab_user_sync_errors_total`, `skylab_user_sync_deferred_total`
- `skylab_user_sync_last_success_timestamp_seconds`

## Against the standard

What matches Microsoft Entra's provisioning: a scheduled pass against the
directory (Entra runs a cycle every 20 to 40 minutes; this one every 5), the
directory as the source of truth for identity fields, matching by the
immutable id (`sub`), overwriting in the target only the attributes the
directory owns (the e-mails and the names; the rest of the profile is core's), a scoping rule (enabled people, no service accounts),
and failures retried by the next cycle rather than lost. For the Welcome mail:
the transactional outbox (microservices.io: the relay sends until the
receiver took it, at least once) with an idempotency key on every retry of
one mail (the IETF Idempotency-Key header draft; Stripe's keys, kept for a
window the client retries within).

Deviations: it is a full read every pass, not a delta (Keycloak has no delta
query and the realm is a few hundred accounts); it never disables or deletes a
row (erasure has its own path, [account-lifecycle.md](account-lifecycle.md));
and it sends the Welcome mail itself, which in Entra would be a lifecycle
workflow apart from provisioning.

## Rolling back

A core from before step 4 replaced values only fills blanks again; the values
already brought in line stay, and they are Keycloak's own.

`USER_SYNC_ENABLED=false` and a redeploy stops it. The rows and Sky numbers it
opened stay (the same rows JIT would open). The migration's down drops
`welcome_sent_at`; the code before this change does not read it.

The Welcome mail's key and `welcome_tried_at` roll back with the image: the
core before them marks before it posts and does not read the column, which
stays (`20261206090000`'s down drops it). A row with a try pending (no
answer yet) is marked and sent once more by that core, without a key: the
one case it could mail twice, as it always could after a crash.
