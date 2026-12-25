# Notices of a person's own records

With `RECORD_NOTIFICATION=on` a person is told what others did to their own
records:

| Notification type | Told when | Where |
| --- | --- | --- |
| `core.guest-items-linked` | the user sync linked guest Tickets or certificates to their account ([guest-account-links.md](guest-account-links.md)) | inbox |
| `club.app-role` | somebody gave them an app role directly, or took it back, as an app assignment ([app-assignments.md](app-assignments.md)) or by `POST` / `DELETE /v1/users/{id}/client-roles` | inbox and e-mail |
| `core.certificate-revoked` | somebody revoked their certificate and issued no other | inbox and e-mail; a guest by e-mail alone |
| `competition.entry-added`, `competition.entry-removed` | somebody entered them in a competition or brought their entry back; somebody took it out | inbox and e-mail |

Unset or `off`: nobody is told and nothing is queued; any other value stops
startup.

A yearly club membership has mails and a setting of its own
([club-membership.md](club-membership.md#mails)).

## Rules

- **Queued with the change.** The write that makes the change queues the notice
  in its own transaction, in [`mail_outbox`](mail-outbox.md). No text, name or
  address is stored: what the notice says is read when it is sent.
- **Two minutes later**, a revoked certificate ten. What one pass links is one
  notice, however many records it was.
- **Not their own doing.** A person's change to their own record is not told.
- **Nothing of what is past.** What happened while the setting was off is not
  told later.
- A person whose account is being erased or is erased is told nothing.

## Guest records linked

`Count` is how many Tickets and certificates the user sync linked to the
account since the notice was queued, those since taken back left out. A Ticket
written linked is not counted (its own mail tells of it), and the one-time
command `guest-account-link -apply` queues nothing.

## App roles

`AppName`, `RoleName`, `Action` (`added` or `removed`), `EffectiveAt`
(`22.12.2026`, Istanbul) and `ActorName` (empty when the account that made the
change is not active) always go. A role given and taken back within the two
minutes, or taken and given back, is told as neither, whichever way each was
done.

`RoleName` is the role's label in `config/app-assignments.json` (`roleLabels`),
never its code. A direct role of no app of the catalogue (an admin role) has no
label and is not told. A test refuses a catalogue role without a label; should one get
through, core says so at startup and that role's changes are not told.

A role given to a Group is not told here: its members are told of their
membership, and ADMIN of the Group's roles
([privilege-change-mail.md](privilege-change-mail.md)). A role changed in
Keycloak's console is not told either; when the console changed the same role
after core did, core's change is no longer told, since it is not so any more.
A service account (Keycloak's link to its client, or a user name starting
with `service-account-`) is told nothing.

Only a change of what the person can do is told. Their effective roles
(Keycloak's composite reading: directly, through Groups, the default roles and
composites) are read twice, and not at all with the setting off:

- Just before a role is given: one they already hold in effect, through a Group
  say, is not news when it is given directly too. If this reading fails, the
  role is given and told.
- When the notice is sent: a role taken that a Group still gives them is not
  told, nor one given that they no longer hold. While Keycloak cannot be read
  the notice waits and is tried again, as when SkyNotify is unreachable; a
  person or client Keycloak does not know (404) is asked for once more, then
  the notice is dropped.

Known and accepted: a change whose audit row stays `pending` is not told even
if it reached Keycloak, and nothing locks the reading before a change to it, so
a Group change within the same instant can still be told, or missed, wrongly.

## Revoked certificates

`FirstName`, `EventName`, `AwardName`, `Serial`, `OwnerTeam`, `Theme` and
`EventBannerUrl` always go, and never a reason. `AwardName` is the Award's title
as the certificate prints it, and empty for a participation certificate: a
person may have one of each, and one for every Award. Nothing goes when another
certificate of the same kind (and Award) was issued for the same Ticket before
the notice is sent: its own mail tells of it.
Whoever gets the certificate's mail gets this one: a member by a Notification,
a guest Ticket's guest, linked to an account or not, at the address on the
certificate.

## Competition entries

`EventId`, `EventName`, `EventDate` (`22.12.2026 18:00`, Istanbul, or empty),
`Venue`, `OwnerTeam`, `Theme` and `EventBannerUrl` always go. Only the
entries of a published Event that has not ended are told; one made afterwards,
to enter a result, is not. An entry made and removed within the two minutes, or
removed and brought back, tells nothing.

An entry given to another person, or moved to another Event, is a new entry for
the person it now names. Whoever it was taken from is not told. The entries are
those of `/v1/competitors`, all accounts; those of a Competition's ledger
([competitions.md](competitions.md)) are not told here; its published result is
told by a setting of its own
([competitions.md](competitions.md#telling-the-competitors)).

## Turning it on

1. SkyNotify has the types of the table above: skynotify-frontend's seed writes
   them. Without its type a notice is tried for 24 hours, then given up.
2. The inbox opens an item without a link (account-center #207):
   `core.guest-items-linked` has none.
3. `RECORD_NOTIFICATION=on`.

To take it back: `RECORD_NOTIFICATION=off`. What still waits is settled unsent.
To go back to a core without these notices, turn it off first and wait until
`mail_outbox` holds no waiting row of their kinds: an older core sends none of
them, and the migration's down refuses while one waits.
