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
- Uploads are paced: at most 90 in any 10 minutes, below the panel's per-person limit (100), which the command does not go through (it calls the Media service, not the route); the pace spares core's CPU, which re-encodes each image, and the bucket. Before a new Event's draft is created the run waits until all its images fit in the window, so no draft waits halfway through its gallery (an Event of more than 90 images still does).

## Order and resuming

A new Event is created as a draft with its cover, gets its gallery image by image and its Co-organizer teams, and is published last. A run cut off halfway (an error, a stop) leaves a draft that nobody outside its editors sees; the next run finds it by its id, adds the gallery images it lacks (found by their Media names, `ig-<post key16>-<file>` after the image's path) and publishes it. An Event already published or cancelled is left as it is (what the panel changed after the import stays), and so is one deleted since. The first unexpected error stops the run.

## Authority

The command runs with the authority of whoever runs it in the core container: they hold core's database and bucket already, and the plan is YK's reviewed decision. Its authorizer allows the writes of this one process; `-actor` (an active core account) is the Events' publisher (`published_by`) and the images' uploader. Before the package is read the actor's own authority is checked as the panel would decide it: their Groups and core roles read from Keycloak now (`identity.PrincipalFor`), decided by the server's policy (`AUTHZ_ROLE_MODE`, the Privileged roots and their readers, `TEAM_DELEGATION`): they must be able to create YK's Events and upload an Event's images (YK, or `event:manage` in the roles mode). Anyone else, an account Keycloak disables, or a Keycloak that cannot be read, is refused (exit 2). The Event and Media services' own rules (the Media's purpose and state, the Team media library, the Co-organizer team rules) hold as for the panel. The images must reach R2: the command refuses to run when R2 is not configured.

## Dashboard

The imported Events are current published Events: the panel's dashboard counts them (`events.total`, `byMonth` by their start month) and the public past-events list and calendar feed show them, as any past Event.

## News

The plan's News rows are kept as written (`Plan.News`) and only counted (`news_rows_not_imported`); ticket 19 imports them with the same package, pacer and uploader (`instagramimport.Uploader`).
