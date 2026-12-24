# Club membership

A person joins the club for a year by paying that year's fee. Core keeps the
year's settings and one record for each payment, entered by hand by whoever
runs the memberships. Code: `internal/membership`. The one route is the one
that sends a mail again ([Mails](#mails)).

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
an account with another record in the same year. The linking itself is not
built yet. `mail_sends` and `mail_last_at` count the [mails](#mails).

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
  is asked for. A duplicate is not told that it was recorded; its cancellation
  is told, as every other's.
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
the right to record a membership (`MEMBERSHIP`, `Create`) and a person's
sign-in; no service has it. The route is `404` while the mails are off. A
cancellation's mail is not counted and is not sent again.

To turn it on: seed the three types in SkyNotify, then set
`CLUB_MEMBERSHIP_NOTIFICATION=on`.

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
| 409 | `membership_not_unlinked` | the mail of a record that is not `unlinked`, or has no address any more |
| 409 | `membership_mail_limit` | the record's three mails went |
| 429 | `membership_mail_too_soon` | less than 24 hours since its last mail, or one still waits |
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
  so no record of the person lands after it looked.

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

A person who never opens an account has no erasure of their own. The table has
`person_expired_at` for the day their name and address go by age; no rule
writes it yet.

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
