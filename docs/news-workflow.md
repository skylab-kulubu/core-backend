# News workflow (foundation)

News (haber and duyuru) is written, versioned and approved in core; its
published form lives in inscribed's `news` collection, the one place the
sites, SkyApp and Notify read (ADR 0099 in e-skylab). A draft, and a version
waiting for a decision, never leaves core. This document covers the
foundation (sky_lab_genel `.scratch/icerik-platformu` ticket 08: the
records, who writes them, the Team setting, the draft routes) and the
workflow (ticket 09: submission, the Leader's review, YK's approval, the
restrictive change, the schedule, the audit routes and the notices). The
publisher (ticket 10), the Media purposes (ticket 11), "publish and e-mail"
(ticket 12) and retention and erasure (ticket 18) build on it.

## Switch

`NEWS_WORKFLOW`: `off` (the default; every route below answers `404`, the
capabilities' `news.mode` is `off`) or `on`. Any other value stops startup,
and so does `on` with `TEAM_DELEGATION` off: a News's Leaders are Team
managers. The Team setting below is taken and answered only while the
switch is on, as the team workspace's settings follow theirs.

## Records (migration `20261203120000`)

| Table | What |
|---|---|
| `news` | A News: `kind` (`haber`, `duyuru`; never changes), `owner_team_group_id` (the owner Team's Keycloak Group id; `NULL` is the club, SKY LAB), `slug` (fixed at the first approval, ticket 09), `source` (`panel`, `skyapp`, `import`, `system`), `created_by`, `revision` (the entity tag), the pointers `draft_version_id`, `pending_version_id`, `live_version_id`, inscribed's side (`published_slug`, `inscribed_version`, `inscribed_state` `none`/`live`/`archived`, `inscribed_synced_at`; only the publisher writes them), and `unpublished_*`, `archived_*`, `trashed_*`. |
| `news_versions` | A version: `number` (1, 2, …), `state`, every field of spec §4.1 (`title` ≤ 120, `summary` ≤ 280, `body` sanitized HTML, `cover`, `gallery` ≤ 40, `attachments` ≤ 10, `links` ≤ 10, `cta`, `event_id` → `events`, `season_id` → `seasons`, `form_url`, `related_team_ids` ≤ 10, `tags` ≤ 8, `surfaces`, `publish_at`, `expires_at`, `featured_until`, `seo`, `credits`, `email`, `change_note`) and the workflow's columns (`submitted_*`, `leader_reviewed_*`, `decided_*`, `decision_note`, `self_approved`, `approved_surfaces`, `approved_email`). One draft per News; a pointer names only a version of its own News. |
| `news_version_media` | A version's Media by role (`cover`, `gallery`, `attachment`, `body`, `og`) and place, each `media_id` a Media (foreign key). Written by the database from the version's own fields (see [Media](#media)). |
| `news_events` | The audit record, append-only: kind, News, version, actor, basis (`leader`, `member`, `manager`, `approver`, `system`, `import`), the Team it was done for, source, surfaces, e-mail decision, `self_approved`, note, the publisher's result, the request's id, and the News's owner Team when it was written (`owner_team_group_id`: a Team's record stays readable by Team after the trash's purge). The Team "it was done for" (`actor_via_group_id`) is the Group the right came from: for a Leader the Team whose Leader group grants it (the owner Team or one above it), for a member the owner Team, none for `news:manage`. A row is never changed but to drop its person (`actor_id`, `note` to `NULL`: account erasure) and is deleted only by the retention sweep. No foreign key: a row outlives its News. |

The workflow's migration (`20261204120000`) adds `news.expired_at` (the live
version's end passed and the scheduler took the News off the surfaces), the
versions' `approval` (`approved` by YK, or `restricted`: a narrowing of the
live version `restricted_from_version_id`, which needs none), YK's terms
`approved_publish_at` and `approved_featured_until` beside `approved_surfaces`
and `approved_email`, `published_at`, `reminded_at`, `featured_ended_at`, and
`news_notices` (below).

The version states are `draft` (the one being written), `leader_review` (a
member's, before the Team's Leaders), `in_review` (before YK), `approved`
(approved for a later time: the record's `pending` version, "scheduled"),
`live`, `superseded` (a live version replaced), `returned`, `rejected`,
`dropped` (seven days without a decision) and `withdrawn` (taken back, or
replaced by a newer submission). A News's `state` in an answer is `trashed`,
else its latest version's (the draft, else the one waiting, else the live
one); `publication` says where it stands with its readers: `none`,
`scheduled`, `live`, `expired`, `unpublished` or `archived`. Down refuses
while a News or an audit row is kept (`20261203120000`), or while a version
left its draft or a notice is kept (`20261204120000`).

### Guards in the database

- **A submitted version never changes** (`news_versions_frozen`): once out
  of the draft, its content (every field a person wrote, its number, its
  News) is a snapshot; only its workflow columns change and its people go to
  `NULL` (account erasure). The Event's and the Season's deletion still
  clears its `event_id`, `season_id` (their `ON DELETE SET NULL`): the guard
  lets that change through when a trigger makes it (`pg_trigger_depth() >
  1`, the foreign key's action), never when a statement does.
- **A version moves only along the workflow** (`news_versions_transition`):
  `draft` → `leader_review`, `in_review` or (a restrictive change) `live`;
  `leader_review` → `in_review`, `returned`, `rejected`, `withdrawn`,
  `dropped`; `in_review` → `approved`, `returned`, `rejected`, `withdrawn`,
  `dropped`; `approved` → `live`, `withdrawn`; `live` → `superseded`. No
  version comes back to `draft`; a version is written as a draft (or live
  only as a restrictive change, `news_versions_guard`).
- **Nothing unapproved goes out** (`news_versions_approval_check`,
  `news_versions_approval`): `approved`, `live` and `superseded` need an
  `approval`, set once: by YK's decision (`in_review` → `approved`, with
  `decided_at`) or by a restrictive change of the live version. YK's terms
  never change after it. `news_version_publishable(version)` is what the
  publisher's outbox (ticket 10) checks every job with.
- **A restrictive change only narrows** (`news_versions_restricted`,
  `news_version_narrows`): its title, summary, body, links, call to action,
  Event, Season, form, related Teams, tags, credits and search texts are
  those of the version it narrows (its share image may go).
- **The pointers** (`news_pointers`, checked at commit): the draft names a
  draft, the pending version one waiting (`leader_review`, `in_review`,
  `approved`), the live one a live version with an approval; a record has at
  most one live version (`news_versions_one_live_idx`) and points at it.

## Who

Decided in `internal/news` from what core reads from Keycloak now with its
own service account (the team workspace's reads: the owner Team by id with
the Groups above it, the caller's direct Groups), never from the token's
paths, and from Privileged's answer (`authz.TypeNews`).

| | Writes (create, edit the draft, trash) | Reads |
|---|---|---|
| Leader or coordinator of the owner Team, or of a Team above it (`authz.Policy.Manages`; a protected Team's Leaders are not) | every News of the Team | every News of the Team |
| Member of the owner Team (its Group or a Group under it), Team setting `members` | their own drafts | their own |
| Member, setting `leaders` (the default) | nothing: `403 news_member_authoring_off` | their own |
| Another Team's Leader or member, a Sub-team's Leader on the Team above (unless a member there) | nothing | nothing: `404` |
| `news:manage` (ADMIN, YK) | every News, the club's included | every News |
| `news:approve` (ADMIN, YK) | nothing more: approves, returns, rejects (Transitions) | every News |
| DK, `global:read` | nothing as DK (no approval, no management): `403 news_not_writable`. A DK member who leads a Team, or is a member of one that lets members write, writes that Team's News on that ground like anyone (ADR-0077 karar 7) | every News |
| a service account | nothing | nothing |
| no token | `401` | `401` |

A News of another Team is `404`, not `403`, to whoever may not read it. A
Leader who stops being one writes no more at once (core forgets its
membership reads on its own writes; a console change is seen within the
minute). The club's News is `news:manage`'s alone. The roles `news:manage`
and `news:approve` are core client roles mapped to ADMIN and YK (ticket 06);
until Keycloak has them, the `groups` role mode (the default) reads the
Privileged Groups, as for every other role.

## Team setting: "Haber yazabilenler"

`PUT /v1/groups/{id}/settings` `{"newsMemberAuthoring": "leaders" | "members"}`,
beside the other Team settings ([team-delegation.md](team-delegation.md#team-settings)):
the Group attribute `team_news_member_authoring`. Written by the Team's
Leader, a Leader of a Team above and Privileged; a protected Group is
Privileged's (`403 protected_group`); each change is a `group.attributes`
row of the Team audit record with its old and new value. Only `members`
opens it; a missing or unknown value is `leaders`. Each Team has its own:
the Team above does not open its Sub-teams. Closed again, the members'
drafts stay; their authors read them and edit them no more (ticket 09: they
are not submitted; what a Leader already holds stays in their queue).

## Routes

Every route is `Cache-Control: no-store`. A News answer carries
`ETag: "<revision>"`.

| Route | What |
|---|---|
| `POST /v1/news` | `{kind, ownerTeamId?, title, …fields}` → `201` with the News and its first draft. Surfaces left out are the default (the owner Team's own sites, `ana-site`, `uygulama`); a duyuru's `expiresAt` left out is 30 days after its publication (or now). A `created` audit row. |
| `GET /v1/news?view=&state=&team=&kind=&season=&limit=&cursor=` | `{items, nextCursor}`, the latest change first, 50 a page (at most 100). `view`: `mine` (the default: the caller's own), `team` (the Teams the caller leads and those below), `review` (members' versions waiting for a Leader: the caller's Teams; every Team's for YK), `queue` (versions waiting for YK: `news:approve`, else `403 news_view_not_allowed`), `all` (YK, DK, else `403 news_view_not_allowed`). `state` is the state an answer shows: the latest version's (the draft, else the waiting one, else the live one) or `trashed`; the trash is left out otherwise. An item also carries `pendingState` (the waiting version's), by which `review` and `queue` list. |
| `GET /v1/news/{id}` | the News with its `draft`, `pending` and `live` versions, `ownerTeam`, `state` and `can` (`read`, `write`, `trash`, `leaderReview`, `approve`, `manage`). |
| `PATCH /v1/news/{id}/draft` | A JSON merge patch (RFC 7396) over the draft with `If-Match`: a field left out keeps its value, `null` clears it, an object merges, a list is replaced whole. Without `If-Match` (or with `*` or a weak tag) `428 news_if_match_required`; any other tag than the current revision's `412 news_version_conflict`. `kind` and `ownerTeamId` are `422 news_kind_immutable`; an unknown field `400 invalid_body`. With no draft (the last version submitted or live) the patch starts a new draft from what that version shows (an approved one with YK's terms; its change note left behind); the live version stays live. An archived News is `409 news_archived`. Autosave writes over the one draft and writes no audit row. |
| `POST /v1/news/{id}/trash` | A News never published and not waiting for a decision goes to the trash (`If-Match` optional): `409 news_not_trashable` otherwise, `409 news_trashed` twice. A `trashed` audit row. The trash is purged after 30 days (ticket 18); a News in it is read but not edited. |
| `GET /v1/news/{id}/preview?version=latest\|draft\|pending\|live` | The version as its readers would get it (`news.Projection`): the byline (the owner Team's code and name, "SKY LAB" for the club), the owner Team's and related Teams' codes, the slug (fixed, else what the title would get now), the surfaces with their names, the canonical address. No person, no workflow field. Whoever reads the News. |

A write (`POST`, `PATCH`) over 512 KiB is `413 news_body_too_large`,
refused before it is read. A write's answer carries `warnings` when it took
something out of what was sent: `news_body_images_removed` (`field: body`,
`count`) for images the body may not show.

## Checks (spec §4.1, §4.4, §5)

- Texts: trimmed, no control characters; the limits above; `title`
  required.
- `links[].url`, `cta.href`: `https`, `http` or `mailto`, absolute, at most
  2048; `formUrl` `https`/`http`. core never fetches them
  (`422 news_link_invalid`).
- `eventId`: a published (or cancelled) Event, not a draft, not archived
  (`422 news_event_not_published`); `seasonId`: a Season that is not
  archived (`422 news_season_invalid`); `relatedTeamIds`, `ownerTeamId`:
  Teams (`422 news_team_invalid`). Checked when they change.
- `surfaces`: keys of the register; a Team's author adds only the Team's own
  sites and those open to everyone, `news:manage` any
  (`422 news_surface_not_allowed`). One that is already there (YK added it)
  stays through a Leader's edit.
- `publishAt` at most 90 days ahead; in the past only `news:manage` (an
  import); `expiresAt` after the publication, required on a duyuru
  (`422 news_expires_required`); `featuredUntil` is `news:approve`'s
  (`403 news_featured_not_allowed`), within 30 days. Checked when they
  change (`422 news_schedule_invalid`).
- `email`: `format` `full` or `summary`; a request names every member or at
  most 20 Teams (ticket 12 checks the audience and sends).
- Media (`cover`, `gallery`, `bodyImages`, `attachments`,
  `seo.ogImageMediaId`): see [Media](#media). A cover's missing `alt` is the
  submission's refusal (`news_alt_required`, `news.AltRequired`, ticket 09),
  not a draft's.

**Body.** Cleaned when written with bluemonday to `p, br, strong, em, s,
code, pre, h2, h3, ul, ol, li, blockquote, a[href], hr, img[src, alt],
figure, figcaption`; `a` only to `https`, `http`, `mailto`; `script`,
`style`, `iframe`, `object`, `svg`, `math`, `template`, `noscript` go with
their content; every other attribute (`on*`, `style`, `class`) and relative,
`javascript:` and `data:` addresses go. An `img` stays only with an `https`
address that is the `page` address of one of this version's own `news_image`
Media (its cover, a gallery photo, a body image) and a non-empty `alt`.
Readers clean again.

**Slug.** `news.Slugify`: Turkish letters in ASCII (`Çağrı Şenliği` →
`cagri-senligi`), lower case, words joined by `-`, at most 80, `haber` for a
title without a letter; unique with `-2`, `-3`, … against core's slugs.
Fixed at the first approval (ticket 09).

## Media

Two Media purposes (`config/media-purposes.json`, ADR-0052's 2026-12-02
addendum), both public and attached by core:

| Purpose | What | Types | Max | How |
|---|---|---|---|---|
| `news_image` | cover, gallery photo, body image, share image | JPEG, PNG, WebP, GIF (no SVG) | 10 MiB | `POST /v1/media` with `purpose`; re-encoded (2560 px; EXIF, GPS and every other metadata gone), `card` 400 px and `page` 1200 px |
| `news_file` | attachment | PDF only | 50 MiB | Direct upload (`POST /v1/uploads`); opened only once the malware scan finds it clean |

An Office document or a ZIP is never a public News attachment (a hard
ceiling, `ErrCeilingNewsFile`): it is attached as a PDF. Another type is
`415 type_not_allowed`.

**Who uploads.** The rule `news_author`: a person who writes News now
(`news:manage`, a Leader or coordinator of a Team, a member of a Team whose
setting is `members`: the capabilities' `writableTeams`), read from
Keycloak. A member of a Team that keeps News to its Leaders, DK as such, a
service account, and everyone while `NEWS_WORKFLOW` is off: `403
purpose_forbidden`. No token: `401`. A Media nothing links expires after
its purpose's 24 hours. `news_file` also needs `news_file` in
`MEDIA_DIRECT_UPLOAD_PURPOSES` and the malware scanner (`MEDIA_CLAMAV_ADDR`);
without them it is `422 purpose_not_available`.

**What a version may name** (`news.MediaCheck`, core's `news.MediaLookup`):
a `news_image` (cover, `gallery`, `bodyImages`, `seo.ogImageMediaId`) or a
`news_file` (`attachments`) that can still be linked (not archived, not
purged, not expired) and that the writer uploaded themselves, or that a
version of the same News already links (the Leader editing a member's
draft, a restore). Anything else (another person's Media, another
purpose's, an image as a file or a file as an image, one that does not
exist) is the same `422 news_media_invalid`, which says nothing of whose it
is. A file the scan rejected is `422 news_media_rejected`. Checked on every
write.

**The body's images.** `bodyImages` are the ids of the images the body
shows besides the cover and the gallery; an `img` stays only when its `src`
is the `page` address of one of the version's images and it has an `alt`.
A write keeps in `bodyImages` only those the cleaned body still shows.

**Warnings** on a write's answer (none refuses a draft):
`news_alt_missing` (gallery photos without `alt`, `count`),
`news_alt_is_file_name` (an `alt` that only repeats the file's name),
`news_file_scanning` (attachments still being scanned: no reader gets them
until clean; a file's address is empty until then), beside
`news_body_images_removed`.

**Links and retention** (migration `20261203183000`). Whenever a version is
written with its Media fields, the database makes `news_version_media` hold
exactly what they name and writes each row's Media attachment (owner
`news_version`, role `news_cover`, `news_gallery`, `news_body`, `news_og`,
`news_attachment`) in the same statement: whoever writes a version (the
draft routes, the workflow, a restore) links its Media, and a version
cannot name a Media it does not link. A Media stays while a version links
it (ADR-0062's 2026-12-02 addendum: "bağlı sürüm durdukça"). When no
version links it any more (the draft dropped it; the version was deleted
by the retention sweep or the trash's purge, ticket 18) it is detached and
purged 7 days later ("kaldırılan görsel 7 gün içinde"); the other purposes
keep their 30 days. A News in the trash keeps its links until the purge
(30 days), so its Media go at most 7 days after it. Down refuses while a
version links a Media.

**Known limit** (spec §10.5): `news_image` is a public purpose; a draft's
image has an address no one can guess, but it opens before the News is
published. Only an approved version's addresses go to inscribed (ticket
10), and a file only once it is clean.

## Surfaces

`config/news-surfaces.json`, carried in the binary and checked at startup:
key, name, the site's root and its News pages by kind (`paths`:
`haber` `/haberler/{slug}`, `duyuru` `/duyurular/{slug}`; none for a site
without News pages of its own), the Team codes that target it (a Team whose
path names the code: the Team, a Team or area above it), or `everyone`.
The Team codes are the Site editor rule's (CONTEXT, ADR-0056's addendum).
First list: `ana-site`, `uygulama` (everyone), `artlab` (`AIRLAB`,
`ARTLAB`), `yildizjam` (`GAMELAB`, `YILDIZJAM`), `skydays` (`SKYSEC`,
`SKYDAYS`; not our site, no pages), `arge` (the `ARGE` area; no News pages
yet). `gecekodu` comes with ticket 22. The canonical address is the owner
Team's own site when targeted and it has News pages, else the main site
when targeted, else none. The roots are production's; the sandbox's and
which sites have pages are ticket 10's.

## Capabilities

`GET /v1/users/me/capabilities` → `news`: `mode`, `writableTeams` (each Team
with `basis` `leader` or `member`), `reviewTeams` (the Teams the caller
leads), `canApprove`, `canManage`, `canReadAll`, `surfaces` (those the
caller may target). A hint; every request is decided again. A Team that
cannot be read answers none and is logged.

## Problem codes

| Status | `code` | Meaning |
|---|---|---|
| 403 | `news_not_writable` | the caller writes no News of this Team (or the club's) |
| 403 | `news_member_authoring_off` | a member of the Team, which keeps News to its Leaders |
| 403 | `news_featured_not_allowed` | `featuredUntil` is YK's |
| 403 | `news_view_not_allowed` | `view=queue` or `view=all` |
| 409 | `news_trashed` | the News is in the trash |
| 409 | `news_not_trashable` | published or waiting for a decision |
| 412 | `news_version_conflict` | `If-Match` names an older revision |
| 422 | `news_field_invalid` | a field's value or length (`field` names it) |
| 422 | `news_link_invalid` | an address that is not `https`/`http`/`mailto` |
| 422 | `news_surface_not_allowed` | a surface the caller may not target, or none such |
| 422 | `news_event_not_published`, `news_season_invalid`, `news_team_invalid` | a link to something that is not there |
| 422 | `news_schedule_invalid`, `news_expires_required` | the times |
| 422 | `news_media_invalid` | a Media the version may not name |
| 422 | `news_media_rejected` | an attachment the malware scan rejected |
| 422 | `news_kind_immutable` | `kind` or `ownerTeamId` in a patch |
| 413 | `news_body_too_large` | a write over 512 KiB (`max`) |
| 428 | `news_if_match_required` | a draft write without one ETag |
| 503 | `directory_unavailable` | Keycloak could not be read; nothing was decided |
| 403 | `news_not_reviewer` | the Leader's review is the owner Team's Leaders' (and those above them) and YK's |
| 403 | `news_not_approver` | YK's decision (`news:approve`) |
| 403 | `news_not_withdrawable` | only its submitter or the Team's Leaders take a version back; an approval waiting for its time, those who restrict |
| 403 | `news_restrict_not_allowed` | narrowing or unpublishing is the Team's Leaders' and YK's |
| 403 | `news_archive_not_allowed` | archiving is `news:manage`'s |
| 404 | `news_version_not_found` | no such version number |
| 409 | `news_not_pending` | no version waits for this decision (decided already: two decisions at once, one wins) |
| 409 | `news_version_changed` | the decision names another version than the one waiting |
| 409 | `news_no_draft` | nothing to submit |
| 409 | `news_no_change` | the draft, or the narrowing, changes nothing readers see |
| 409 | `news_featured_limit` | five News are featured already (`field: featuredUntil`) |
| 409 | `news_not_published` | restricting or unpublishing a News not on the surfaces |
| 409 | `news_archived`, `news_not_archived` | the archive |
| 409 | `news_slug_unavailable` | no free address for the title (fifty tried) |
| 422 | `news_incomplete` | a submission misses a title, summary, body or surface (`field`) |
| 422 | `news_alt_required` | a cover without an alternative text, at submission |
| 422 | `news_change_note_required` | a change of a published News says what changed |
| 422 | `news_note_required` | returning and rejecting say why |
| 422 | `news_not_restrictive` | `/restrict` asked for more than a narrowing |
| 422 | `news_email_not_requested` | YK approves an e-mail the version did not ask for |

## Transitions

Every transition is decided on the record as it is locked (`FOR UPDATE`) in
its own transaction and writes there its `news_events` row (with the actor,
the basis, the Team the right came from and the News's owner Team), its
notices and the publisher's job: a row that cannot be written undoes the
transition. Each adds one to the record's revision and answers the News as
`GET /v1/news/{id}` does, with its `ETag`. A News of another Team is `404`
to whoever may not read it; DK, who reads every News, is `403` on each.

| Route | Who | From | To | Audit row |
|---|---|---|---|---|
| `POST …/submit` (`If-Match` required; `{note?}`) | whoever writes the draft | a draft that is complete: title, summary, body, a surface, the cover's `alt` (`news.AltRequired`), a duyuru's end still ahead, a `changeNote` once published; its Media checked again (a file the scan rejected since: `422 news_media_rejected`, a Media gone: `422 news_media_invalid`) | a member's: `leader_review`; a Leader's, YK's, ADMIN's: `in_review`. A version waiting is replaced (`withdrawn`; an approval waiting drops). A change of the live News that only narrows it goes live at once when the author may restrict (below) | `submitted` (or `restricted`); `withdrawn` / `approval_dropped` for the replaced one |
| `POST …/withdraw` (`{note?}`) | its submitter, the Team's Leaders, `news:manage`; an approved version waiting for its time: those who restrict | `leader_review`, `in_review`, `approved` | `withdrawn`; the version comes back as the draft | `withdrawn` / `approval_dropped` |
| `POST …/review/forward` (`{versionId, note?}`) | the owner Team's Leaders and those above, YK (`news:manage`, `news:approve`) | `leader_review` | `in_review` | `forwarded` |
| `POST …/review/return`, `…/review/reject` (`{versionId, note}`, note required) | the same | `leader_review` | `returned`, `rejected`; back as the draft | `leader_returned`, `leader_rejected` |
| `POST …/approve` (below) | `news:approve` (YK, ADMIN), their own submission too | `in_review` | `approved`; `live` at once when its time has come or it has none | `approved` (`selfApproved`, surfaces, e-mail decision), `published` |
| `POST …/return`, `…/reject` (`{versionId, note}`, note required) | `news:approve` | `in_review` | `returned`, `rejected`; back as the draft | `returned`, `rejected` |
| `POST …/restrict` (`{surfaces?, expiresAt?, endFeatured?, withdrawEmail?, note?}`) | those who restrict: the Team's Leaders and those above, YK, ADMIN (not a member author, not DK) | published | a new `live` version (`approval: restricted`); an approval waiting for its time drops (it was given against the version narrowed) | `restricted`, `approval_dropped` |
| `POST …/unpublish` (`{note?}`) | those who restrict | published | `publication: unpublished`; an approval waiting drops | `unpublished` |
| `POST …/archive`, `…/unarchive` (`{note?}`) | `news:manage` | any (the trash aside) | archived: a version waiting comes back as the draft, an approval waiting drops, a published News leaves the surfaces; unarchived, a published News comes back `unpublished` (republishing is a submission and YK's approval) | `archived`, `unarchived` |
| `POST …/versions/{n}/restore` (`If-Match` required) | whoever writes the draft | any version | the draft (over the one there is) | `version_restored` |

A decision names the version it decides (`versionId`): another one waiting
is `409 news_version_changed`, none `409 news_not_pending` (two YK approvals
at once: one `200`, the other `409`). A returned, rejected, withdrawn or
dropped version is never lost: it comes back as the draft when the News has
none (a Media gone since it was written, archived, purged or rejected by
the malware scan, is left out: the draft could not link it), and `GET
/v1/news/{id}` answers it as `lastDecided` with its note. A Media a
transition cannot link any more is `422 news_media_invalid`, never a
`500`. A
Leader who stops leading writes no more; what waits for the Team stays and
its Leaders decide (ADR 0099 karar 6). With the Team's setting closed again,
a member's draft is not submitted (`403 news_member_authoring_off`); what
already waits for the Leader stays, and its submitter may take it back.

**YK's approval** `{versionId, surfaces?, email?: {approved}, publishAt?,
featuredUntil?, note?}`: the surfaces a non-empty part of those asked
(`422 news_surface_not_allowed` otherwise: YK narrows, never adds); the
e-mail kept or taken off, never added (`422 news_email_not_requested`);
`publishAt` and `featuredUntil` replace the version's (left out: as written;
`null`: at once, not featured): the time at most 90 days ahead and before
the version's end, the featuring within 30 days of the publication and at
most five News featured at once (`409 news_featured_limit`, counted under a
lock). They are YK's terms (`approved_*`): what readers see and the
publisher writes, never the content's own (`Version.Terms`). The approver is
`selfApproved` when they submitted the version or wrote it. The slug is
fixed at the first approval: `Slugify` of the title, unique with `-2`, `-3`,
…; two first approvals of one title at once meet at the unique index, and
the second takes the next (a savepoint keeps the transition).

**Restrictive and expansive** (spec §7.3, `news.Classify`): a change of the
live News that only narrows it (a surface off, the end brought earlier or
set, the featuring ended or shortened, the cover, a photo, a body image or
a file taken off, the e-mail request withdrawn) goes live without YK, and an
approval waiting for its time drops (spec §7.4); anything else
(a text, a link, a call to action, an image or file added or changed, a
surface added, the end moved later or cleared, an e-mail request made or
changed, the publication time) is a new version that waits for YK while the
live one stays. The change note is not content. core decides; nothing the
client says about the change is read. Every field of the content is
compared (a test reads them from the struct: a field added later fails it
until it is placed).

## History and audit

| Route | What |
|---|---|
| `GET /v1/news/{id}/versions` | `{items}`: every version, the latest first, without its body (number, state, approval, title, change note, its terms' surfaces, who submitted, reviewed and decided, when, the note) |
| `GET /v1/news/{id}/versions/{n}` | the version with its `terms` |
| `GET /v1/news/{id}/diff?from=&to=` | `{from, to, changes: [{field, from, to}], classification: {restrictive, expansive}}`: their terms, field by field |
| `GET /v1/news/{id}/events` | `{items}`: the audit rows, oldest first |

Whoever reads the News reads them: its Leaders, its author, YK, ADMIN, DK.

## Scheduler

One loop (`Service.RunScheduler`, every 30 seconds; `Pass` once) runs on
every core; each record it takes is locked with `FOR UPDATE SKIP LOCKED`, so
two cores never take the same one. The clock is the service's (`Options.Now`,
injected in tests).

- An **approved** version whose time came goes **live** (the live one before
  it `superseded`; `published` row, an `upsert` job). Only an approval gets a
  version there: a version waiting for YK whose time passed stays waiting,
  and when YK approves it goes live at once and its submitter is told it was
  late.
- A published News **past its end** leaves the surfaces (`expired_at`,
  `expired` row, an `archive` job).
- A **featuring** ends at its time (`featured_ended` row, an `upsert` job).
- A version waiting **48 hours** (since its submission, or since the Leader
  forwarded it) is reminded once to its Leaders or YK; after **seven days**
  it is `dropped` and comes back as the draft (`dropped` row, a notice to
  its submitter).
- Then the due notices go out, and those done 30 days ago are deleted.

A record whose step fails (its transaction undone) is logged, counted
(`kind="failed"`) and passed over until the next pass; the other records,
the other steps, the notices and the pruning go on.

Counters at `/v1/metrics` while the switch is on:
`skylab_news_transitions_total{kind}` (published, expired, featured_ended,
reminded, dropped, restricted, unpublished, failed) and
`skylab_news_notices_total{kind,outcome}`.

## Publisher's jobs (ticket 10)

`news.Outbox.Enqueue(ctx, tx, news.Publication)` runs in the transition's
transaction: `upsert` (a version went live: approval, restrictive change,
featuring's end), `archive` (unpublished, expired, archived) with the
reason and the version. A job names only a version
`news_version_publishable()` holds for; the publisher reads it
(`Store.Version`, `Version.Terms`, `Projection`) and writes the whole
record. Until ticket 10 the service keeps none (`NoOutbox`): the record's
pointers, `publication` and the audit rows say what it has to catch up
with.

## Notices (spec §7.5)

Written with the transition in `news_notices` (kind, News, version,
audience: the owner Team's Leaders, the approvers, or one person) and sent
by the scheduler through `news.Notifier` (Notify, ADR-0070), one
notification per batch:

| Kind | Template key | To | When |
|---|---|---|---|
| `review_requested` | `news.review-requested` | the owner Team's Leaders | a member's version waits; 15 minutes gathered into one |
| `approval_requested` | `news.approval-requested` | `news:approve` | a version waits for YK; 15 minutes gathered |
| `reminder` | `news.reminder` | the Leaders or YK | 48 hours waiting |
| `decided` | `news.decided` | the submitter (not when they decided) | forwarded, approved (`late` when its time had passed), returned, rejected |
| `dropped` | `news.dropped` | the submitter | seven days |
| `published` | `news.published` | the submitter | live |
| `restricted` | `news.restricted-digest` | `news:approve` | restrictive changes and unpublishing, gathered until 09:00 Europe/Istanbul |

`news.sync-failing` is the publisher's (ticket 10). The templates and the
`Notifier` (resolving a Team's Leaders and the approvers to people, sending
by subject) are ticket 13's; until then core logs each batch and counts it
`unsent`. A batch Notify refuses is tried again (1 minute, doubling, at most
an hour) and given up after a day (`failed`).

## For the next tickets

- **10 (publisher):** implement `news.Outbox` with `news_publications`
  (its rows checked with `news_version_publishable`) and pass it as
  `Options.Outbox`; `Projection` maps a version to inscribed's record (spec
  §4.2) and shows its terms; `news.inscribed_*` and `published_slug` are its
  columns. A `news_file` still `scanning` may be submitted and approved, but
  the publisher sends only a file whose address is served (`MediaRef.URL`).
- **11 (Media, the rest):** "Görseli kaldır", the person mark (`personFocus`,
  `consentConfirmed`) and the Team's media library (spec §10.6). A submitted
  version stays frozen: a removal is recorded on its own
  (`news_media_removals`: Media, News, who, why, when), the version's links
  leave the removed Media out, the publisher never publishes it, its link is
  detached and it is deleted within seven days. The person mark is checked
  at submission (`complete`).
- **12 (publish and e-mail):** the approved e-mail is `approved_email` of
  the live version (`Version.Terms().Email`); the member's audience chosen at
  the Leader's forward is not taken yet (`review/forward` takes `versionId`
  and `note`).
- **13 (Notify):** seed the templates above and implement `news.Notifier`.
- **14, 15 (panel):** `can` (`submit`, `withdraw`, `forward`, `decide`,
  `restrict`, `unpublish`, `archive`, `unarchive`), `publication`,
  `pendingState`, `lastDecided`, the history and audit routes.
- **18 (retention and erasure):** never-published versions a year after
  their last change; trashed News (with their Media) after 30 days;
  `news_events` three years; account erasure sets `news.created_by`,
  `trashed_by`, `unpublished_by`, `archived_by`, the versions' `*_by`
  columns (`submitted_by`, `leader_reviewed_by`, `decided_by` among them),
  `decision_note` and `news_events.actor_id`/`note` to `NULL` ("Silinmiş
  kullanıcı"), deletes the person's never-submitted drafts and their
  `news_notices`, and leaves inscribed alone (no person there). A
  restrictive version names the one it narrowed
  (`restricted_from_version_id`, no `ON DELETE`): a sweep deletes the
  narrowing with it or first. Done notices are deleted after 30 days by
  the scheduler.

## Against the industry

Matches: drafts stay in the management store and only the published
version is delivered (Contentful's Delivery API, Ghost's Content API); the
rule is enforced on the server, never in the client (Sanity's workflow
warning); a Team's owner opens writing to its members (Microsoft Teams'
"owners and members", Drupal Group); optimistic concurrency with `ETag` and
`If-Match` (`412`; `428` without it, RFC 6585) and JSON merge patch (RFC
7396), as Microsoft Graph and the Azure REST guidelines use; server-side
HTML allowlist sanitization (OWASP). Deviations: a Team's News is invisible
(`404`) rather than forbidden to outsiders (Graph answers `404` too, GitHub
as well); a member's own draft stays readable to them after the Team closes
member writing, but not editable (SharePoint keeps a contributor's draft
editable while they keep the right; here the right is gone with the
setting); and DK as such writes nothing, while a DK member keeps their own
Team's rights (ADR-0077 karar 7, Entra's Global Reader with a separate
group membership).

The workflow: the live version stays while a change waits (Drupal's forward
revision); a scheduled version is published by a job at its time, only once
approved (Contentful's scheduled actions); a restored version is a new draft
that goes to approval again (SharePoint); featuring is bounded and ends by
itself (SharePoint boost, at most ten there, five here); the reviewer is a
group, any member approves (Microsoft Entra access reviews' group
reviewers). Deviations: YK approves its own submission and the record says
so (Contentful's admins skip the workflow instead; ADR 0099 karar 7); a
change that only narrows a published News needs no approval (SharePoint's
page approval sends every change; ADR 0099 karar 8); YK narrows the
surfaces and the e-mail at approval (Viva Amplify has no partial approval).

