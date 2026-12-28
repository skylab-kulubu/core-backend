# Competition predictions

A data contest: the Entrants get a test set without its answers, send a CSV file
of predictions, and core compares it with the organizers' answer key. Two scores
come out of one file. The public one is of a part of the rows and is what the
table shows while the contest runs; the private one is of the rest and makes the
result. So nobody wins by guessing at the table until it says yes.

Core compares two files and counts. Nothing a competitor wrote is ever run.

## Turning it on

`COMPETITION_METRIC` is `off` (default) or `on`; any other value stops startup,
and so does `on` without private Media (`MEDIA_PRIVATE_ENABLED`), which both
files are. Off, the routes below answer 404, nobody uploads the two purposes and
no Stage is given the strategy `metric`; one that has it keeps its table. Erasure
and retention run either way.

## Data

Migration `20261228210000_competition_predictions` adds two tables. The release
before neither reads nor writes them. The down migration refuses while a
prediction is there; a code rollback needs none. The release before has no
strategy `metric`: there the table and the result of a Stage that has it are an
error until this one is back.

| Table | What |
|---|---|
| `competition_metric_keys` | a Stage's answer key: its private Media (purpose `competition_answer_key`), the metric it was read for, its two column names, how many rows it has, and `split_seed`, 32 random bytes that decide which rows are public. The seed is as secret as the key |
| `competition_predictions` | a file one Entrant sent: its private Media (purpose `competition_prediction`), who sent it and when, its `state` (`queued`, `scored`, `failed`), both scores in thousandths, and whether the Entrant chose it for the result (`final_at`). `attempts` are the worker's tries, `outages` those that found the private storage down |

Not the score ledger (`competition_submissions`,
[competitions.md](competitions.md)): a prediction is no typed score, and the
standings read both. The person column follows the account lifecycle guard
([account-lifecycle.md](account-lifecycle.md)).

## The strategy

`metric`, with one preset, `kaggle`. The setting:

| Field | Default | What |
|---|---|---|
| `metric` | `accuracy` | `accuracy`, `f1_macro`, `rmse` or `mae` |
| `publicFraction` | 0.3 | the share of the rows the public score is of |
| `dailyLimit` | 5 | files an Entrant, a team together, sends in a day; at most 100 |
| `finalSelections` | 2 | how many predictions count for the result; at most 10 |
| `maxFileMib` | 10 | the largest file; at most 10 |
| `tieChain` | `earlier_prediction` | or `shared` |

- `accuracy` is the share of right labels and `f1_macro` the mean of every
  label's F1, over the labels the key's part or the file has there. Both are out
  of 100. Labels are compared as text, spaces around them aside.
- `rmse` and `mae` are errors, so their score is the error's negative: the
  higher score is the better one for every metric, and 0 is the best there is.
- Scores have three decimals, as every score of a Competition. Where the errors
  are small (prices as a fraction, say), multiply the answers in the key and in
  the test set by a power of ten first, or the ranks are made of ties.
- An error's best score is 0, and 0 is also what a Stage gives in a composite
  result to whoever has no score in it. So a weighted sum with such a Stage in it
  takes the normalization `minmax` alone (`normalization_required`): with `none`
  who sent nothing would be ahead of everybody who did, and `max` makes every
  error 0.

**While it runs** an Entrant is ranked by its best public score. **The result**
is the best private score among the predictions that count: the ones the Entrant
chose, and, when it chose fewer than `finalSelections`, its best public ones of
the rest. Penalties and bonuses are added to either. Of two equal scores the one
whose counting prediction was sent first is ahead. An Entrant without a scored
prediction is not in the table.

### Compared with Kaggle

The model is Kaggle's: two leaderboards from one key, a daily limit a team
shares, chosen submissions, and the best public ones for whoever does not
choose. Kaggle leaves the fraction, the daily limit and the number of chosen ones
to each contest; 30 %, 5 and 2 are our defaults. The earlier one of two equal
scores is ahead by default here; a contest may have them share the place
(`tieChain`). Kaggle ranks an error the lowest first and shows it as it is; here
it is negative, since every Stage's table is the highest first.

## The answer key

A CSV file in UTF-8 with a header of two columns, the row's id and its value, in
that order: at least 2 rows, at most 200 000 and 10 MiB. The columns are separated
by a comma and a number has a decimal point, `0.5`, in the predictions too: a
spreadsheet set to Turkish saves neither unless it is told to. The organizers upload it
as `competition_answer_key` and set it on the Stage. Core reads it at once and
refuses one it cannot score with (422 `metric_key_invalid`, with the reason and
the line).

- Nobody gets it back, the organizers neither: they see its columns, how many
  rows it has and how many of them are public.
- Core draws which rows are public, by a keyed hash of the row's id with the
  Stage's own seed. Nobody chooses them and no answer of core's names them.
  Another key for the Stage keeps the seed. With `rmse` and `mae` a competitor can
  still work out which rows are public, from the score of a file with a value of
  its own size far off on each row. It tells nothing of the private rows' answers.
- While a prediction is queued or scored the key stays (409 `predictions_exist`),
  and so do the metric, `publicFraction` and the strategy: the scores that were
  shown would not be those of what counts. The other settings still change, with a
  reason. Predictions that all failed keep nothing: a wrong key makes them fail,
  and it is replaced then. Whoever sent one sends it again.
- A key is read for one metric. After a change of the metric it is set again; the
  Stage takes no predictions until then (`ready` is false).

## Routes

All under `/v1/competitions/{id}/stages/{stageId}`, signed in, never cached.

| Route | Who | What |
|---|---|---|
| `GET metric-key` | whoever edits the Competition, staff included | what is known of the key, or `null` |
| `PUT metric-key` | the same, but not one of its Entrants (403 `competes_here`) | sets it: `{mediaId}`, the caller's own upload. In the history as `updated` with the field `metricKey` |
| `GET predictions/mine` | the Entrant's own people | what the Stage takes, how many files are left today, whether they may send and choose now and why not, and every prediction, the last one first |
| `POST predictions` | the Entrant's own people | sends a file: `{mediaId}`, the caller's own upload of `competition_prediction` |
| `PUT predictions/final` | the Entrant's own people | the predictions that count, all of them: `{predictionIds}` |
| `GET predictions?entrantId=` | an organizer | one Entrant's predictions with both scores |

An Entrant's own people are who they are for a submission
([competition-submissions.md](competition-submissions.md#routes)); everyone else
gets the same 404 as for a Competition that does not exist.

## Sending

- **When.** While the Competition is `open` or `running`, between the Stage's
  dates, and until a result is published. The time is the database's, read as the
  row is written.
- **What.** A CSV file with the key's header and every row of the key once, in any
  order. It is queued and scored within seconds. One that cannot be scored is
  `failed`, with why (`unreadable`, `columns`, `row_count`, `row_twice`,
  `row_unknown`, `value`) and the line; nothing of the key is in the answer.
- **How often.** `dailyLimit` files in a day of Istanbul. A failed file is not one
  of them, but 20 failed ones end the day too.
- **Again.** The same `mediaId` is the prediction it already is (200).
- **The choice** changes as often as the Entrant likes within the same time. A
  queued prediction can be chosen; a failed one cannot, and is taken out when it
  fails.

One worker in each instance of core scores the files in the order they came, a
minute at most for each. While the private storage, or the keys of it, cannot be
reached a file stays queued, however long that is: it is tried again after half a
minute, then at growing intervals of at most five minutes, and holds up no other.
When core fails with the file itself (its object is gone, say) it is tried 6 times
and is then `failed` with `not_scored`: it was not one of the day's, the Entrant
sends it again.

## Who sees the private scores

The organizers, in the leaderboard (`score`, beside `publicScore`), the list of an
Entrant's predictions, the exports and the result's preview. Nobody else before a
result is published: `predictions/mine` leaves `privateScore` out, and the live
and the frozen table rank by the public scores. An organizer who competes gets
none of it until then (403 `competes_here`), as in a Stage judges score
([competition-judging.md](competition-judging.md#the-table)). With the first
published result an Entrant reads its own private scores too.

A publication ranks what is scored by then. The preview warns with
`predictions_waiting` while a file is queued, and a prediction that is scored or
chosen after the preview refuses the publication (`result_changed`).

## Copying

A copied Competition's Stage has the setting, not the key: another contest has
other answers.

## Account erasure

`anonymize_core` lets the person's files go and forgets who sent them; their
uploads are purged by `erase_profile_media`. The scores stay with the Entrant. A
file still queued is `failed` with `removed`. An answer key is the Club's and
stays, without its uploader.

## Retention

90 days after the Event the sweep takes the files and who sent them
([retention-sweep.md](retention-sweep.md), `competition_prediction_files`); the
scores stay. An Event with no date is counted and left. The answer key has no
period of its own: it stays with the Stage.
