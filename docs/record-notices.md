# Notices of a person's own records

With `RECORD_NOTIFICATION=on` a person is told what others did to their own
records:

| Notification type | Told when | Where |
| --- | --- | --- |
| `core.guest-items-linked` | the user sync linked guest Tickets or certificates to their account ([guest-account-links.md](guest-account-links.md)) | inbox |

Unset or `off`: nobody is told and nothing is queued; any other value stops
startup.

## Rules

- **Queued with the change.** The write that makes the change queues the notice
  in its own transaction, in [`mail_outbox`](mail-outbox.md). No text, name or
  address is stored: what the notice says is read when it is sent.
- **Two minutes later.** What one pass links is one notice, however many
  records it was.
- **Nothing of what is past.** What happened while the setting was off is not
  told later.
- A person whose account is being erased or is erased is told nothing.

## Guest records linked

`Count` is how many Tickets and certificates the user sync linked to the
account since the notice was queued, those since taken back left out. A Ticket
written linked is not counted (its own mail tells of it), and the one-time
command `guest-account-link -apply` queues nothing.

## Turning it on

1. SkyNotify has the type (`core.guest-items-linked`): skynotify-frontend's
   seed writes it. Without it a notice is tried for 24 hours, then given up.
2. The inbox opens an item without a link (account-center #207):
   `core.guest-items-linked` has none.
3. `RECORD_NOTIFICATION=on`.

To take it back: `RECORD_NOTIFICATION=off`. What still waits is settled unsent.
To go back to a core without these notices, turn it off first and wait until
`mail_outbox` holds no waiting row of their kinds: an older core sends none of
them, and the migration's down refuses while one waits.
