# Team invitations

Whoever may change a Team's membership invites an e-mail address to it
(`TEAM_INVITATIONS=on`; off by default). Core opens no account: it keeps a
row that waits and sends one mail. The person signs in or registers on their
own, with that address, and joins from the Account center.

Core never says whether the address has an account. The answer to an
invitation is the same either way.

## Routes of those who invite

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
  `400 invitation_target`, and so is a protected Team (it or a Group above it
  holds an administration role), for a Privileged writer too: such a
  membership is given by hand. When Keycloak does not show protection the
  answer is `503 protection_unverified`. The invitations a Team already has
  can still be listed and taken back once it is protected, not resent.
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

## Routes of the invited

| Route | Who | Answer |
|---|---|---|
| `GET /v1/users/me/invitations` | the person | `[{id, teamName, inviterName, createdAt, expiresAt}]`, those waiting for a proven address of theirs, newest first |
| `POST /v1/users/me/invitations/{id}/accept` | the same | `200 {id, status, groupId, teamName}` |
| `POST /v1/users/me/invitations/{id}/decline` | the same | `204` |
| `POST /v1/invitations/decline` `{"token"}` | anyone with the mail's key; no sign-in | `204`, whatever the key |

**Proven addresses.** An invitation is the person's when it went to an
address they have shown to be theirs:

- the Primary e-mail, once Keycloak has it as verified;
- the School e-mail, while Keycloak has the account linked to the YTÜ identity
  provider (`KEYCLOAK_YTU_IDP_ALIAS`);
- the Personal e-mail, once `personalEmailVerifiedAt` says it is proven.

Each of them also signs the person in.

An invitation to any other address is `404`, as one that does not exist, and
so is one already finished. A disabled account has no proven address.

**Joining** is the inviter adding the person, at that moment and by the rights
they have then:

1. The inviter's account, Groups and roles are read anew and the
   [membership decision](team-delegation.md) is made for them. When they could
   not add the person themselves, or the Team is protected by now, the
   invitation ends as `void` and the answer is `410 invitation_void`.
2. The member is added in the inviter's name: the [Team audit](team-audit.md)
   row has them as the actor and `via` `invitation`, their own write limit
   counts, and the membership mail goes as for any add. A person already
   directly in the Team is not added again.
3. The row becomes `accepted` and lets go of the address and the keys.

What would refuse a Leader's add for the person's or the tree's sake
(`group_limit`, `team_code_not_unique`) is looked at before the add, so trying
again spends none of the inviter's writes and leaves no `denied` row.

What may pass leaves the invitation waiting, and the person can try again: a
conflict or a limit of the add (`409`, `429`), a read that failed (`503`), and
a Team Keycloak says is not there (`410 invitation_void`; one such answer can
be a fault, and the mail queue ends the invitation when it lasts).
After the last day the answer is `410 invitation_expired`. Accepting again what
one accepted is `200` and writes nothing.

The row is locked while the member is added, so two accepts write once and an
invitation cannot be taken back halfway. When the member was added and the row
could not be written, the answer is `503` and the next try only ends the
invitation.

**The link's decline** says nothing about the key: right, wrong, used and
unreadable are all `204`. Only `503` (the database cannot be asked), `413` and
`429` differ. One client address has 600 requests a minute, against a flood:
the Account center's server sends everyone's, from its own address, and counts
each visitor itself. The address is in the limiter's memory alone, never in a
row or a log line.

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
| `void` | it can no longer be kept: the inviter's account was erased, or the Team is gone |

## Limits

| Limit | Value | Refusal |
|---|---|---|
| one person's invitations in 24 hours | 20 | `429 invitation_rate` |
| waiting in one Team | 50 | `409 invitation_team_full` |
| to one address in 30 Istanbul days, club-wide, its `+tag`s together | 3 | `429 invitation_rate` |
| resends of one invitation | 2, each at least 24 hours after the last mail, none while one still waits | `429 invitation_rate` |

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
400/422, it gives up; the invitation keeps waiting and can be resent. A Team
Keycloak says is not there is asked for again; after an hour of that answer the
invitation ends as `void`.

Every try of a send carries the same body under the same `Idempotency-Key`
(`core:team-invitation:<id>:<send>:v1`), so a try repeated because its answer
was lost mails nothing twice.

**The decline key** is an HMAC-SHA256 of the invitation's id and the number of
the send. Its secret is derived from the SkyPass signing key, as the door QR's
is, so there is no new one to keep. The mail has the key, the row only its
SHA-256. It follows a `#`, so no server or proxy logs it. It declines and does
nothing else. Each send has a key of its own and all of them work until the
invitation ends.

## Data and retention

- `team_invitations`: ids, the Group's path, status and times. The address and
  the decline digests are there only while the invitation waits; the write that
  ends it empties both. A finished row is deleted after 90 days.
- `team_invitation_address_counts`: the SHA-256 of an address without its
  `+tag`, a day and a number, deleted after 30 days.
- Account erasure (`anonymize_core`) ends the person's waiting invitations as
  `void`, and those waiting for any of their addresses as `declined`, so that
  whoever sent one does not learn of the erasure. It removes the person as
  inviter and as the one who joined, and deletes the counts of their addresses.
- No log line, metric or audit row holds an address, a key or a client IP.

## Metrics

Per process, while on:

- `skylab_invitations_total{result}`: `created`, `duplicate`, `rate_limited`
  (a full Team included), `target_refused`, `denied`.
- `skylab_invitation_mails_total{result}`: `sent`, `failed` (tried again),
  `rejected`, `expired` (72 hours), `skipped_closed` (ended just before the
  send), `skipped_team_gone`.
- `skylab_invitation_decisions_total{result}`: `accepted`, `declined`, `void`,
  `expired`, `not_found` (also a link's key core does not know).

The backlog and the given-up mails are in the
[outbox metrics](outbox-metrics.md) as `team_invitations`.
