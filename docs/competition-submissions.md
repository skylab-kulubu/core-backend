# Competition submissions

An Entrant hands in what a Stage asks for: links, files, or both. A game jam's
build, a design contest's presentation, a data contest's notebook. The
organizers see every Entrant's and say what became of each.

Not the score ledger. A row of the ledger (`competition_submissions`,
[competitions.md](competitions.md)) is a score or a verdict; what is handed in
gives no score by itself. Judges may score it
([competition-judging.md](competition-judging.md)).

## Data

Migration `20261226100000_competition_stage_submissions` adds three tables. The
release before neither reads nor writes them. The down migration refuses while
something was handed in; a code rollback needs none.

| Table | What |
|---|---|
| `competition_submission_settings` | a Stage's settings, one row a Stage: when it opens (`opens_at`, optional) and closes (`closes_at`), whether it takes links and files, how many files, how big, of which types. A Stage without a row takes nothing |
| `competition_submission_versions` | one hand-in of one Entrant for one Stage. Handing in again adds a version; the last one counts and the earlier ones stay. `submitted_as` is `entrant` (one of its own people) or `organizer` (for them), `late` says it came after the close, `status` is `pending`, `accepted`, `rejected`, `hidden` or `disqualified` with its `status_reason` |
| `competition_submission_files` | a version's files, in order. Each is private Media of the purpose `competition_submission` ([media-lifecycle.md](media-lifecycle.md)): encrypted, scanned for malware, an image encoded again, no public address. The database writes its Media attachment (owner `competition_submission`, the version) |

The person and actor columns follow the account lifecycle guard
([account-lifecycle.md](account-lifecycle.md)).

## Turning it on

`COMPETITION_SUBMISSIONS` is `off` (default) or `on`; any other value stops
startup. Off, the routes below answer 404 and nobody uploads a
`competition_submission`. Erasure and retention run either way, so it can be
turned off again without leaving anything behind. Links need nothing else. Files
need private Media and the malware scanner, as every private purpose does.

## Routes

All under `/v1/competitions/{id}/stages/{stageId}`, signed in, never cached.

| Route | Who | What |
|---|---|---|
| `GET submission-settings` | whoever reads the Competition as an organizer | the settings, or `null` |
| `PUT submission-settings` | whoever edits the Competition, staff included, but not one of its Entrants (403 `competes_here`) | writes all of them; `basedOn` is the `updatedAt` they were made from (409 `stage_changed`). In the Competition's history as `updated`, with the old and new values |
| `GET submissions/mine` | the Entrant's own people | the settings, whether they may hand in now and why not, and every version, the last one first |
| `POST submissions` | the Entrant's own people; with `entrantId` an organizer | a new version of `links`, `files` or both; `basedOnVersion` is the last one read |
| `GET submissions` | an organizer | every Entrant's last version, the latest sent first; `?entrantId=` every version of one. Of an archived Competition or Event and of a Stage taken out too |
| `POST submissions/{submissionId}/status` | an organizer | the decision on an Entrant's last version; `basedOnStatus` is the status read |
| `DELETE submissions/{submissionId}/content` | who may archive the Competition | empties one version, for its people |
| `POST submissions/{submissionId}/files/{mediaId}/link` | who sees the version | a five-minute read link, once the scan found the file clean; recorded |

An organizer is whoever edits the Competition, its staff included, and is not
one of its Entrants: one who competes sees and sends their own like anyone else,
and gets 403 `competes_here` for the rest. The Competition's history gives them
no `submission_…` row either, and next to nothing of the judges
([competitions.md](competitions.md#history)). The privileged readers do not see
submissions.

An Entrant's own people are the person, or whoever is in the team now, by their
own active Ticket. Everyone else gets the same 404 as for a Competition that does
not exist: another Entrant, an organizer, whoever withdrew, was disqualified or
left the team, and in a later Stage whoever did not advance. Nothing says that a
Stage or a version is there but not theirs. A guest's Ticket has no account, so a
guest hands nothing in themselves.

## Handing in

- **The close is read as the row is written.** The submission holds the
  Competition's row shared, then the Entrant's, and only then asks the database
  for the time. A change of the settings, the status, the teams or who is in the
  Stage takes the Competition's row, so it is either before the submission or
  after it. The caller's clock is never asked.
- **After the close an Entrant hands in nothing** (409 `submission_closed`), not
  even late. An organizer may send for them, or move `closesAt`; the history
  keeps from when to when.
- **Again is a version.** While the Stage is open any of the team sends another,
  up to 20. The same links and files from the same person as the last version are
  that version again (200, nothing written), also after the close: their first
  answer got lost.
- **Over the version one has read.** `basedOnVersion` is the number of the last
  one, 0 for none. When there is another by now nothing is written: 409
  `submission_changed` with `lastVersion` and, when there is one, its
  `lastStatus`. So an organizer who sends for an Entrant does not put an old file
  over what the Entrant sent meanwhile. Without it the new version comes after
  whatever there is.
- **Links** are text. `https` with a host, no user name, no space or invisible
  character, 500 characters, 5 of them. Core never opens, checks or previews one.
- **Files** are uploaded first (`POST /v1/media`, `purpose=competition_submission`)
  by the person who hands them in, and deleted after a day if they are not. A
  file in one of this Entrant's versions for this Stage goes on into the next
  one, whoever uploaded it. Of others only the caller's own upload, linked to
  nothing, is taken; the rest are all the same 422 `file_invalid`.

## Deciding

An organizer sets the last version to `accepted`, `rejected`, `hidden` or
`disqualified`, or back to `pending`. All but `accepted` and `pending` need a
reason. The Entrant reads the status and the reason, never who decided. It writes
no score. In a Stage judges score, one made before the first result was published
also says whether what they gave the submission counts: not while it is rejected,
hidden or disqualified ([competition-judging.md](competition-judging.md#the-table)).
In any other Stage, and after that result, it moves nobody in the ranking.

A newer version meanwhile, or one whose content is gone, is 409
`submission_changed`, with `lastVersion` and `lastStatus`. So is a status other
than `basedOnStatus`, the one the organizer read: another's rejection and its
reason are not lost to a decision made before it was seen. Without `basedOnStatus` the last decision stands. The same status
and reason again are no other decision (200, nothing written).

After `disqualified` the Entrant sends no other version until it is put back to
`pending`; that alone also works on one whose content is gone, or they could
never hand in again. The Competition's history keeps the decision
(`submission_status`), not the reason: that goes with the submission.

## Removing one

Somebody asks to have what they handed in taken out: a wrong file with personal
data in it, or the winner's project the Club keeps. They ask an organizer.
`DELETE …/content` empties one version, the last or an earlier one, at any time:
its links, files and reason go, who handed it in and decided on it, and what the
judges wrote about it, not their points. Its
number, status and time stay, with `content_removed_at`, as after the retention
period. A second call changes nothing.

It cannot be undone, so it is for who may archive the Competition and hide a
name: the Leaders, the co-organizers and the privileged roles (`can.archive` of
the Competition), but not for a Competition they compete in. The Competition's
staff and the members a Team lets edit decide on a submission, and get 403 here;
so does the Entrant.

Unlike a decision it does not wait for the Competition: it works on a cancelled
or archived one, of an archived Event too, and for a Stage that was taken out.
The organizers' list shows those too, for that is where the version's id is. A
Stage taken out does not come back; its id is in the Competition's history
(`stage_archived`). To everyone else the list of an archived Competition is not
there (404), while this route answers 403, as for any other Competition; and the
files of what is archived do not open. The Media routes delete none of these
files (404), so this is the only way to remove one.

One call empties one version: a file carried into others stays there until each
of them is emptied too. In none any more, it is let go and purged as any detached
Media, 30 days later. The Entrant may hand in again while the Stage takes
submissions. The Competition's history keeps who emptied which version
(`submission_removed`), not what was in it.

## For an Entrant

A guest has no account, and somebody's connection dies at the last minute: an
organizer sends the version with `entrantId`. It is marked `submittedAs`
`organizer`, and `late` after the close. An organizer may still send for them in
a closed Competition, not in a cancelled one, and past the 20 versions, which are
the Entrant's own limit. The files are ones the organizer uploaded, or ones
already in this Entrant's versions, and stay the Entrant's when the organizer's
account is erased. The limit is on the version's number, so one an organizer sent
leaves the Entrant one fewer. For an Entrant nobody is left in, every account
erased or about to be and every guest's data cleared, nothing is sent (400
`unknown_entrant`). The Competition's history keeps that they sent it
(`submission_sent`): the Stage, the Entrant and the version, not what is in it.

Copying a Competition leaves the settings out: a close is a moment of its own
Event.

## Account erasure

`anonymize_core` takes out

- the links and files of every version of an Entrant nobody but the person is
  in: their own, a team of one, a guest's Ticket with one of their addresses,
  whoever handed it in. A teammate whose account or guest data went before counts
  as nobody;
- of a team, the links the person handed in, and the files they uploaded in every
  version, whoever handed them in again. A teammate's file stays, also in a
  version the person handed in: it may be the one that counts. All of that
  version's links go, one they copied from a teammate included: a link does not
  say whose it is.

A version left with nothing loses its reason too and gets `content_removed_at`;
one with a link or a file left keeps its reason and still counts. Every version's
number, time and status stay without the person, and whoever they were as an
organizer (who handed in, judged, wrote the settings) is forgotten. Their
uploads are purged at once by `erase_profile_media`, but for a file they handed
in as an organizer for another Entrant, which is that Entrant's, also in the
versions its people sent it again in, and stays without their name. (Once the
version they handed it in with is emptied, nothing says so any more: the file
then goes with their account from the Entrant's versions too.) A file an
organizer uploaded for the person is let go with the version and purged as any
detached Media, 30 days later.

It holds the person's Competitions while it runs, as whoever hands something in
holds the same row shared: a submission is there before it and goes with the
rest, or comes after it and is refused where nobody is left.

## Retention

A year after the Event the sweep empties what was handed in
([retention-sweep.md](retention-sweep.md), `competition_submission_files` and
`competition_submission_content`): files, links, reasons and who. The versions
stay as counts. The last version of an Entrant with an award in the last
published result is the Club archive's and stays; their earlier versions go. An
Event with no date is counted and left. Both rules run whether or not the
feature is on.
