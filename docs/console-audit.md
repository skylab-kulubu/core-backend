# Keycloak console changes in the audit record

Keycloak's own console (and its Admin REST API) can change Groups, role
mappings and clients without core. The club keeps the console for
emergencies; this is the detection: with
`KEYCLOAK_CONSOLE_AUDIT=on`, core reads Keycloak's admin events back, writes
each change made outside core to the [Team audit record](team-audit.md), and
sends the [privilege notice](privilege-change-mail.md) and the
[membership mail](team-membership-mail.md) for it as it does for the same
change made in the panel. Nothing is undone.

## How it reads

- Every `KEYCLOAK_CONSOLE_AUDIT_INTERVAL` (default 1m, 15s to 10m) core asks
  `GET /admin/realms/{realm}/admin-events` (`realm-management/view-events`,
  which core's service account holds) for the events from where it stopped,
  oldest first, 200 a page, at most 10 pages of new events a pass; a page
  with only events it has handled is not counted. Resource types:
  `GROUP`, `GROUP_MEMBERSHIP`, `REALM_ROLE_MAPPING`, `CLIENT_ROLE_MAPPING`,
  `CLIENT`, `CLIENT_ROLE`, `REALM_ROLE`, and `USER` while
  `SECURITY_NOTIFICATION` is on (below).
- One core reads at a time (a Postgres session advisory lock); another
  core's pass is skipped (`outcome="locked"`).
- Each pass starts two minutes before where it stopped. Keycloak stamps an
  admin event when the change is made, before its transaction commits, so
  an event that commits after a later one was read would otherwise fall
  behind the cursor. What the overlap reads again is skipped: by the
  process's memory of the events it handled, and after a restart by the
  record's unique `keycloak_event_id` (a `duplicate`, no second row, no
  second mail).
- Where it stopped is `console_audit_cursor` (one row: the newest event time
  read, in epoch milliseconds, and the ids read at that millisecond). The
  first pass after the switch is turned on only sets it to now: the 30 days
  Keycloak already keeps are not read, so no old change is mailed.
- The realm has to keep its admin events (`adminEventsEnabled`), and their
  representation (`adminEventsDetailsEnabled`) for a role's name or a Group's
  path. Check both in the realm before turning this on.
- An event made by core's own service account (the `sub` of core's token)
  is skipped: core's write has its row already, naming the person. An event
  of a write that failed (`error`) is skipped.
- Keycloak keeps admin events 30 days ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md)). A cursor older than 29 days
  (core off that long) logs a WARN and counts
  `skylab_console_audit_gap_total`: changes may have been missed.
- Keycloak unreachable, or a row that cannot be written: the pass stops,
  the cursor stays before the event, the next pass reads it again.

## What is written

Every row: `via` `console`, `actor_basis` `console`, `outcome` `ok`,
`occurred_at` Keycloak's time of the change, `actor_id` the subject Keycloak
names (an account of the master realm or of the club's), `client`
`keycloak:reconcile` (a reconciler, below), `keycloak:master` (the author
signed in to another realm) or `keycloak:realm`, `keycloak_event_id` the admin event's id (unique: an event
is written once, so reading it again writes and mails nothing). Never a
name, an e-mail address, an IP address, a user name or a client secret;
Keycloak's `details` are not read.

| Admin event | Row | Mail |
|---|---|---|
| `GROUP_MEMBERSHIP` `CREATE` / `DELETE` (`users/{u}/groups/{g}`) | `member.add` / `member.remove`, the Group and the person | the person's membership mail; for a Privileged Group the privilege notice (ADMIN and the root's members) |
| `*_ROLE_MAPPING` on a Group (`groups/{g}/role-mappings/…`) | `group.roles`: `after.roles` the roles mapped (`CREATE`), or `before.roles` those unmapped (`DELETE`); only the change, not the Group's whole mapping | the privilege notice to ADMIN |
| `*_ROLE_MAPPING` on a person (`users/{u}/role-mappings/…`), a service account's included | `user.roles`, the person as target, no Group | none yet: a WARN line without the person and `skylab_console_audit_direct_user_roles_total` (the notice's template has no wording for a direct role; the groups-only model has none) |
| `GROUP` `CREATE` / `UPDATE` / `DELETE` | `team.create` / `group.attributes` / `team.delete` with the Group's id, path and code | none |
| `CLIENT` | `keycloak.client`: the client's id and client id, the operation, and the kind of a sub-resource (its name only) | none |
| `CLIENT_ROLE`, `REALM_ROLE` (a role made, changed, deleted; composites added or removed) | `keycloak.role`: client, role, and the composites' names | none |

Role names are `client:role`, a realm role `:ROLE` (the notice shows
`realm:ROLE`); a client Keycloak cannot name any more is `?`. A Group gone
and not named by the event keeps the path `/` (unknown) and its notice is
not sent. Rows and notices go through the same writers as the panel's
([team-audit.md](team-audit.md), [privilege-change-mail.md](privilege-change-mail.md)):
the notice of a console change names the console ("Keycloak konsolu") and
keeps Keycloak's time.

## A person's password and credentials

With `SECURITY_NOTIFICATION=on` a person is told when their password is set, a
credential of theirs removed or a sign-in account linked or removed in the console:
a `USER` `ACTION` on `users/{u}/reset-password` or `users/{u}/credentials/{c}`, a
`USER` `UPDATE` of `users/{u}` that set the password (below), or a `USER` `CREATE`
or `DELETE` on `users/{u}/federated-identity/{provider}`. It is told by the
[account security notices](account-security-notices.md) and is no row of the
record; who did it is in Keycloak's own admin events, for 30 days. The other
`USER` events are read past: their representation, the person's names and
addresses, is dropped as it is read.

- Told from the moment the setting is first on: `accounts_since` in
  `console_audit_cursor`, empty while it is off. The place where the reader
  stopped does not do for that, since it may be days old.
- The event's id goes into `consumed_events` with the notice, so an event is told
  once whichever core reads it.
- A person who cannot be told (Keycloak not answering for their account) is asked
  for again each pass and keeps nothing else waiting: the rows, their mail and the
  other people go on. The pass counts as `failed` meanwhile, and the stored cursor
  stays at that event, so that a restarted core reads it again. An event more than
  24 hours old is passed.
- A reconciler's change is told as well (below): none of them touches a person's
  credentials.

### An account's update

An update set the password when `GET /users/{u}/credentials` says that the password
was set in the ten seconds before it (`PasswordWindow`). Keycloak stamps both
within the one request, by the same clock.

- One password is told once. Its event is the first one since it was set: an
  update after a reset (core's own too) or after another update is not told. Nor
  is one at the moment of the person's own change, which Keycloak keeps as an
  `UPDATE_CREDENTIAL` (`GET /events`): they are told of that one. For a core that
  starts in between, each pass reads ten seconds further back than its two-minute
  overlap; an update from there only says what may have set a password.
- An update is looked at once it is ten seconds old, so usually in the pass that
  reads it, else in the next.
- Each pass reads a person's credentials once, however many updates their account
  had, and at most 200 people's (`MaxPasswordChecks`); a password it finds costs one
  more read. The next pass goes on with the others, and what needs no look does
  not wait for them. core's own updates are not looked at.
- A read that fails leaves the update waiting, and the stored cursor at it. The pass
  is no failed one: `skylab_console_audit_updates_waiting` counts them and a WARN
  line says why. After three in one pass
  (`MaxFailedChecks`) the rest are left to the next, so a Keycloak that does not
  answer does not hold the reader up.
- An update not looked at within 24 hours is let go: `outcome="unchecked"` and a
  WARN line with how many.

## Reconcilers

A change made by a reconciler, an automation that signs in with a
**confidential** client of the club's realm and its service account, is
recorded with `client` `keycloak:reconcile` and **sends no mail** (no
membership mail, no privilege notice, no direct-role warning: reconcilers
map roles to Groups and service accounts by design). The
management terms still hear of a membership, and a person of their password or
credential.

`KEYCLOAK_CONSOLE_AUDIT_AUTOMATION_CLIENTS` names those clients. Today that
is `account-center-config` (e-skylab-keycloak
`config/reconcile-account-center.sh` signs in with it and its secret, and
writes Group and person role mappings). The setting takes client ids only,
which core reads with `view-clients` on the first pass (a client recreated
keeps its client id, not its internal id). An internal id (a UUID) is
refused at startup: it could be the master realm's `admin-cli`, which core
cannot read, and silence people. A client Keycloak does not know, a public
client, or one without a service account (`publicClient=false` and
`serviceAccountsEnabled=true` are required) stops the reader with an error
until the setting is fixed: nothing is skipped (the next pass reads from the
same place).

**Never a public client.** `admin-cli` and `security-admin-console` are
refused: people sign in through them (the master realm's administrators use
`admin-cli` by hand with kcadm), and their changes must be mailed. So
`config/app-assignments.sh`, `leader-app-roles.sh` and `dk-read-only.sh`,
which sign in as a master administrator through `admin-cli`, are recorded
and **mailed** as the console's until they move to a confidential client
(an e-skylab-keycloak change, after its release freeze).

## Configuration

| Variable | Unset | Values |
|---|---|---|
| `KEYCLOAK_CONSOLE_AUDIT` | `off` | `on`, `off`; anything else stops core |
| `KEYCLOAK_CONSOLE_AUDIT_INTERVAL` | `1m` | a Go duration from `15s` to `10m` |
| `KEYCLOAK_CONSOLE_AUDIT_AUTOMATION_CLIENTS` | none | the reconcilers' confidential clients, by client id (`account-center-config`), comma separated (above); a UUID, `admin-cli`, `security-admin-console` or a malformed value stops core; a client that is public or has no service account stops the reader |

The startup line says `keycloak console audit: off (…)` or
`keycloak console audit: on (every 1m0s; GROUP,…)`. On without Keycloak (the
in-memory directory) it says OFF and reads nothing.

## Metrics (`/v1/metrics`, internal)

- `skylab_console_audit_enabled`
- `skylab_console_audit_events_total{outcome}`: `recorded`, `account_notice`
  (given to the account security notices, whose own metrics say what became of
  it), `duplicate`, `skipped_self`, `skipped_error`, `unsupported` (an event
  neither the record nor a notice has a use for, or one without an author),
  `write_failed`, `unchecked` (an account's update not looked at within 24 hours).
  With `SECURITY_NOTIFICATION=on` every change of an account is
  read, most of them core's own, so `skipped_self` and `unsupported` rise with
  them.
- `skylab_console_audit_pass_total{outcome}`: `ok`, `failed`, `locked`
- `skylab_console_audit_updates_waiting`: updates of an account whose person may
  still have to be told: not looked at yet, or not told
- `skylab_console_audit_gap_total`, `skylab_console_audit_direct_user_roles_total`
- `skylab_console_audit_last_success_timestamp_seconds`,
  `skylab_console_audit_lag_seconds`

No label names a person or a path.

`skylab_console_audit_lag_seconds` is the age of the newest event read: it
grows in a quiet period (nobody changes anything), so it is no alarm alone.
Alarm on `skylab_console_audit_last_success_timestamp_seconds` older than a
few intervals, or `pass_total{outcome="failed"}` rising. A person who cannot be
told does both; the log line says `account notice` and how many wait, and the
record is written all the same. `skylab_console_audit_updates_waiting` that stays
above 0 for an hour is mostly Keycloak not answering for someone's credentials: they
are not told after 24 hours.

## Guarantees

- A row is written once per admin event (the unique `keycloak_event_id`).
- The mail is queued after the row: if core stops between the two, the
  row stands and its mail is lost. Reading the event again finds the row
  and sends nothing. This is the panel's guarantee too (its mail is queued
  after Keycloak answered).
- An event older than Keycloak keeps (30 days) is gone: see the gap
  metric.

## Rollout and rollback

1. Release core (migration `20261126110000`, after `20261126101700`, and
   `20261224810000` for `accounts_since`) with the switch off.
2. `KEYCLOAK_CONSOLE_AUDIT_AUTOMATION_CLIENTS=account-center-config`, then
   `KEYCLOAK_CONSOLE_AUDIT=on`. The first pass sets
   the cursor to now.
3. Check from the metrics (the release wizard reads them, `/v1/metrics`):
   `skylab_console_audit_enabled 1`; within a few intervals
   `skylab_console_audit_last_success_timestamp_seconds` moves forward and
   `skylab_console_audit_pass_total{outcome="failed"}` stays where it was
   (a failing pass, e.g. an automation client refused, counts there and
   logs why).
4. By hand, if wanted: add someone to a test Group in the console; within
   a minute the panel's audit tab shows a `via` `console` row.

Rollback: `KEYCLOAK_CONSOLE_AUDIT=off` (the cursor stays; turned on again
within 30 days, it goes on from there). **The down migration deletes the
console rows** (the record's narrowed checks cannot keep them), the cursor
and the notice marker; export them first if they must be kept. An older core runs on the
new schema: it writes none of the new values and sends a queued console
notice without the console's name.

## Compared with Microsoft Entra

- **Matches:** the directory's audit log keeps every change with its author
  (Entra audit logs, read through Graph `directoryAudits`); a privileged
  assignment tells the administrators and the person (PIM's "role
  assigned" notification); the record cannot be changed (the finish-only
  trigger).
- **Deviation 1:** the record is up to one interval late (Entra writes it
  with the change).
- **Deviation 2:** the console's write is not prevented, only recorded and
  told (prevention is a rule people follow, this is detection).
- **Deviation 3:** a master realm account is not named in the mail
  ("Keycloak konsolu"); its subject is in the record.
- **Deviation 4:** a role mapped to a person directly is recorded and logged
  but not mailed until the template has wording for it (PIM mails it).
- **Deviation 5:** the 30 days Keycloak kept before the switch was turned
  on are not imported.
