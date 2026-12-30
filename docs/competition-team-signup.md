# Teams competitors make themselves

With `COMPETITION_TEAM_SIGNUP=on` a person with a Ticket of the Event opens a
team in a Competition, gives its code to the others, and they join. Off, only
organizers make teams ([competitions.md](competitions.md#teams)), as before.
Organizers still change every team, whoever opened it.

`COMPETITION_TEAM_SIGNUP` is `off` (default) or `on`; any other value stops
startup. Off, the routes below are not there: `404`, and `400 invalid_id` for
`my-teams`, which is then read as a Competition's id. Teams opened while it was
on stay, and an organizer goes on with them.

## Routes

All signed in, `Cache-Control: no-store`. Codes:
[problem-codes.md](problem-codes.md#competitions).

| Route | Who | What |
|---|---|---|
| `GET /v1/competitions/my-teams` | any person | the open Competitions that take teams, of the Events they hold an active Ticket of, and every one they are in a team of; with the team, its members' names and what they may do now (`canEnter`, `canLeave`, and why not) |
| `POST /v1/competitions/{id}/teams` `{teamName}` | who has the Ticket | `201`, a team with them alone in it |
| `POST /v1/competitions/{id}/teams/join` `{code}` | who has the Ticket | `200`, in the team the code opens. In it already: `200`, nothing changes |
| `POST /v1/competitions/{id}/teams/mine/leave` | a member who neither runs the Competition nor reads it as its organizers do | `200`, in no team |
| `POST /v1/competitions/{id}/teams/mine/invite` | the captain | `201 {code, expiresAt}`. The code before it opens nothing any more |
| `DELETE /v1/competitions/{id}/teams/mine/invite` | the captain | `204`, with or without a code |

Everything is about the caller: no route takes another person's or team's id.
Whoever has no active Ticket of the Event gets the `404` of a Competition that
does not exist, as for a draft and an archived one. A guest's Ticket has no
account, so an organizer puts a guest into a team. A service account is `403`.

## Rules

- **Only while the Competition is `open`.** Before and after it is
  `409 competition_status`, for leaving too. Once it runs an organizer still
  changes a team.
- **One place.** Who is in the Competition already, alone or in a team, opens
  and joins none (`409 ticket_taken`). Neither does one of its judges, nor one
  taken off whose scores still count (`409 judge_assigned`).
- **An organizer who competes stays.** Whoever may change the Competition, its
  staff included, or read it as its organizers do, as DK does, does not leave
  their team (`403 own_entrant`): out of it they would read what the others hand
  in and their private scores, which one who competes does not
  ([competition-submissions.md](competition-submissions.md),
  [competition-predictions.md](competition-predictions.md)). It is asked when
  they leave, so also of one who became an organizer after they came in. Another
  organizer takes them out.
- **What the token does not say, Keycloak does.** Elsewhere a token without an
  organizer's right is refused. Here it would make an organizer a competitor, so
  a token that gives no such right is not taken at its word: it may carry no
  Groups or roles, or be older than they are. Opening, joining and leaving then
  read from Keycloak what the person may do now. While it does not answer they
  are `503 directory_unavailable` with `Retry-After`, and nothing is written.
  `my-teams` is answered all the same, with `canLeave` false for that reason.
  Nobody waits for Keycloak longer than 2 seconds.
- **The name** follows the rules of an organizer's (`409 team_name_taken`).
- **The size.** A team with `teamMax` members takes nobody
  (`409 team_full`); without a limit it is 100. A member whose account was
  deleted does not count. `teamMin` stops nothing: a team
  below it is a warning in the result preview. An organizer still goes past
  both.
- **No code opens a score.** Nobody joins a team that has a score of any kind,
  a judge's, a prediction's and a penalty included, and not taken back
  (`409 team_scored`): an organizer puts them in. A prediction that waits to be
  scored counts, one that failed does not.
- **At most five** teams opened by one person in a Competition, the ones they
  left included (`409 team_limit`): a team is never deleted.
- **The last one out** withdraws the team. It keeps its name, and nobody comes
  back into it but by an organizer.
- **A team an organizer made** is theirs: its members do not leave it on their
  own (`409 team_by_organizer`), and it has no captain and no code.

## The captain

The captain is the member who has been in the team the longest and has an
account, so it is who opened it until they leave or their account goes. Then it
is the next one, without anybody choosing. The captain alone gives the code and
takes it back (`403 not_team_captain`); they rename nothing and take nobody out,
which an organizer does.

## The code

- Sixteen characters of Crockford's base 32, 80 random bits, as
  `7K2M-9QXT-4B8C-HJ5R`. Case, spaces and dashes do not count, and `O`, `I` and
  `L` are read as the digits they look like.
- It opens its team for seven days. It ends earlier when the captain asks for
  another or takes it back, and when anybody leaves the team or is taken out:
  whoever is out does not come back with the code they have.
- One team has one code, for everybody it is given to.
- Core keeps its SHA-256 digest alone (`competition_team_invites`) and answers
  the code once, when it is made. A lost one is replaced.
- A code that opens nothing is always the same `404 invite_not_found`: a wrong
  one, one that ended or was taken back, one of another Competition, one of a
  team that is out.
- One person asks each of the routes that change something ten times a minute
  (`429 team_signup_rate_limited`), counted per server instance by the account.
  No address of the caller's is read or kept.

## The record

Opening, joining and leaving are in the Competition's
[history](competitions.md#history) as `member_joined` and `member_left` with the
`basis` `entrant`: the person did it on nobody's right but their own. The last
one out adds `entrant_status`. In `GET …/entrants` a team one of its own people
opened has `openedByMember: true`.

None of it makes a person one of who ran the Competition: the preview's
`organizer_awards` counts neither those rows nor who opened their own team. What
an organizer does here is on their own `basis`, as `leader`, and counts: a team
they opened or joined is in that warning from the start. Who only reads the
Competition as an organizer runs nothing, and their `basis` is `entrant`.

## Data

Migration `20261228200000_competition_team_signup` adds
`competition_entrants.opened_by_member`, false on the teams there are,
`competition_team_invites` and the basis `entrant`;
`20261228200100_competition_team_signup_validate` validates the last. The
release before reads and writes none of it. The down migration refuses while a
competitor opened a team or is in the history.

**Account erasure** ([account-lifecycle.md](account-lifecycle.md)) clears the
person from the team's `created_by` and `status_changed_by` and from the
history, as it does an organizer. The team stays with its other members, and
the next one is its captain. A code names nobody.
