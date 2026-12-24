# Club membership

A person joins the club for a year by paying that year's fee. Core keeps the
year's settings and one record for each payment, entered by hand by whoever
runs the memberships. Code: `internal/membership`. There is no route yet:
nothing outside core reads or writes this.

A **Year member** is a person with a record that stands in the year today is
in. It is a fact about a payment and gives no right: no Group, role or
permission is read from it. Do not confuse it with

- a registered person (`/v1/members`, [club-members.md](club-members.md)):
  anyone with an account, paid or not;
- a [management membership term](management-membership-terms.md): how long
  YK, DK and a Team's Leaders serve.

## The year

A year is a Season with a membership year: columns of `seasons`.

| Column | |
|---|---|
| `membership_starts_on`, `membership_ends_on` | the first and the last day, Istanbul days; the last one counts to 23:59:59 |
| `membership_fee_kurus` | the fee, more than 0 |
| `membership_payment_note` | how to pay, at most 300 characters; NULL for none |
| `membership_updated_by`, `membership_updated_at` | the last change |

The days and the fee are set together or not at all. A year is named by its
days, not by the Season's name: "2026–2027", or "2027" when both days are in
the same calendar year.

**The membership reads these two days and nothing else.** `seasons.active`
moves at the handover, before the old year is over, and `seasons.end_date`
ends the management terms. Neither makes or ends a membership, and the
membership's days move no term. `POST`, `PUT` and `PATCH /v1/seasons` do not
write the membership columns.

Rules of the settings (`SetYear`):

- two years that are not archived never share a day (the database refuses it,
  `seasons_membership_year_excl`);
- a year that is over does not change, and no year is set to be over already;
  the last day may be today at the earliest;
- the first day of a year with a record does not move later; earlier it may;
- a new fee is the fee of later records. A record keeps the one it was written
  with;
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
box. A person without an account is a Year member too.

**Which year.** One rule, in core: the day the money was received is one of
the year's days and not after today. So

- a year that has not begun takes no record, not even for its first day;
- a payment received on 30 August and entered on 2 September goes to the year
  that ended on 31 August, with its own day. It does not make the person a
  member of today.

**Once per person and year.** A second record of the same account, or the same
address, is refused while the first one stands. The answer holds that record,
so whoever is about to take the money again sees the day and who recorded it.

**Again with the same key.** The same `Idempotency-Key` from the same recorder
answers with its first record; with another content it is refused. Only the
key's SHA-256 is kept. One person records at most 300 payments in 24 hours.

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
an account with another record in the same year ([Linking](#linking)). The
mails (`mail_sends`, `mail_last_at`) are not built yet.

## Linking

With `CLUB_MEMBERSHIP=on` (`off` or unset by default, any other value stops
core) a record made with a name and an address becomes its person's once they
have proven the address. It is a step of the user sync's pass, the one that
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
cancelled one is not.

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
failed, `club_membership_link_failed`. The next pass tries again.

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

`internal/membership` answers these; each carries its status and problem code.

| Status | `code` | When |
|---|---|---|
| 409 | `membership_exists` | the person has a record that stands in the year; `ExistsError` holds it |
| 422 | `membership_year_not_started` | today is before the year's first day |
| 422 | `membership_received_outside_year` | the money was received on a day outside the year, or after today |
| 422 | `membership_year_not_set` | the Season has no membership year |
| 422 | `membership_address_refused` | the address is on the club's own domain |
| 409 | `membership_year_closed` | the year is over, or would be |
| 409 | `membership_year_has_payments` | a later first day for a year with a record |
| 409 | `membership_year_overlap` | a day of another year |
| 409 | `membership_already_cancelled` | |
| 409 | `idempotency_conflict` | the key was used for something else |
| 400 | `request_key_too_long` | a key of more than 128 characters |
| 429 | `membership_record_limit` | 300 records of one person in 24 hours |

A field that cannot be read is an `InvalidError` with the field and the reason
(`required`, `format`, `too_long`, `range`, or `account` for one that is not
active).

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
  with such an address is emptied too, whoever paid it;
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
