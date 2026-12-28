# Access reviews

Once a season, before it ends, the people who manage a Team say of each of
its members whether the membership stays. The members of the permission
packages, the app roles given to one person and ADMIN are reviewed in the
same round. The decision and its reasons:
[access reviews run every season](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0085-access-reviews-run-every-season-with-reminders-and-apply-at-close.md).

Code: `internal/accessreview`; routes: `/v1/access-reviews`; tables:
`access_reviews`, `access_review_items`, `access_review_mails`.

## Switch

`ACCESS_REVIEWS_MODE`:

| Value | What core does |
|---|---|
| `off`, or unset | nothing: no review opens, no row is written, the routes answer 404 and the capabilities' `accessReview` is `null` |
| `dry-run` | reviews open and take answers; each is a **trial** (`dryRun`): it closes with its counts and takes nobody out, whatever the mode is by then. No mail goes. A review started in `apply` that ends while the mode is `dry-run` takes nobody out either |
| `apply` | a review started in this mode mails its reviewers, and the people answered `remove` are taken out |

Any other value stops core.

**To pause, set `off`.** Nobody is taken out and no mail goes; the review and
its answers stay as they are. Back in `apply`, the job goes on where the
review's dates say. Come back within seven days of its last moment: after
that its answers are not carried out any more, and it closes with them
counted as `failed`. `dry-run` is no pause: a review whose last moment has
passed closes at the next look, and its `remove` answers are dropped for
good.

The version before `apply` existed does not start with it: set `off` before
going back to it.

In `apply` without `SKYNOTIFY_URL` people are taken out that no reviewer was
mailed about; core logs a WARN as it starts.

Turning the switch on opens nothing by itself unless the active season's
last 30 days have begun. The order to roll out in: a manual three-day review
on sandbox in `dry-run`, then one in `apply`, then production in `dry-run` in
the months before the season's last 30 days, then `apply` **before those 30
days begin**. A yearly review that starts in `dry-run` stays a trial, and it
is the only one that season gets. Before `apply`, SkyNotify has the type
`club.access-review` with its template, and `PANEL_URL` is the panel's
origin, where `/access-reviews` is served.

## What is reviewed

| `scope` | An item is | Who answers |
|---|---|---|
| `team_member` | a direct membership of a Team or a Sub-team, its Leader groups aside | whoever may change that membership at that moment: a Privileged writer, or with `TEAM_DELEGATION` a Leader who manages the Team ([team-delegation.md](team-delegation.md)) |
| `role_group` | a direct membership of a permission package (`/ROLLER/…`) | a Privileged writer |
| `app_assignment` | one app role given to the person themselves, of the apps core's catalogue lists ([app-assignments.md](app-assignments.md)) | a Privileged writer |
| `admin` | a direct membership of ADMIN or a Group under it | the other members of ADMIN; when ADMIN has nobody else, any Privileged writer. While ADMIN cannot be read, or reads empty, only its own members answer |

- **Nobody answers for themselves.** Their own item is shown to them as
  theirs, for someone else to answer (`self_review`), and never what was
  answered or by whom: it has no `decision`, and filters and counts take it
  as undecided.
- A Privileged reader (DK, `global:read`) reads everything and answers
  nothing. One who also leads a Team answers there, as its Leader.
- The **management memberships** (YK, DK, the Groups under them, a Team's
  Leader groups) are no items: they end with the season and are handed over
  on their own page ([management-membership-terms.md](management-membership-terms.md)).
- App roles given to a Group are not reviewed: its members are.
- With `APP_ASSIGNMENTS` off core changes no app role, so no app is reviewed.
  Turned off while a review runs, the `remove` answers about app roles are
  not carried out (`skipped_reviewer_lost_right`).
- Service accounts are left out.

## A review's life

`status`:

| | |
|---|---|
| `opening` | started; its first day has not come, or Keycloak could not be read whole yet. It has no items |
| `open` | takes answers until `closesAt` |
| `closing` | takes no more answers; the ones given are carried out |
| `closed` | over. With `openedAt` `null` it never opened |

One review runs at a time, and a season has one yearly review: two unique
indexes hold both, whichever replica or person comes first.

A yearly review that closed without having opened, at its last moment or by
hand, is not the season's: the job starts another when it looks next, if the
dates still allow one. That is within the hour, and sooner after a look that
failed. So closing a yearly review that waits in `opening` does not keep it
away: only `ACCESS_REVIEWS_MODE=off` does.

**The yearly review** opens at the start of the 30th day before the active
season's last day and closes at the end of that last day, in Istanbul: a
season that ends on 30 June has its review from 31 May to 30 June. It covers
every scope. There must be exactly one active season with an end; otherwise
none opens and core logs a WARN. A season whose end is less than three days
away gets none. Moving a season's end does not move a review already
started.

**A manual review** is started by a Privileged writer with a first and a last
day, 3 to 60 days counting both and at most 30 days ahead, and its scopes.
While one runs, the yearly review waits; it starts in the hour after the
manual one closes and is that much shorter.

A Privileged writer may close a review early. That cannot be undone.

**The job** looks once an hour on every replica (`accessreview.CheckInterval`)
and when a review is started or closed by hand. A look that failed, or found
another replica at work, is repeated after a minute, then two, four and so on
up to the hour. A session advisory lock lets one replica work at a time.
Each step is one transaction that looks at the row again as it writes, so a
run cut short is taken up by the next:

1. no review runs, and the yearly one's first day has come: start it;
2. `opening` and its first day has come: read Keycloak, write the items and
   open it. **All or nothing**: a Group list with a branch missing, or a
   Group or a role that cannot be read, leaves the review `opening` with no
   items, and the next look reads everything again. One whose last moment
   passes first is closed without having opened. An app of the catalogue
   that Keycloak has **no client** of has no assignment to review: the review
   opens without it and names it in `missingApps`. Keycloak has none when its
   client list answers without it and shows core's own client; while core's
   is not shown either, the list is not trusted and the review waits;
3. `open`: once a day, and before a notice, compare the items with Keycloak
   (below); queue the notice whose day it is ([Mails](#mails));
4. `open` past its last moment: `closing`;
5. `closing`: carry out the answers ([Taking people out](#taking-people-out)),
   then `closed`, with its counts.

## Items

The items are what Keycloak held when the review opened: a person in two
Teams has two. Someone added later waits for the next review.

What changes meanwhile:

- **the membership or the assignment ends**, or the Group or the app's client
  is deleted: the item is `gone`. The daily comparison finds it, and so does
  every read of a page of items for the people on it. Once gone it stays
  gone: a person added again waits for the next review;
- **a Group is renamed or moved**: the item keeps its answer and follows it
  to the new path. Who answers is decided by where the Group is now;
- **the person's account is erased**: their items are deleted at once.
  Someone whose erasure has begun gets none;
- **the reviewer's account is erased**: the answer stays, without them, and is
  not carried out;
- **the reviewer loses the right to answer**: answers they gave stay, and are
  not carried out unless they have the right again when the review closes.

An answer is `keep` or `remove`, without a reason, and can be changed until
the review closes. When two reviewers answer the same item the later one
stays, with who gave it and when. An item without an answer changes nothing.

## Taking people out

Only an answer `remove` takes anyone out. An item answered `keep`, or not
answered, changes nothing.

When the review closes the job takes the `remove` answers **one by one**, each
in the name of whoever gave it. It reads that person's Groups and roles from
Keycloak again (`identity.PrincipalFor`) and then uses the same functions as
the member and app routes, so the right is checked, the change recorded and
the membership mail sent there. A row of the Team audit record has the
reviewer as its actor, `system:access-review` as its client and
`access_review` as its way ([team-audit.md](team-audit.md)). A person is taken
out of the Group the item names and of no other: a member of a Sub-team stays
in it, and the Leader groups are never touched, so a Team keeps its Leaders.

`outcome` says what became of an answer:

| `outcome` | |
|---|---|
| `removed` | taken out |
| `gone` | the membership or the assignment had ended already |
| `skipped_reviewer_lost_right` | the reviewer may not answer it now, or has no active account |
| `skipped_now_management` | since the review opened the person became YK, DK or a Leader, or the Group makes its members so |
| `skipped_added_again` | someone added the person again after the answer; it waits for the next review |
| `skipped_last_admin` | ADMIN would have nobody left who can sign in |
| `failed` | Keycloak failed or refused (a Group that gives a Keycloak administration role is changed in its console only) |

Whatever cannot be read leaves the person where they are, as `failed`. A
failed one is tried once more a day later, and the review stays in `closing`
until then. The try is written before the removal is made: a run cut short
goes on with the ones not tried, and the one it was at is tried the next day.
When Keycloak took the person out but its answer was lost, the item counts as
`removed` all the same, at once or when it is next found gone: the last
removal in the Team audit record, a `pending` one included, is then the
review's.

`skipped_added_again` and `skipped_now_management` read the Team audit
record, and so does `since`. A member added in Keycloak's own console is in
it only with `KEYCLOAK_CONSOLE_AUDIT=on` ([console-audit.md](console-audit.md));
without it the older answer `remove` is carried out. An app role given to a
person in the console is never seen as given again, with or without it.

A Leader's removals share the limit of their other changes
([team-delegation.md](team-delegation.md)); past it the job goes on a minute
later.

**Before the close** a reviewer may carry out their own answers with
`POST …/apply`: every item whose last answer is theirs and `remove`, by the
same rules, up to 50 a request. `notApplied` names those that were not, with
the reason; they are tried again at the close. The answers not tried yet come
first; a request that finds none takes the refused ones again, the one tried
longest ago first. `remaining` is how many it did not come to: above 0 it
asks for the request again, whether or not this one took anyone out. A client
stops when `remaining` is no smaller than the time before.
The item is locked and its answer read again right before the person is taken
out: another reviewer's answer given meanwhile stands. The job and these
requests take turns: one that finds the other at work for five seconds is
`review_busy`.

## Mails

Notification type `club.access-review`, by e-mail; SkyNotify has its template.
In `apply` only, never for a trial. A mail has counts and Teams' names and
names no person.

| `Notice` | Yearly | Manual | To |
|---|---|---|---|
| `opened` | the day it opens | the same | the first reviewers with something to answer |
| `reminder` | 14 days before the last day | halfway | the same |
| `escalated` | 7 days before | at three quarters | the backup reviewers, with a line for each Team |
| `closing` | 3 days before | the last day | both |
| `summary` | the morning after it closed | the same | ADMIN and YK |

They go from nine in the morning, Istanbul time, in the hour after. Someone
who has answered everything gets none, and nobody hears of their own item. A
notice goes once; of several due at once (core was down) only the last goes.

Who is first and who the backup:

- `team_member`: the Team's Leaders, then those of the Team above it, and so
  on, then YK. The first level with anyone but the item's own person is
  first, the next one the backup. Leaders count only with `TEAM_DELEGATION`.
- `role_group`, `app_assignment`: YK, then ADMIN.
- `admin`: ADMIN's other members, no backup; YK for ADMIN's only member.

The summary counts by Team, package and app what stayed, what was taken out,
what nobody answered and which `remove` answers were not carried out, and
marks a target nobody finished in the review before either
(`undecidedTwice`). Its reader's own item counts as unanswered.

A mail waits in `access_review_mails` until SkyNotify takes it, tried after a
minute and then up to every half hour, 48 hours at most. One that asks for
answers is dropped once the review takes none.

## Routes

`GET /v1/access-reviews`, `POST /v1/access-reviews`,
`GET /v1/access-reviews/{reviewId}/items`,
`PUT /v1/access-reviews/{reviewId}/decisions`,
`POST /v1/access-reviews/{reviewId}/apply` and
`POST /v1/access-reviews/{reviewId}/close`. The OpenAPI document has their
fields; refusals are in [problem-codes.md](problem-codes.md#access-reviews).

- A reader of Groups sees every item, anyone else those of the Teams whose
  membership they may change. The list's `counts` and `targets` follow the
  same line, and `pending` is what the caller may still answer.
- `counts` has each item once: `keep`, `remove` (not carried out, or not
  yet), `undecided`, `gone`, `removed`, `skipped` or `failed`.
- `missingApps` are the apps Keycloak had no client of when the review
  opened, and those whose client is found deleted or renamed while it runs;
  the items of the latter are gone. One stays there until the review closes.
- `missingApps` and `summary` are for a reader of Groups. `summary` is `null`
  until the items are deleted: it counts every answer, `counts` takes the
  caller's own item as undecided, and the difference would tell them what was
  answered about them.
- `PUT …/decisions` takes 1 to 200 answers in one transaction. The rights are
  read from Keycloak for the request. One item the caller may not answer
  refuses all of it, names the items and writes nothing. An item that is gone,
  or whose person was erased, refuses nothing: it comes back in `gone`.
- `since` is the last add or assignment in the Team audit record
  ([team-audit.md](team-audit.md)); `null` when core recorded none.
- `GET /v1/users/me/capabilities` has `accessReview`: the open review, its
  last moment and how many items wait for the caller; `null` when there is
  none, the caller answers nothing in it, or it could not be read within
  three seconds. After such a failure it is `null` for 15 seconds without
  another try. Its `trial` is the open review's `dryRun`;
  `features.accessReviewsTrial` says whether a review started now would be a
  trial. `features.accessReviews` there says whether these routes are
  served at all, for a menu that DK, or YK between two reviews, needs too.

## Data

The tables hold ids only. A name, a masked e-mail address and the YTÜ mark
are read when a page is answered.

| Kept | How long |
|---|---|
| the items: who was reviewed in which Group or app role, the answer, who gave it and when, what became of it | 30 days after the review closed (`access_review_items_age`, [retention-sweep.md](retention-sweep.md)); a review that waits in `closing` counts from its last moment |
| the review: its dates, scopes, status, who started it, and its counts by Team, package and app (`summary`), the apps left out | kept; nobody is named once the starter's account is erased |
| a mail waiting to be sent: its reader's id, counts and Teams' names | until it is sent, 48 hours at most; deleted with the reader's account |

## Metrics

On `/v1/metrics`: `skylab_access_reviews_mode{mode}`, and unless off
`skylab_access_review_status{status}`, `skylab_access_review_undecided_items`,
`skylab_access_review_missing_app{app}` (1 for an app of the catalogue the
running review is without, by client id), `skylab_access_review_late_seconds` (how long a review has
waited to open past its first moment, or to end past its last: over a day
means Keycloak cannot be read whole; a removal that failed holds a review for
that day), `skylab_access_review_run_failures_total`,
`skylab_access_review_apply_total{outcome}` (answers carried out, or not, by
this process) and `skylab_access_review_mails_total{notice,result}` with
`result` `sent`, `skipped`, `refused` or `expired`. The mail queue is in the
[outbox metrics](outbox-metrics.md) too.
