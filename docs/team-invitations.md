# Team invitations

Whoever may change a Team's membership invites an e-mail address to it
(`TEAM_INVITATIONS=on`; off by default). Core opens no account: it keeps a
row that waits and sends one mail. The person signs in or registers on their
own, with that address, and joins from the Account center.

Core never says whether the address has an account. The answer to an
invitation is the same either way.

This is the inviting side. Joining and declining are not served yet, so the
switch stays off until they are.

## Routes

All need a personal bearer token and answer `Cache-Control: no-store`. With
the switch off they are `404`. Codes: [problem-codes.md](problem-codes.md#team-invitations).

| Route | Who | Answer |
|---|---|---|
| `POST /v1/groups/{groupId}/invitations` `{"email"}` | whoever may change the Team's membership | `202 {id, status, expiresAt}` |
| `GET /v1/groups/{groupId}/invitations` | the same | the waiting ones and those finished in the last 90 days, newest first |
| `POST /v1/invitations/{id}/resend` | whoever may change the Team's membership now | `202`, the same body |
| `DELETE /v1/invitations/{id}` | its inviter, whatever became of their rights, or whoever may change the Team's membership | `204` |

- **Who may.** The decision a member add makes: a Privileged writer, and with
  `TEAM_DELEGATION=on` a Leader who manages the Team. A Privileged reader
  cannot invite, nor can a service account. A Leader is refused on a protected
  Team, as when adding a member.
- **Where to.** A Team or Sub-team itself, as an ordinary member. Leader
  groups, Privileged roots, areas and permission packages are
  `400 invitation_target`.
- **The address** is trimmed and lower-cased, nothing more. An address on the
  club's own domain is refused: it is nobody's sign-in address.
- **The same address and Team again** answers the invitation that waits. No
  second mail goes.
- **The list** shows the address masked (`a***@example.com`) and only while
  the invitation waits, the inviter's name, the last day, where the mail is
  (`queued`, `sent`, `not_sent`) and whether it may be resent.

Opening or taking back an invitation changes no Group, so neither writes a
[Team audit](team-audit.md) row. A refusal is one log line with the Group's id
and the code.

## The last day

An invitation waits `TEAM_INVITATION_TTL` (default `336h`, 14 days) and ends
with the Istanbul day that falls on, at 23:59:59. `expiresAt` and the mail
name that day. Resending does not move it. An hourly job ends the ones past
it, also while the switch is off, and every read treats them as ended before
the job has run.

| Status | Meaning |
|---|---|
| `pending` | waits |
| `accepted`, `declined` | the person's answer |
| `expired` | its last day passed |
| `revoked` | taken back |
| `void` | it can no longer be kept: the inviter's account or the address's was erased, or the Team is gone |

## Limits

| Limit | Value | Refusal |
|---|---|---|
| one person's invitations in 24 hours | 20 | `429 invitation_rate` |
| waiting in one Team | 50 | `409 invitation_team_full` |
| to one address in 30 Istanbul days, club-wide | 3 | `429 invitation_rate` |
| resends of one invitation | 2, at most one in 24 hours, none while its mail still waits | `429 invitation_rate` |

The `429` does not say which limit was met: the club-wide one would tell that
someone else invited the address. Taking an invitation back gives no place in
the first and third back.

## The mail

`club.team-invitation`, by `POST /v1/mail_tasks/single` with its template key
(`SKYNOTIFY_TEAM_INVITATION_TEMPLATE_KEY`). With `TEAM_INVITATIONS=on` core
does not start without SkyNotify and the key.

| Variable | Value |
|---|---|
| `InviterName` | the inviter's name; empty when core may not show it |
| `TeamName` | `WEBLAB · Web Geliştirme` |
| `ExpiresAt` | the last day, `06.01.2027` |
| `InvitationsUrl` | the Account center's `/davetler` |
| `DeclineUrl` | the Account center's `/davet/reddet#t=<key>` |
| `NoticeUrl` | the privacy notice (`CONTACT_CONSENT_NOTICE_URL`) |
| `YtuLogin` | the text `yes` for an address on a YTÜ domain, `no` otherwise; never a JSON boolean |

The invited person has no name in it: core knows only an address someone
typed.

**The queue** is columns of the invitation's row (`mail_queued_at`,
`mail_next_attempt_at`, `mail_claimed_at`, `mail_attempts`). The worker looks
every 15 seconds, leases a row for 2 minutes and waits 30 seconds after a
failed try, doubling up to 30 minutes. After 72 hours, or at SkyNotify's
400/422, it gives up; the invitation keeps waiting and can be resent.

**The decline key** is 32 random bytes made just before the send. The mail has
the key, the row only its SHA-256. It follows a `#`, so no server or proxy
logs it. It declines and does nothing else. Each try has a key of its own and
the row knows only the last one: a resend, or a try repeated because its
answer was lost, ends the older mail's link.

## Data and retention

- `team_invitations`: ids, the Group's path, status and times. The address and
  the decline digest are there only while the invitation waits; the write that
  ends it empties both. A finished row is deleted after 90 days.
- `team_invitation_address_counts`: an address's SHA-256, a day and a number,
  deleted after 30 days.
- Account erasure (`anonymize_core`) ends the person's waiting invitations and
  those waiting for any of their addresses, removes them as inviter and as the
  one who joined, and deletes the counts of their addresses.
- No log line, metric or audit row holds an address, a key or a client IP.

## Metrics

Per process, while on:

- `skylab_invitations_total{result}`: `created`, `duplicate`, `rate_limited`
  (a full Team included), `target_refused`, `denied`.
- `skylab_invitation_mails_total{result}`: `sent`, `failed` (tried again),
  `rejected`, `expired` (72 hours), `skipped_closed` (ended just before the
  send), `skipped_team_gone`.

The backlog and the given-up mails are in the
[outbox metrics](outbox-metrics.md) as `team_invitations`.
