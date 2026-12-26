# Club membership

A person joins the club for a year by paying that year's fee. Core keeps the
year's settings and one record for each payment, entered by hand by whoever
runs the memberships. Code: `internal/membership`. The routes are served with
`CLUB_MEMBERSHIP=on`; off, the default, they answer 404 and the capabilities
below are `false`, nothing is linked ([Linking](#linking)) and no News e-mail
goes to the members ([Who reads it](#who-reads-it)). On needs
Keycloak, whose verified addresses tell which account an address is.

A **Year member** is a person with a record that stands in the year today is
in. It is a fact about a payment and gives no right: no Group, role or
permission is read from it. Do not confuse it with

- a registered person (`/v1/members`, [club-members.md](club-members.md)):
  anyone with an account, paid or not;
- a [management membership term](management-membership-terms.md): how long
  YK, DK and a Team's Leaders serve.

## Routes

All of them take a person's token, never a service account's, and answer with
`Cache-Control: no-store`. Request and answer: [the OpenAPI
document](openapi.md).

| Route | Who | |
|---|---|---|
| `GET /v1/memberships/years` | read | the years with their numbers, and the amount by who took it |
| `PUT /v1/seasons/{id}/membership` | manage | sets the year; in the [Team audit record](team-audit.md) |
| `GET /v1/memberships?seasonId&q&state&page&size` | read | a year's records, the last recorded first |
| `GET /v1/memberships/people?q=` | record | whom to record: 3 letters at least, 10 people at most |
| `POST /v1/memberships` | record | a payment, with an `Idempotency-Key` |
| `POST /v1/memberships/{id}/cancel` | manage | no body |
| `POST /v1/memberships/{id}/resend-mail` | record | no body; while the [mails](#mails) are on |
| `GET /v1/memberships/renewal-mail` | manage | whom the [renewal mail](#the-renewal-mail) would go to, in numbers; while it is on |
| `POST /v1/memberships/renewal-mail` | manage | sends it, with an `Idempotency-Key` |
| `GET /v1/users/{id}/memberships` | read | a person's records and whether they are a Year member |
| `GET /v1/users/me/membership` | anyone signed in | their own |

| Right | Capability | Who has it |
|---|---|---|
| read | `membership.read` | who records, and Privileged readers (DK, `global:read`) |
| record | `membership.record` | who manages, and `membership:record` |
| send the mail again | `membership.mail` | who records, while the [mails](#mails) are on |
| send the renewal mail | `membership.renewalMail` | who manages, while the [renewal mail](#the-renewal-mail) is on |
| manage | `membership.manage` | ADMIN and YK, or `membership:manage` in the `both` and `roles` modes |

`membership:record` is for whoever stands at the desk, and is read in every
`AUTHZ_ROLE_MODE`: it is given to people who are in no Privileged Group. It
opens no cancellation and no year. A Leader or a member has none of the three.
See [authz-roles.md](authz-roles.md).

**What an answer shows.** Amounts and who took the money are for the three
rights. An account's address is masked everywhere, and matched by a search
only whole. The address typed for a person without an account is whole, and
matched by its parts, for who records: a mistyped one is found and corrected
by them. A reader gets it masked. A people search waits at most 2 seconds for
the verified addresses: without them it answers all the same, and only does not
say that a person's record waits with one of their addresses
(`yearMember: false`); recording the payment asks again and is refused. There is no export. The log has one line for
a record and one for a cancellation, with ids and nothing of the person or the
money.

**One's own membership** is `member`, `not_member` or `no_year`, the current
year, one's own payment without who took it, and the names of the past years
one was a member of. A year to come is not in it. `reminder` is `true` only
for a member of a Team who is not a Year member. The Groups are the token's,
or Keycloak's when the token has none; unread, it is `false`, and so it is
while the verified addresses cannot be read. A person who has just verified
the address of their payment is a `member` before the record is
[linked](#linking), without `payment`: what was typed for that address, the
amount and who took it come with the link.

## Where it shows

Two answers outside these routes carry the membership. Both are there only
with `CLUB_MEMBERSHIP=on` and with a year today.

**A Team's list.** `GET /v1/groups/{groupId}/members` has `yearMember` on each
person, for

- ADMIN, YK and DK, on every Group's list;
- a Leader or coordinator of the Team, or of a Team above it (the rule of
  [team-delegation.md](team-delegation.md)).

For anyone else who reads the list the key is not in the answer at all, not
even as `null`: `membership:record` does not give it, nor does managing Groups
by a role. Without a year, or when the memberships cannot be read, the list
comes without the key for everyone. No other list of people has it: not the
people search, an Event's Tickets, the team workspace or its downloads.

**The panel's home page.** `GET /v1/dashboard/summary` has the year's numbers
for who may read the memberships, and tells who sets the years that the next
one is not set ([dashboard-summary.md](dashboard-summary.md)).

**Who counts.** The two, the people search, a person's own membership and
their card (`GET /v1/users/me/membership`, `GET /v1/users/{id}/memberships`)
ask one rule (`membership.Members`): an account with a record that stands on
it, or with a verified address such a record waits for. So none of them waits
for the [linking](#linking), but all do for the copy of the verified
addresses: a person who has just verified the address is a member once it is
read again, 5 minutes later at the most, and later while Keycloak does not
answer. Without that copy the waiting records are left out, and one line is
logged. The card lists the record itself once it is linked.

The number of members on the home page is the one of the membership page
([States and numbers](#states-and-numbers)): a person recorded twice is two in
both until one of the records is cancelled.

## The year

A year is a Season with a membership year: columns of `seasons`.

| Column | |
|---|---|
| `membership_starts_on`, `membership_ends_on` | the first and the last day, Istanbul days; the last one counts to 23:59:59 |
| `membership_fee_kurus` | the fee, more than 0 |
| `membership_payment_note` | how to pay, at most 300 characters; NULL for none |
| `membership_updated_by`, `membership_updated_at` | the last change |
| `membership_renewal_sent_at`, `membership_renewal_sent_count`, `membership_renewal_request_hash` | the last sending of the [renewal mail](#the-renewal-mail) for this year |

The days and the fee are set together or not at all. A year is named by its
days, not by the Season's name: "2026–2027", or "2027" when both days are in
the same calendar year.

**The membership reads these two days and nothing else.** `seasons.active`
moves at the handover, before the old year is over, and `seasons.end_date`
ends the management terms. Neither makes or ends a membership, and the
membership's days move no term. `POST`, `PUT` and `PATCH /v1/seasons` do not
write the membership columns.

Rules of the settings (`PUT /v1/seasons/{id}/membership`):

- a year may be prepared before it begins. Until its first day only who sets
  the years sees it (`state: upcoming`); for everyone else it is not there;
- two years that are not archived never share a day (the database refuses it,
  `seasons_membership_year_excl`);
- a year that is over does not change, and no year is set to be over already;
  the last day may be today at the earliest;
- the first day of a year with a record does not move later; earlier it may;
- a new fee is the fee of later records. A record keeps the one it was written
  with;
- every change is a row of the [Team audit record](team-audit.md)
  (`club_membership.year`), a refused one too: the days and the fee before and
  after, and whether the note changed, not its text. The days and the fee
  before are read under the Season's lock, so of two changes at once the second
  row begins where the first ended. Without the record there is no change
  (`503 audit_unavailable`);
- a Season with a record, a cancelled one too, is not archived
  (`409 season_has_memberships`). A Season whose days another year took while
  it was archived is not restored (`409 membership_year_overlap`).

## A record

One row of `club_memberships` is one payment: the Season, the person, the
amount copied from the year's fee, `method` (`cash` or `transfer`), who took
the money and on which day, who recorded it and when.

The person is known one way at a time: an account (`user_id`), or a name and
an address while they have none. The address is trimmed and lower-cased; one on
the club's own domain is refused, since every such address is the same shared
box, and so is one with a letter outside ASCII before or after the `@`
(`membership_invalid`, `field: email`, `reason: ascii`): mailboxes with one are
rare, and at a desk it is a typing mistake. The answer proposes no other
address. A person without an account is a Year member too.

**Which year.** One rule, in core: the day the money was received is one of
the year's days and not after today. So

- a year that has not begun takes no record, not even for its first day;
- a payment received on 30 August and entered on 2 September goes to the year
  that ended on 31 August, with its own day. It does not make the person a
  member of today.

**Once per person and year.** A second record of the same account, or the same
address, is refused while the first one stands. The answer holds that record,
so whoever is about to take the money again sees the day and who recorded it.
The two are one person when the account has the address verified: a payment for
an address with such a record on its account is refused as a second one, and so
is a payment for an account whose verified address waits with a record. The
verified addresses are asked from a copy that is up to 5 minutes old, and up to
15 while Keycloak does not answer. So a person who verified an address within
that time can be recorded twice, once by the account and once by the address;
so can one whom two desks record at the same moment. The next pass of the
linking finds the second and it shows among the duplicates.

**An address that has an account.** A payment for an address that one active
account has verified is not recorded without the account
(`409 membership_address_has_account`): the answer names the account, and the
payment is recorded on it. The addresses are the ones a guest Ticket is linked
by ([guest-account-links.md](guest-account-links.md)). While they cannot be
read nothing is recorded (`503 membership_unavailable`).

**Again with the same key.** The same `Idempotency-Key` from the same recorder
answers with its first record, `200` and `replayed: true`; with another content
it is refused. The record comes as it is now: one that was cancelled since has
`state: cancelled`, and the person is no member by it. Only the key's SHA-256
is kept. One person records at most 300 payments in 24 hours.

**Cancelling** is for a record entered by mistake: the wrong person, the wrong
address, one too many, no money taken. The person stops being a member at once
and can be recorded again; the cancelled row never changes again. There is no
refund and no way to leave during the year: whoever changes their mind stays a
member until its last day.

A row is never deleted, and the database keeps what it says: a trigger
(`club_memberships_append_only`) lets a row be linked to an account once, be
cancelled once, count its mails and lose the people in it, and refuses
everything else.

`linked_at` and `link_source` say when and how the account came: `write` when
the record was made on it, `sync` when an address was proven later.
`duplicate_of` marks an unlinked record whose address turned out to belong to
an account with another record in the same year ([Linking](#linking)).
`mail_sends` and `mail_last_at` count the [mails](#mails).

## Linking

A record made with a name and an address becomes its person's once they have
proven the address. It is a step of the user sync's pass, the one that
links the guest Tickets ([guest-account-links.md](guest-account-links.md)): a
new account, a changed address and a verification wake it, and it runs every
five minutes. Code: `internal/guestlink/memberships.go`.

**Whose the address is** is that document's rule, by the same code: exactly
one account holds it verified (the Primary e-mail, the School e-mail of an
account linked to YTÜ, the proven Personal e-mail), that account is enabled,
and core has it active with no erasure asked for. An address nobody has
verified, or two accounts have, links nothing; the record waits.

**A linked record** has `user_id`, `linked_at` and `link_source` `sync`, and no
name or address any more: the account knows them. It is linked once. Who holds
the address later changes nothing; a record that came to the wrong person is
cancelled and entered again. A record of a year that is over is linked too; a
cancelled one is not. The name and address that were typed are kept nowhere
else: whose payment it is is read from `user_id`, and the
[Team audit record](team-audit.md) has the changes of a year, not the
payments. The person stays a member throughout. Linking sends no
mail ([Mails](#mails), "Linked in between").

**A second record.** If the account has a record that stands in that year, the
one that waits is not linked but marked `duplicate_of` it, and shows as
`duplicate`. Of two that wait with two addresses of one person, the first
recorded is linked and the other marked. Whoever runs the memberships cancels
the one entered by mistake; when that is the one on the account, the next pass
links the other. A mark goes when the address is no longer that account's,
since the account's erasure takes the marked records with it. It stays while
that erasure is under way.

**Its own switch.** The guest Tickets' switch, and `guest-account-link` with
`-apply`, `-off` or `-undo`, neither link a membership nor take a link back.
With `CLUB_MEMBERSHIP` off nothing new is linked and the links stay.

A pass that changed something logs counts only:
`{"event":"club_membership_link","source":"sync","linked":1,…}`; one that
failed, `club_membership_link_failed`. A record that fails does not hold up the
others: `failed` counts them, one warning a pass, and the next pass tries
again.

## Mails

With `CLUB_MEMBERSHIP_NOTIFICATION=on`, and `CLUB_MEMBERSHIP=on` too, the person
is told:

| SkyNotify type | Told when | Where | Variables |
|---|---|---|---|
| `club.membership-recorded` | their membership was recorded on their account | inbox and e-mail | `YearLabel`, `Amount`, `ReceivedOn`, `EndedOn` |
| `club.membership-invite` | it was recorded with an address and no account: how to open one | e-mail | the same, `RegisterURL` |
| `club.membership-cancelled` | the record was a mistake | inbox and e-mail; without an account by e-mail alone | `YearLabel` |

`YearLabel` is the year as above, `Amount` "20 TL", a day "31.08.2027".
`EndedOn` is the year's last day when that was over by the time the mail was
asked for, else empty. `RegisterURL` is the Account center
(`COMMUNICATION_PREFERENCE_ACCOUNT_CENTER_URL`), the same for everybody: no
address, name or identifier is in a link.

- **Queued with the record.** The write queues its mail in its own
  transaction, in [`mail_outbox`](mail-outbox.md), under one key: a try whose
  answer was lost does not mail twice. The same `Idempotency-Key` again queues
  nothing.
- **Read when it goes.** A record cancelled before its mail went is told as
  cancelled only. Nobody is told once their account is erased or its erasure
  is asked for. A duplicate is not told that it was recorded.
- **Still a member.** The cancellation of a record is not told while the person
  has another one that stands in the same year: on the account, or marked as a
  duplicate of a record on it. This is read in the cancellation's transaction,
  under a lock on that person's records, so of two cancelled at once the last
  one is told. If the cancelled record's own mail was still waiting and the
  other's had been passed over as a duplicate, the other's is queued. It is
  asked again at every try to send, with the account's verified addresses too:
  a person recorded again meanwhile, or recorded twice and not linked yet, is
  not told. While the addresses cannot be read the mail waits.
- **Linked in between.** A record that is linked to an account before its mail
  went tells the account. If the mail was tried before that, the account is not
  told: the address may have it already.
- **SkyNotify without the template.** The mail waits and is tried for 24 hours,
  then it is given up and counted ([mail-outbox.md](mail-outbox.md#worker)). The record
  stands either way.
- **Off**, nothing is queued, now or later, and what still waits is settled
  unsent.

`POST /v1/memberships/{id}/resend-mail` sends the invite of an unlinked record
again: `202` with `id`, `mailSends` and `mailLastAt`. At most twice, 24 hours
after the last mail at the earliest, and not while one still waits. It takes
the right to record a membership and a person's sign-in; no service has it. The route is `404` while the mails are off. A
cancellation's mail is not counted and is not sent again.

To turn it on: seed the three types in SkyNotify, then set
`CLUB_MEMBERSHIP_NOTIFICATION=on`.

## The renewal mail

With `CLUB_MEMBERSHIP_RENEWAL_MAIL=on`, and `CLUB_MEMBERSHIP=on` too, whoever
manages the memberships may mail last year's members this year's fee and how
to pay it. **It never goes by itself**: no day, no new year and no setting
sends it, only `POST /v1/memberships/renewal-mail`. Code:
`internal/membership/renewal.go`.

This year is the one today is in, last year the latest one that ended before
it. Without the first nothing is sent (`422 membership_renewal_no_year`), nor
without the second (`422 membership_renewal_no_previous_year`).

**Who gets it.** Last year's members, each person once. The records of one
account, those with an address it verified, and those with one address are one
person's. A person without an account gets it at the address of their record.
Not mailed, each counted once:

| `skipped` | |
|---|---|
| `renewed` | they have a record this year: on the account, with an address of it, or with the address of last year's record |
| `waiting` | their mail of the last sending has not left yet |
| `unreachable` | the account is closed or being erased; an account has the address without having verified it, or two have it |
| `optedOut` | the account turned the club's announcements (`club:duyuru`) off |

A cancelled or erased record is no member's. Who turned the announcements off
without an account is known to SkyNotify alone: they count among `recipients`
and SkyNotify sends them nothing.

**It is an announcement.** An account's mail has core's unsubscribe link, one
without an account SkyNotify's own. Turning the News e-mails off from their
link stops this mail and the other way round. In the Account Center the
switches that stop it are the club-wide `duyuru` (`club:duyuru`) and the
e-mail master (`all`); no other does. SkyNotify is given the account's
verified addresses and when its person last turned the announcements on
themselves (`account_addresses`, `turned_on_at`): whoever turned them off
before opening the account stays without.

**Sending it again.** It may be sent any day of the year and as often as wanted.
Each sending goes to everybody who has not renewed by then, who was mailed
before among them; the preview's `lastSent` says when the last one was and to
how many. `people` counts whom it was sent to, not whom it reached. A person
whose mail still waits is not queued twice.

**Once for a sending.** Each mail goes under its queue row's own key, so a try
whose answer was lost, or a core that stopped midway, does not mail twice;
SkyNotify keeps a key 72 hours and the queue stops trying before that
([mail-outbox.md](mail-outbox.md)). A mail given up is not tried again: its
person gets the next sending. Two records that turn out to be one person's
while their mails wait are one mail.

**Two at once.** The body has `lastSentAt`, the last sending the sender saw. If
there is a later one the answer is `409 membership_renewal_already_sent` with
`lastSent`, and nothing is sent; of two at the same moment the second one gets
it. The last sending's `Idempotency-Key` answers `200` with `replayed: true`,
so a double click is one sending.

**Queued, then asked again.** The sending queues a row for each person in
[`mail_outbox`](mail-outbox.md), three seconds apart, in one transaction with
its row in the [Team audit record](team-audit.md)
(`club_membership.renewal_mail`). As each mail leaves it is asked again whether
its person still gets it: who renewed, turned the announcements off or whose
record was cancelled meanwhile does not. While the verified addresses cannot be
read the mail waits.

| SkyNotify type | Where | Variables |
|---|---|---|
| `club.membership-renewal` | e-mail | `YearLabel`, `PreviousYearLabel`, `Amount`, `PaymentLines` (the payment note, a list of its lines; empty for none) |

The subject and the text are the template's, in SkyNotify; the preview names
its `type` and the year's own values.

To turn it on: SkyNotify's release that takes a recipient without an account,
its own unsubscribe link (`SKYNOTIFY_UNSUBSCRIBE_LINK`), the type seeded, then
`CLUB_MEMBERSHIP_RENEWAL_MAIL=on`. Off, the routes answer 404 and what still
waits is settled unsent.

## States and numbers

| State | A record that |
|---|---|
| `active` | stands, on an account |
| `unlinked` | stands, with a name and an address |
| `duplicate` | is unlinked and repeats another record that stands |
| `cancelled` | was entered by mistake |
| `erased` | stands, and whose person erased their account |

| Number of a year | |
|---|---|
| members | records not cancelled and not erased, those without an account and duplicates included |
| unlinked | the members without an account, duplicates included |
| duplicates | the members that repeat another |
| cancelled | the cancelled records |
| amount | the money of the records not cancelled, the erased ones **included**: it was received |
| by receiver | the same amount by who took it; erased accounts together |

Members times the fee need not be the amount: an erased person is out of the
first and in the second, and the fee may have changed during the year.

## Refusals

| Status | `code` | When |
|---|---|---|
| 409 | `membership_exists` | the person has a record that stands in the year; `membership` holds its id, name, day and recorder |
| 409 | `membership_address_has_account` | the address is an account's; `person` holds its id and name |
| 422 | `membership_year_not_started` | today is before the year's first day |
| 422 | `membership_received_outside_year` | the money was received on a day outside the year, or after today |
| 422 | `membership_year_not_set` | the Season has no membership year |
| 422 | `membership_address_refused` | the address is on the club's own domain |
| 409 | `membership_year_closed` | the year is over, or would be |
| 409 | `membership_year_has_payments` | a later first day for a year with a record |
| 409 | `membership_year_overlap` | a day of another year |
| 409 | `membership_already_cancelled` | |
| 409 | `membership_not_unlinked` | the mail of a record that is not `unlinked`, or has no address any more |
| 409 | `membership_mail_limit` | the record's three mails went |
| 429 | `membership_mail_too_soon` | less than 24 hours since its last mail, or one still waits |
| 422 | `membership_renewal_no_year` | the renewal mail: today is in no year |
| 422 | `membership_renewal_no_previous_year` | the renewal mail: no year ended before this one |
| 422 | `membership_renewal_no_recipients` | the renewal mail: nobody is left to mail |
| 409 | `membership_renewal_already_sent` | the renewal mail was sent since the sender looked; `lastSent` holds when and to how many |
| 409 | `idempotency_conflict` | the key was used for something else |
| 400 | `request_key_too_long` | a key of more than 128 characters |
| 429 | `membership_record_limit` | 300 records of one person in 24 hours |
| 400 | `membership_invalid` | a field cannot be written: `field`, and `reason` `required`, `format`, `ascii`, `too_long`, `range` or `account` (not an active one) |
| 400 | `query_too_short` | a people search of fewer than `min` letters |
| 503 | `membership_unavailable` | the accounts' addresses cannot be read now; `Retry-After` |

## Two at once

A record, a cancellation and a change of the year each take, in this order:
the subject locks of the people they name, the table (`ROW EXCLUSIVE`), then
the Season's row, shared for a record and for update for a change of the year.
What day it is is read after them. So

- a record waits for a change of the fee and copies the new one, and one that
  waited over midnight is judged on the new day;
- a change of the first day, and the archive of a Season, wait for a record
  being written and then see it;
- of two records of one person, the unique indexes
  (`club_memberships_season_user_key`, `club_memberships_season_email_key`)
  let one through and the other is told of it;
- a cancellation, while the [mails](#mails) are on, also locks the rows of its
  person's records in that year, in the order of their ids;
- an account's erasure holds the table (`SHARE ROW EXCLUSIVE`) before any row,
  so no record of the person lands after it looked;
- a link holds the account's subject lock and reads the account's state and
  records after it. A record made on the account at that moment either comes
  first, and the one that waits is marked a duplicate, or is refused as
  `membership_exists`. An erasure asked for at that moment either comes first,
  and nothing is linked, or finds the linked record and empties it;
- two passes that read two accounts for one address link it once, to one of
  them.

## Account erasure

A person's erasure ([account-lifecycle.md](account-lifecycle.md)) keeps the
payments and takes the person out, in `anonymize_core`'s transaction:

- the account, name and address go from their own records, from those that
  wait with any address the erasure knows of, cancelled ones too, and from
  those that repeat a record of theirs; `erased_at` is written. The year,
  amount, day and method stay;
- the addresses are the ones that take the person's guest Tickets
  ([account-lifecycle.md](account-lifecycle.md)), an address on the account
  that was never verified among them. So a record without an account that waits
  with such an address is emptied too, whoever paid it. One that waits with an
  address the account no longer has is not found, and stays until the
  [retention](#retention) rule takes its name and address;
- `received_by`, `recorded_by` (with the key's digest) and `cancelled_by`
  become NULL on other people's records, and `membership_updated_by` on the
  years.

The proof counts `club_memberships`, the records that lost their person.

## Retention

A person who never opens an account has no erasure of their own. The retention
sweep ([retention-sweep.md](retention-sweep.md)) empties the name and address
of a record that was never linked, and writes `person_expired_at`:

| Rule | A record | Period |
|---|---|---|
| `club_membership_people` | not cancelled | `ClubMembershipPersonPeriod`, 180 days after the end of the year's last day |
| `club_membership_cancelled_people` | cancelled | `ClubMembershipCancelledPersonPeriod`, 90 days after `cancelled_at` |

The year, amount, day and method stay, and the record still counts in its
year's numbers. It cannot be linked any more. A record on an account lasts as
long as the account.

The rules only count until `CLUB_MEMBERSHIP_RETENTION=apply` (`dry-run` or
unset by default). The periods are two constants in
`internal/retention/rules.go`.

## Who reads it

Outside the routes above, two answers to SkyNotify name the Year members while
`CLUB_MEMBERSHIP` is on ([news-audience.md](news-audience.md)): the audiences
`year_members` and `members`, and `yearMember` of a recipient. Both read the
records at the question. The audiences hold the current year's members who have
no account by the name and address of their record
([Members without an account](news-audience.md#members-without-an-account)):
the News e-mail reaches them there. An account opened later and linked is mailed
at its own address from then on.

## Going back a release

The release before this table runs on the new schema and writes nothing to it,
but an account it erases stays named in the memberships. So do not go back to
it once there are records. If it has to be done, run it with
`ACCOUNT_ERASURE_WORKER_ENABLED=false`: the erasures asked for meanwhile wait,
and this release does them when it is back with the worker on. If an account
was erased by the older release all the same, then after coming forward again:

```
docker exec <core container> ./core-backend erase-club-memberships          # dry run
docker exec <core container> ./core-backend erase-club-memberships -apply   # clear
```

It clears the accounts erased already as their erasure would have, and prints
numbers only. An unlinked record that held nothing but the person's address
cannot be found this way: the address went with the account.

The down migration refuses while there is a record.
