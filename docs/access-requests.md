# Access requests

A signed-in person asks to join a Team (`ACCESS_REQUESTS=on`; off by
default). Whoever may change that Team's membership approves or denies. An
approval is the approver adding the person, through the same audited write as
the member route.

Before `ACCESS_REQUESTS=on`:

1. The panel serves `/my-teams/requests`: the approvers' mails link it, and
   nothing else shows them a request.
2. SkyNotify has the template `club.access-request`, `WaitingCount` in it.
3. `TEAM_DELEGATION=on`. Leaders decide only with it; without it every request
   waits for a Privileged writer.

## Routes

All need a personal bearer token and answer `Cache-Control: no-store`. With
the switch off they are `404`. Codes: [problem-codes.md](problem-codes.md#access-requests).

| Route | Who | Answer |
|---|---|---|
| `GET /v1/access-requests/targets` | anyone with an active account | the Teams a request may name, in path order, with the person's `state` |
| `POST /v1/users/me/access-requests` `{"groupId", "justification"?}` | the same | `201`, the request |
| `GET /v1/users/me/access-requests` | the person | the waiting ones and those finished in the last 90 days, newest first |
| `DELETE /v1/users/me/access-requests/{id}` | the person | `204`; again too |
| `GET /v1/access-requests?status=pending` | whoever may decide; a Privileged reader sees all | the waiting ones, newest first |
| `POST /v1/access-requests/{id}/approve` | whoever may change the Team's membership now | `200 {id, status}` |
| `POST /v1/access-requests/{id}/deny` | the same | `200 {id, status}` |

**Targets** are the publicly listed Teams and Sub-teams: a Team's own
`public_listing` counts, or, when it has none, the nearest Team above's that
has one, so `false` hides a Sub-team of a listed Team too. Leader groups,
Privileged roots, areas and permission packages are never one, nor is a
protected Team (it or a Group above it holds an administration role): such a
membership is given by hand. Anything else is `400 access_request_target`,
whether or not the Group exists. `state` is:

| `state` | Meaning |
|---|---|
| `member` | the person is in the Team or a Sub-team of it, or a Leader over it |
| `pending` | their request waits |
| `requestable` | neither; `requestableFrom` is there while a denial still holds |

**The justification** is optional plain text, at most 500 characters. Those
who may decide and a Privileged reader see it, and the person themselves. It
is gone the moment the request ends and is never in a mail or a log line.

**The approvers' list** names the person, with their address masked
(`a***@example.com`) and whether they are YTÜ-linked. `canDecide` is `false`
for a Privileged reader and on one's own request. Requests of an account that
is not active are left out, and mailed to nobody. `pendingAccessRequests` of
[`GET /v1/users/me/capabilities`](authz-roles.md) counts those the caller may
decide, for the panel's badge. It is a hint: kept for 30 seconds (a failed
read, as `0`, for 10), read for 3 seconds at most, and corrected by the list.

## The decision

It is the [membership decision](team-delegation.md) a member add makes, for
the caller at that moment: a Privileged writer, or with delegation on a Leader
who manages the Team, those of the Teams above included. A Privileged reader
is refused (`403`), and nobody decides their own request
(`403 access_request_own`).

**Approve** adds the person as an ordinary member. The membership has no end
date, as one given by hand has none; an access package of Microsoft Entra,
which this follows otherwise, has one. The [Team audit](team-audit.md)
row has the approver as the actor and `via` `access_request`, and the
[membership mail](team-membership-mail.md) goes as for any add. A person
already directly in the Team is not added again and the request ends as
`approved`. The same ends it when anybody reads the request after they joined
another way, with nobody named as the one who decided; denying it then is
`409 access_request_closed`. What would refuse a Leader's add for the person's or the tree's
sake (`group_limit`, `team_code_not_unique`) is looked at before the add, so
trying again spends none of the Leader's writes and leaves no `denied` row.
Such an answer, a limit (`429`) or a failed read (`503`) leaves the request
waiting.

The row is locked while the member is added, so two approvals write once. When
the member was added and the row could not be written, the answer is `503` and
the next try only ends the request.

**Deny** takes no reason. It writes no audit row; the request's own row has
who denied it. The person is not told who that was.

Repeating a decision already made is `200`. Any other finished request is
`409 access_request_closed`.

## Mails

`club.access-request`, by `POST /v1/mail_tasks/single` with its template key
(`SKYNOTIFY_ACCESS_REQUEST_TEMPLATE_KEY`). With `ACCESS_REQUESTS=on` core does
not start without SkyNotify and the key.

| `Notice` | When | To | Button |
|---|---|---|---|
| `new` | at once, or with the approver's next mail | the approvers | the panel's `/my-teams/requests` |
| `reminder` | after 7 days, once, while it waits | the approvers of that moment | the same |
| `denied` | when denied | the person | the Account center's `/permissions` |
| `expired` | when its last day has passed | the person | the same |

**An approver has one mail in 24 hours**, `new` and `reminder` together. The
first request after a quiet day is mailed at once; those that come within 24
hours of it are kept, and go in one mail when the 24 hours are over. The same
holds for the board, and for one person who asks and takes it back again and
again.

`WaitingCount` is how many requests wait for the approver, those they have been
told of before too: the ones whose approvers, as below, they are now. The
panel's badge counts every request they may decide, so a board member's mail
can say 1 while the badge says 41. It is left out when it is one, and a request
that cannot be read is not counted.
The names and the day the mail still carries are those of the request whose
last day comes first. The mail is a `reminder` when no `new` one is due.

What waits is looked at again just before an approver's mail goes. A request
that has ended, whose person has joined the Team or whose account is not active
any more, or whose Team is protected now or gone, is not counted. When nothing
the mail was queued for waits any more there is no mail, and the next request
is mailed at once. `expired` does not go for a Team that takes no request any
more, since it says to ask again.

An approval sends the membership mail only; a request taken back or void sends
nothing, and neither does one of a person who has joined the Team another way.
The approvers' mails name the person, the Team and the last day; the person's
name the Team. None has the justification: approvers read it in the panel.
Without `PANEL_URL` the approvers' mails have no button.

**The approvers written to** are fewer than those who may decide:

1. the Leaders of the Team itself;
2. without one, the Leaders of the nearest Team above it that has one;
3. without one, or with `TEAM_DELEGATION` off, the board: every member of `/YK`
   and `/UYELER/YK`.

One whose account is not active or has no address does not count, a Leader or
one of the board, nor does the person who asks. When the Leaders cannot be read
three times running, the fourth try goes to the board and is counted.

They are found when the request or its reminder is queued, and looked at again
when the mail goes. One who may not decide the request any more, or who cannot
be written to, has no mail about it: the approvers of that moment are found,
and those who had no mail of their own about it have one. This never starts the
72 hours below again, and goes on at once only the first time in a pass for the
same person. However many mails of a request's notice move, one row looks for
the approvers, and one more while a worker is at it already.

The queue is `access_request_mails`: first one row for the request, then one
for each approver, so a failure repeats one mail only. `access_request_approvers`
holds each approver's 24 hours. A failed send, or one core stopped in, is tried
again with the same `Idempotency-Key`, for 72 hours from when it could first
go; a refusal (`400`, `422`) ends it.

## States

A request waits 14 days and ends with the Istanbul day that falls on, at
23:59:59 (`expiresAt`). An hourly job ends the ones past it, also while the
switch is off, and every read treats them as ended before the job has run.

| Status | Meaning |
|---|---|
| `pending` | waits |
| `approved`, `denied` | decided |
| `expired` | its last day passed |
| `cancelled` | the person took it back |
| `void` | the Team is protected now or gone, or the person's account was not active at the approval |

`void` is written when somebody reads or decides the request. A Team counts as
gone when two reads miss it, or when it has been moved out of the Teams: one
`404` alone may be a fault, and answers a decision `503`.

## Limits

| Limit | Value | Refusal |
|---|---|---|
| waiting for one Team | 1 | `409 access_request_open` |
| a person's waiting requests | 3 | `429 access_request_limit` |
| a person's requests in 24 hours, those taken back included | 5 | `429 access_request_rate` |
| a Team that denied the person | 30 days | `429 access_request_cooldown` |

## Data and retention

- `access_requests`: ids, the Group's path, status and times. The
  justification is there only while the request waits. A finished row is
  deleted after a year ([retention-sweep.md](retention-sweep.md)).
- `access_request_mails`: ids and times of the mails not sent yet, at most 72
  hours after they could go, deleted once sent. A deleted request takes its mails with it.
- `access_request_approvers`: an approver's id and the end of their 24 hours,
  deleted by the hourly job after it, once no mail waits for them.
- Account erasure (`anonymize_core`) deletes the person's requests and the
  mails to them, their 24 hours, and removes them as the one who decided.
- No log line, metric or audit row holds a name, an address or a
  justification.

## Metrics

Per process, while on:

- `skylab_access_requests_total{result}`. What became of requests: `created`,
  `approved`, `denied`, `expired`, `cancelled`, `void`. Why one was refused:
  `target_refused`, `already_open`, `cooldown`, `rate_limited` (three waiting
  or five a day), `forbidden`.
- `skylab_access_request_mails_total{result}`: `sent`, `failed` (tried again),
  `rejected`, `expired` (72 hours), `skipped_closed` (nothing waits any more),
  `skipped_inactive`, `skipped_no_email`, `moved` (the recipient may not decide
  any more; many in a day mean Keycloak and core disagree about a Team).
- `skylab_access_request_approvers_total{to}`, per request and reminder:
  `leaders`, `leaders_above`, `board`, `board_leaders_unread`, `none` (nobody
  could be written to; the request still waits in the panel).

The queue is `access_request_mails` in [outbox-metrics.md](outbox-metrics.md).
