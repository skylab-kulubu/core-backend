# Instagram import (past Events)

`core-backend import-instagram` writes the club's past Events from its Instagram account into core (content platform ticket 03). A person first reviews every post on a Mac with the preparation script, which writes a plan (`plan.json`, format `skylab-instagram-import-plan` version 1) and a package of the chosen images; the command reads both. It runs in the core container, with the server's environment, as the other one-time commands do. Code: `internal/instagramimport`, `cmd/core-backend/instagram_import.go`.

```
core-backend import-instagram -plan paket/plan.json -media paket/ -actor <core id or e-mail>
    [-since YYYY-MM-DD] [-expect-sha256 <hex>] [-optional-teams CODE,CODE] [-skip-co-organizers] [-apply]
```

- **Dry run by default.** Without `-apply` nothing is written; the command reads the plan, every image of the package and the database, and prints what `-apply` would do.
- **Output.** `key: value` lines: the plan's SHA-256, the run time (UTC), the actor's id, and counts (`events_create`, `events_finish`, `events_done`, `images`, `images_uploaded`, …), then one line per Event written (its id and counts) and `result: dry run`, `result: applied` or `result: stopped`. No name, description, place or address is printed. Exit 0 done, 1 stopped by an error (the same command goes on from there), 2 refused before anything was written (plan, package, actor, flags).
- **`-since`** leaves out the Events that start before that day (Istanbul).
- **`-expect-sha256`** refuses a plan that is not the reviewed one.
- **`-optional-teams CODE,CODE`**: Co-organizer codes that, when not a Team of the realm, are left out with a warning (`co_organizer_teams_unknown_left_out`, `unknown_optional_team_codes`) instead of stopping the run (Yusuf, 2026-12-03: Biz Bize, SOCILAB, whose Groups may not exist). Every other code of the plan is checked against the realm's Teams before anything is written (the Event service's Co-organizer rule: a Group below `/UYELER`, not a Leader subgroup, compared without case): an unknown one stops the run with the list of problems and the realm's codes (`known_team_codes`); nothing is dropped quietly. `co_organizer_team_codes_found` lists the codes found.
- **`-skip-co-organizers`** checks the Co-organizer teams as above but writes none (counted as left out): the way out when the Team audit cannot be written; the teams are added from the panel later.
- **Past only.** An Event of the plan must have started and ended before the run (the plan's contract): an upcoming Event is entered from the panel by its team, with its form and capacity, not imported.

## What it writes

Each Event of the plan, with the id the plan gives it: `uuid5(uuid5(NAMESPACE_URL, "https://yildizskylab.com/ns/instagram-import"), "event:" + key)`, the key being the post's (`sha256(first media uri + "\n" + creation timestamp)`). The same post always gives the same Event, so the command runs again without doubling anything.

- `status: published` (last, see below), the plan's past `startDate` and `endDate` (none: core counts the day), `name`, `description`, `location`.
- Owner team `YK`: the club's own account posts for the whole club; outside the panel the Event shows as the club's.
- No form, no capacity, no Ticket; `feedbackAutoSend`, `attendanceWelcomeMail` and `attendanceRecordedMail` false. No mail and no notification of any kind is queued: the Event has nobody to tell, and the command's stores queue neither co-organizer nor update notifications.
- Cover: an `event_cover` Media; gallery: `event_gallery` Media. They go through the Media service as a panel upload does (re-encoded, so EXIF and location are dropped; sized). Each file is read and checked against the plan (size, SHA-256, type by its first bytes) and put through the upload's own checks and re-encoding without storing (`media.CheckForPurpose`) before anything is written, and read and checked again right before its upload. An image the reviewer marked as a person in focus without consent is left out and counted (`images_withheld_no_consent`).
- Co-organizer teams of the plan: shown as `co_organizer`, through the Event service's Co-organizer write (Team audit rows name the actor, with `import-instagram:<plan sha>` as their correlation). Off while `EVENT_CO_ORGANIZERS_WRITE` is off or Keycloak is not configured: they are then counted as left out (`co_organizer_teams_left_out`); a later run once it is on adds them only to Events it still finishes.
- Uploads are paced: at most 90 in any 10 minutes, under the person's own limit (100), so the importing person can still use the panel meanwhile.

## Order and resuming

A new Event is created as a draft with its cover, gets its gallery image by image and its Co-organizer teams, and is published last. A run cut off halfway (an error, a stop) leaves a draft that nobody outside its editors sees; the next run finds it by its id, adds the gallery images it lacks (found by their Media names, `ig-<post key16>-<file>` after the image's path) and publishes it. An Event already published or cancelled is left as it is (what the panel changed after the import stays), and so is one deleted since. The first unexpected error stops the run.

## Authority

The command runs with the authority of whoever runs it in the core container: they hold core's database and bucket already, and the plan is YK's reviewed decision. Its authorizer allows the writes of this one process; `-actor` (an active core account) is the Events' publisher (`published_by`) and the images' uploader. The Event and Media services' own rules (the Media's purpose and state, the Team media library, the Co-organizer team rules) hold as for the panel. The images must reach R2: the command refuses to run when R2 is not configured.

## Dashboard

The imported Events are current published Events: the panel's dashboard counts them (`events.total`, `byMonth` by their start month) and the public past-events list and calendar feed show them, as any past Event.

## News

`-part news` imports the plan's News rows instead (ticket 19; `-part events`, the default, only counts them: `news_rows_not_imported`). Run it after the Events, with the same plan, package and person. Code: `internal/instagramimport/news.go`, `cmd/core-backend/instagram_import_news.go`, `internal/news/importing.go`.

```
core-backend import-instagram -part news -plan paket/plan.json -media paket/ -actor <core id or e-mail>
    [-since YYYY-MM-DD] [-expect-sha256 <hex>] [-apply]
```

- **The person's own rights decide.** Unlike the Events, the News are written by core's News service with the server's authorizer, as the person (`-actor`) as Keycloak reads them now (their Groups and core's roles, identity's `PrincipalFor`). They must hold `news:manage` and `news:approve` (YK, ADMIN); anyone else imports nothing (`actor_rights: missing`, exit 2).
- **The panel's paths.** Each News goes through the same `Create`, `Submit` and `Approve` as the panel's, each its own transition with its checks and audit row: created with the plan's id (`uuid5(namespace, "news:" + key)`) as a draft, submitted, approved by the same person (`selfApproved`: the reviewed plan is YK's decision, ADR 0099 karar 7). The audit rows say `source import`; the created row's basis is `import`, and its note, the submission's and the approval's name the plan's SHA-256 (`import, plan <sha>`), their correlation id `import-instagram:<sha16>`. No notice is queued (nobody is told a version waits: it is approved right after) and no e-mail is asked.
- **What a News is.** The club's (no owner Team), `kind` haber or duyuru as reviewed, `publishAt` the post's date (in the past: `news:manage`'s alone), the title, summary, body (`<p>` paragraphs, cleaned as any body), tags, surfaces (`ana-site`, `uygulama`), related Teams (the plan's codes as the realm's Groups: a code that is not a Team of the realm is left out and reported, `related_team_codes_unknown`; a News naming more than 10 gets none: it speaks to the whole club, `news_too_many_related_teams`), the cover and gallery as `news_image` Media (uploaded as the person, paced with the Events' pacer). The cover's alternative text is the plan's: a row whose cover has none, or only the title or the file's name, is left out and reported (`news_skipped_row <id>: why`); an image with a person in focus and no consent is withheld (`images_withheld_no_consent`), the News goes without it. `partners` are only information.
- **History stays.** A duyuru's `expiresAt` is the end the post said, or none (Yusuf, 2026-12-03: every imported haber and duyuru stays visible). An imported News (`news.source = 'import'`) takes an end that has passed, or none, and the scheduler never takes it off for its end: it stays live, and inscribed gets its `expiresAt` (a reader shows "the date passed" itself). YK unpublishes or archives it as any other. A duyuru written in the panel keeps every rule it had (an end, ahead, 30 days by default).
- **The publisher, in order.** The approval puts the News live in core with its post's date (`publishedAt` in inscribed) and the publisher's job in the outbox. The command then runs a publisher pass itself and waits (at most 5 minutes) until inscribed has the record before it approves the next one. The rows go the oldest first: inscribed lists records by when it got them (sky-app reads `sort=createdAt:desc`), so the order there is the posts'. A News to create older than one already imported is counted (`news_out_of_order`): it would reach inscribed after it.
- **Needs** `NEWS_WORKFLOW=on` and the publisher configured (`NEWS_INSCRIBED_URL` and its client): `-apply` refuses without them and writes nothing (`news_workflow`, `publisher` lines). The dry run checks every row as `Create` and `Submit` would (`news.Service.CheckImport`), without its Media.
- **Resuming.** A News is skipped once live in core and in inscribed (`news_done`); one live in core and not yet in inscribed (`news_waiting_inscribed`) is waited for again; a draft or a version waiting (a run cut off between transitions, `news_finish`) is submitted and approved. A publication job that stopped (inscribed refused it) stops the run at once; one that fails is tried again by the publisher and the run stops after its wait. An id that names a News not imported stops the plan. Archived or trashed News are left as they are (`news_archived`).
- **Output** as the Events': counts and ids (`news_create`, `news_create_kinds`, `news_published`, `images_uploaded`, …), one line per News written, `result: …`; never a title, a text or a name. Exit codes as above.
