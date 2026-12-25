# Team history import

`core-backend import-team-history` writes a Team's past work from another tool's MariaDB dump into its [workspace](team-workspace.md): meetings and attendance, tasks and who did them, courses and progress, lesson notes. It is run once by hand, in the core container with the server's environment, as the other one-time commands are. Code: `internal/teamhistory`, `cmd/core-backend/team_history_import.go`.

```
core-backend import-team-history -source <file|-> -team <code> -season 2025-2026
    [-sub-team <source code>=<Sub-team code>]… [-expect-sha256 <hex>] [-meeting-minutes 60] [-datetime-zone Europe/Istanbul]
    [-timestamp-zone <zone>] [-unescape-html] [-added-by <account id>] [-matches <new file>] [-leave-out <source id>,…]
    [-undo] [-apply]
```

- **Dry run by default.** Without `-apply` the command reads in a transaction that can only read, and prints what `-apply` would write.
- **Counts only.** The answer is `key: value` lines: the source's SHA-256, counts, `meeting_start_hours` (how many meetings start in each hour of Istanbul's day), `meeting_first` and `meeting_last` (when the first and the last one started, Istanbul) and `result: dry run`, `applied`, `undone`, `refused, nothing written` or `stopped`. No name, address, title, id of a person or row is printed, in an error neither: one names a table, a column and a row's number, or an SQLSTATE. Exit 0 done, 1 stopped by an error, 2 refused.
- **`-source -`** reads the dump from standard input, so it is never written into the container. It is kept in memory alone, at most 64 MiB. `-expect-sha256` refuses another source than the one looked at.
- **`-team`** is the top Team's code. A meeting of a source's sub-group goes to the Sub-team whose code has the same letters and digits; `-sub-team cv=ABC-CV` names another.
- **`-season`** is the source's own season: meetings and tasks of others are counted and left out. Courses, progress and notes belong to no season there.

## The source

A dump as phpMyAdmin or mysqldump writes it: `CREATE TABLE` with the column types and `INSERT` with its column list. Only these columns are read; everything else, among it passwords, notes about people, votes and files, is dropped while the dump is read:

| Table | Columns |
|---|---|
| `users` | `id`, `email`; `name`, `surname` only to compare with the account's |
| `squads` | `id`, `code` |
| `active_sessions` | `id`, `session_name`, `created_at`, `season`, `squad_id` |
| `attendance` | `id`, `student_id`, `session_id`, `meeting_date`, `status`, `created_at` |
| `tasks` | `id`, `title`, `description`, `status`, `due_date`, `assigned_to`, `created_at`, `module_id`, `completed_at`, `season`; of `file_path` only whether there is one, for the count |
| `courses`, `course_modules` | title, description or subtitle and duration, start day, order |
| `user_progress` | `id`, `user_id`, `module_id`, `is_completed`, `completed_at` |
| `kaggle_courses`, `kaggle_lessons` | the course's name; the lesson's title, description, key concepts, syntax rules, code, examples, exercises |

A missing table or column refuses the source.

## Who

A person's records are written only for the one enabled, active account their address is proven to be of (the verified primary address, the linked school address, a proven personal address: the rule guest Tickets are linked by), and only while that account is in the Team or under it. Somebody invited who has not accepted is not in the Team yet, so nothing of theirs is written; run the command again once they accepted. No account and no invitation is ever made. An account being erased gets nothing, and an erasure asked for during the run waits for it.

Each reason is counted: `people_without_an_account`, `people_with_an_address_of_two_accounts`, `people_with_a_disabled_account`, `people_not_in_the_team`, `people_with_an_inactive_account`. Not one match refuses the run.

A proven address says whose account it is, not that the source kept the right address. So the names are compared too: `people_named_otherwise` counts the matched people whose name in the source shares no word with their account's (case and Turkish letters aside). They are imported all the same. `-matches <new file>` lists who matched whom, those named otherwise first, for the one who runs the import: the source's number, name and address and the account's name. It is personal data: the file must not exist yet, only its owner may read it, and it is deleted once read. `-leave-out 7,12` leaves people out by the source's number. It takes nothing back: undo first what was already imported.

## What it writes

- **Meetings** closed, from the source's time for `-meeting-minutes` (the source keeps no end), with every attendance row of a matched person: present, excused, and an empty status as absent (`source: import`). Somebody without a row in the source gets none: they were not expected.
- **Tasks**: the source has a row per person; the rows of one title and due are one task, published and closed to its matched people alone (named people). `done` is submitted at its time, late when past the due; what was not done shows as missing, its due being past. A due day ends at 23:59 in Istanbul. Files stay out. A task without a due, due ahead, or of nobody matched is counted and left out. Two rows of one person in one task are one assignment, the one that is done; the other is counted in `assignments_of_somebody_there` (as is a second attendance or completion of one person, `attendance_…`, `progress_…`).
- **Courses** with their modules in order, completed by hand, and who completed them (`source: import`).
- **Notes**: a lesson is a note of the library, tagged with its course's name; one longer than a note holds is split. They name nobody as having added them, which the panel shows as an erased person; `-added-by` names an active account in the Team.

Every meeting and task takes core's Season its day is in, an archived one too; one in no Season refuses the run (`meetings_in_no_core_season`, `tasks_in_no_core_season`): make the Season first.

Nobody is told anything: no mail, notification or event is queued, and since no meeting is ahead and no task due, the workspace's reminders find nothing in it later either.

## Again, and stopped halfway

A record's id is `uuid5(uuid5(NAMESPACE_URL, "https://yildizskylab.com/ns/team-history-import"), "<Team id>:<kind>:<source row>")`. A second run finds what is there (`…_there`) and adds only what is new, among it the records of who accepted since. What people changed in between stays: a Leader's word on attendance, a completion taken back (`progress_taken_back`). One case is not seen: somebody of whom the source has completions alone, no attendance and no task, and who took back every one of them, looks like somebody new and gets them again. It does not correct what an earlier run read otherwise (another zone, length or `-unescape-html`): undo first.

All of a run is one transaction: one that fails leaves nothing.

## Undo

`-undo` with the same `-source`, `-team` and `-season` counts what the import wrote, and with `-apply` deletes it. A meeting, task, note or course that people used since stays whole and is counted (`…_kept_in_use`): one edited or archived, attendance changed by hand, minutes, a review or a comment, a submission, a completion or a module of their own, or a task or resource that belongs to the course.

## Reading the dry run

- `meeting_first`, `meeting_last` and `meeting_start_hours` tell whether the times were read right: hold one against a meeting whose time somebody knows. `TIMESTAMP` columns are read as UTC, and the source must say itself that they are (`SET time_zone = "+00:00"`, which phpMyAdmin and mysqldump write); one that says nothing or another zone is refused until `-timestamp-zone` says which it is. A `DATETIME` column has no zone, `-datetime-zone` says which one it was written in. `attendance_on_another_day` counts rows whose day is not their meeting's.
- `texts_with_html_entities` above 0: the source may keep its texts escaped (`&amp;`); `-unescape-html` turns them back.
- `progress_without_a_time` and `task_rows_done_without_a_time` take the course's creation and the task's due.
- `…_of_nothing_known` are rows of a person, meeting or module the source no longer has.
