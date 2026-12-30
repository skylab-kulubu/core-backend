# The Event's mail list

The panel writes to an Event's attendees through a SkyNotify list. Core makes
the list (`POST /v1/events/{eventId}/mail-list`), SkyNotify sends to it, and it
reads who is on the list **when the mail goes**, not when it was written. A
mail scheduled for later (SkyNotify takes one 10 minutes to 30 days ahead)
therefore goes to whoever is on the list at that moment.

| Request | List | Afterwards |
|---|---|---|
| no body | the Event's own, made the first time (`events.mail_list_id`) | core keeps it on who holds an active Ticket, until the Event ends |
| `ticketIds` (the panel's "Seçilenlere gönder") | a new one of the selected Tickets' holders | never changes; removed after 31 days |

Errors: [problem-codes.md](problem-codes.md#event-mail-list).

## The Event's own list

`eventmail.Keeper` makes a pass every minute:

- **Which Events.** Every current Event that has a list: not archived and not
  over (its end, else a day after its start; an undated Event is not over). An
  Event without a list is left alone; the Keeper never makes one. Core does not
  know which lists a scheduled mail waits on, so it keeps them all: an Event
  whose attendees did not change costs a share of one query and no request to
  SkyNotify.
- **What changed.** The query digests the addresses of each Event's active
  Tickets. A Ticket opened, cancelled or restored, a waiting person promoted,
  a member's address changed or an erasure begun gives another digest, and only
  then is the list read and written. However many people register in a minute, that is one sync.
- **Who is left out.** A person whose account is being erased or is erased, and
  a guest Ticket under that account's e-mail or school e-mail: a sync does not
  put back whom SkyNotify erases. The panel's request leaves them out too.
- **One replica at a time**, under a PostgreSQL advisory lock. The digests are
  kept in memory, so the first pass after a start, or on another replica, syncs
  every list once.
- **Two writers.** The panel's request may write the same list on another
  replica at that moment. Each reads the Tickets again after it wrote and
  starts over if they changed (at most three times), so the list does not stay
  on the older set.
- **SkyNotify not answering.** Nothing about a Ticket waits for it or fails for
  it. The Event is tried again after 1 minute, doubling up to 10, and a sync
  cut short goes on with what is missing. The log line (`event mail lists: …`)
  names no person.
- **A list archived in SkyNotify** is left archived. The next request from the
  panel makes a new one.

Whoever does not hold an active Ticket is taken off, **also someone added to
this list by hand in SkyNotify**; a Ticket holder taken off by hand comes back
at the next sync. To write to other people too, use a list of their own.

A mail scheduled for a minute in which people register may miss the last
minute's changes.

## A list of selected Tickets

It is a snapshot: a Ticket cancelled later stays on it. It is kept for 31 days
(`eventmail.SnapshotRetention`), one more than the 30 days ahead a mail can be
scheduled, because SkyNotify sends a mail whose list is gone to nobody. Core
removes it hourly after that (`event_mail_snapshots.expires_at`); the retention
sweep raises an alarm for one that is overdue
([retention-sweep.md](retention-sweep.md), `mail_snapshots_age`). A list made
before the release that raised this from 7 days keeps the expiry it was given.
