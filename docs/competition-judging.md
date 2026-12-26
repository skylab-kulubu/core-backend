# Competition judging

Judges score what Entrants handed in for a Stage
([competition-submissions.md](competition-submissions.md)). A judge is a person
an organizer assigns to one Competition, a club member or a guest of the club
with an account. Being a judge gives no other right to the Competition.

Not the score ledger. A row of the ledger (`competition_submissions`,
[competitions.md](competitions.md)) is what an organizer typed in or imported.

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
