# Competition tasks and flags

A small CTF: every task hides a flag, a piece of text the Entrant finds and
sends, and core says at once whether it is right. The tasks are the questions
(Items) of a Stage scored by the strategy `ctf`. Core keeps their flags and
hints and what they are worth, and scores them. The tasks themselves (their
text, files and servers) are wherever the organizers run them; a big CTF stays
on CTFd, and its result is imported
([competitions.md](competitions.md), "Importing results").

## Turning it on

Two settings:

- `COMPETITION_CTF` is `off` (default) or `on`; any other value stops startup.
- `COMPETITION_FLAG_KEY` is the key the flags are stored with: 32 random bytes,
  unpadded base64url. It is a secret and lives with the others. Without it core
  stays off whatever `COMPETITION_CTF` says, and logs why: no flag is ever kept
  in plain text. A value that is no such key stops startup while `on`.

Off, the routes below answer 404 and no Stage is given the strategy; one that
has it keeps its table. Retention runs either way.

## Scoring

The strategy `ctf` has two presets, `ctfd-static` and `ctfd-dynamic`, after the
CTFd our big contests run on. They differ only in what a task without a `value`
is worth: 100, or 500 dropping by 20 with every solve to 100.

A question's setting:

| Field | Default | What |
|---|---|---|
| `value` | the preset's | `{"type": "static", "points"}`, or `{"type": "dynamic", "initial", "minimum", "decay", "function"}` with `function` `linear` (default) or `logarithmic`. Whole points, 1–1 000 000; `decay` 1–10 000 |
| `maxAttempts` | 0 | how many wrong flags an Entrant may try on the task, at most 1000; 0 is any number |

The Stage's:

| Field | Default | What |
|---|---|---|
| `firstBloodBonus` | 0 | whole points for whoever solved a task first |
| `wrongPerMinute` | 10 | wrong flags an Entrant may try in the Stage within a minute, 1–60 |
| `tieChain` | `last_accepted` | or `shared` |

- A solved task gives every Entrant that solved it the same: its value after the
  last solve. With `n` active Entrants who solved it,
  - `linear` is `initial − decay × (n − 1)`,
  - `logarithmic` is `initial − (initial − minimum) × (n − 1)² / decay²`, rounded
    up to a whole point,

  and never under `minimum`. An Entrant that withdraws or is disqualified, and a
  solve that is revoked, count for no value any more.
- Of two equal scores the one that reached it first is ahead: the one whose last
  solve is the earlier.
- A solve is an accepted verdict in the ledger with `source` `native` and nobody's
  name. An organizer revokes and restores it like any other
  ([competitions.md](competitions.md), "Bringing a score back"), and can type
  verdicts in or import them beside it.
- What a hint cost is an adjustment of the kind `hint`, taken off the score. Only
  core writes one; an organizer may revoke it, which gives the points back.

### Compared with CTFd

The values are CTFd's own, golden tables from its formulas in the tests. Its
documentation has `n` where its code has `n − 1`: the first solve gives the whole
value, there and here. Differences:

- Core computes exactly. CTFd's floating point gives a point more in rare cases (a
  task of 2328 to 421 with a decay of 56 gives 422 after 57 solves there, 421
  here).
- The bonus for the first solve is ours.
- CTFd breaks a tie by the last change of the score, an opened hint included; here
  only a solve counts.
- CTFd keeps flags, and every wrong one that was sent, in plain text. Core keeps
  neither.

## The flags

A task has up to 10; one is enough to solve it. Without any it cannot be solved.
Spaces around a flag, and around what is tried, do not count; 500 characters at
most.

- `static`: the text itself. Stored as an HMAC-SHA256 digest.
- `regex`: a pattern all of what is tried has to match, in Go's syntax (RE2),
  which takes time in proportion to the text whatever the pattern. Stored
  encrypted (AES-256-GCM). One that matches the empty text is refused, and one
  that is longer than 1000 with its repetitions written out (`a{100}` is 100).
- `caseInsensitive` on either, with the same letters taken for each other: Unicode's
  simple case folding, no language's own. `i` and `I` are one letter; `İ` and `ı`
  are each only themselves, so a flag with either in it needs a second one, or a
  pattern with both.

Nobody gets a flag back, whoever set it: an organizer sees how many there are and
of which type. No flag, right or wrong, is in an answer, a log line or the
Competition's history, which has only that the flags of a question changed
(`items.flags`).

**Comparing.** What is tried is compared with every flag of the task, a digest in
constant time and without stopping at the right one, before anything is locked.
When an organizer replaces the flags meanwhile it is compared again.

**The key.** The digests, the encryption and the id kept beside each flag have
their own keys, derived from `COMPETITION_FLAG_KEY` (HKDF-SHA256), and each is
bound to its question: moved to another one it opens nothing. After the key
changed a task's flags have to be set again: the task is not `ready` until then,
and says so to the organizers and the Entrants. What was solved stays solved.

## Hints

Up to 10 for a task, each a text of up to 2000 characters with a cost in whole
points, 0 for a free one. An Entrant sees that there is one and what it costs, and
the text once it opened it.

- Opening takes the cost off the score, and is refused when the score is lower
  (409 `hint_cost_not_covered`), as on CTFd. A team pays once. It is the score as
  it is now, also while the table is hidden or frozen: the refusal then tells an
  Entrant something of its own score, and of nobody else's.
- What a hint of an archived question cost does not count, as its solves do not.
  It counts again when the question is brought back.
- No hint of a solved task opens (409 `already_solved`).
- One an Entrant opened stays as it is: a change or its removal is 409
  `hint_opened`. The others change at any time.

## Trying a flag

`POST …/items/{itemId}/attempts` with `{flag}` answers `{correct, attemptsLeft}`.
Each of these answers alone, without a word on whether the flag was right:

- **When.** While the Competition is `running` and between the Stage's dates, by
  the database's clock.
- **Solved.** A task is solved once for the Entrant (409 `already_solved`).
- **The task's limit.** After `maxAttempts` wrong ones it takes no more (409
  `flag_attempt_limit`). They stay used when the organizers correct a flag that was
  wrong: they raise the question's `maxAttempts` for it.
- **The rate.** `wrongPerMinute` wrong ones in the Stage within a minute, all of a
  team's together: 429 `flag_rate_limited` with how long to wait. One person's
  requests are limited too, 100 a minute, counted by each instance of core. No
  address is read or kept.

An attempt is kept as when, on which task and whether it was right: not the text,
and not who of a team it was.

## Routes

All under `/v1/competitions/{id}/stages/{stageId}`, signed in, never cached.

| Route | Who | What |
|---|---|---|
| `GET tasks` | whoever edits the Competition, staff included | every question: the types of its flags, whether it is `ready`, its hints with their text and how many opened them |
| `PUT items/{itemId}/flags` | the same | all of its flags: `{flags: [{type, flag, caseInsensitive?}]}` |
| `PUT items/{itemId}/hints` | the same | all of its hints in their order: `{hints: [{id?, cost?, text}]}`; one with its `id` stays, one without is new, one left out goes |
| `GET attempts?entrantId=` | the same | what one Entrant tried, and how many were wrong on each question |
| `GET tasks/mine` | the Entrant's own people | the tasks, what they give now, what they solved, the attempts they have left, their hints, and whether they may try a flag now and why not |
| `POST items/{itemId}/attempts` | the Entrant's own people | tries a flag |
| `POST items/{itemId}/hints/{hintId}/open` | the Entrant's own people | opens a hint, or answers with an open one |

The questions themselves are made, ordered and archived by the routes every Stage
with questions has ([competitions.md](competitions.md)).

An Entrant's own people are the person, or whoever is in the team now; everyone
else gets the same 404 as for a Competition that does not exist.

**What the Entrants see.** No task before the Stage begins. A task whose value
drops says by its value how many solved it, so `points` is `null` while the
Entrants may not see the table (`visibility` `hidden`, another Stage's is shown,
the Event is not published, or the public pages are off) and once a result is
published; a frozen table freezes it too. A fixed value is always there.

**An organizer who competes** in it reads neither the hints nor the attempts
before a result is published, nor after one while the Competition runs again, and
never sets a flag or a hint (403 `competes_here`).

## Data

Migration `20261228220000_competition_flags` adds five tables. The release before
neither reads nor writes them. The down migration refuses while a flag, a hint or
an attempt is there; a code rollback needs none. The release before has no
strategy `ctf`: there the table and the result of a Stage that has it are an error
until this one is back.

| Table | What |
|---|---|
| `competition_item_secrets` | a question's flags: the type, whether case counts, the id of the key, and the digest or the encrypted pattern |
| `competition_item_hints` | its hints: the text and the cost |
| `competition_hint_openings` | which Entrant opened which, when, and the adjustment it paid with |
| `competition_flag_attempts` | what an Entrant tried: the question, when, right or wrong |
| `competition_flag_counts` | how many wrong ones an Entrant tried on a question |

## Copying

A copied Competition's Stage has the setting and the questions, not their flags
and hints: whoever solved the old one knows them. While `COMPETITION_CTF` is off
the Stage is scored by hand in the copy.

## Account erasure

None of the tables names a person, and neither does a solve in the ledger. They
are the Entrant's, whose name goes as in every Competition
([competitions.md](competitions.md)).

## Retention

90 days after the Event the sweep deletes the attempts
([retention-sweep.md](retention-sweep.md), `competition_flag_attempts`); how many
were wrong stays, as do the solves. An Event with no date is counted and left.
Flags and hints name nobody and stay with their question.
