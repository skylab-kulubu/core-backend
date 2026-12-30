# Competitions

**A Competition belongs to one Event; its score is computed from an
append-only ledger** ([ADR 0068](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0068-competitions-belong-to-an-event-and-score-through-strategies.md), e-skylab). The Event gives it its Owner team,
Season and Tickets; the Competition stores none of them again. It has one
Stage, scored by hand (`manual`) or from the verdicts on its questions
(`problems`, **Questions and verdicts** below), with penalties, bonuses and tie decisions, people and teams of the Event's Tickets as its Entrants, guests included, and
the organizers' live table, and publishes the result in versions
([public-competitions.md](public-competitions.md) shows them to anyone). A
**Series** adds the published results of a team's Competitions up. A person
reads the Competitions they are in with `GET /v1/competitions/me` (**A
person's own list** below). The old `/v1/competitors…` routes read, edit,
withdraw and bring back the records there are, but add none: `POST
/v1/competitors` is `410 competitors_closed`
(`http_server_request_duration_seconds_count{method="POST",route="/v1/competitors",status_code="410"}`
in `/v1/metrics` counts who still tries, [observability.md](observability.md)).
Only who manages the Event's Competitions (this rule) writes someone else's
competitor there (a plain member withdraws only themselves:
[team-delegation.md](team-delegation.md) "Team settings").

## Who

Every route but `GET /v1/competitions/me`, `/mine-staff` and the ones for a
competitor's own team ([competition-team-signup.md](competition-team-signup.md))
needs a signed-in organizer of the Competition, or its **staff** (below): a Leader
(`LIDERLER`, `KOORDINATORLER`) of the Event's Owner team or of a Team above
it, or a holder of `competition:manage` ([authz-roles.md](authz-roles.md)).
Membership of the team alone manages nothing, unless the Team's own setting
"Yarışmaları kim yönetir" says all members (`competitionManagers: members`,
[team-delegation.md](team-delegation.md) "Team settings"; [ADR 0068](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0068-competitions-belong-to-an-event-and-score-through-strategies.md),
the Team's Leader turns it on). Then the Owner team's members, its
Sub-teams' members included, do what an organizer does (create, edit, move
the status, add Entrants, write and revoke scores, publish the result) except
archiving, restoring and hiding a published name. A member of the Team above, of a sibling Team, or another
Team's Leader manages nothing either way. A Competition of an Event without
an Owner team is managed by the Privileged only ([ADR 0018](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0018-events-may-have-no-owner-team.md)); no setting is
read for it. The admin panel reads `competition.manage`,
`competition.publish` and `competition.archive` from the Event's `viewer.can` (which reads its
Co-organizers too, [co-organizers.md](co-organizers.md)), else from
`GET /v1/users/me/capabilities` (team scopes); it never decides from the token. Anonymous: `401`; anyone else: `403`.

**Nobody scores themselves** (yarışma modülü A3): a score write, a
correction or a revocation for an Entrant whose Ticket the writer owns is
`403` with `code: own_entrant`, for a Leader and the Privileged too. Another
organizer writes it.

**Every ledger row keeps its basis:** `basis` is what its writer wrote on
(`privileged`, `leader`, `member_setting`, `staff`), `revokedBasis` the
revoker's. Turning the setting off, or taking a staff member back,
ends their rights; their rows stay, and still say why they were
allowed. Rows written before the basis was kept have neither.

### Staff

An organizer may make any Member the staff of **one** Competition, whatever
their Team: the person who runs a friend Team's weekly round without a seat
on the Event. Who assigns, takes back and looks for people is who archives:
a Leader, a Co-organizer person, `competition:manage`; not a member through
the Team setting, and not staff. The panel reads the Competition's
`can.assignStaff`; `GET /v1/users/me/capabilities` has it a Team at a time
(`competition.assignStaff`).

| On their Competition | Staff |
|---|---|
| Read it, its Entrants, scores, history and result versions, the Event's Tickets as entrant candidates | yes |
| Edit it, its Stage, questions and Awards, move its status, cancel it | yes |
| Add Entrants; add teams, one by one or from a list | yes |
| Change an Entrant's status, a team's name and members | yes, but never for an Entrant they are in, nor by adding their own Ticket to a team that is there (`403 own_entrant`) |
| Write, correct and revoke scores, penalties, bonuses and tiebreaks | yes, but never for an Entrant they are in (`403 own_entrant`) |
| Give a manual Award or take it back | yes, but never for an Entrant they are in (`403 own_entrant`) |
| Add a Stage, archive one, advance Entrants, take an advancement back, choose how the Stages make the result | yes, but never name an Entrant they are in in a `manual` advancement (`403 own_entrant`) |
| Publish the result | yes |
| Issue the Awards' certificates | no |
| Assign or take back staff | no |
| Put it into a Series or take it out, archive, restore, hide a published name, empty what an Entrant handed in ([competition-submissions.md](competition-submissions.md#removing-one)) | no |
| Create a Competition, list the Event's, open another one | no |

On the Event they get nothing: no Event, Ticket list, door, certificate or
competitor right. The decision knows the staff of the one Competition it is
on (`authz.Resource.CompetitionStaffIDs`), and only there: no decision on the
Event sees them.

- The right ends when it is taken back, when the person leaves the club, and
  30 days after the Event ended, as a Co-organizer person's
  ([co-organizers.md](co-organizers.md)); an Event without a date ends none.
  Each is `403` at the next request. Once those 30 days have passed nobody is
  assigned any more (`409 staff_expired`).
- The list says of each when the right ends (`expiresAt`, absent for an Event
  without a date) and whether it holds now (`status`): `active`, `expired`,
  `not_member` (they left the club, or their account is closed) or `unknown`
  while Keycloak does not answer within three seconds; the list comes anyway.
- A draft Event is not shown to them: its Competitions are `404`.
- The person has an account in core (they signed in once), is a Member and is
  not being erased. A cancelled Competition takes nobody new; taking somebody
  back works in every status, not on an archived one.
- Somebody who organizes anyway keeps that basis; being staff takes nothing
  from it.
- An assignment is a row with who gave it and who took it back. Assigned
  again, it is another row. Each is in the Competition's **History**.

`GET /v1/competitions/{id}/staff-candidates?q=` finds whom to assign: enabled
Members whose name holds every word of `q` (3–64 characters, with or without
Turkish letters), by family name and then given name, at most 10. `email` is
the school e-mail masked, to tell two people of the same name apart, and
nothing else of the person is in it. One person may search 30 times a minute,
counted per server instance (`429 staff_search_rate_limited`). With Keycloak
away the search and an assignment are `503 directory_unavailable`; who
already is staff works on.

`GET /v1/competitions/mine-staff` is the person's own list, `[{competition:
{id, name, status}, event: {id, name, startDate, endDate}, grantedAt}]`:
drafts and cancelled ones too, since they manage them. Left out: an archived
Competition or Event, a draft Event, and one whose right has ended. The Event
that starts last comes first, one without a date last. A service account is
`403`.

## Model

| Thing | What |
|---|---|
| Competition | `name` (1–200), `description` (≤ 5000), `entrantMode` (`individual`, `team` or `both`), `teamMin` and `teamMax` (how many members a team should have, 1–100, `null` without a limit; **Teams**), `status`, `stages`, `ownerTeam` (the Event's, read-only), `slug` (the address of the public result, [public-competitions.md](public-competitions.md)), `publicResults` (whether the public pages may show the published result; `true` until an organizer turns it off), `latestResult` (`{version, publishedAt}` or `null`), `unpublishedChanges` (the places, scores, awards or names are other than the last version's; `false` without one or once cancelled), `can.publish` (the caller may publish, whatever the status), `can.assignStaff` (the caller may assign and take back staff), `can.archive` (the caller may archive, restore and hide a published name), `seriesId` (its Series; `null` without one or while that is archived), `scorePresets` (the Series' scores to offer in a score form, `[]` without), `can.attachSeries` (the caller may put it into a Series, or take it out of the one it is in, an archived one too) |
| Stage | one, or up to ten that follow each other (**Several Stages**); a new Competition has one, `position` 1, without a `name`, `strategy` `manual`, `config` `{}`. `config` is the strategy's setting, `configVersion` counts its changes and its questions', `startsAt` and `endsAt` are optional; `visibility` and `freezeAt` say who sees the table before the result (**Who sees the table**); `weight` and `outsideEvent` come only with several |
| Item | a question of a Stage: `key` (what the table calls it, `A`), `name`, `position`, `config` (what the strategy needs to know of it, such as its points), `archivedAt` |
| Entrant | one Ticket of the Event (`REGISTERED` or `GUEST`), or a team of them (**Teams**); an individual's `displayName` is the person's name now, `Silinmiş kullanıcı` once their account is being deleted or a guest's name was erased |
| Entry | one ledger row: `source` `manual`, `points`, who and when and on what `basis`; or a verdict, with `itemId`, `verdict` and no `points` (`null`). A task solved by its flag has `source` `native` and names nobody ([competition-flags.md](competition-flags.md)). An imported row has `source` `import:<importId>`, `importId` and, on a total, the source's place as `externalRank` (**Importing results**). A correction revokes the row with its reason (and the revoker's `revokedBasis`) and writes a new one that names it (`replacesId`). Nothing is edited or deleted |

**Points** are numbers with at most three decimals (`30`, `50.5`, `0.125`),
within ±1 000 000 000. Core keeps thousandths as integers, so equal scores are
equal. A string, `null`, an exponent or a fourth decimal is `400`
(`code: invalid_points`).

**Ranking:** highest score first; equal scores share a rank (1, 1, 3). An
active Entrant without a score is listed after the ranked ones with `rank` and
`score` `null`.

## Status

```
draft ──open──▶ open ──start──▶ running ──close──▶ closed ──reopen──▶ running
  │ start / close skip ahead                         │
  └──────────────── cancel (reason) ◀─────────────────┘   cancelled is final
archive / restore: hidden from reads, status kept
```

| Status | Entrants join | Scores are written |
|---|---|---|
| `draft`, `open`, `running` | yes | yes |
| `closed` | no (`reopen` first) | yes: results are mostly typed in after the Event |
| `cancelled` | no | no |

Cancelling the Event cancels its current Competitions that are not cancelled
already, in the same write, with the Event's reason (or "Etkinlik iptal
edildi."); each keeps the status it had (`status_before_event_cancel`,
`cancelled_with_event_at`) so that undoing the Event's cancellation brings
back these, and only these ([event-cancel.md](event-cancel.md)). A
Competition cancelled on its own stays cancelled.

Copying the Event with `includeCompetitions` copies its current Competitions
and their stages as drafts, stage dates moved, `publicResults` kept, without Entrants, scores or
results (`competition.CopyForEvent`, [event-copy.md](event-copy.md)).

No Competition is created in, or copied into, a cancelled Event, nor is an
archived one of it restored (`409 event_cancelled`); once the cancellation is
undone, all three work again. An archived Competition that is cancelled itself
is restored all the same: it comes back cancelled. Adding Entrants no longer depends on the Event being active. A wrong status is
`409` with `code: competition_status`. An archived Event hides its
Competitions (`404`).

**A write and a cancellation at once:** adding Entrants, changing an
Entrant's status, writing, revoking or restoring a score (or several) and writing or
revoking an adjustment read the Competition's status again in their own transaction, holding its row. Once a
cancellation (its own or the Event's) is in, no row lands after it: the write
that waited is `409 competition_status`.

## Entrants

An Entrant is never deleted. An organizer takes it out and brings it back,
each time with a reason (1–1000 characters):

| Route | From | To |
|---|---|---|
| `withdraw` | `active` | `withdrawn` |
| `disqualify` | `active`, `withdrawn` | `disqualified` |
| `reinstate` | `withdrawn`, `disqualified` | `active` |

- Any other change is `409 entrant_status`. A cancelled Competition takes
  none (`409 competition_status`); a closed one does.
- One that is out is not on the leaderboard nor in the person's own list, and
  takes no score (`400 unknown_entrant`) and no adjustment
  (`409 entrant_status`). Its ledger rows stay as they are: reinstated, it is
  back with its scores.
- Its Ticket stays the Entrant's (adding it again is `409 ticket_taken`:
  reinstate instead), but it may be cancelled
  ([ticket-cancellation.md](ticket-cancellation.md)). Then the Entrant does
  not come back: `409 entrant_ticket_inactive`.
- Nobody changes the status of an Entrant they are in (`403 own_entrant`).
- `GET …/entrants` answers the last change: `statusReason`,
  `statusChangedAt`, `statusChangedBy`, `statusBasis`. Every change is in the
  **History**.

### Teams

A team is one Entrant of one or more Tickets with a `teamName`: one score, one
place. A Ticket is in one Entrant of the Competition at a time, alone or in a
team (`409 ticket_taken`).

`entrantMode` says what the Competition takes: people, teams or both; adding
the other kind is `409 entrant_mode`. It changes, like `teamMin` and
`teamMax`, only while the Competition is `draft` or `open`
(`409 competition_status`), and only without Entrants, the ones that are out
included (`409 entrants_exist`). In `PATCH` a limit of `0` takes it off.
**The limits stop nothing**: a team below or above them is a warning in the
result preview. A Competition of people ignores them.

`POST …/entrants` with `{kind: "team", teamName, ticketIds}` makes one team of
all the Tickets. The name is 1–100 characters, its runs of spaces made one,
and the Competition's own (`409 team_name_taken`): two names are one when they
differ only in case, every Turkish i (`İ`, `I`, `ı`, `i`) being the same, so
`KEDİLER`, `KEDILER` and `Kediler` are. `Şahin` and `Sahin` are two. A team that is out keeps its name.

While `COMPETITION_TEAM_SIGNUP` is on the competitors also make teams
themselves, with a code for their members
([competition-team-signup.md](competition-team-signup.md)). An organizer
changes those teams as any other; `openedByMember` in `GET …/entrants` says
which they are.

`PATCH …/entrants/{entrantId}` with
`{teamName?, addTicketIds?, removeTicketIds?, reason?}` renames a team and
moves members, all or none:

- Members change while the Competition is `draft`, `open` or `running`, the
  name until it is cancelled. A team that is out changes too.
- Whoever leaves may join another team. The score stays the team's.
- The last member does not leave a team that is in the Competition: `400`,
  `reason: team_empty`. **Withdraw the team first**; then they may, and join
  another. A team without members is not reinstated until it has one (the
  same `team_empty`).
- `GET …/entrants` answers who is in the team now. Who joined and who left
  after it was made, when, by whom and why stays in the **History**, whose
  rows are never deleted.
- Nobody changes a team they are in, nor puts their own Ticket into one that
  is there (`403 own_entrant`), but with its captain's code, as a competitor
  does ([competition-team-signup.md](competition-team-signup.md)). A score, an
  adjustment and a status of the team follow the same rule.

A person who was in a published team has that team and its place in their own
list (`GET /v1/competitions/me`) until the next version, wherever they went
since. One who joined a published team later has no `result` until then.

Since an Entrant is never deleted, a person added on their own to a `both`
Competition cannot join a team of it later: withdraw frees no Ticket.

### Teams from a list

`POST …/entrants/import` with `{text}` makes the teams of a CSV file's text,
or of rows pasted from a spreadsheet. The first row names the columns:
`takim`, and `ticketId` or `eposta` (with both, `ticketId` is read). A row is a
member; rows of one team name, as above, are one team. The separator and
the limits are the attendee import's ([attendee-import.md](attendee-import.md)):
2 MB and 1000 rows.

`?dryRun=true` writes nothing and answers `200`:

```json
{
  "dryRun": true,
  "teams": [{ "teamName": "Kediler", "members": [{ "line": 2, "ticketId": "…", "displayName": "Ayşe Işık" }] }],
  "errors": [{ "line": 3, "code": "ticket_invalid" }]
}
```

Without it one bad row refuses the whole list: `400 team_import_refused` with
the same `errors`. A good one is `201`, each team with its `entrantId`.

| `code` of a row | Meaning |
|---|---|
| `team_name_required`, `team_name_too_long`, `team_name_invalid` | the team's name, as when one is added |
| `team_name_taken` | the Competition has a team of the name; a list does not add to a team that is there |
| `ticket_invalid` | no active Ticket of the Event has the id or the e-mail |
| `email_ambiguous` | the e-mail has more than one Ticket: use `ticketId` |
| `ticket_taken` | the Ticket is in an Entrant already |
| `duplicate_ticket` | an earlier row has the Ticket |

**An e-mail is only compared** with the Event's Tickets: a guest's address, or
an account's own or school address. No answer, log line or error repeats it, and core
keeps nothing of the list.

### Adding who came

`POST …/entrants/from-attendance` adds an individual Entrant for each active
Ticket of the Event that is in none yet, guests included: with `scope`
`checked_in` the Tickets that came, with `all` every one. It is
adding Entrants, with the same authority and statuses.

**Who came** is the certificate rule's measure
([certificate-rule.md](certificate-rule.md) "An Event with no Session"): a
check-in at a live Session; on an Event with no live Session, whose door
writes no check-in, a Venue entry. With a live Session a Venue entry alone is
not enough, and a cancelled Session's check-ins do not count. `checkedIn` of
the entrant candidates is the same.

A deleted account's Ticket (or an erased guest's), which only shows
"Silinmiş kullanıcı", is not added and counted in `skipped`.

A Ticket that already is in an Entrant is left as it is and counted in
`skipped`, so the request may be sent again after more people came. A
withdrawn or disqualified Entrant's Ticket is one of them: only `reinstate`
brings it back. `added` are the new Entrants, in the Tickets' order. A
cancelled Ticket and one on the waiting list are neither.

## Routes

| Route | Body | Answer |
|---|---|---|
| `GET /v1/events/{eventId}/competitions[?lifecycle=current\|inactive\|all]` | | `200` list (oldest first) |
| `POST /v1/events/{eventId}/competitions` | `{name, description?, entrantMode?, teamMin?, teamMax?}` | `201` Competition; `404` without the Event, `409 event_cancelled` in a cancelled one |
| `POST /v1/events/{eventId}/competitions/copy` | `{id, sourceCompetitionId, name?}` | `201` the new Competition; the same request again `200`. See **Copying a Competition** below |
| `GET /v1/competitions/me` | | `200` the caller's own list, see **A person's own list** below |
| `GET /v1/competitions/mine-staff` | | `200` the Competitions the caller is staff of. See **Staff** above |
| `GET /v1/competitions/{id}` | | `200` |
| `PATCH /v1/competitions/{id}` | `{name?, description?, publicResults?, slug?, entrantMode?, teamMin?, teamMax?}` | `200`; `slug` is `a-z`, digits and single dashes, at most 100 characters; without it a new `name` also makes a new one, unless an organizer gave the one it has or its table was ever set for everyone ([public-competitions.md](public-competitions.md) "The slug"). `409 slug_taken` when another Competition has it, `409 slug_fixed` once a result is published |
| `POST /v1/competitions/{id}/open`, `/start`, `/close`, `/reopen` | | `200` |
| `POST /v1/competitions/{id}/cancel` | `{reason}` | `200`; no reason: `400 reason_required` |
| `POST /v1/competitions/{id}/archive`, `/restore` | | `204`, `200`; restoring one of a cancelled Event that is not cancelled itself: `409 event_cancelled` |
| `GET /v1/competitions/{id}/history` | | `200` who changed the Competition, latest first. See **History** below |
| `GET /v1/competitions/{id}/staff` | | `200` `[{userId, name, grantedAt, grantedBy?, grantedByName, expiresAt?, status}]`, the longest assigned first. See **Staff** above |
| `POST /v1/competitions/{id}/staff` | `{userId}` | `201` the assignment; already staff: `409 staff_assigned`; the right would have ended: `409 staff_expired`; no Member or no account: `400` |
| `DELETE /v1/competitions/{id}/staff/{userId}` | | `204`; not staff: `404 staff_not_found` |
| `GET /v1/competitions/{id}/staff-candidates?q=` | | `200` `[{userId, name, email?, staff}]` |
| `GET`, `POST /v1/competitions/{id}/judges`, `DELETE`, `PATCH …/judges/{judgeId}`, `GET …/judge-candidates?q=` | | the judges, while `COMPETITION_JUDGING` is on. See [competition-judging.md](competition-judging.md) |
| `GET /v1/judging/queue`, `/v1/judging/submissions/{id}…` | | what a judge does, while `COMPETITION_JUDGING` is on. See [competition-judging.md](competition-judging.md#judging) |
| `GET`, `PUT …/stages/{stageId}/metric-key`, `GET`, `POST …/predictions`, `GET …/predictions/mine`, `PUT …/predictions/final` | | files of predictions scored against an answer key, while `COMPETITION_METRIC` is on. See [competition-predictions.md](competition-predictions.md) |
| `GET /v1/competitions/my-teams`, `POST /v1/competitions/{id}/teams…`, `DELETE …/teams/mine/invite` | | what competitors do about their own team, while `COMPETITION_TEAM_SIGNUP` is on. See [competition-team-signup.md](competition-team-signup.md) |
| `GET …/stages/{stageId}/tasks`, `GET …/tasks/mine`, `GET …/attempts`, `PUT …/items/{itemId}/flags`, `PUT …/items/{itemId}/hints`, `POST …/items/{itemId}/attempts`, `POST …/items/{itemId}/hints/{hintId}/open` | | tasks solved by their flags, while `COMPETITION_CTF` is on. See [competition-flags.md](competition-flags.md) |
| `GET /v1/competitions/{id}/entrants` | | `200` |
| `GET /v1/competitions/{id}/entrant-candidates[?q=&checkedIn=true\|false]` | | `200` the Event's Tickets, oldest first: `[{ticketId, displayName, ticketType, checkedIn, entrant}]`. Who adds Entrants reads it (a member through the setting has no `ticket.read`); no e-mail, phone number or form answer. `q` is a part of the name (case aside, at most 100 characters), `entrant` whether the Ticket already is in an Entrant. Left out: a Ticket whose account is deleted or being deleted, and a guest whose name was erased. A bad `checkedIn` is `400` |
| `POST /v1/competitions/{id}/entrants` | `{ticketIds: [..], kind?, teamName?}` (1–500) | `201` the new Entrants; all or none: a Ticket already in the Competition is `409 ticket_taken`, a Ticket of another Event, or one the candidates leave out, `400` (`ticket_invalid`) |
| `PATCH /v1/competitions/{id}/entrants/{entrantId}` | `{teamName?, addTicketIds?, removeTicketIds?, reason?}` | `200` the team. See **Teams** above |
| `POST /v1/competitions/{id}/entrants/import[?dryRun=true]` | `{text}` | `201` the teams, `200` in a dry run. See **Teams from a list** above |
| `POST /v1/competitions/{id}/entrants/from-attendance` | `{scope: "checked_in"\|"all"}` | `200` `{added, skipped}`. See **Adding who came** above |
| `POST /v1/competitions/{id}/entrants/{entrantId}/withdraw`, `/disqualify`, `/reinstate` | `{reason}` | `200` the Entrant; not from its status: `409 entrant_status`. See **Entrants** below |
| `POST /v1/competitions/{id}/scores` | `{entrantId, points, replacesId?, reason?, stageId?}` | `201` the new Entry. See **Writing a score** below |
| `POST /v1/competitions/{id}/scores/bulk` | `{items: [{entrantId, points, replacesId?}], stageId?, reason?}` (1–500); optional `Idempotency-Key` header | `201` the new Entries, in the items' order; all or none. See **Writing several scores** below |
| `POST /v1/competitions/{id}/entries/{entryId}/revoke` | `{reason}` | `200`; already revoked: `409` |
| `POST /v1/competitions/{id}/entries/{entryId}/restore` | `{reason, replacesId?}` | `201` the new Entry; the row is not revoked: `409`. See **Bringing a score back** below |
| `GET /v1/competition-strategies` | | `200` how a Stage can be scored, for any signed-in person: `[{key, title, presets: [{key, title, config, itemSchema?, needsStart}], configSchema, itemSchema?}]`. The judges' `rubric` ([competition-judging.md](competition-judging.md#scoring)) is there while judging is on, `metric` ([competition-predictions.md](competition-predictions.md#the-strategy)) while files of predictions are taken, `ctf` ([competition-flags.md](competition-flags.md#scoring)) while tasks are solved by their flags. The schemas are JSON Schema 2020-12; a form is drawn from them. A preset's `itemSchema` is what an Item takes by it (no `properties` when nothing), the strategy's what it takes by any of them; `needsStart` is whether the Stage must have a `startsAt` |
| `POST /v1/competitions/{id}/stages` | `{name, strategy?, config?, startsAt?, endsAt?}` | `201` the Competition with a Stage after the ones it has. See **Several Stages** below, for the five below too |
| `POST /v1/competitions/{id}/stages/{stageId}/archive` | `{reason?}` | `200` the Competition without the Stage |
| `POST /v1/competitions/{id}/stages/{stageId}/advance` | `{rule, n?, threshold?, entrantIds?, reason}` | `201` the advancement: who went to the next Stage |
| `GET /v1/competitions/{id}/advancements` | | `200` every advancement, latest first, the ones taken back included; without `outdated`, and `entrantIds` by name, for whoever a judged Stage's table is closed to ([competition-judging.md](competition-judging.md#the-table)) |
| `POST /v1/competitions/{id}/advancements/{advancementId}/revoke` | `{reason}` | `200` the advancement; already taken back: `409 competition_conflict` |
| `PUT /v1/competitions/{id}/composite` | `{kind, normalization?, rankPoints?, weights?, reason?}` | `200` the Competition: how its result is made of the Stages |
| `PATCH /v1/competitions/{id}/stages/{stageId}` | `{name?, strategy?, config?, clearItemConfigs?, startsAt?, endsAt?, visibility?, freezeAt?, configVersion?, basedOn?, reason?}` | `200` the Competition. See **Questions and verdicts** below, for the three below too, and **Who sees the table** |
| `GET /v1/competitions/{id}/stages/{stageId}/items` | | `200` the Items in their order, archived ones included |
| `POST /v1/competitions/{id}/stages/{stageId}/items` | `{key, name?, config?, position?}` | `201` the Item |
| `PATCH /v1/competitions/{id}/stages/{stageId}/items/{itemId}` | `{key?, name?, config?, position?, archived?, reason?}` | `200` the Item |
| `POST /v1/competitions/{id}/stages/{stageId}/verdicts` | `{entrantId, itemId, verdict, subtasks?, occurredAt?}`; optional `Idempotency-Key` header | `201` the new Entry |
| `POST /v1/competitions/{id}/imports/preview` | multipart: `file`, `format`, `mapping?`, `stageId?` | `200` what importing the file would write; nothing is written. See **Importing results** below, for the three below too |
| `POST /v1/competitions/{id}/imports` | the same and `basedOn`, `skipRefused?`; optional `Idempotency-Key` header | `201` the import |
| `GET /v1/competitions/{id}/imports` | | `200` the imports, latest first, reverted ones included |
| `POST /v1/competitions/{id}/imports/{importId}/revert` | `{reason}` | `200` the import; already reverted: `409 import_reverted` |
| `GET /v1/competitions/{id}/entries` | | `200` every row, revoked ones included, oldest first: why a score changed |
| `GET /v1/competitions/{id}/adjustments` | | `200` every penalty, bonus and tiebreak, revoked ones included, oldest first; `lapsed` is whether a tiebreak no longer counts (**Penalties, bonuses and ties**), absent for whoever a judged Stage's table is closed to |
| `POST /v1/competitions/{id}/adjustments` | `{entrantId, kind, points?, reason, stageId?, aheadOf?}`; optional `Idempotency-Key` header | `201` the new adjustment. See **Penalties, bonuses and ties** below |
| `POST /v1/competitions/{id}/adjustments/{adjustmentId}/revoke` | `{reason}` | `200`; already revoked: `409` |
| `GET /v1/competitions/{id}/leaderboard[?stageId=&asOf=]` | | `200` `{competitionId, stageId, strategy, asOf?, public, aheadOfPublic, rows: [{rank, entrantId, kind, displayName, members, score, rawScore, adjustments?, tieReopened, entryId}]}`; `score` has the penalties and bonuses in it, `rawScore` is the score without them (what a score form shows and corrects), `adjustments` is what they add up to (absent without any); `tieReopened` is whether the row shares its rank in a tie that has to be decided again (**Penalties, bonuses and ties**); `items` is what the Entrant did on each question (only with questions), `penaltyTime` its penalty time in minutes (only by the ICPC rules), `penaltySeconds` in seconds (only by the AtCoder rules); in a Stage judges score, `items` is what they gave on each criterion and `partiallyJudged` whether not all of them did ([competition-judging.md](competition-judging.md#the-table)); in a Stage files of predictions score, `score` is of the private rows and `publicScore` of the public ones ([competition-predictions.md](competition-predictions.md)); `entryId` is the live score's Entry (the `replacesId` of a correction, the target of a revocation), `null` without one and with `asOf`. `stageId` is the Stage, the first one without it. `asOf`, `public` and `aheadOfPublic`: **Who sees the table** |
| `GET /v1/competitions/{id}/leaderboard.csv[?stageId=&withEmail=true]` | | `200` the leaderboard as a CSV file. See **The leaderboard as a file** below |
| `GET /v1/competitions/{id}/me/leaderboard` | | `200` the table a person who is in the Competition may see. See **Who sees the table** below |
| `GET /v1/competitions/{id}/awards` | | `200` every Award in the list's order, archived ones included. See **Awards** below |
| `POST /v1/competitions/{id}/awards` | `{title, kind, rankFrom?, rankTo?, position?}` | `201` the new Award |
| `PATCH /v1/competitions/{id}/awards/{awardId}` | any of `title`, `rankFrom`, `rankTo`, `position` | `200` the Award |
| `DELETE /v1/competitions/{id}/awards/{awardId}` | | `204`; in a published result: `409 award_published` |
| `POST /v1/competitions/{id}/awards/{awardId}/archive`, `/restore` | | `200` the Award |
| `POST /v1/competitions/{id}/awards/{awardId}/recipients` | `{entrantId}` | `200` the Award, given to that Entrant |
| `DELETE /v1/competitions/{id}/awards/{awardId}/recipients/{entrantId}` | | `200` the Award, taken back |
| `POST /v1/competitions/{id}/results/{version}/certificates`, `GET /v1/competitions/{id}/certificates`, `GET /v1/competitions/{id}/awards/{awardId}/certificate-preview` | | the Awards' certificates, [award-certificates.md](award-certificates.md) |
| `GET /v1/competitions/{id}/results/preview` | | `200` what publishing now would write, and its `basedOn`. See **Result publication** below |
| `POST /v1/competitions/{id}/results` | `{basedOn, reason?}` | `201` the new version with its rows |
| `GET /v1/competitions/{id}/results`, `/results/{version}` | | `200` the versions, latest first, without their rows; one version with them |
| `POST /v1/competitions/{id}/results/names/{entrantId}/hide` | `{reason, ticketId?}` | `204`; an Entrant of another Competition, or a `ticketId` that was never in the team: `404` |
| `PUT /v1/competitions/{id}/series` | `{seriesId}` (`null` takes it out) | `200` the Competition. See **Series** below |

The `/v1/series…` routes are under **Series**.

Errors are RFC 9457 problem details with a `code`
([problem-codes.md](problem-codes.md) "Competitions").

### A person's own list

`GET /v1/competitions/me` is for any signed-in person, not only organizers:
the Competitions one of their active Tickets is an active Entrant of, a guest
Ticket linked to their account ([guest-account-links.md](guest-account-links.md))
included. The answer, field by field: [mobile-competitions.md](mobile-competitions.md).

- Left out: a draft or archived Competition, one of a draft or archived Event
  (for who may see drafts too), one that was still a draft when its Event was
  cancelled, and a withdrawn or disqualified Entrant.
- A cancelled Competition is listed as `cancelled`, without its reason.
- No live score or rank is in it, only the place in the last published version
  (`result`): `null` before one, for an Entrant that is not in it and once the
  Competition is cancelled. `publicResults` does not hide a person's own place.
- The Event that starts last comes first; one without a date comes last.
- A service account is `403`; the answer is `Cache-Control: no-store`.

The old `GET /v1/competitors/me` answers these results too, in its own shape,
for the versions of the mobile app that read it
([mobile-competitions.md](mobile-competitions.md) "The old endpoint").

### Writing a score

A score write says which live score its writer saw, the way HTTP `If-Match`
does (optimistic concurrency): two organizers on the same cell never
overwrite each other unseen.

| Live score now | Body | Answer |
|---|---|---|
| none | no `replacesId` | `201` |
| some | no `replacesId`, no `reason` | `409 score_changed`, nothing written, `current` is the live Entry |
| some | `replacesId` = its id, `reason` | `201`; the live row is revoked with `reason` and the new row names it |
| some | `replacesId` = its id, no `reason` | `400 reason_required` |
| another, or none | `replacesId` = an older id | `409 score_changed` with `current` (`null` when there is none) |
| some | no `replacesId`, `reason` | `201`, replaces whatever is live (kept for callers without `replacesId`; the panel always sends it) |

Two first writes at once: one lands, the other gets `409 score_changed`. The
panel shows `current` and lets the organizer decide. Revoking a correction
does not bring the earlier score back: the Entrant has no score until one is
written again, or restored.

Other `400` codes of a score write: `invalid_points`, `missing_field`
(`entrantId` or `points`), `invalid_body` (not JSON, a bad UUID),
`unknown_entrant` (not an active Entrant of this Competition),
`unknown_stage`, and `competition_invalid` with `reason`
`entrant_not_in_stage` (the Entrant did not advance to the Stage, **Several
Stages**).

### Writing several scores

`POST …/scores/bulk` writes the scores of 1–500 Entrants in one transaction,
all or none. It is **Writing a score** for each item, with its authority, its
`basis` on every row and its statuses (a closed Competition takes it, a
cancelled one is `409 competition_status`), and one difference: an item only
replaces the live score it names in `replacesId`. `reason` is the whole
request's, for the items that correct something; it never lets an item
without `replacesId` overwrite a score nobody saw (`score_changed`). All of
them are of one Stage, `stageId`, the first one without it.

One refused item refuses the request, and the answer lists every refused one
in `errors`: `{index, code, current?}`. `index` is the item's place in
`items`, from 0; `current` comes with `score_changed`, the live Entry or
`null`.

| Item `code` | Status | When |
|---|---|---|
| `own_entrant` | `403` | the writer is in the Entrant, a Leader and the Privileged too |
| `missing_field`, `invalid_points` | `400` | no `entrantId` or `points`, or not a score |
| `duplicate_entrant` | `400` | the Entrant is in an earlier item |
| `unknown_entrant` | `400` | not an active Entrant of the Competition: a withdrawn or disqualified one takes no score |
| `entrant_not_in_stage` | `400` | the Entrant did not advance to the Stage (**Several Stages**) |
| `reason_required` | `400` | `replacesId` without the request's `reason` |
| `score_changed` | `409` | the live score is not the one the item names, or it names none |

The answer's own status and `code` are the first item's of the gravest
status: `403`, then `400`, then `409`. Items with `missing_field` or
`invalid_points` are answered before the others are looked at.

- An `Idempotency-Key` header works as on an adjustment
  (**Penalties, bonuses and ties**): the same person's second request with
  the key writes nothing and gets the first one's rows, `201`, as they are
  now; with other items, or another `reason` for a correction, it is
  `409 idempotency_conflict`. Without a key a repeated request is
  `score_changed`: it never writes a score twice. The keys of adjustments
  and of scores are apart.
- The write holds the Competition's row alone, which a single score write
  holds shared before its own row: a single and a bulk write of the same
  Entrant come one after the other, the later one is `score_changed`, and no
  two of them wait for each other.

### Bringing a score back

`POST …/entries/{entryId}/restore` writes a revoked row's score again, as a
new row: `restoresId` names the revoked row, `restoreReason` says why. The
revoked row stays revoked. It is a score write, with its rules for
`replacesId` and one difference: a live score is never replaced unseen.

| Live score now | Body | Answer |
|---|---|---|
| none | `reason` | `201` |
| some | `reason`, no `replacesId` | `409 score_changed` with `current` |
| some | `reason`, `replacesId` = its id | `201`; the live row is revoked with the same reason |

A verdict comes back too, with its question and its time of submission. It
replaces nothing, so with a `replacesId` it is `score_changed`; and since an
Entrant may have many, one that already came back is `competition_conflict`,
be it through another row: a submission counts at most once however often it
is revoked and brought back.

A row that is not revoked is `409 competition_conflict`, one of the caller's
own Entrant `403 own_entrant`, one of an Entrant that is out
`400 unknown_entrant`.

### Importing results

A contest held elsewhere comes in as a file. An import writes ledger rows and
nothing else, so what is typed in and what is imported are ranked, corrected,
revoked and published the same way. It is a score write: whoever writes scores
imports, staff included, in every status but `cancelled`, and nobody imports a
result of an Entrant they are in.

| `format` | The file | Into a Stage | Finds an Entrant by |
|---|---|---|---|
| `csv` | core's own, below | either kind | `ticketId`, `eposta`, `takim` or `ad`; or `handle` and the `mapping` |
| `ctfd` | the scoreboard CTFd exports as CSV, of users or of teams | scored by hand | a user's e-mail, a team's name; or either's name in the `mapping` |
| `codeforces_gym` | the JSON answer of Codeforces' `contest.status` | scored by questions | the `mapping`, which it needs |

**`csv`** has the column names in its first row; case, spaces and Turkish
letters do not matter, other columns are not read, and the separator is a
comma, a semicolon or a tab. Two columns for one thing (`puan` and `score`,
`ad` and `isim`) are `import_columns_ambiguous`: core does not choose.

- A Stage scored by hand: `puan`, and `derece` (the place there) and `zaman`
  if there are any. A decimal comma is read where commas do not separate the
  cells. There `1,234` and `1.234` are refused, since they may be a thousand;
  `0.125` is not.
- A Stage scored by questions: `soru` (the question's `key`), `sonuc`
  (`kabul`, `ret`, `derleme hatasi`, or the `verdict` itself) and `zaman`, a
  submission a row.
- A time is RFC 3339, or `2026-12-01 13:30[:05]` or `1.12.2026 13:30[:05]` on
  Istanbul's clock, in the years 2000 to 2100.

**`mapping`** is a CSV list of whose account in the source is whose: `handle`
(or `hesap`) and one of `ticketId`, `eposta`, `takim` and `ad`. An account in
it twice, or with nobody, and two columns for one thing are
`import_mapping_invalid`.

A row names its Entrant by the first of those cells that is not empty, and
only by it. An e-mail is of a Ticket of the Event, as in a list of teams; a
Ticket, an e-mail or a name of a team's member finds the team. A name is
compared without case and `İ`, `I`, `ı` and `i` apart; two Entrants of one
name are found by neither. A deleted account has no name to be found by.

**Codeforces.** Only submissions made in the contest count (`participantType`
`CONTESTANT`); practice, virtual participation and the like are skipped as
`not_contestant`. `OK` is `accepted`, `COMPILATION_ERROR` `compile_error`, and
`WRONG_ANSWER`, `RUNTIME_ERROR` and the time, memory and idleness limits are
`rejected`. Any other verdict, and a submission not judged yet, is refused
(`verdict_unknown`): nobody's result is guessed. The questions are the Stage's
Items with the problem's `index` as their `key`. `mapping` is by the members'
handles, or the name of a Codeforces team.

**First the preview, then the import.** `…/imports/preview` answers what would
be written and writes nothing:

| Field | What |
|---|---|
| `rows`, `written` | the results in the file, and how many would become ledger rows |
| `entrants` | whom, with the name in the file (`source`) and the total and place, or the number of submissions and accepted ones |
| `refused` | `[{code, source, item?, line, rows}]`: what cannot be written and why |
| `skipped` | `[{code, rows}]`: `already_recorded` (the ledger has the very result), `not_contestant` |
| `warnings` | `file_imported` (the same file, by its SHA-256, is imported and not reverted: `importId`, `importedAt`), `submissions_same_minute` (the `count` of submissions that would be written beside an imported one of the same Entrant, question and minute, at another second of it: see below), `rejected_without_subtasks` (only by the IOI rules: the `count` of `rejected` submissions that would be written, each worth nothing, to a question the Entrant has no `accepted` one to, in the file or live in the ledger), `external_rank_unused`, `external_rank_contradicts`, `entrants_missing` (active Entrants without any result, with the `count`) |
| `basedOn` | the digest of all that |

| Refused `code` | When |
|---|---|
| `entrant_not_found` | the row names nobody of the Competition |
| `not_entrant` | the e-mail has a Ticket of the Event, which is in no Entrant |
| `entrant_ambiguous`, `email_ambiguous` | the name, or the e-mail, is of more than one; or a Codeforces party's members are in more than one Entrant |
| `entrant_inactive` | the Entrant withdrew or was disqualified |
| `entrant_not_in_stage` | the Entrant did not advance to the Stage (**Several Stages**) |
| `own_entrant` | the caller is in it |
| `score_exists` | the Entrant has a live score, typed in or imported: an import never replaces one |
| `verdict_changed` | the ledger has a live row of the same Entrant, question and time with another verdict, which this file does not have any more: the source judged the submission again, and both rows would count; or it has none for it now that core knows (`SKIPPED`), and the ledger's no longer holds. Take the earlier import back, or revoke that one row, and import the file again |
| `revoked_before` | somebody revoked this very result, a row of an import that is not taken back: the same verdict of the same question and time, or a total of the same points. An import does not bring it back; if it counts after all, restore the row |
| `duplicate_entrant` | the file has a total of the Entrant already |
| `points_invalid`, `rank_invalid`, `time_invalid`, `verdict_unknown`, `unknown_item` | the cell is none; a `verdict_unknown` whose submission the ledger has is `verdict_changed` |
| `verdict_outside_stage`, `verdict_in_future`, `verdict_time_required` | as on a verdict; a submission always needs its time, and a total's is checked when it has one |

`POST …/imports` is the same request with the preview's `basedOn`. If it would
write anything else by then (a score came, an Entrant left, the file is
another one), it is `409 import_changed`. A refused result stops the whole
import (`400 import_refused`, with `refused`) unless `skipRefused=true` leaves
those out. All rows are written in one transaction, or none; with nothing left
to write it is `409 nothing_to_import`. So a longer file of the same contest
only adds what is new, and the same file twice adds nothing: what the ledger
has is skipped, what the source judged again (`verdict_changed`) and what
somebody revoked by itself (`revoked_before`) is refused. A repeated request
with the same `Idempotency-Key` gets the first import, and one without
`basedOn` is `400 missing_field`. The answer to the request that wrote the
import has the preview's `warnings`; they are not kept, so a repeated request
and the list have none.

**Import a contest from one format, always.** A submission is known by its
Entrant, question and time. Codeforces' answer has seconds and a spreadsheet
often only minutes, so the same submission from the other one is a new row:
it counts twice, adds to the ICPC penalty, and one that was revoked by itself
comes back unseen. The preview cannot tell it from a second submission of that
minute, so it warns (`submissions_same_minute`) and refuses nothing. To change
the format, take the earlier import back first. A file of only the new rows
has to bring the old ones of the same minute too: without them a new row is
warned of, and one at the very moment of a live row with another verdict is
refused as `verdict_changed`.

A row's `occurredAt` is the source's time; a total without one has the time of
the import. A file has no subtasks: by the IOI rules an imported `rejected`
row got nothing. The preview warns how many there are to questions the Entrant
has not solved (`rejected_without_subtasks`) and refuses none: type in the
ones that did get points.

The file is not kept: the import has its SHA-256, how many results it had and
how many were written. No answer repeats a whole e-mail, and a cell is only
ever a text: a formula in one is a name nobody has. At most 5 MiB and 10 000
results (`413 import_too_large`, `import_too_many_rows`), 256 KiB of
`mapping`, and 100 cells in a row of a CSV file (`413
import_too_many_columns`). A file with a NUL byte, as a UTF-16 one has, is
`400 import_unreadable`: save it as UTF-8.

**The source's places.** Equal totals the source ranked apart, by a rule core
does not know, share a rank here. `tieChain: ["external_rank", "shared"]` in
the Stage's `config` puts the better `externalRank` ahead among equal scores;
a score without one comes last of them. The preview says when it would matter
(`external_rank_unused`). It never overrides a score: a place the totals do
not give is `external_rank_contradicts`.

**Taking an import back** revokes every live row of it with the reason, in one
transaction; none is deleted. Afterwards its results may be imported again,
the ones that were revoked by themselves before included. A score somebody
corrected by hand since stays as corrected. While it has a live row of the
caller's own Entrant it is `403 own_entrant`. A single row is revoked,
corrected and restored as any other. A published version does not change; the
next one is published from the ledger as it is then.

### The leaderboard as a file

`GET …/leaderboard.csv` is the leaderboard for a spreadsheet: the place, the
name as shown, the kind, the score, the penalties and bonuses, the penalty
time (minutes by the ICPC rules, seconds by the AtCoder ones) and a column a
question, or a judged criterion, with one that says whose judges are not
complete. UTF-8 with a byte order mark,
semicolons and decimal commas, as Excel opens it on a Turkish system; a name
that looks like a formula stays a text. It has no e-mail address.
`withEmail=true` adds them, a team's of all its members: that needs the right
to read the Event's Tickets, which staff and members through the Team setting
do not have, and it is in the **History** (`emails_exported`) with the number
of addresses in the file. Core keeps no copy.

### Copying a Competition

`POST /v1/events/{eventId}/competitions/copy` makes a `draft` in the Event from
one Competition (`competition.CopyOne`; an Event's copy writes its
Competitions the same way).

| | |
|---|---|
| Copied | name (or the `name` sent), description, `entrantMode`, `teamMin`, `teamMax`, `publicResults`; every stage's position, name, strategy, config, config version, `visibility` and weight, and its questions but the archived ones; how the result is made of several stages. While judging is off a stage judges score is `manual` in the copy, without its criteria; so is one that files of predictions score, or flags, while they are off ([competition-predictions.md](competition-predictions.md#copying), [competition-flags.md](competition-flags.md#copying)). No flag or hint is copied. An archived stage is not |
| Stage dates | moved by the distance between the two Events' starts on the Europe/Istanbul wall clock ([event-copy.md](event-copy.md) "Dates"); empty when either Event has no start. `freezeAt` moves with them; a frozen table whose moment is empty is `hidden` in the copy |
| Not copied | staff, Entrants, members, who advanced, scores, adjustments, Awards, published results, status, cancel reason, slug (the copy gets one of its own), history (the copy's starts with `copied_from`) |

- **Who:** an organizer of both Events' Competitions (**Who** above); the two
  may have different Owner teams. Without the right on the target: `403`. Who
  reads the source but does not manage it: `403`. Who may not read it: `404`,
  as if it were not there.
- The source may be in any status, in the same Event too. An archived one, or
  one of an archived Event, is `404`.
- The target may be a draft (for who may see it) or published. A cancelled one
  is `409 event_cancelled`, an archived one `404`; both are read again in the
  transaction that writes.
- The client makes `id`. The same `id`, source and Event again answers `200`
  with the copy as it is now, and writes nothing, even when the source was
  archived or the Event cancelled since. An `id` any other Competition has
  (another source or Event, not a copy, or an archived copy) is
  `409 competition_conflict`. Of two such requests at once one writes.
- `features.competitionCopy` of `GET /v1/users/me/capabilities` is `true` while
  core serves this route ([authz-roles.md](authz-roles.md)): a client asks
  there, not by trying the route.
- A blank `name` is `400 competition_invalid` (`name_required`).

### Questions and verdicts

`PATCH …/stages/{stageId}` with `{"strategy": "problems", "config": {"preset":
"fixed"}}` makes the Stage one that is scored from its questions. Its Items
are the questions; a verdict says what became of one submission of an Entrant
to one Item:

| `verdict` | What it is |
|---|---|
| `accepted` | the question is solved |
| `rejected` | a wrong answer, a run that failed, was too slow, and the like |
| `compile_error` | a submission that never ran; it is not an attempt |

| `preset` | A solved Item gives | Equal scores |
|---|---|---|
| `fixed` | its `points` (in the Item's `config`, `1` without them) | `last_accepted`: whose last accepted submission that counted came earlier is ahead |
| `icpc` | `1`; an Item takes no `points` | `penalty_time`, then `last_accepted` in whole minutes. See **The ICPC rules** below |
| `atcoder` | its `points`, as `fixed` | `penalty_time` in seconds. See **The AtCoder rules** below |
| `decay` | its `points`, less by the minute and by each rejected submission until it is solved. See **The Codeforces rules** below | the rank is shared |
| `ioi` | what each of its subtasks gave at best. See **The IOI rules** below | the rank is shared |

- The first accepted submission solves an Item. Whatever is submitted to it
  later changes nothing. Only by `ioi` does every submission count.
- The score is what the Items gave, plus the Entrant's bonuses, minus
  its penalties. Only by `decay` does a rejected submission take something
  off it.
- `tieChain` in the `config` sets another order of the rules, or fewer:
  `["shared"]` lets equal scores share the rank. A preset's own `config` in
  `GET /v1/competition-strategies` has every setting it takes, with its
  default.
- An Item without a `config` is one that every preset takes: 1 point, 100 by
  `ioi`. A Stage changes its preset only when every live Item's `config` is
  one the new preset takes (`item_config_invalid`); `clearItemConfigs` empties
  them in the same request. See **Changing how a Stage is scored** below.
- An Entrant without a verdict on any live Item is unscored, as one without a
  score is; with rejected ones only, its score is 0 and it is ranked.
- The order the rows were written in has no say, only `occurredAt`: the time
  of the submission. A rejected submission of the very same moment as the
  accepted one counts as before it. A time before `startsAt` or after `endsAt`
  is `verdict_outside_stage`, one more than 5 minutes ahead
  `verdict_in_future`.
- Without `occurredAt` the time is now. A Stage without an `endsAt` and a
  closed Competition refuse that (`verdict_time_required`): the row may be
  written long after the contest, and now would be a wrong time.

#### The ICPC rules

`{"preset": "icpc", "penaltyMinutes": 20, "compileErrorPenalty": false}` is
the scoring of the ICPC World Finals; the two settings are its values when
left out:

1. Most solved questions first.
2. Then the lower penalty time: for every solved question the whole minutes
   from the contest's start to its first accepted submission, plus
   `penaltyMinutes` (0–1000) for each rejected submission to it before that.
   A question that is not solved costs nothing, whatever was tried, and
   neither does a compile error, unless `compileErrorPenalty` is `true`: then
   it is a rejected submission.
3. Then the earlier last accepted submission, in whole minutes as well.
4. What is still equal shares the rank.

A minute is rounded down: 59.99 seconds after the start is minute 0. So the
Stage needs its `startsAt` (`400 competition_invalid`,
`reason: stage_start_required`), and a new `startsAt` computes every penalty
time again. Each row with a score has `penaltyTime`, in minutes, next to its
`items`. An organizer's penalty or bonus (`…/adjustments`) is points, as
everywhere: a bonus of 1 counts as a solved question and leaves the penalty
time alone. Whoever solved nothing comes after everyone with the same score
who did, though its `penaltyTime` is 0.

Sources, read on 2026-12-23:

- [ICPC World Finals 2026, "Scoring of the Finals"](https://worldfinals.icpc.global/2026/about/)
  and its [judging notes](https://image.icpc.global/wf2026/doc/Judging-Notes.pdf):
  the order of the rules, 20 minutes for each rejected run before the
  accepted one, none for a compile error or an unsolved problem.
- [Contest Control System Requirements 2023-06](https://ccs-specs.icpc.io/2023-06/ccs_system_requirements):
  whole minutes, rounded down, for the penalty time and the last accepted
  submission, and shared ranks.
- [DOMjudge, "Scoring"](https://www.domjudge.org/docs/manual/main/scoring.html)
  and its [team manual](https://www.domjudge.org/docs/manual/main/team.html):
  the same computation, with the penalty and whether a compile error costs one
  as settings.

#### The AtCoder rules

`{"preset": "atcoder", "penaltyMinutes": 5, "compileErrorPenalty": false}`:

1. Most points first.
2. Then the lower penalty time: the time from the contest's start to the last
   question the Entrant solved, plus `penaltyMinutes` (0–1000) for each
   rejected submission to a solved question before it was accepted. A question
   that is not solved costs nothing, and neither does a compile error, unless
   `compileErrorPenalty` is `true`.
3. What is still equal shares the rank; `last_accepted` may be added to the
   `tieChain`.

The time is counted in seconds, rounded down, so it is `penaltySeconds` on
the row, not `penaltyTime`; the Stage needs its `startsAt`. Whoever solved
nothing comes last among equal scores, as by the ICPC rules.

Source, read on 2026-12-23:
[AtCoder Beginner Contest, "Rules"](https://atcoder.jp/contests/abc350/rules?lang=en),
whose two examples are in the tests. It does not say what happens when the
score and the time are both equal, nor how a part of a second is rounded:
the shared rank and the rounding are ours.

#### The Codeforces rules

`{"preset": "decay", "attemptPenalty": 50, "minimumPercent": 30,
"durationMinutes": 120, "compileErrorPenalty": false}` is a Codeforces round
with classic scoring. An Item worth `points`, solved in minute *t* after *w*
rejected submissions, gives

```text
max(points × minimumPercent / 100,
    points − ⌊points × 120 × t / (250 × durationMinutes)⌋ − attemptPenalty × w)
```

- In a contest of 120 minutes that is a 250th of the points each minute. In a
  longer one the drop is spread over it: set `durationMinutes` to its length.
  It is a setting and not read from the Stage's dates, so extending the
  contest changes nobody's score, as there.
- *t* is the whole minutes from the Stage's `startsAt`, rounded down, and the
  drop is whole points, rounded down too: give a question hundreds of points,
  as they do, or the drop comes in steps.
- An Item that is not solved gives 0 and its rejected submissions cost
  nothing. A compile error is no attempt, unless `compileErrorPenalty` is
  `true`.
- Equal scores share the rank; `last_accepted` may be added to the
  `tieChain`.

Sources: [Codeforces Contest Rules](https://codeforces.com/blog/entry/4088)
(the 250th, the 50 points, the 30 %) and
[Everything about Codeforces scoring system](https://codeforces.com/blog/entry/133094)
(the length of the round in the formula). On 2026-12-23 the formula gave
every one of the 32 183 question scores of the rounds 2279, 2280, 2297 and
2302 (120, 150 and 180 minutes) in the
[site's API](https://codeforces.com/apiHelp/methods#contest.standings); some of
them are tests.

What differs here:

- There the last accepted submission counts and the ones before it are
  rejected ones; here, as by every other rule, the first accepted one counts
  and nothing after it does.
- There a submission that fails the very first test is no attempt. Here
  whoever writes the verdicts leaves it out, or writes it as
  `compile_error`.
- Points for hacks are not computed; an organizer gives them as a bonus or a
  penalty (`…/adjustments`).

#### The IOI rules

`{"preset": "ioi"}` has no settings. An Item's `config` lists its subtasks'
points, `{"subtasks": [10, 30, 60]}` (1–50 of them, at most two decimals);
without the list it is one piece of 100 points. A subtask is known by its
place in the list.

1. A subtask gives the best score any submission got from it. An Item gives
   the sum of its subtasks, so two submissions may solve it together.
2. Most points first; equal scores share the rank.
3. Time does not count and a submission never lowers the score, so the Stage
   needs no `startsAt`, and `tieChain` is not a setting. An organizer's
   `tiebreak` works as everywhere.

A submission that solved every subtask is an `accepted` verdict. Any other
one is `rejected`, with what it got from each subtask in `subtasks`:
`{"verdict": "rejected", "subtasks": [10, 12.5, 0]}`. Without `subtasks` it
got nothing. A list of another length, a score above the subtask's points,
every point there is (once rounded), or a list with another verdict or preset
is `400 competition_invalid`, `reason: verdict_subtasks_invalid`.

**Once there are submissions, add a new subtask at the end and do not change
the order: scores are read by their place in the list.** When the subtasks
change later the rows stay as they are: a score counts up to what the subtask
gives now, a new subtask has none, and an `accepted` row has them all.

In `items` each question has `subtasks`, the best of each, in place of
`minute` and `acceptedAt`; `solved` is whether all of them are full, and
`attempts` counts every submission that ran.

Source, read on 2026-12-23:
[IOI 2026, "Contest Rules"](https://www.ioi2026.uz/contest-rules), whose
example (30 and 10, then 0 and 40, are 70) is a test. A subtask's score is
rounded to two decimals, as there; half a hundredth goes up. What differs
here:

- There a question is 100 points in all. Here that is not checked.
- There an Entrant has 50 submissions to a question. Here nobody counts them.
- A submission that is judged again there has its last score. Here the row is
  revoked and the new score written.
- The page does not say how equal scores rank: sharing the rank is ours.

#### Verdicts

A verdict is a ledger row with the ledger's rules: who writes it and on what
`basis`, never for one's own Entrant (`403 own_entrant`), in every status but
`cancelled`, only revoked and never edited, and brought back with
`…/restore`. Unlike a score it replaces nothing: every submission is a row of
its own. So a request that may be repeated needs an `Idempotency-Key`: the
same person's second request with it writes nothing and gets the first one's
row, `201`; with another verdict, or after scores were written with the key,
it is `409 idempotency_conflict`.

The leaderboard, the preview and a published version have `items` on each row
with a score: one `{itemId, key, solved, attempts, points, subtasks?,
minute?, penaltyTime?, acceptedAt?}` for every live Item, in their order.
`attempts` counts the accepted submission and the rejected ones before it, or
every rejected one without it. `minute` is the whole minutes from `startsAt` to
`acceptedAt`, rounded down; absent without a `startsAt`. `penaltyTime` is a
solved question's share of the row's `penaltyTime` by the ICPC rules, in
minutes: `minute` and the cost of the rejected submissions before it. They add
up to the row's. By the AtCoder rules the penalty is no sum over the questions,
so they have none. A new `startsAt` that changes `minute` is an unpublished
change, though nobody moves. A published version keeps the `items` it was
published with: one from before `penaltyTime` has none. The public pages show
the row's penalty time and only which questions were solved, that not on a row
whose name is gone
([public-competitions.md](public-competitions.md)).

#### Changing how a Stage is scored

It is a new computation over the same ledger:

- `strategy`, `config`, the dates, an Item's `config` and archiving an Item
  (or taking it back) need a `reason` once the Competition is `running` or
  `closed`, or has a live row or a judge's score that counts in the Stage
  (`400 reason_required`). A new Item, a `key`, a `name` and a `position` change
  no score and need none; but the order of the criteria breaks ties where judges
  score, so a `position` there needs one too.
- Every change raises `configVersion`, so a preview from before it is not
  published (`409 result_changed`), and is a row of the **History**, with the
  old and the new value. What changes nothing leaves neither.
- A new `strategy` starts from the `config` sent with it, or from none; the
  old one's is not carried over. The rows of the other kind stay in the
  ledger and are not read: verdicts under `manual`, scores under `problems`.
  They count again when the strategy comes back.
- `"clearItemConfigs": true` empties the `config` of every live Item in the
  same request, for a preset that takes another one:
  `{"config": {"preset": "icpc"}, "clearItemConfigs": true, "reason": "…"}`.
  All of it is written or nothing. It is one `configVersion`, and each Item
  that had a setting is a row of the history, as if it were edited alone. An
  archived Item keeps its setting: take it back with
  `{"archived": false, "config": {}}` where the preset does not take it.
- `configVersion`, optional, is the Stage's the change was made on. Every edit
  of the Stage or of a question makes a new one, so another one now is
  `409 stage_changed` and nothing is written: send it with
  `clearItemConfigs`, or a question added meanwhile loses its points unseen.
- `basedOn`, optional, is the Stage's `updatedAt` the change was made on,
  checked the same way. It sees a change of `visibility` and `freezeAt` too,
  which make no new `configVersion`: send it with those, or two people who
  change who sees the table at once write over each other unseen. Send the text
  of `updatedAt` as it was read: cut to milliseconds, as a JavaScript `Date`
  does, it is another moment and `409`.
- A setting the strategy does not take is `400 competition_invalid` with
  `reason` `stage_config_invalid` and the settings at fault in `fields`
  (`config.preset`); an Item's is `item_config_invalid`. Dates that leave out
  a live verdict are `stage_dates_exclude_verdicts`: revoke it first.
- `null` takes `startsAt` or `endsAt` off.
- `visibility` and `freezeAt` score nothing: they do not raise `configVersion`
  and a preview stays good (**Who sees the table**).

An Item's `key` is 1–32 letters, digits, `-` and `_`, and one live Item of the
Stage has it, whatever its case. `position` is its place in the list, from 1;
the others make room. An archived Item keeps its verdicts, which do not count
until it is taken back with `{"archived": false}`; nothing else of it changes
meanwhile (`404 item_not_found`). A Stage has at most 100 Items, the archived
ones included.

A new kind of scoring is a `scoring.Strategy` (`internal/competition/scoring`)
registered with `scoring.Register`: it describes itself, checks its settings
and computes the standings from the ledger, whatever the order of its rows.
One with questions is a `scoring.ItemStrategy`.

### Several Stages

A Competition may have several Stages that follow each other, a qualifier and
a final. One with a single Stage answers as it did before there could be more:
no client has to know of Stages to read it.

**Adding and removing.** `POST …/stages` puts a Stage after the ones there are,
at most ten, while the Competition is `draft`, `open` or `running`. It needs a
`name`; `PATCH …/stages/{stageId}` gives the first one a name too, or changes
one. A new Stage has nobody in it and its table is `hidden`. The client may
make its `id`: the same request again then adds no second Stage.

- Stages do not overlap: one starts when the one ahead has ended, or later
  (`409 stage_overlap`, on `PATCH` of the dates too). A Stage without a date
  is not compared.
- A Stage whose dates go outside the Event's is written, and answers
  `outsideEvent: true`: a warning for the organizer.
- `…/archive` takes a Stage out. Its scores stay in the ledger and count
  nowhere; it does not come back. Never the first one (`409 first_stage`), one
  that somebody advanced to or from (`409 stage_advanced`: take that back
  first), or one with a weight in a sum of more than two Stages
  (`409 stage_has_weight`). With one Stage left the rule and the weights below
  are gone. `reason` as on a change of how a Stage is scored.

**Who is in a Stage.** In the first one everybody; in a later one who advanced
to it, and nobody before that. An Entrant that did not advance stays in the
table of the Stage it was in and is in no later one: not in the organizers'
table of it, not in the public one, not in the person's own, not in the
result. A score, a verdict, a penalty or an imported row for it there is
refused (`entrant_not_in_stage`), in the transaction that writes.

**Advancing**, `POST …/stages/{stageId}/advance`, takes Entrants to the next
Stage by a `rule`:

| `rule` | Who advances |
|---|---|
| `top_n` | the places from 1 to `n`. Whoever shares the last of them goes along, so there may be more than `n`; a tiebreak decides it before |
| `threshold` | a score of `threshold` or more |
| `manual` | the active Entrants in `entrantIds`, with a score or without; never one the caller is in (`403 own_entrant`) |

- By `top_n` and `threshold` an organizer may be among who advances: somebody
  else wrote their score, and the history shows the reason and who advanced
  them.
- For `top_n` and `threshold` `entrantIds` is optional: whom the caller saw
  meet the rule. When others do now nothing is written and
  `409 advance_changed` has the new list in `entrantIds`.
- `409`: `no_next_stage`, `stage_advanced` (a Stage has one advancement at a
  time), `nobody_advances`, `competition_status` once cancelled.
- It is a ledger row with its rule, `reason`, writer and `basis`, never edited.
  **A score corrected later does not change who advanced**: the advancement
  then says `outdated: true`, since the rule would take others. Take it back
  and advance again if that should count.
- `POST …/advancements/{advancementId}/revoke` takes it back with a `reason`:
  nobody is in the next Stage any more. What was scored there stays in the
  ledger without counting, and counts again for whoever advances again. The
  last advancement goes first (`409 stage_advanced`).
- It holds the Competition's row alone, as a bulk score write does: a score
  written meanwhile is before the advancement or after it, and of two
  advancements at once one is written.

**The table outside the organizers' screens** (**Who sees the table**) is of
the last Stage somebody advanced to, of the first one before that, by that
Stage's own `visibility` and `freezeAt`. So a table goes from sight when
Entrants advance to a Stage that is still `hidden`. Who advances after that
Stage's `freezeAt`, or after the Competition's closing, is not in its table,
which stands still by then: the earlier Stage's stays until the result is
published. `stage` in the answer is the Stage's name. The tables of the other
Stages are for the organizers; `aheadOfPublic` is always `true` on them.

**The result is the Competition's, never a Stage's**: it ranks who is in the
last Stage, by the `composite` rule of `PUT …/composite`:

| `kind` | The score of a row |
|---|---|
| `last_stage` | its score in the last Stage; the default |
| `weighted_sum` | each Stage's part, by its `weights` (percent, one for each Stage, 100 together) and `normalization` |
| `rank_points` | what `rankPoints` gives for the place in each Stage, the first place first, 0 past its end (at most 100 places) |

| `normalization` | A score's part of the weight |
|---|---|
| `none` | the weight's percent of the score itself. Only when every Stage has the same `strategy`, and the same `preset` of it and, where judges score, the same `normalization` (`normalization_required`): points of two kinds do not add up, and `icpc` gives 1 for a question. Not with a Stage scored by an error (`rmse`, `mae`) or by the judges' `zscore`: whoever has no score gets 0, ahead of everyone below it |
| `max` | score / the Stage's highest, never below 0; 0 for everyone when the highest is not above 0. Not with a Stage scored by an error either (`normalization_required`): its best is 0 ([competition-predictions.md](competition-predictions.md#the-strategy)); nor by `zscore`: everyone below the middle would get 0 ([competition-judging.md](competition-judging.md#scoring)) |
| `minmax` | (score − lowest) / (highest − lowest); all of it when all are equal |

- The highest, the lowest and the places are among everybody who was in the
  Stage, those who did not advance included: the parts do not change with who
  advanced.
- Each part is rounded to a thousandth, half up, and then added. By 40 and 60
  percent and `max`, 150 of at most 200 and 10 of at most 10 are 30 + 60 = 90.
- Without a score in a Stage an Entrant gets 0 from it; the preview warns
  (`missing_stage_scores`). Without any score it is not in the result.
- Equal sums rank by the place in the last Stage, so a tiebreak there decides;
  who is equal there too shares the rank.
- The whole rule is written each time. `reason` is required once the
  Competition runs or is closed, or a Stage has a live row or a judge's score
  that counts. The Stages' own tables do not change.

The preview and a published version have `composite`: the rule and the Stages
with their names and weights of that moment; it is absent under `last_stage`.
Each row's `stages` has the place, the score and the part from each Stage. Its
`rawScore` is the sum and it has no `items`. Awards, their certificates, the
notice to the competitors and the Series count the row's place and score, as
for any other result; who did not reach the last Stage is in none of them.

**A published version does not change** with an advancement, one taken back, a
Stage added or removed, or another rule: the Competition has
`unpublishedChanges`, a preview from before is `409 result_changed`, and a new
version needs its reason. While nobody has advanced to the last Stage there is
no result to publish: the preview has no row and warns (`last_stage_empty`),
and a publication is `409 last_stage_empty`. So a Stage added after a
publication does not empty the published result.

### Who sees the table

Until the result is published an organizer decides who sees the table, with
the Stage's `visibility`:

| `visibility` | Before the publication |
|---|---|
| `hidden` | nobody but the organizers; the default |
| `live` | anyone, live |
| `frozen` | anyone, live until `freezeAt`; the table of that moment from then on |
| `participants` | the signed-in people who are in the Competition, live |

Anyone reads it at `GET /v1/public/competitions/{slug}/leaderboard`
([public-competitions.md](public-competitions.md)), a participant at
`GET /v1/competitions/{id}/me/leaderboard`
([mobile-competitions.md](mobile-competitions.md)). Both answer `404` while
`PUBLIC_COMPETITIONS` is off, and `public` below says `hidden` for `nobody`.
Whatever `visibility` is:

- there is a table only while the Competition is `running` or `closed`, not
  archived, and its Event is published. `publicResults` off closes it to
  everyone but the participants of a `participants` one;
- once closed it stays as it was at the closing until the result is published:
  what is typed in or corrected afterwards is not seen. Reopening makes it live
  again, those included. One closed by a release before this rule has no such
  moment and shows no table;
- once published it is the last published version, for everyone (with
  `publicResults` off, for the participants of a `participants` one);
- a submission typed in a little ahead of its time is in it from that time on;
- a name an organizer hid, or the Series hides, reads `Gizli yarışmacı`, a team
  member's too.

**A frozen table is computed, not kept**: the standings of the ledger as it was
at `freezeAt`. A row that was recorded later, or occurred later, is not in it,
the ones about an earlier submission included, typed in or imported with the
source's time; one that was revoked later, by itself or with its import, still
counts; an Entrant is in the status, and the Stage scored the way, of that
moment. Core decides the moment, by the time each row was written; no request
can name another. That is when the write got its turn: a score that waited
while the Competition was closed, or while an import ran, came after it.
Who is in a team and every name are today's: a name that is
hidden or erased leaves the frozen table too.

**Changing it**, `PATCH …/stages/{stageId}`, is for whoever may publish. Once
the Competition is `running` or `closed` it needs a `reason`
(`400 reason_required`); each change is a row of the **History** with the old
and the new value.

- `frozen` needs `freezeAt` (`stage_freeze_required`), within the Stage's
  dates; `freezeAt` with any other `visibility` is `stage_freeze_invalid`.
  Another `visibility` drops the moment.
- `freezeAt` may be a moment already past. Moving it back shows the table of
  that moment again: rows written since then disappear from it, but whoever saw
  them saw them, and a copy may live on in a cache
  ([public-competitions.md](public-competitions.md) "Cache").
- Moving a passed `freezeAt` forward, or choosing `live`, shows what the freeze
  hid. That is how a table is opened before the publication; there is no
  undoing it.

**The organizers' table is always the live one**, `GET …/leaderboard`:

- `public` is the table outside: `{state, audience, asOf, stageId?}`, `state` `hidden`,
  `live`, `frozen`, `ended` (closed, not published) or `published`, `audience`
  `nobody`, `participants` or `everyone`, `asOf` the last moment it shows,
  `stageId` the Stage it is of, hidden or not (absent with one Stage, and once
  published).
- `aheadOfPublic` is `true` when the rows may hold what not everyone sees: a
  record the public table has not, an Entrant without a score, a hidden name (a
  person's or a team member's, hidden in the Competition or in its Series).
  **Never put such a table on a screen others see**: project the public page
  instead. A client shows it with a clear mark.
- `false` says only that there is no such record, row or name. The attempts, the
  subtasks' points, the accepted minutes and the adjustments in the organizers'
  rows are for them alone all the same: do not project your own table, project
  the public page.
- `?asOf=` (RFC 3339) answers the table of that moment by the rule above; the
  public read ignores it. `aheadOfPublic` is then `true` but at the very moment
  of the freeze or of the closing, `public.asOf`: a score taken back before the
  table was open is in the earlier ones, and nobody else ever saw it.

### History

`GET /v1/competitions/{id}/history` is the Competition's lifecycle record:
who created, edited, moved, archived or copied it, when, and on what right.
Whoever reads the Competition reads it; an archived one is `404`, as on every
read. Scores are not in it: `GET …/entries` is their record, and
`GET …/adjustments` that of the penalties, bonuses and tiebreaks, with the ones
that lapsed.

`[{id, kind, at, actorId?, actorName, basis?, personName?, data}]`, latest first:

| `kind` | When | `data` |
|---|---|---|
| `created` | the Competition was created | `{}` |
| `copied_from` | it was copied, alone or with its Event (in place of `created`) | `competitionId`, `eventId`: the source |
| `updated` | `PATCH` changed something, of a Stage or an Item too | `fields`: the names of the changed fields. Of a Stage: `name`, `strategy`, `config`, `startsAt`, `endsAt`, `visibility`, `freezeAt`; of the rule of several Stages: `composite`, with the `reason` when it has one; of an Item: `items` (a new one), `items.key`, `items.name`, `items.config`, `items.position`, `items.archived`, `items.flags` and `items.hints` (never what they are); with `stageId`, `itemId`, the new `configVersion` (absent when it is scored the same) and the `reason` when it has one. `changes`: `[{field, from, to}]` for the ones that decide how the Stage is scored or who sees its table (`strategy`, `config`, `startsAt`, `endsAt`, `visibility`, `freezeAt`, `composite` with the Stages and their weights, `items.config`, `items.archived`, `items.position` where judges score), `null` for none; of the other fields only the name is kept, never the value |
| `stage_added`, `stage_archived` | a Stage was put after the others, or taken out | `stageId`, `stage`: its name; `reason` when it has one |
| `stage_advanced`, `advancement_revoked` | Entrants went on to the next Stage, or that was taken back | `advancementId`, `stageId` and `stage`: the Stage they went from, `entrants`: how many, `reason` |
| `submission_sent` | an organizer handed in for an Entrant ([competition-submissions.md](competition-submissions.md#for-an-entrant)) | `stageId`, `entrantId`, `version`; not what is in it |
| `submission_status` | an organizer decided on what an Entrant handed in | `stageId`, `entrantId`, `version`, `from`, `to`; the reason is with the submission |
| `submission_removed` | an organizer emptied a version an Entrant handed in ([competition-submissions.md](competition-submissions.md#removing-one)) | `stageId`, `entrantId`, `version`; not what was in it |
| `status` | the status changed | `from`, `to`; `reason` of a cancellation; `withEvent: true` when the Event's cancellation, or its undoing, changed it |
| `archived`, `restored` | | `{}` |
| `entrant_status` | an Entrant was withdrawn, disqualified or reinstated | `entrantId`, `from`, `to`, `reason` |
| `published` | a version of the result was published | `version`; `reason` when it has one |
| `member_joined`, `member_left` | a Ticket was put into a team, or taken out of it, after an organizer made the team; for one a competitor opened, its first member too | `entrantId`, `ticketId`; `reason` when it has one |
| `entrant_renamed` | a team got another name | `entrantId`; `reason` when it has one |
| `name_hidden` | an Entrant's name was hidden in the published results | `entrantId`, `reason`; `ticketId` when it is one member's of a team |
| `award_created`, `award_updated`, `award_deleted`, `award_archived`, `award_restored` | an Award was | `awardId`, `award`: its title after the change, a deleted one's last; `fields` of `award_updated` |
| `award_given`, `award_taken` | a manual Award was given to an Entrant, or taken back | `awardId`, `award`, `entrantId` |
| `series_attached`, `series_detached` | the Competition was put into a Series, or taken out of it; moving it to another is both | `seriesId` |
| `results_imported`, `import_reverted` | results were imported from a file, or that import was taken back | `importId`, `stageId`, `rows`: how many ledger rows were written or taken back; `reason` of a revert |
| `emails_exported` | the leaderboard was downloaded with e-mail addresses | `rows`: how many addresses the file has |
| `staff_granted`, `staff_revoked` | somebody was made the Competition's staff, or taken back | `staffId`: the assignment |
| `judge_assigned`, `judge_revoked` | somebody was made a judge, or taken off ([competition-judging.md](competition-judging.md)) | `judgeId`: the assignment |
| `judge_scores_excluded`, `judge_scores_restored` | what a judge gave was left out of the scores, or taken back in | `judgeId`; `reason` when it has one |
| `judge_recused` | a judge does not judge an Entrant | `judgeId`, `entrantId` |
| `judge_rescored` | a judge changed what they had given an Entrant | `judgeId`, `stageId`, `entrantId`, `version`; not the points |

- One who competes in the Competition is given no `submission_…` row, as they
  read no other Entrant's submissions
  ([competition-submissions.md](competition-submissions.md#routes)), and of the
  `judge_…` ones only `judge_assigned` and `judge_revoked`
  ([competition-judging.md](competition-judging.md#the-table)).
- `actorName` is the person's name now, `Silinmiş kullanıcı` (without
  `actorId`) once their account is being deleted or erased. `basis` is as in
  the ledger; a change that came with the Event's has none, since its right
  was the Event's.
- `basis` is `judge` for what a judge did as one, and `entrant` for what a
  competitor did about their own team
  ([competition-team-signup.md](competition-team-signup.md#the-record)).
- `personName` is who was assigned or taken back, named as `actorName` is;
  absent once the assignment is gone (their account was erased, or 90 days
  passed after the Event).
- The row is written in the transaction of the change: a change whose row
  cannot be written does not happen. What changes nothing (a `PATCH` with the
  same values, archiving twice) leaves no row.
- The record starts with the release that added it; earlier changes are not
  in it.
- Code that changes a Competition calls `audit.Record` (`internal/competition/audit`) in its transaction. A
  client shows a kind it does not know without its detail.

### Penalties, bonuses and ties

`POST …/adjustments` writes an organizer's correction with its reason. Like a
score it is a ledger row (only revoked, never edited), it keeps its writer's
`basis`, it is written while the Competition is not cancelled, and nobody
writes one for an Entrant they are in (`403 own_entrant`). An Entrant that is
withdrawn or disqualified takes none (`409 entrant_status`): core reads its
status again in the write's transaction, so a penalty never lands after a
withdrawal did.

An `Idempotency-Key` header (at most 128 characters, longer is
`400 request_key_too_long`) makes a repeated request safe: a second request
of the same person in the Competition with the same key writes nothing and
gets the first one's row, `201`, as it is now. The authority is checked
before that, the state of the Competition and the Entrant after it, so a
retry whose first answer was lost still finds its row. The same key for
another adjustment is `409 idempotency_conflict`, and so is a repeated
tiebreak whose `aheadOf` is not its row's. Send a new key for each
adjustment the organizer means to write; core stores only its digest.

| `kind` | `points` | Effect |
|---|---|---|
| `penalty` | above zero | taken off the score |
| `bonus` | above zero | added to the score |
| `hint` | above zero | taken off the score: what a hint the Entrant opened cost; not while its task is archived. Core writes it, nobody else ([competition-flags.md](competition-flags.md#hints)) |
| `tiebreak` | none | the Entrant ranks ahead of everyone it shares its rank with, until somebody else reaches the tie; the score does not change |

- A penalty or bonus is not a score: an Entrant without a score stays
  unranked, and its adjustments count once it has one. Correcting the score
  (`POST …/scores`) leaves them in place, on top of the new score.
- A tiebreak is a decision made outside the contest, such as a sudden death
  round. Core fills `aheadOf` with the Entrants that share the rank at that
  moment; when nobody does it is `409 not_tied`. For three tied Entrants the
  winner is written first, then the second.
- A tiebreak may send the `aheadOf` its organizer saw, in any order. When
  others are tied by then, the decision is not written: `409 tie_changed`,
  with the present list in `aheadOf`. Without it the decision covers whoever
  is tied at that moment. On a penalty or bonus it is `competition_invalid`
  (`ahead_of_not_tiebreak`).
- A decision is about the Entrants of its tie: its own and those in `aheadOf`.
  When one of them leaves the tie (another score, a withdrawal), what was
  decided between the others holds.
- When somebody else reaches the tie, the decision lapses: with `B` decided
  over `A`, a `C` that ties with them later shares the rank with both, 1, 1, 1,
  until it is decided again. So do all decisions of that tie. The row stays as
  it is, with `lapsed: true` in `GET …/adjustments`, and the tied rows of the
  leaderboard have `tieReopened: true`: show there that the tie has to be
  decided again.
- `lapsed` is computed on every read, never stored. If the newcomer leaves
  before anything new is decided (its score was a mistake), the decision counts
  again. A tiebreak written meanwhile replaces it for good: the old one stays
  `lapsed` as long as its Entrants are tied, whoever leaves, unless the new one
  is revoked.
- A published result does not change when a decision it was made with lapses:
  `unpublishedChanges` turns `true`, and a new version says otherwise only when
  an organizer publishes it.
- Revoking a tiebreak that put the caller's own Entrant behind is
  `own_entrant` too.

The rank is decided in this order, the same for every strategy:

1. the score, the highest first;
2. the Stage's `tieChain` (in its `config`): `penalty_time`, `last_accepted`,
   `higher_item`, `fewer_submissions`, `external_rank`, `earlier_prediction`, `shared`. Each strategy takes only the rules it has a
   value for: `manual` takes `external_rank`, the place in the source a score
   was imported from (**Importing results**), and `shared`;
   `problems` takes `last_accepted` and `shared`, and under `icpc`
   `penalty_time`; `ctf` takes `last_accepted` and `shared`; `rubric` takes `higher_item`, the criteria in their list's
   order, and `shared`; `metric` takes `earlier_prediction`, the counting
   prediction sent first, and `shared`;
3. the tiebreaks;
4. what is still equal shares the rank: 1, 1, 3.

`PATCH …/stages/{stageId}` sets it. Other `400` codes: `missing_field` (`entrantId` or `kind`),
`invalid_points`, `unknown_entrant`, `unknown_stage`, `reason_required`, and
`competition_invalid` with `adjustment_kind_invalid`,
`adjustment_points_invalid`, `tiebreak_points` or `ahead_of_not_tiebreak`.

### Awards

An Award is a title an Entrant gets with the published result. A
Competition's list has two kinds:

| `kind` | Who gets it |
|---|---|
| `rank_range` | every place from `rankFrom` to `rankTo` (both included, 1 to 10000; `rankTo` is `rankFrom` when a new one leaves it out). Entrants who share a place all get its Award: with two firsts both are "Birincilik", and second place's goes to nobody |
| `manual` | the Entrants it is given to (`recipients`), one or several; `rankFrom` and `rankTo` are `null` |

- An Entrant gets every Award it falls under, in the list's order, so ranges
  may overlap. A team's Award is the team's, as its score is.
- `title` is 1–200 characters, `position` the place in the list from 1 on: a
  write that gives it moves the Award there and the others make room. The
  `kind` does not change. A Competition has at most 100, archived ones
  included.
- They are written in every status that takes a score, after the publication
  too. A published version keeps the Awards it gave with their titles of that
  moment; a change shows in `unpublishedChanges` and is published as a new
  version.
- An Award a published version names (`published`) is not deleted
  (`409 award_published`) but archived: it counts in no version to come and
  stays in the old ones. An archived one is only restored, or deleted if it
  was never published: any other write answers `404 award_not_found`.
- Only an active Entrant is given one (`400 unknown_entrant`), and nobody
  gives or takes one for an Entrant they are in (`403 own_entrant`). Giving
  twice, or taking what was not given, changes nothing.
- A manual Award counts only on an Entrant in the result: without a score
  there is no row to carry it.
- Awards are not copied with the Competition.
- A published version's Awards may be issued as certificates
  ([award-certificates.md](award-certificates.md)).

The Event's `prizeInfo` text is another thing and stays as it is.

### Result publication

A published result is a snapshot: the places, scores, awards and names of the
moment.
Nothing later changes it; a correction is a new version with its reason, and
the old ones stay readable.

`GET …/results/preview` answers what publishing now would write:
`{competitionId, stageId, strategy, basedOn, version, nothingToPublish, rows,
warnings}`. It works in every status. The rows are the active Entrants with a
score, in the leaderboard's order (the same computation, with penalties,
bonuses and tiebreaks). Warnings stop nothing but `last_stage_empty`, nobody
in the last of several Stages, which names nobody. `unscored_entrants` are active
Entrants left out for want of a score, `shared_ranks` those that share a
rank, `team_too_small` and `team_too_large` the teams of the result with fewer
members than `teamMin` or more than `teamMax`, `missing_stage_scores` those
without a score in one Stage of a composite result (**Several Stages**),
`partially_judged` those whose judges are not complete
([competition-judging.md](competition-judging.md#the-table)),
`predictions_waiting` those with a file of predictions that is not scored yet
([competition-predictions.md](competition-predictions.md)); each
names its `entrantIds`. The others come only with an Award
(**Awards**) and a ranked Entrant:

| `code` | `entrantIds` |
|---|---|
| `ranks_without_award` | the Entrants on a place no range covers, before the last one a range does |
| `awards_without_entrant` | none; `awardIds` are the Awards nobody in the result gets |
| `recipients_not_in_result` | the Entrants given a manual Award who are not in the result |
| `organizer_awards` | the Entrants with an Award and a member who ran the Competition: who added an Entrant, scored, adjusted or changed anything in it, its staff, or a Co-organizer person of its Event; not a competitor who only opened, joined or left their own team ([competition-team-signup.md](competition-team-signup.md#the-record)). They may win; the organizer sees it before publishing |

`basedOn` is a digest of what the result comes from: the Stage, every score
and adjustment (tiebreaks too) and whether it is live, what the judges gave, every Entrant, its
status and who is in a team, the Awards and who they are given to, and the last published version.
`POST …/results` sends it back, and core computes it again in the transaction
that writes, holding the Competition's row. So an organizer publishes what they saw or nothing, and of
two publications at once one is written. In this order:

| Answer | When |
|---|---|
| `409 competition_status` | the Competition is not `running` or `closed`, or is archived |
| `409 result_changed` | `basedOn` is not the present one: show the new preview |
| `409 last_stage_empty` | nobody advanced to the last of several Stages (`nothingToPublish` in the preview too) |
| `409 nothing_to_publish` | the places, scores, awards and names are the last version's, or a first version would have no row (`nothingToPublish` in the preview) |
| `400 reason_required` | a second or later version without `reason` (at most 1000 characters; optional in the first) |

- Publishing a `running` Competition closes it in the same transaction, with
  a `status` row of its own in the history.
- What counts as a change is a place, a score, an award, a name, who is in a
  team, a penalty time or what an Entrant did on a question (`items`). So a corrected name
  is published as a new version. An erased or hidden name is no change, and
  neither are a penalty and a bonus that cancel out. `basedOn` does not cover
  names: a version takes them as they are when it is written.
- `reason` is kept with the version and never edited, account erasure
  included. **Nobody's name is written in it.** Only the organizers' routes
  answer it, never a public one.
- A later version may be empty: it takes back a result whose Entrants are all
  out.
- A version keeps who published it and on what `basis`, as the ledger does.
  Each row has `rank`, `score`, `rawScore`, `adjustments`, `items`,
  `penaltyTime`, `penaltySeconds`, `displayName`, `nameState` and `awards`
  (`[{id, title}]`, empty without one); a team's also `teamName` and `members`, each with
  `ticketId`, `displayName` and `nameState` of their own.

A name goes from every version at once and for good, and with it which
questions the Entrant solved from the public page; the place and score stay:

| `nameState` | `displayName` | When |
|---|---|---|
| `shown` | the name at the publication | |
| `erased` | `Silinmiş kullanıcı` | the person's account was erased, or its deletion was asked for ([account-lifecycle.md](account-lifecycle.md)), or the guest's identity was (`competition_result_names`, [retention-sweep.md](retention-sweep.md)) |
| `hidden` | `Gizli yarışmacı` | an organizer took it off on the person's objection: `POST …/results/names/{entrantId}/hide` with a `reason` |

Only the organizers hide a name (as they archive), never a member through the
team setting. The mark is the Entrant's (`nameHidden` in `GET …/entrants`),
so it is set before a result is published too, and then no version ever shows
the name. It works on an archived or cancelled Competition and on one of an
archived Event as well. A second time is `204` and leaves no row in the
history. A person in a Series need not object every week: **Series**,
"A hidden name". Its `reason` stays in the history, account erasure included, and no
public route answers it: nobody's name is written in it either. A team's name is not a person's and is not
erased with a member's account; the member's own name in `members` is.

With a `ticketId` the route hides one member's name (`nameHidden` in the
team's `members`), in every version and in whatever team of the Competition
they are; the team's name stays. Without it the team's own name goes,
`teamName` too, and the members' stay.

### Telling the competitors

With `COMPETITION_RESULT_NOTIFICATION=on` the people in a published result are
told that it is out: `competition.result-published`, to a member in the inbox
and by e-mail, to a guest Ticket's guest by e-mail alone, at the Ticket's
address, linked to an account or not. Unset or `off`: nobody is told and
nothing is queued; any other value stops startup.

- **Once, for the first version.** A correction is not told, and neither is the
  first correction of a result published while the setting was off.
- **It does not say the result.** No place and no score, also on a phone's
  lock screen: the person reads theirs in the app
  ([mobile-competitions.md](mobile-competitions.md)). `CompetitionId`,
  `CompetitionName`, `EventId`, `EventName`, `OwnerTeam`, `Theme` and
  `EventBannerUrl` always go, and `ResultUrl`: the result's page on the club's
  site, `/yarisma/{slug}`, empty while the page is not there for everyone
  ([public-competitions.md](public-competitions.md#what-is-public)), as it is
  when the notice is sent.
- **Who is in it.** Each Entrant of the result, a team's members as the result
  has them, whoever's name is hidden too. An Entrant without a score is in no
  result and is not told.
- The publication queues one [`mail_outbox`](mail-outbox.md) row for each
  Entrant in its own transaction, due two minutes later; who is told is read
  when it is sent. Nobody is told of a Competition cancelled or archived by
  then, of one whose Event is not published or is archived, or of an Entrant
  that is out by then (withdrawn, or not in a correction). A person whose
  account is being erased or is erased is told nothing.
- Its push follows the person's `event:updates` choice
  ([communication-preferences.md](communication-preferences.md#event-notifications)).

To turn it on, SkyNotify has the type first: without it a notice is tried for
24 hours, then given up. To go back to a core without it, turn it off and wait
until `mail_outbox` holds no waiting row of the kind: the migration's down
(`20261224910000_competition_result_notices`) refuses while one waits.

## Series

A Series is a standing table over the published results of one team's
Competitions, such as AGC's weekly event over a term. A **round** is one
Competition of it. Nothing of the table is stored: it is computed when it is
read, so a new version of a result changes the total at once.

| Route | Body | Answer |
|---|---|---|
| `GET /v1/series[?ownerTeam=&lifecycle=current\|inactive\|all]` | | `200` the Series the caller may read, by name; none is `[]` |
| `POST /v1/series` | `{ownerTeam, name, slug?, aggregation?, bestN?, rankPoints?, tieRule?, scorePresets?, public?}` | `201`; `409 slug_taken` |
| `GET /v1/series/{id}` | | `200`; an archived one is `404` |
| `PATCH /v1/series/{id}` | the same without `ownerTeam`, each optional | `200` |
| `PUT /v1/series/{id}/periods` | `{periods: [{name, slug?, startsOn, endsOn}], basedOn?}`, the whole list | `200` the Series. `basedOn` is the `updatedAt` of the Series the list was made from; changed since, it is `409 series_changed` and nothing is written. Without it nothing is checked |
| `POST /v1/series/{id}/archive`, `/restore` | | `204`, `200`; a Series is never deleted |
| `POST /v1/series/{id}/names/{entrantId}/hide`, `/show` | `{ticketId?}` | `204`; hides a person's name in the whole Series, or shows it again: **A hidden name** below |
| `GET /v1/series/{id}/history` | | `200` who changed its settings, as in **History**: `created`, `updated` (`fields`, `periods` among them), `archived`, `restored`; and `name_hidden`, `name_shown` (`entrantId`, and `ticketId` for a member of a team) |
| `POST /v1/series/{id}/competitions` | `{eventId, name?}` | `201` a new draft Competition of the Event, in the Series; its name is the Event's without one |
| `PUT /v1/competitions/{id}/series` | `{seriesId}` | `200` the Competition |
| `GET /v1/series/{id}/leaderboard[?period=\|season=]` | | `200` the table, below |

**Is it on the site.** `publicPage` of a Series is `{audience, reason}`:
`audience` is `everyone` when `GET /v1/public/series/{slug}` answers it, else
`nobody`, the words the leaderboard's `public` has; `reason` is `null` for
`everyone`. One rule decides both. For `nobody`, `reason` is the first of these
that holds:

| `reason` | Why |
|---|---|
| `archived` | the Series is archived |
| `not_public` | its `public` is off |
| `public_pages_off` | its `public` is on, but `PUBLIC_COMPETITIONS` is off |

So a Series that is not public says `not_public` with the pages off as well, and
`public_pages_off` means that nothing about the Series is in the way. Show the
Series' address only for `everyone`.

**Who.** The rule of **Who** above, on the Series' Owner team:

- its settings, periods and archive are the organizers' own (`can.manage`;
  `series.manage` in `GET /v1/users/me/capabilities`), as archiving a
  Competition is: never a member's through the Team's setting;
- opening a Competition in it, putting one in and taking one out needs the
  right to create Competitions both on the Event and on the Series
  (`can.attach`), which the Team's setting gives its members;
- hiding a person's name in it, and showing it again, is the organizers' own
  too (`can.hideNames`), as hiding a name in one result is: never a member's
  through the Team's setting, nor a Co-organizer's of one Event;
- reading it and its table is reading the Owner team's Competitions.

**Owner team.** Given once, it does not change. A Competition's Event is that
team's or one of its Sub-teams'; another's, or an Event of no team, is
`409 series_owner_mismatch`. This is checked when the Competition is put in:
an Event whose Owner team changes later keeps its Competition in the Series.
A cancelled Competition's Series does not change (`409 competition_status`).
The right to take one out is asked on the Series it is in when it is written,
whoever moved it meanwhile. An archived Series keeps its Competitions, but
they do not show it: `seriesId` is `null` and `scorePresets` `[]` until it is
restored.
A copy of an Event or a Competition is in no Series.

### The table

| `aggregation` | A person's total |
|---|---|
| `sum` (default) | all their scores |
| `best_n` | their `bestN` (1–100) best scores |
| `rank_points` | the points of their places, `rankPoints` in the order of the places (at most 100); a place past the list gives 0 |
| `count_awards` | the awards they won, every one counting 1 |

Equal totals share the rank with `tieRule` `shared` (1, 1, 3; the default);
`more_rounds` puts who took part in more rounds first, and only then shares.

**Scores below 0.** A round nobody was in adds 0, so by `sum` and `best_n`
whoever stayed away would be ahead of who took part and got less. A Competition
whose result comes from the judges' `zscore`
([competition-judging.md](competition-judging.md#scoring)) or from predictions
scored by `rmse` or `mae`
([competition-predictions.md](competition-predictions.md)) is therefore in no
Series that adds scores up (`competition_invalid`, `series_needs_rank_points`):
take `rank_points`. Its result comes from it when the last Stage alone decides
and is scored so, or when a weighted sum takes such a Stage's scores as they are
(`none`). It is checked when the Competition is put in, when its Stages or its
`composite` change, and when the Series' `aggregation` changes. Archived
Competitions and those cancelled with their Event count then, since they may
come back; one cancelled on its own does not. How the Stages are scored now is
what is checked: a version published by `zscore` before a change counts as it is
until the next one is published. A Series that already has such a Competition is
read as before, and everything else about the two can still change. A score
below 0 that an organizer types in, or a penalty makes, is taken as it is.

**What counts:** the last published version of each Competition in the Series
that is not archived nor cancelled, whose Event is published and not
archived. Unpublished corrections do not. A Competition with `publicResults`
off counts here, in the organizers' table; its round says so. The public
table leaves it out ([public-competitions.md](public-competitions.md)
"Series").

**Who is who:** a registered Ticket's owner, or a guest by the Ticket's
e-mail, case and blanks around it aside. The e-mail is only compared: it is
stored nowhere else and is in no answer, log or error. A name taken off
one result alone, or gone with its account, matches nobody, so each
such round is a row of its own; a name hidden in the Series keeps its person
in one row. The name shown is the one of the latest round that shows it; two
Tickets of one person in a round count by the better place.

**Teams** have no such identity: a team of one round is nobody of another, so
a team Competition in a Series gives a row per team and round, whatever the
teams are called. Each row's `kind` is `individual` or `team`, as on the
leaderboard; a `team`'s name cannot be hidden in the Series.

**Periods** are ranges of days, both ends in, that do not overlap (at most
100). A round is in the period its Event starts in, by the day in Istanbul;
one without a start date is in none. `?period=` is a period's `slug`
(`404 period_not_found`), `?season=` the id of the Event's Season; both is
`400`. With neither it is the current period, or the last one that ended;
all the rounds while no period has begun. `outsidePeriods` counts the
Series' rounds that are in none of its periods, whichever table is asked for,
so that a week between two periods does not go missing unseen; 0 without
periods. A period without a `slug` gets one of its name, with `-2`, `-3`, …
when another period has it.

The table's answer: `{seriesId, period, seasonId, aggregation, tieRule, rows: [{rank,
entrantId, displayName, nameState, nameHiddenInSeries, total, rounds}], competitions: [{competitionId,
eventId, name, startsAt, seasonId, version, publishedAt, publicResults}], outsidePeriods}`,
the rounds that count, the earliest first.

### A hidden name

A person who objects asks once, not for every round. `POST
/v1/series/{id}/names/{entrantId}/hide`, with any Entrant of theirs in a
Competition of the Series (`entrantId` of a table row is their latest), hides
the name in the public results and the public table of the Series: in the
versions already published and in every one to come, on their own or in a team.
`/show` takes it back. A member of a team is named by their Ticket, the team's
`entrantId` with a body of `{"ticketId": …}`: one who is in the team, or was in
a published version of it. Anywhere else the body may be left out.

- The person is who the table says they are (**Who is who**), and stays one
  row with their own total. Two hidden people are two rows.
- The public pages show `Gizli yarışmacı`. The organizers go on seeing the
  name, with `nameHiddenInSeries: true` beside it, in the table, the results,
  the preview and `GET …/entrants`; `nameState` stays `shown`. A team's member
  has it on their own row of `members`, on the leaderboard too, and the team
  never: its name and the other members stay.
- It is apart from hiding a name in one result (**Result publication**): that
  one deletes the published name for good, and showing the name in the Series
  does not bring it back there. With both, the person is still one row.
- No reason is asked for or kept. The Series' history has who hid or showed
  the name, when, the `entrantId` and a team member's `ticketId`; hiding it
  again is another row only when a Ticket of theirs was not marked yet.
- It works on an archived Series, and with an Entrant of an archived or
  cancelled Competition. A team without a `ticketId`, or a Ticket with neither
  an account nor an e-mail, is `400 competition_invalid` (`entrant_person_unknown`): nobody can
  be found in the other rounds by it. Hide that name in its own result.
- The mark is on the person's Tickets in the Series' Competitions
  (`competition_series_hidden_tickets`); their account or e-mail is not stored
  for it. It holds for their other Tickets by who those are of, so a guest's
  Ticket linked to an account joins the two. A publication marks the Tickets it
  hides too, so the name stays hidden when an older guest Ticket loses its
  identity ([retention-sweep.md](retention-sweep.md)). The rows name nobody, so
  no retention rule takes them.
- A Competition that leaves the Series keeps its marks, team members' too: the
  name stays hidden there. In another Series it hides the same person there as
  well, until that Series shows the name.
- Those that stay keep the name hidden too: as a Competition leaves, the places
  its marks hide in the others are marked there, a guest's Ticket linked to the
  account after the name was hidden among them. Neither history has a row for
  these marks, as for a publication's; `/show` takes them off with the others.
- Once no marked Ticket of the person is left in the Series, the rounds that
  come later show the name again: hide it there once more.
- Account erasure leaves the mark on a Ticket that names nobody; the results
  say `Silinmiş kullanıcı`.

## Storage

Migration `20261012140000_competitions` adds `competitions`,
`competition_stages`, `competition_entrants`, `competition_entrant_members`,
`competition_submissions` and `competition_adjustments`. The database keeps the rules on its own:

- a Ticket is in one Entrant of a Competition, and is a Ticket of its Event;
- one live score per Entrant and Stage, typed in or imported;
- ledger rows are never deleted or edited; a row is revoked once, with a
  reason; purging an account only clears the actor columns;
- a Competition stays with its Event (`event_id` cannot change);
- actor columns follow the account lifecycle guard (no new link to an account
  being deleted), and account anonymization clears them: the ledger keeps
  every score, revocation and reason without who wrote or revoked it
  ([account-lifecycle.md](account-lifecycle.md)).

The tables are new and nothing else reads them, so the release is backward
compatible. The down migration refuses while a Competition exists.

Migration `20261031120000_competition_actor_basis` adds
`competition_submissions.actor_basis` and `revoked_basis` (one of
`privileged`, `leader`, `member_setting`, `staff`; `NULL` on older rows) and
lets the append-only rule write `revoked_basis` with the revocation, once.
Its down migration takes them off and puts the rule back.

Migration `20261223100000_competition_audit` adds `competition_audit_events`
(**History**). Its rows are only added; erasing the actor's account clears
`actor_id`, the row and its `actor_basis` stay. They are kept as long as the
Competition. The down migration refuses while a row exists.

Migration `20261223110000_competition_adjustment_writes` adds the same two
columns to `competition_adjustments`, and `ahead_of`, whom a tiebreak decides
over. Nothing wrote the table before. The down migration refuses while an
adjustment exists.

Migration `20261223120000_competition_entrant_status` adds
`status_changed_by`, `status_changed_at` and `status_basis` to
`competition_entrants`, and `restores_id` and `restore_reason` to
`competition_submissions`; all `NULL` on older rows. Its constraints come
`NOT VALID`; `20261223121000_competition_entrant_status_validate` validates
them. The down migration refuses while one of the columns holds something.

Migration `20261223140000_competition_adjustment_requests` adds
`competition_adjustments.request_hash`, the digest of an `Idempotency-Key`
(`NULL` without one), unique per Competition and author. The down migration
refuses while a row has one.

Migration `20261223190000_competition_score_requests` adds the same column to
`competition_submissions`, for the bulk score write, unique per Competition,
author and Entrant. The down migration refuses while a row has one.

Migration `20261223210000_competition_results` adds `competition_results`,
`competition_result_rows` (**Result publication**),
`competitions.public_results` and `competition_entrants.name_hidden`. The database refuses every change to a version
but forgetting its publisher, and every change to a row but losing its name,
once. The down migration refuses while a result or a hidden name exists.

Migration `20261223230000_competition_slug` adds `competitions.slug`, unique.
A trigger makes it for a row written without one, so a copied Competition gets
its own; the rows already there get theirs in the migration. The down
migration refuses while a result is published: its address would be lost.

Migration `20261224000000_competition_series` adds `competition_series`,
`competition_series_periods` and `competitions.series_id`; an audit row is
now a Competition's or a Series' (`competition_audit_events.series_id`). Core
keeps periods apart; the database keeps their slugs and order. Its constraints
on the older tables come `NOT VALID`;
`20261224000100_competition_series_validate` validates them. The down
migration refuses while a Series exists.

Migration `20261224100000_competition_teams` adds `competitions.team_min` and
`team_max`, the rule and the uniqueness of a team's name,
`competition_result_members` (a team's members in a version, which only lose
a name, once) and `competition_hidden_members`.
`competition_entrant_members` holds who is in an Entrant now. Its constraints
on the older tables come `NOT VALID`;
`20261224100100_competition_teams_validate` validates them. The down
migration refuses while a team, one of its changes or a hidden member's name
exists.

Migration `20261224200000_competition_awards` adds `competition_awards`,
`competition_award_recipients` and `competition_result_rows.awards` (`[]` on
older rows, and on those the release before writes), which no write changes
later, and the Awards' kinds to the lifecycle record. Its checks on the older
tables come `NOT VALID`; `20261224200100_competition_awards_validate`
validates them. The down migration refuses while an Award, a published row's
or an Award's row in the lifecycle record exists.

Migration `20261224400000_competition_items` adds `competition_items` and
`competition_submissions.item_id` and `verdict` (**Questions and verdicts**),
`NULL` on every older row. A verdict's Item is one of the row's own Stage, a
`manual` row has a value or a verdict, and the one live manual score per
Entrant and Stage no longer covers verdicts. Its constraints on the ledger
come `NOT VALID`; `20261224400100_competition_items_validate` validates them.
The down migration refuses while an Item exists.

Migration `20261224400200_competition_verdict_subtasks` adds
`competition_submissions.subtasks` (**The IOI rules**), what a `rejected`
verdict got from each subtask in thousandths of a point; `NULL` on every
other row and on the older ones.
`20261224400300_competition_verdict_subtasks_validate` validates its
constraint. The down migration refuses while a row has some.

Migration `20261224750000_competition_series_hidden_names` adds
`competition_entrants.name_hidden_in_series` (**A hidden name**) and the
history's kind `name_shown`; `20261224750100_competition_series_hidden_names_validate`
validates its constraint. The down migration refuses while a name is hidden in
a Series or the history says one was shown again.

Migration `20261224760000_competition_series_hidden_tickets` adds
`competition_series_hidden_tickets` and copies the marks into it;
`competition_entrants.name_hidden_in_series` is not read or written after it.
The down migration puts the marks back on the individual Entrants, and refuses
while a member of a team is hidden.

Migration `20261224790000_competition_visibility` adds
`competition_stages.visibility` and `freeze_at`, `competitions.closed_at` (when
it was closed last, taken from the lifecycle record for the ones that are) and
`competition_stage_past_settings`, how a Stage was scored before each change
(**Who sees the table**). A row of the last is written with the change, only for
a Stage that has a row in the ledger; it holds settings and questions, nobody's
name or account. The down migration refuses while a Stage's `visibility` is not
`hidden`, whatever its Competition's status, the archived ones included. Set
each to `hidden` first (`PATCH …/stages/{stageId}`); an archived Competition has
to be restored for that and can be archived again, and a cancelled one takes no
change, so its Stage is set in the database: `UPDATE competition_stages SET
visibility = 'hidden', freeze_at = NULL WHERE id = …`. While a deploy still runs
a release without the migration beside the new one, do not reopen and close a
Competition: that release does not write `closed_at`, so the table would be that
of an earlier closing, or none.

Migration `20261224500000_competition_staff` adds `competition_staff`
(**Staff**): one row an assignment, at most one live row a person and
Competition. Its person and actor columns follow the account lifecycle guard;
erasing an account deletes the person's own rows and clears the actor
columns of the others. The rows go 90 days after the Event
([retention-sweep.md](retention-sweep.md)). The down migration refuses while
an assignment exists, one taken back included.

Migration `20261224700000_certificate_awards` adds the Awards' certificates:
[award-certificates.md](award-certificates.md#migration-and-rollback).

Migration `20261224770000_competition_imports` adds `competition_imports`
(**Importing results**: the format, the file's SHA-256 and counts, never the
file or a name in it) and `competition_submissions.import_id` and
`external_rank`, both `NULL` on the rows there are. The ledger's append-only
rule covers the new table, and the index of the one live score covers imported
totals. Its constraints on the ledger come `NOT VALID`;
`20261224770100_competition_imports_validate` validates them. The down
migration refuses while an import exists.
`20261224770200_competition_import_kinds` adds the kinds of the lifecycle
record, and refuses down while it has a row of them.

Migration `20261225200000_competition_advancement` adds
`competition_advancements` and `competition_advancement_entrants` (**Several
Stages**: who advanced, by which rule, why, and once taken back by whom and
why), `competitions.composite`, `competition_stages.weight` and `archived_at`,
and `competition_results.composite`; all `NULL` on the rows there are, which is
a Competition with one Stage as before. The rows of the two tables are never
deleted or edited, an advancement is taken back once, and a Stage has one live
advancement at most. The release before reads the first Stage alone, which is
never archived. `20261225200100_competition_advancement_validate` validates the
history's kinds. The down migration refuses while a Competition has or had a
second Stage.
