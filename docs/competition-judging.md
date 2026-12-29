# Competition judging

Judges score what Entrants handed in for a Stage
([competition-submissions.md](competition-submissions.md)). A judge is a person
an organizer assigns to one Competition, a club member or a guest of the club
with an account. Being a judge gives no other right to the Competition.

On this page: [who judges](#judges), [what a judge does](#judging),
[how far they are](#progress), [how it becomes a score](#scoring) and
[who sees it](#the-table).

Not the score ledger. A row of the ledger (`competition_submissions`,
[competitions.md](competitions.md)) is what an organizer typed in or imported.

`COMPETITION_JUDGING` is `off` (the default) or `on`; any other value stops
startup, and so does `on` without `COMPETITION_SUBMISSIONS=on`, since judges
score what was handed in. It is a setting of its own because handing in is of
use without judges, and judging can be closed alone. While it is off the routes
below are `404`, `GET /v1/competition-strategies` leaves `rubric` out, and no
Stage is made one that judges score (`strategy_unknown`), nor by a copy, where
such a Stage is `manual`; one that already is keeps its scores and its table. Account erasure and retention run either way.

## Judges

| Request | Body | Answer |
|---|---|---|
| `GET /v1/competitions/{id}/judges` | | `200` `[{id, userId?, name, stageIds, assignedAt, assignedBy?, assignedByName, revokedAt?, scoresExcludedAt?}]`: the judges, the longest assigned first, then the ones taken off who gave a score |
| `POST /v1/competitions/{id}/judges` | `{userId, stageIds?}` | `201` the judge; already one: `409 judge_assigned` |
| `DELETE /v1/competitions/{id}/judges/{judgeId}` | | `204`; `judgeId` is the assignment's `id` |
| `PATCH /v1/competitions/{id}/judges/{judgeId}` | `{scoresExcluded, reason?}` | `204`; whether the scores of a judge who was taken off are left out |
| `GET /v1/competitions/{id}/judge-candidates?q=` | | `200` `[{userId, name, email?, judge}]` |

Whoever assigns the Competition's staff assigns its judges
([competitions.md](competitions.md#staff)): a Leader, a Co-organizer person,
`competition:manage`; not staff, and not a member through the Team setting. The
panel reads the Competition's `can.assignJudges`, absent for whoever may not and
while judging is off. Whoever manages the Competition reads the list; for one who
is in an active Entrant of it, neither the list nor the answer to assigning a
judge has `scoresExcludedAt`, as the history does not tell them either
([The table](#the-table)).

- A judge has an account in core (they signed in once) and need not be a Member.
  Without one, or while it is being deleted: `400 competition_invalid`,
  `judge_no_account`. Nobody is told that they were assigned.
- `stageIds` are the Stages they judge; without it, or empty, every Stage judges
  score, one added later too. To change it, take the judge off and assign them
  again: they are the same judge, with the scores and recusals they had.
- Whoever is in an Entrant may judge the others, never their own. Core knows
  that by the account the Entrant's Tickets belong to: a judge who is in a team
  with a guest's Ticket not linked to their account is not recognized, so the
  organizers see to that themselves.
- A judge taken off scores no more and sees nothing. What they gave stays and
  counts, unless an organizer leaves it out (`scoresExcluded`): then nobody's
  average or normalization has it, as if the judge had never scored. A judge who
  gave everybody 1 at random is taken off and left out. That needs a `reason`
  (`400 reason_required`, at most 1000 characters). It is in the history, which
  the organizers read; no judge is told, and the list of judges does not have it.
- What is left out is not deleted, and is taken back in the same way, without a
  reason. Both go until the first result is published (`409 result_published`). It is for a judge who
  was taken off (`409 judge_assigned`), and not done by an organizer who competes
  (`403 competes_here`). Assigned again, the judge is still left out, with what
  they give from then on, until an organizer takes them back in.
- A cancelled Competition takes no judge, nor does one whose Event ended more
  than 30 days ago (`409 judging_ended`), when the staff's rights end too.
- Each assignment, each judge taken off and each time their scores were left out
  or taken back in is in the Competition's [history](competitions.md#history), by
  the assignment and not the person.

The search by a name is the staff's: enabled Members, at most 10, `email` the
school e-mail masked. A query with an `@` finds the person who has an account
with exactly that address, a Member or not, and nobody by a part of one. One
person may search 30 times a minute (`429 staff_search_rate_limited`).

## Judging

A judge reads what to score and gives it, on routes of their own. Everybody
else, and a judge for what is not theirs to judge, gets the `404` of a submission
that does not exist. No answer is cached.

| Request | Body | Answer |
|---|---|---|
| `GET /v1/judging/queue` | | `200` the Competitions the caller judges now: `[{competition, event, stages: [{id, name, picks?, criteria, submissions}]}]` |
| `GET /v1/judging/submissions/{id}` | | `200` one submission of the queue: its links, files and `late`, what the Stage asks for, and what the caller gave it (`given`, or `null`) |
| `PUT /v1/judging/submissions/{id}/scores` | `{scores: [{itemId, points}], comment?}`, or `{pick, comment?}` | `200` what they gave, in place of what they gave before |
| `POST /v1/judging/submissions/{id}/recuse` | | `204` |
| `POST /v1/judging/submissions/{id}/files/{mediaId}/link` | | `201` a five-minute read link, once the scan found the file clean; recorded |

`id` is the version's, as the queue has it. The panel shows the menu by
`can["competition.judge"]` of `GET /v1/users/me/capabilities`: whether the caller
judges a Competition now. The key is absent while judging is off.

The queue of a Stage has the last version of every active Entrant in it, the
first sent first, but for

- the Entrant the judge is in themselves,
- an Entrant they recused themselves from,
- a version an organizer rejected, hid or disqualified, and one whose content is
  gone,
- the Stages they are not a judge of.

`scored` says whether the judge gave everything the Stage asks for now. It is
`false` again when the Entrant hands in another version, when a criterion is
added and when its scale leaves what they gave outside it.

- A judge scores every criterion at once, each within its scale, with at most
  three decimals (`400 competition_invalid`, `judge_scores_invalid`;
  `invalid_points`). Where the judges pick (`picks`), `pick` is a place from 1 to
  `picks`, or `null` for a submission they looked at and did not pick; a place
  goes to one submission (`409 pick_taken`), so to swap two, take one back first.
  The place of a submission that no longer counts (an organizer took it out, its
  Entrant left) is free; once it is given on, the first has none, also when an
  organizer takes the decision on it back. A submission whose content was removed
  left the queue and still counts, so its place stays taken.
- Until the first result is published a judge may change what they gave. The
  history says that they did, not what it was.
- A comment has at most 2000 characters. Until the first result is published
  only who wrote it reads it.
- No answer says what another judge gave, or who handed a submission in.
- Recusing needs no reason and is not taken back. It is about the Entrant: every
  version, in every Stage. What the judge gave it no longer counts.

A Competition is judged while it is `open`, `running` or `closed`
(`409 competition_status`), until its first result is published
(`409 result_published`) and at most until 30 days after its Event
(`409 judging_ended`). A version that is not the last any more, or was taken out,
is `409 submission_changed` to its judges.

An organizer who is a judge too has these routes as any judge.

## Progress

`GET /v1/competitions/{id}/stages/{stageId}/judging` is for whoever sees the
Stage's submissions as an organizer, staff included: not for one who competes
(`403 competes_here`). A Stage judges do not score is `404 stage_not_found`.

It answers the Stage with what it asks for, its judges and the submissions there
are to score, each with its state for every judge:

| `state` | |
|---|---|
| `scored` | the judge gave everything the Stage asks for now |
| `incomplete` | they scored it, and a criterion was added or rescaled since |
| `pending` | not yet |
| `recused` | they recused themselves from the Entrant |
| `own_entrant` | they are in the Entrant |

A judge who was taken off is there for what they scored, with `scoresExcludedAt`
when that is left out of the scores. Before the first result is published the
answer has no points. After it, `given` is what each judge gave, with the
comment, and the submissions are the ones that counted in any result published so
far and the ones that count now: one stays though it was taken out, emptied or
its Entrant left since, and an Entrant put back for a later result is there too,
also once they are out again. An Entrant counts at a moment when they are active
and in the Stage then; one who never was both at once is not there.

## Data

Migration `20261226300000_competition_judging` adds three tables. The release
before neither reads nor writes them. The down migration refuses while a
Competition has a judge; a code rollback needs none.

| Table | What |
|---|---|
| `competition_judges` | who judges a Competition, one row a person. `stage_ids` is the Stages they judge, empty for all of them. Taking a judge off fills `revoked_at`; assigning them again takes the same row up again, so their scores stay one judge's. `scores_excluded_at` is since when an organizer leaves what they gave out of the scores |
| `competition_judge_scores` | what a judge gave one version of a submission at one time: a criterion's points in thousandths, or the judge's pick, and a comment. A trigger lets a row be added, revoked once, or emptied of its comment, and nothing else. Changing a score revokes the row, without its comment, and adds another |
| `competition_judge_recusals` | a judge who does not judge an Entrant. Only added |

A score belongs to the version it was given to, not to the Entrant: an Entrant
who hands in again is judged again.

Migration `20261226310000_competition_judging_record` (validated by
`20261226310100`) lets the lifecycle record
([competitions.md](competitions.md#history)) keep `judge_assigned`,
`judge_revoked`, `judge_recused`, `judge_rescored`, `judge_scores_excluded` and
`judge_scores_restored`, and a change a judge made on their own right (`judge`).

The person and actor columns follow the account lifecycle guard
([account-lifecycle.md](account-lifecycle.md)).

## Scoring

A Stage the judges score has the strategy `rubric`. Its Items are the criteria,
on the same routes as a question
([competitions.md](competitions.md#questions-and-verdicts)). It takes no
verdict, typed score or import (`stage_takes_no_items`, `stage_not_manual`,
`import_format_stage`), and its `visibility` is `hidden`
(`stage_visibility_judged`): nobody but the organizers sees the judges' scores
before the result is published.

| Preset | A criterion | A judge gives |
|---|---|---|
| `devpost` | 1–5, all of one weight; takes no `config` | points for each |
| `weighted` | `weight` (default 1, above 0 and at most 1000) and `scale` (default `[1, 10]`, within 0–1000) | points for each |
| `mlh-stack` | none | the best `picks` (default 3) in order: the first gives as many points, the last 1 |

The score of an Entrant by criteria:

1. `normalization`, `none` by default, rescales each judge's points on each
   criterion by the points that judge gave there. `zscore` is how many standard
   deviations a point is from the judge's mean (all of the judge's points, not a
   sample). `minmax` puts the judge's lowest at 0 and highest at 1. A judge who
   gave everybody the same, or scored one Entrant, says nothing about who is
   better: that is the middle, 0 by `zscore` and 0.5 by `minmax`.
2. `aggregate` makes one of the judges' points on a criterion: `mean` (the
   default), `median` (the mean of the two in the middle for an even number) or
   `trimmed_mean`, the mean without one highest and one lowest from three judges
   on.
3. The score is the sum of weight × that, plus the Entrant's bonuses, minus its
   penalties. By `mlh-stack` it is the sum of the picks.

With a normalization an Entrant's score depends on the others the same judges
scored: when one leaves, or their submission is taken out, the scores of the rest
may change, and with them who is ahead. A judge gave ada 2, bob 4 and cem 10; by
`minmax` bob has (4 − 2) / (10 − 2) = 0.25. Without cem he has
(4 − 2) / (4 − 2) = 1. By `none` nobody's score changes.

A number is rounded to thousandths, a half up, as everywhere: a normalized
point, and the score once, from the exact averages. The averages of the table
are rounded for the reader, so they may add up to 0.001 more or less.

By `zscore` a score may be below 0, and 0 is what a Stage gives in a composite
result to whoever has no score in it. So a weighted sum with such a Stage in it
takes the normalization `minmax` alone (`normalization_required`): with `none`
whoever nobody judged would be ahead of everyone below the middle, and `max`
gives those 0 too. A Competition that already has one of the two is read as
before; how its Stages are scored cannot be changed until its rule is another
one.

A criterion of weight 1, scored 2, 4 and 6 by a strict judge and 8, 9 and 7 by a
generous one:

| | ada | bob | cem |
|---|---|---|---|
| `none` | (2 + 8) / 2 = 5 | (4 + 9) / 2 = 6.5 | (6 + 7) / 2 = 6.5 |
| `zscore` | (−1.225 + 0) / 2 = −0.612 | (0 + 1.225) / 2 = 0.613 | (1.225 − 1.225) / 2 = 0 |
| `minmax` | (0 + 0.5) / 2 = 0.25 | (0.5 + 1) / 2 = 0.75 | (1 + 0) / 2 = 0.5 |

An Entrant is partially judged when fewer than `minJudges` (default 1) judges
scored it, or when one of them did not score every criterion. The second happens
when a criterion is added, or its scale changed so that a point given before is
outside it: such a point does not count. An Entrant no judge scored has no score. By `mlh-stack` a pick past `picks`,
from when there were more, does not count either.

Equal scores are told apart by `higher_item`, the default: who is ahead on the
first criterion of the list, between equal ones on the next, and so on. So the
most important criterion goes first, and another order is another rule of the
score: it asks for a reason once there are scores. `mlh-stack` has nothing to tell them apart
by; they share the rank until an organizer decides
([competitions.md](competitions.md)).

## The table

The scores are the organizers', on the leaderboard, its file and the preview of
the result, as any Stage's. `items` are the criteria: `points` is the average
without the weight, `judges` how many judges' points are in it.

- Only the last version's scores count. A version the Entrant hands in starts
  without any, and the scores of the one before are out of the table; `asOf`
  still shows them. A version handed in after the first result was published (an
  organizer can still send one) is scored by nobody and changes nothing.
- What the judges gave a submission an organizer rejected, hid or disqualified
  does not count, and does again once it is accepted or `pending`. Only what was
  decided before the first result was published says so: a decision after it
  changes no score. `asOf` has it out from the first of the decisions since it was
  last in: rejected at 10.00 and hidden at 12.00, it does not count at 11.00.
- What the judges gave stays in the table when a judge is taken off, but for one
  whose scores are left out ([Judges](#judges)), and when an organizer empties the
  submission on its people's request.
- What a judge gave an Entrant they are in never counts, also when they joined
  it afterwards.
- `partiallyJudged` marks an Entrant whose judges are not complete, of any Stage
  in a result made of several. The preview lists them as `partially_judged`; it
  stops no publication.
- Nobody outside sees any of it before the publication, and after it the public
  result has the score and not the criteria. A published version does not change.

An organizer who competes would know there whom to beat. Until the first result is
published the Stage's table, its file, a result it is part of, an advancement
from it by rank or score and a decision on its ties are `403 competes_here` for
whoever is in an active Entrant, also while judging is off. Another organizer
previews and publishes the result. A Stage scored by hand is open to them as it
always was, but not at an `asOf` when judges scored it.

What is open to them says no order either. In `GET …/advancements` `entrantIds`
are by name and `outdated` is absent for an advancement from such a Stage, also
from one judges scored only when it was made, and `lapsed` is absent from its
adjustments in `GET …/adjustments`. So it is for an organizer who may not see the
table as a judge, below. An advancement from an archived Stage is taken for one
from a Stage judges scored; `lapsed` of an archived Stage's adjustments is
`false` for everyone.

The Competition's history gives whoever is in an active Entrant no row of what a
judge did about an Entrant (recused themselves, changed a score), nor of a
judge's scores left out or taken back in, also after the result. Who was made a
judge, and taken off, they read as in the list of judges, which does not tell
them of the scores left out either.

An organizer who judges the Stage would see there what the others gave. So while
something in their queue of the Stage is not scored, the same are
`403 judges_here` for them. They open once every submission is scored or its
Entrant recused from, and close again with a new submission or version. Changing
a score afterwards closes nothing; the history says it was changed. So no
publication waits for a judge: the organizer can take themselves off the judges,
or another one publishes. That way out is a way around it too, for one who may
assign judges: off the judges, read the table, on again and score. So is having
the Stage scored by hand, reading an earlier `asOf` and having it judged again.
Nothing stops either but the history, which has every step. And with `COMPETITION_JUDGING` off nobody
scores, so nothing is kept from them.

Sources: [Devpost, "Setting up judging"](https://help.devpost.com/article/131-setting-up-judging)
(every criterion 1–5), [MLH, "Judging
plan"](https://guide.mlh.com/general-information/judging-and-submissions/judging-plan)
(each judge picks three, for 3, 2 and 1 points, added up).

## Account erasure

`anonymize_core` takes a judge off and clears their name and every comment they
wrote. Their scores stay and count, without them. A score they gave an Entrant
they are in themselves is revoked: it never counted, and nothing would say it is
their own any more. Whoever assigned them, took them off or left their scores
out is forgotten too.

A comment on what a person handed in goes with it, whoever wrote it. It goes
whole, too, where a teammate's file keeps the version: nothing says which part of
it the comment is about. The points stay. The same when an organizer empties a
version ([competition-submissions.md](competition-submissions.md#removing-one)).

It holds the Competitions they judge while it runs, as whoever scores holds the
same row shared, so nothing of theirs lands afterwards.

## Retention

The sweep ([retention-sweep.md](retention-sweep.md),
`competition_judge_comments`, `competition_judge_people` and
`competition_judge_record`) empties the comments a year after the Event, with
what they are about, and clears the judges' names 90 days after it, as the
staff's, also from what they did themselves in the history. The scores stay as
long as the results they made, but for one a judge gave an Entrant they are in,
which is revoked with the name. An Event with no date is counted and left.
