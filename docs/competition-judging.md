# Competition judging

Judges score what Entrants handed in for a Stage
([competition-submissions.md](competition-submissions.md)). A judge is a person
an organizer assigns to one Competition, a club member or a guest of the club
with an account. Being a judge gives no other right to the Competition.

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
| `GET /v1/competitions/{id}/judges` | | `200` `[{id, userId?, name, stageIds, assignedAt, assignedBy?, assignedByName, revokedAt?}]`: the judges, the longest assigned first, then the ones taken off whose scores count |
| `POST /v1/competitions/{id}/judges` | `{userId, stageIds?}` | `201` the judge; already one: `409 judge_assigned` |
| `DELETE /v1/competitions/{id}/judges/{judgeId}` | | `204`; `judgeId` is the assignment's `id` |
| `GET /v1/competitions/{id}/judge-candidates?q=` | | `200` `[{userId, name, email?, judge}]` |

Whoever assigns the Competition's staff assigns its judges
([competitions.md](competitions.md#staff)): a Leader, a Co-organizer person,
`competition:manage`; not staff, and not a member through the Team setting. The
panel reads the Competition's `can.assignJudges`, absent for whoever may not and
while judging is off. Whoever manages the Competition reads the list.

- A judge has an account in core (they signed in once) and need not be a Member.
  Without one, or while it is being deleted: `400 competition_invalid`,
  `judge_no_account`. Nobody is told that they were assigned.
- `stageIds` are the Stages they judge; without it, or empty, every Stage judges
  score, one added later too. To change it, take the judge off and assign them
  again: they are the same judge, with the scores and recusals they had.
- Whoever is in an Entrant may judge the others, never their own.
- A judge taken off scores no more and sees nothing. What they gave stays and
  counts.
- A cancelled Competition takes no judge, nor does one whose Event ended more
  than 30 days ago (`409 judging_ended`), when the staff's rights end too.
- Each assignment and each judge taken off is in the Competition's
  [history](competitions.md#history), by the assignment and not the person.

The search by a name is the staff's: enabled Members, at most 10, `email` the
school e-mail masked. A query with an `@` finds the person who has an account
with exactly that address, a Member or not, and nobody by a part of one. One
person may search 30 times a minute (`429 staff_search_rate_limited`).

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

A number is rounded to thousandths, a half up, as everywhere: a normalized
point, and the score once, from the exact averages. The averages of the table
are rounded for the reader, so they may add up to 0.001 more or less. By `zscore`
a score may be below 0.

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
outside it: such a point does not count. An Entrant no judge scored has no score.

Equal scores are told apart by `higher_item`, the default: who is ahead on the
first criterion of the list, between equal ones on the next, and so on. So the
most important criterion goes first, and another order is another rule of the
score: it asks for a reason once there are scores. `mlh-stack` has nothing to tell them apart
by; they share the rank until an organizer decides
([competitions.md](competitions.md)).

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
