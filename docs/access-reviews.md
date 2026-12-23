# Access reviews

Once a season, before it ends, the people who manage a Team say of each of
its members whether the membership stays. The members of the permission
packages, the app roles given to one person and ADMIN are reviewed in the
same round. The decision and its reasons:
[access reviews run every season](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0085-access-reviews-run-every-season-with-reminders-and-apply-at-close.md).

Code: `internal/accessreview`; routes: `/v1/access-reviews`; tables:
`access_reviews`, `access_review_items`.

**Not here yet:** the mails to reviewers and taking out the people answered
`remove`. Until they are, answers are only collected and counted.

## Switch

`ACCESS_REVIEWS_MODE`:

| Value | What core does |
|---|---|
| `off`, or unset | nothing: no review opens, no row is written, the routes answer 404 and the capabilities' `accessReview` is `null` |
| `dry-run` | reviews open and take answers; each is a **trial** (`dryRun`): it closes with its counts and takes nobody out, whatever the mode is by then |

Any other value stops core, and so does `apply` for now: it comes with the
version that takes people out. Without one, such a review would wait in
`closing` and keep every other from starting. Turned off while a review runs,
the review stays as it is; turned on again, the job takes it up where its
dates say.

Turning the switch on opens nothing by itself unless the active season's
last 30 days have begun. The order to roll out in: a manual three-day review
on sandbox in `dry-run`, then production in `dry-run` in the months before
the season's last 30 days, then `apply`, once core has it, **before those 30
days begin**. A yearly review that starts in `dry-run` stays a trial, and it
is the only one that season gets.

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
- Service accounts are left out.

## A review's life

`status`:

| | |
|---|---|
| `opening` | started; its first day has not come, or Keycloak could not be read whole yet. It has no items |
| `open` | takes answers until `closesAt` |
| `closing` | takes no more answers |
| `closed` | over. With `openedAt` `null` it never opened |

One review runs at a time, and a season has one yearly review: two unique
indexes hold both, whichever replica or person comes first.

A yearly review that closed without having opened, at its last moment or by
hand, is not the season's: the job starts another at its next hourly look if
the dates still allow one.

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
3. `open`: once a day, compare the items with Keycloak (below);
4. `open` past its last moment: `closing`;
5. `closing` and a trial: `closed`, with its counts.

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
- **the reviewer's account is erased**: the answer stays, without them;
- **the reviewer loses the right to answer**: answers they gave stay.

An answer is `keep` or `remove`, without a reason, and can be changed until
the review closes. When two reviewers answer the same item the later one
stays, with who gave it and when. An item without an answer changes nothing.

## Routes

`GET /v1/access-reviews`, `POST /v1/access-reviews`,
`GET /v1/access-reviews/{reviewId}/items`,
`PUT /v1/access-reviews/{reviewId}/decisions` and
`POST /v1/access-reviews/{reviewId}/close`. The OpenAPI document has their
fields; refusals are in [problem-codes.md](problem-codes.md#access-reviews).

- A reader of Groups sees every item, anyone else those of the Teams whose
  membership they may change. The list's `counts` and `targets` follow the
  same line, and `pending` is what the caller may still answer.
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
  another try.

## Data

Both tables hold ids only. A name, a masked e-mail address and the YTÜ mark
are read when a page is answered.

| Kept | How long |
|---|---|
| the items: who was reviewed in which Group or app role, the answer, who gave it and when | 30 days after the review closed (`access_review_items_age`, [retention-sweep.md](retention-sweep.md)); a review that waits in `closing` counts from its last moment |
| the review: its dates, scopes, status, who started it, and its counts by Team, package and app (`summary`), the apps left out | kept; nobody is named once the starter's account is erased |

## Metrics

On `/v1/metrics`: `skylab_access_reviews_mode{mode}`, and unless off
`skylab_access_review_status{status}`, `skylab_access_review_undecided_items`,
`skylab_access_review_missing_apps` (how many apps the running review was
opened without), `skylab_access_review_late_seconds` (how long a review has
waited to open past its first moment, or to end past its last: over a day
means Keycloak cannot be read whole, or a review waits for a version that
acts on it) and
`skylab_access_review_run_failures_total`.
