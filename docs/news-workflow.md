# News workflow (foundation)

News (haber and duyuru) is written, versioned and approved in core; its
published form lives in inscribed's `news` collection, the one place the
sites, SkyApp and Notify read ([ADR 0099](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0099-news-is-written-and-approved-in-core-and-core-alone-publishes-it-to-inscribed.md) in e-skylab). A draft, and a version
waiting for a decision, never leaves core. This document covers the
foundation (the records, who writes them, the Team setting, the draft
routes), the workflow (submission, the Leader's review, YK's approval, the
restrictive change, the schedule, the audit routes and the notices) and the
publisher (the outbox, inscribed's record, the consistency check). The Media
purposes, "publish and e-mail" and [retention and
erasure](#retention-and-erasure) build on it.

## Switch

`NEWS_WORKFLOW`: `off` (the default; every route below answers `404`, the
capabilities' `news.mode` is `off`) or `on`. Any other value stops startup,
and so does `on` with `TEAM_DELEGATION` off: a News's Leaders are Team
managers. The Team setting below is taken and answered only while the
switch is on, as the team workspace's settings follow theirs.

## Records (migration `20261203120000`)

| Table | What |
|---|---|
| `news` | A News: `kind` (`haber`, `duyuru`; never changes), `owner_team_group_id` (the owner Team's Keycloak Group id; `NULL` is the club, SKY LAB), `slug` (fixed at the first approval), `source` (`panel`, `skyapp`, `import`, `system`), `created_by`, `revision` (the entity tag), the pointers `draft_version_id`, `pending_version_id`, `live_version_id`, inscribed's side (`published_slug`, `inscribed_version`, `inscribed_state` `none`/`live`/`archived`, `inscribed_synced_at`; only the publisher writes them), and `unpublished_*`, `archived_*`, `trashed_*`. |
| `news_versions` | A version: `number` (1, 2, …; a deleted one's is not given again while an audit row names it), `state`, every field of the version (`title` ≤ 120, `summary` ≤ 280, `body` sanitized HTML, `cover`, `gallery` ≤ 40, `attachments` ≤ 10, `links` ≤ 10, `cta`, `event_id` → `events`, `season_id` → `seasons`, `form_url`, `related_team_ids` ≤ 10, `tags` ≤ 8, `surfaces`, `publish_at`, `expires_at`, `featured_until`, `seo`, `credits`, `email`, `change_note`) and the workflow's columns (`submitted_*`, `leader_reviewed_*`, `decided_*`, `decision_note`, `self_approved`, `approved_surfaces`, `approved_email`). One draft per News; a pointer names only a version of its own News. |
| `news_version_media` | A version's Media by role (`cover`, `gallery`, `attachment`, `body`, `og`) and place, each `media_id` a Media (foreign key). Written by the database from the version's own fields (see [Media](#media)). |
| `news_events` | The audit record, append-only: kind, News, version, actor, basis (`leader`, `member`, `manager`, `approver`, `system`, `import`), the Team it was done for, source, surfaces, e-mail decision, `self_approved`, note, the publisher's result, the request's id, and the News's owner Team when it was written (`owner_team_group_id`: a Team's record stays readable by Team after the trash's purge). The Team "it was done for" (`actor_via_group_id`) is the Group the right came from: for a Leader the Team whose Leader group grants it (the owner Team or one above it), for a member the owner Team, none for `news:manage`. A row is never changed but to drop its person (`actor_id`, `note` to `NULL`: account erasure) and is deleted only by the retention sweep. No foreign key: a row outlives its News. |

A write's `source` (the News's on create, each audit row's) comes from the token's client (`azp`), one table in `internal/news/source.go`: `skyapp` → `skyapp`, every other client (core-frontend's panel, an unknown one) → `panel`; an import is `import`, the scheduler and publisher `system`. Audit only: no right reads it.

The workflow's migration (`20261204120000`) adds `news.expired_at` (the live
version's end passed and the scheduler took the News off the surfaces), the
versions' `approval` (`approved` by YK, or `restricted`: a narrowing of the
live version `restricted_from_version_id`, which needs none), YK's terms
`approved_publish_at` and `approved_featured_until` beside `approved_surfaces`
and `approved_email`, `published_at`, `reminded_at`, `featured_ended_at`, and
`news_notices` (below). The publisher's (`20261205130000`) adds
`news_publications` (the outbox), `news_consistency_checks`, the record's
`inscribed_digest` and `sync_failing_since`, and the notice kinds
`sync_failing` and `sync_drift` ([Publisher](#publisher)); `20261205120000` makes the
narrowing check hold the Media and the terms too (below). `20261224610000`
adds `news_mail_outbox`, the versions' `leader_email` and `email_due`, and the
notice kind `mail_failed` ([E-mail](#e-mail)). `20261224900000` adds the
versions' `others_wrote` ([Retention and erasure](#retention-and-erasure));
its down refuses while a version says it, and a code rollback needs none, but one step before core is
upgraded again (there).
`20261225300000` adds `news_mail_totals` ([Measures](#measures)),
`20261225310000` `urls.news_id` and `news_click_days` ([Short link](#short-link)),
and `20261225310100` fills both from the links and the clicks there are.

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
  publisher's outbox checks every job with.
- **A restrictive change only narrows** (`news_versions_restricted`,
  `news_version_narrows`): the version it narrows went out (an approval,
  `live` or `superseded`); its title, summary, body, links, call to action,
  Event, Season, form, related Teams, tags, credits and search texts are
  that version's; its gallery, attachments and body images are that
  version's with some left out, in their order, each item unchanged
  (`news_jsonb_subsequence`, as `news.Classify`), its cover and share image
  the same or none, its
  surfaces (its own and its approved ones) a part of that version's terms,
  its end the same or earlier (or set where there was none), its featuring
  the same or shorter (none once that version's ended), its e-mail the same
  or none, its publication time the same (`20261205120000`).
- **The pointers** (`news_pointers`, checked at commit): the draft names a
  draft, the pending version one waiting (`leader_review`, `in_review`,
  `approved`), the live one a live version with an approval; a record has at
  most one live version (`news_versions_one_live_idx`) and points at it.
- **A publisher's job names only a version that may go out**
  (`news_publications_publishable`, `news_version_publishable()`): a
  draft's or a version in review's job is refused; a job names a version of
  its own News (`news_publications_version_fk`), an upsert names one, and
  a job is written once (`news_publications_job`: only its progress
  changes).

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
| DK, `global:read` | nothing as DK (no approval, no management): `403 news_not_writable`. A DK member who leads a Team, or is a member of one that lets members write, writes that Team's News on that ground like anyone ([ADR 0077](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0077-dk-reads-everything-and-writes-nothing.md)) | every News |
| a service account | nothing | nothing |
| no token | `401` | `401` |

A News of another Team is `404`, not `403`, to whoever may not read it. A
Leader who stops being one writes no more at once (core forgets its
membership reads on its own writes; a console change is seen within the
minute). The club's News is `news:manage`'s alone. The roles `news:manage`
and `news:approve` are core client roles mapped to ADMIN and YK;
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
drafts stay; their authors read them and edit them no more (they
are not submitted; what a Leader already holds stays in their queue).

## Routes

Every route is `Cache-Control: no-store` but two: the public
`GET /v1/news/featured?surface=` and `GET /v1/news/surfaces`, each with the
header its row names. A News answer carries
`ETag: "<revision>"`.

| Route | What |
|---|---|
| `POST /v1/news` | `{kind, ownerTeamId?, title, …fields}` → `201` with the News and its first draft. Surfaces left out are the default (the owner Team's own sites, `ana-site`, `uygulama`); a duyuru's `expiresAt` left out is 30 days after its publication (or now). A `created` audit row. |
| `GET /v1/news?view=&state=&team=&kind=&season=&limit=&cursor=` | `{items, nextCursor}`, the latest change first, 50 a page (at most 100). `view`: `mine` (the default: the caller's own), `team` (the Teams the caller leads and those below), `review` (members' versions waiting for a Leader: the caller's Teams; every Team's for YK), `queue` (versions waiting for YK: `news:approve`, else `403 news_view_not_allowed`), `all` (YK, DK, else `403 news_view_not_allowed`). `state` is the state an answer shows: the latest version's (the draft, else the waiting one, else the live one) or `trashed`; the trash is left out otherwise. An item also carries `pendingState` (the waiting version's), by which `review` and `queue` list; `publication` (as `GET /v1/news/{id}`); `failingSince` (the record's `inscribed.failingSince`, when its publication fails); and, when a version waits, `pending`: `{id, number, state, title, surfaces, emailRequested, changeNote, submittedBy?, submittedAt?, leaderReviewedBy?, leaderReviewedAt?, surfaceRequests?, surfaceOutcomes?}` (the surfaces and the e-mail the version itself asks for, `[]` and `false` when none). The page's `people` names its items' `createdBy`, `pending.submittedBy` and `pending.leaderReviewedBy` ([People](#people)). |
| `GET /v1/news/{id}` | the News with its `draft`, `pending` and `live` versions, `ownerTeam`, `state`, `can` (`read`, `write`, `trash`, `leaderReview`, `approve`, `manage`, the transitions', `removeMedia` and, here only, `withdrawEmail`), `emailSends` and `emailTeams` ([E-mail](#e-mail)) and `people`: the record's `createdBy` and the draft's, the waiting, the live and `lastDecided`'s `createdBy`, `updatedBy`, `submittedBy`, `leaderReviewedBy`, `decidedBy` ([People](#people)). Every write and transition that answers the News carries `people` too. |
| `PATCH /v1/news/{id}/draft` | A JSON merge patch (RFC 7396) over the draft with `If-Match`: a field left out keeps its value, `null` clears it, an object merges, a list is replaced whole. Without `If-Match` (or with `*` or a weak tag) `428 news_if_match_required`; any other tag than the current revision's `412 news_version_conflict`. `kind` and `ownerTeamId` are `422 news_kind_immutable`; an unknown field `400 invalid_body`. With no draft (the last version submitted or live) the patch starts a new draft from what that version shows (an approved one with YK's terms; its change note left behind); the live version stays live. An archived News is `409 news_archived`. Autosave writes over the one draft and writes no audit row. |
| `POST /v1/news/{id}/trash` | A News never published and not waiting for a decision goes to the trash (`If-Match` optional): `409 news_not_trashable` otherwise, `409 news_trashed` twice. A `trashed` audit row. The trash is purged after 30 days ([Retention and erasure](#retention-and-erasure)); a News in it is read but not edited. |
| `GET /v1/news/{id}/preview?version=latest\|draft\|pending\|live` | The version as its readers would get it (`news.Projection`): the byline (the owner Team's code and name, "SKY LAB" for the club), the owner Team's and related Teams' codes, the slug (fixed, else what the title would get now), the surfaces with their names, the canonical address. No person, no workflow field. Whoever reads the News. |
| `GET /v1/news/featured` | `{limit, items: [{id, kind, title, slug?, featuredUntil, publication}]}`: the News the five-at-once limit counts (featured now, or approved to be; `publication` `live` or `scheduled`), each once, the earliest end first: YK's decision screen shows "5'ten 3'ü dolu". Readers of every News (`news:approve`, `news:manage`, DK, `global:read`); others `403 news_view_not_allowed`. `slug` is the published record's, none before the first publication. |
| `GET /v1/news/featured?surface=` | The same shape, a surface's public read (SkyApp's strip: `surface=uygulama`): the News featured now on that surface and nothing else (live, its record live in inscribed, not archived, trashed, unpublished or expired, its featuring not ended; a featuring approved for later is not in it), at most five, the earliest end first, `publication` always `live`. No sign-in, the same to anyone; the rest of the News (summary, cover, body) is the surface's record, by `slug`. A budget per client address (120 a minute, `429 rate_limited`), `Cache-Control: public, max-age=300` and an ETag, as the sites' public Event reads. A key the register does not have: `400 invalid_query` (`param: surface`). |
| `GET /v1/news/surfaces` | `{items: [{key, name, url?}]}`: the whole [register](#surfaces) in its order, a surface the caller may not target included: the names the panel shows for any key. Any signed-in caller (`Cache-Control: private, max-age=300`); who may target which is the capabilities' `surfaces`. |

### People

An answer names people by id; its `people` gives their names:
`{"<id>": {"displayName": "Ad Soyad"}}`, read from core's accounts in one
read an answer (`news.AccountNames`). The name is the profile's first and
last name, trimmed; an account blocked or being erased (and the erased
subject) is `Silinmiş kullanıcı`; a person core has no row of, or whose
profile has no name, is not in it (the panel shows "—"). `people` is
always an object, `{}` when no one. Whoever reads the answer reads the
names: no other right. A failed read of the names fails the answer
(`500`), as the Team audit's names do.

A write (`POST`, `PATCH`) over 512 KiB is `413 news_body_too_large`,
refused before it is read. A write's answer carries `warnings` when it took
something out of what was sent: `news_body_images_removed` (`field: body`,
`count`) for images the body may not show.

## Checks

- Texts: trimmed, no control characters; the limits above; `title`
  required.
- `links[].url`, `cta.href`: `https`, `http` or `mailto`, absolute, at most
  2048; `formUrl` `https`/`http`. core never fetches them
  (`422 news_link_invalid`).
- `eventId`: a published (or cancelled) Event, not a draft, not archived
  (`422 news_event_not_published`); `seasonId`: a Season that is not
  archived (`422 news_season_invalid`); `relatedTeamIds`, `ownerTeamId`:
  Teams (`422 news_team_invalid`). Checked when they change. A Team's id
  is its Keycloak Group id: the Teams the caller writes for (`ownerTeamId`)
  are `news.writableTeams[].id` in `GET /v1/users/me/capabilities`
  ([Capabilities](#capabilities)), hidden Teams included; any listed Team
  (`relatedTeamIds`) is `id` in `GET /v1/teams` (`public_listing=true`).
- `surfaces`: keys of the register; a Team's author adds only the Team's own
  sites and those open to everyone, `news:manage` any
  (`422 news_surface_not_allowed`), and another Team's site to ask for it
  ([Another Team's site](#another-teams-site)). One that is already there (YK added it)
  stays through a Leader's edit: a site with a Team is asked as any other, and
  one without goes on to YK with the version.
- `publishAt` at most 90 days ahead; in the past only `news:manage` (an
  import); `expiresAt` after the publication, required on a duyuru
  (`422 news_expires_required`); `featuredUntil` is `news:approve`'s
  (`403 news_featured_not_allowed`), within 30 days. Checked when they
  change (`422 news_schedule_invalid`). An imported News (`source import`,
  `core-backend import-instagram -part news`, docs/instagram-import.md)
  is history: a duyuru's end is the post's, or none, and may have passed;
  the scheduler never takes an imported News off for its end.
- `email`: `format` `full` or `summary` (left out: a duyuru's full, a haber's
  summary); a request names every member or at most 20 Teams, whom the writer
  may choose ([E-mail](#e-mail)). Checked when it changes, and again as the
  version is submitted.
- Media (`cover`, `gallery`, `bodyImages`, `attachments`,
  `seo.ogImageMediaId`): see [Media](#media). A cover's missing `alt` is the
  submission's refusal (`news_alt_required`, `news.AltRequired`),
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
Fixed at the first approval.

## Media

Two Media purposes (`config/media-purposes.json`, [ADR 0052](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0052-media-declares-a-purpose-and-the-owner-decides-reads.md)), both public and attached by core:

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
it ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md): "bağlı sürüm durdukça"). When no
version links it any more (the draft dropped it; the version was deleted
by the retention sweep or the trash's purge) it is detached and
purged 7 days later ("kaldırılan görsel 7 gün içinde"); the other purposes
keep their 30 days. A News in the trash keeps its links until the purge
(30 days), so its Media go at most 7 days after it. Down refuses while a
version links a Media.

**"Görseli kaldır"** (migration `20261207120000`): `POST
/v1/news/{id}/media/{mediaId}/remove` (`{note?}`, `If-Match` optional)
takes a Media (a cover, gallery photo, body image, share image or
attachment) off the News at once and without approval: `news:approve` or
`news:manage` (YK, ADMIN; `can.removeMedia`), in any state but the trash
(an archived News too). A Media no version of the News links is `404
news_media_not_found`, one removed already `409 news_media_removed`, anyone
else `403 news_media_remove_not_allowed`. A submitted version's content
stays frozen; the removal is a row of its own (`news_media_removals`: the
News, the Media, the address the body showed it at, who, why, when). From
then on core reads every version of the News without it (the store leaves
it out of the cover, gallery, body images, attachments and share image);
the body keeps its text, frozen as it is, and what readers get (the
preview, the publisher's record) and the News's answers leave out its `img`
at that address. The
removal deletes the News's links of the Media in the same statement (a
trigger), so it detaches and is purged 7 days later unless another News
links it (only its uploader can have named it there); the link function
never links it to the News again, and `MediaCheck` refuses it to the News,
its uploader too (`422 news_media_invalid`). A `media_removed` audit row
(the note); a published News gets an `upsert` job (`media_removed`) and
inscribed holds it without the Media. A narrowing afterwards writes the
version read without it, which the database's narrowing check accepts (its
Media only lose items, its body is the same): a draft's write keeps the
body's `img` at a removed address as it is (never shown), so a draft from
the live version that only drops something still only narrows. The News's
answer gives whoever removes (`can.removeMedia`) `media`: every Media any
version links, with its roles (`cover`, `gallery`, `body`, `og`,
`attachment`), an older version's included.

**Known limit**: `news_image` is a public purpose; a draft's
image has an address no one can guess, but it opens before the News is
published. Only an approved version's addresses go to inscribed (ticket
10), and a file only once it is clean.

## Surfaces

`config/news-surfaces.json`, carried in the binary and checked at startup:
key, name, the site's root and its News pages by kind (`paths`:
`haber` `/haberler/{slug}`, `duyuru` `/duyurular/{slug}`; none for a site
without News pages of its own), the Team codes that may target it
(`ownerTeams`: a Team whose path names the code: the Team, a Team or area
above it), or `everyone`, and among them the Teams whose own site it is
(`defaultTeams`). The Team codes are the Site editor rule's (CONTEXT,
[ADR 0056](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0056-cms-is-stock-inscribed-cms-backend-is-retired.md)). First list: `ana-site`, `uygulama` (everyone),
`artlab` (`AIRLAB` may choose it, `ARTLAB`'s own), `yildizjam` (`GAMELAB`
may choose it, `YILDIZJAM`'s own), `skydays` (`SKYSEC` may choose it,
`SKYDAYS`'s own; not our site), `arge` (the `ARGE` area's own). Only
`ana-site` has News pages today; ARTLAB's, YıldızJam's and `gecekodu`'s come
later. A new News targets, when its author names
none, the surfaces open to everyone and its Team's own sites
(`DefaultSurfaces`): a Lab's News goes to an event's site only when chosen
(orchestrator, 2026-12-02). The canonical address is the owner Team's own
site when targeted and it has News pages, else the main site when
targeted, else none. The roots are production's; `NEWS_SURFACE_ROOTS`
(`key=https://root,…`) moves those with pages for another environment (the
sandbox's sites); a key that is no surface with pages, or a root that is
not an https root, stops startup. A surface may also have a
`revalidateUrl`, under its root ([Site revalidation](#site-revalidation)).

## Another Team's site

A News may ask for a Team's own site its owner Team may not choose by itself
(a surface of the register with `defaultTeams`, outside the owner Team's
`ownerTeams`). The News stays the owner Team's; the site's Team only decides
what its site shows. Migration `20261224780000` keeps the requests
(`news_surface_requests`: version, site, `state`, who answered, when, the
note); a waiting version's are its `surfaceRequests`.

1. **Asked** when the version starts to wait for YK (`in_review`): with a
   Leader's submission, or when the Leader forwards a member's. The site's
   Leaders and YK are told at once and answer in any order; the version does
   not change its state. A draft asks nobody. A version `news:manage`
   submits (YK, ADMIN) asks nobody either: it targets every surface. A Team's
   author cannot choose a site without a Team (`422
   news_surface_not_allowed`); one YK put in the draft, one live there
   already, or one whose Team was closed after it was chosen has nobody to ask:
   no request is opened and YK decides it with the version. The sites are read
   before the record is locked: a caller who became, or stopped being, the
   Team's Leader meanwhile is `409 news_version_changed`.
2. **Answered** by the site's Leaders: those of its `defaultTeams` Team and of
   a Team above it, never a Sub-team's. `news:manage` and `news:approve`
   answer in their place (a Team without Leaders, an answer that does not
   come, a site the version goes to without having asked), with their own basis
   in the record. DK reads. The answer may change until YK decides.
3. **Approved**: YK's approval leaves out each site that did not accept, or
   whose Team was closed since (`dropped`, the answer's warning
   `news_surfaces_dropped`). A site with a Team that a version `news:manage`
   did not submit never asked (one sent on by a core before the requests) did
   not accept either. The request of a site YK leaves out by hand is `dropped`
   too, without the warning. With no surface left it is `409
   news_surface_not_accepted`: YK waits, answers in the Leaders' place or
   returns the version.

**Before YK decides**, the version waiting for YK (`pending`, `in_review`, on
`GET /v1/news/{id}`, in the lists and in a write's answer) says what an
approval would do now: `surfaceOutcomes`, one
`{surface, answer, drops, canAnswer}` for each surface it asks for, in its
order.

- `answer`: the request's `waiting`, `accepted` or `declined` when there is
  one; without one, `not_needed` (a site the owner Team may choose by itself,
  or a surface open to everyone) or `not_asked` (another Team's site).
- `drops`: YK's approval leaves the surface out. The approval and this field
  use one rule, so an accepted site whose Team was closed since drops, and one
  never asked stays when `news:manage` submitted the version or the site has no
  Team. When all of them drop, the approval is `409 news_surface_not_accepted`.
- `canAnswer`: the reader may call `accept` and `decline` for the site now. YK
  and ADMIN may for any Team's site the version goes to, asked or not, the
  owner Team's own too; a site's Leader only for a request.

Whoever reads the News reads them, as its `surfaceRequests`. A version waiting
for its Leader has asked nobody yet and an approved one is decided: neither has
the field. It only adds to the News: when the sites' Teams cannot be read from
Keycloak within three seconds (a request's, a whole list together), the answer
comes without it and `surfaceRequests` as ever, and core logs it. The read goes
on without the request, one for all who wait, a minute at most, and the
requests after it have the field. YK's approval
does not guess: it is `503` then.

An acceptance is the version's: a later one asks again, and until YK approves
it the live one stays on the site. Whoever sends on a version and leads the
site's Team too has accepted by that (`selfApproved` on the
`surface_accepted` row), as YK's own News is approved.

**Taking it off.** The site's Leaders (or YK in their place) take any News off
their site at any time without approval, one that targeted it without asking
too. The live version is narrowed by that site alone (a restrictive change,
an `upsert` job). The owner Team's approval waiting for its time does not drop:
YK's terms never change, so the request's row says `removed` and the version
goes live without the site. A News that was only there is unpublished; one
waiting for its time comes back as the draft. A version that waits for YK
meanwhile and goes to the site is `declined` for it, with the removal's note if
there is one: its request, accepted or not, and also when it had none (the
owner Team may choose the site by itself, or `news:manage` submitted it).
Otherwise YK's approval would bring the News back. The site's Leaders, or YK in
their place, may accept it again. The history shows a version without the site that took it off before
its time.

**Going back to a release before the requests.** The schema stays (down
refuses while a request is kept), but the older code reads no request: YK's
approval would publish a version on a site that did not accept it, and the
scheduler one on a site that took it off. Look first, and decide these versions
(return them, or take the approval back):

```sql
SELECT r.news_id, r.surface, r.state, v.state AS version
FROM news_surface_requests r JOIN news_versions v ON v.id = r.version_id
WHERE v.state = 'in_review' AND r.state <> 'accepted'  -- waiting, declined
   OR v.state = 'approved' AND r.state = 'removed';
```

| Route | Who | What |
|---|---|---|
| `GET /v1/news/surface-requests?surface=` | the site's Leaders, YK, ADMIN; DK reads | what their sites are asked while the version waits for YK, answered ones too, the longest waiting first (at most 200): title, summary, owner Team, `site`, `state`, `onSite`, `canAnswer`; no writer |
| `GET /v1/news/{id}/surface-requests/{surface}/preview` | the same | the version asked, as `GET /v1/news/{id}/preview` |
| `POST /v1/news/{id}/surface-requests/{surface}/accept`, `…/decline` (`{versionId, note}`, the note required to decline) | the same but DK | `accepted`, `declined`; `409 news_not_pending`, `news_version_changed` as YK's decisions |
| `GET /v1/news/sites/{surface}?limit=&cursor=` | the same; DK reads | the News on the site and those approved to be |
| `POST /v1/news/{id}/surfaces/{surface}/remove` (`{note?}`) | the same but DK | off the site; `204` |

Another Team's site is `403 news_site_not_allowed`. These answers never carry
the News itself: the site's Leaders read no draft, version, note or audit row
of another Team's News (`404`, as anyone's). The capabilities' `news` says
which sites may be asked (`requestableSurfaces`), what each writable Team
targets without asking (`writableTeams[].surfaces`) and which sites the caller
answers for (`sites`).

Audit rows, `surfaces` naming the sites: `surface_requested`,
`surface_accepted`, `surface_declined`, `surface_dropped`, `surface_removed`.
Notices, of the types there are: `review_requested` and `reminder` to the
site's Leaders (`Change` `site`, `in_review`; `Url` is the queue, they do not
read the News), `decided` to the submitter (`surface_declined`,
`surface_removed`: whoever sent the version YK approved, however it was narrowed
since, and whoever sent the one waiting), `restricted` to YK
(`surface_removed`). An acceptance is told by YK's decision.

## Pinned on a Team's site

The site's Leaders (or YK in their place) keep at most three News at the top
of their own site, each for at most 30 days, whoever wrote them. YK approved
the News for the site already, so a pin asks nobody; it is
`news_surface_pins` (migration `20261224780100`) with an audit row,
`surface_pinned` (the end in its note) or `surface_unpinned`. Only a News live
on the site is pinned. A pin counts and shows while the News is live there: it
ends at its time, with the News taken off the site, or early.

| Route | Who | What |
|---|---|---|
| `PUT /v1/news/{id}/surfaces/{surface}/pin` (`{until}`) | the site's Leaders, YK, ADMIN | pins, or moves the end; `204`; `409 news_pin_limit` with three pinned, `422 news_schedule_invalid` past 30 days, `404` when the News is not live there |
| `DELETE …/pin` | the same | ends it early; `204` |
| `GET /v1/news/pinned?surface=` | anyone, no sign-in | `{limit, items: [{id, kind, title, slug, pinnedUntil}]}`, the latest pinned first; budget and caching as `GET /v1/news/featured?surface=` |

`GET /v1/news/sites/{surface}` shows the site's `pinned` and each item's
`pinnedUntil`. The site puts these first and drops them from its list (by
`slug`). core alone knows the pins, as a site's own order is no part of the
News: inscribed's definition and record do not change, and a pin or its end
shows on the site within the answer's five minutes.

## Capabilities

`GET /v1/users/me/capabilities` → `news`: `mode`, `writableTeams` (each Team
with `basis` `leader` or `member`), `reviewTeams` (the Teams the caller
leads), `canApprove`, `canManage`, `canReadAll`, `surfaces` (those the
caller may target), `requestableSurfaces` and `sites` ([Another Team's
site](#another-teams-site)), `email` (`enabled`: a News may ask to be e-mailed;
`summary`: false while a summary goes as the whole text). A hint; every request
is decided again. A Team that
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
| 403 | `news_media_remove_not_allowed` | "Görseli kaldır" is YK's and ADMIN's (`news:approve`, `news:manage`) |
| 404 | `news_media_not_found` | no version of the News links the Media |
| 409 | `news_media_removed` | the Media was taken off the News already |
| 404 | `news_version_not_found` | no such version number |
| 409 | `news_not_pending` | no version waits for this decision (decided already: two decisions at once, one wins) |
| 409 | `news_version_changed` | the decision names another version than the one waiting |
| 409 | `news_no_draft` | nothing to submit |
| 409 | `news_no_change` | the draft, or the narrowing, changes nothing readers see |
| 409 | `news_featured_limit` | five News are featured already (`field: featuredUntil`) |
| 403 | `news_short_link_not_allowed` | the News has no short link and the caller may not make one |
| 404 | `news_no_short_link` | nobody opened the News's short link |
| 409 | `news_no_page` | no site shows a page of the News |
| 404 | `news_season_not_found` | the year asked for in `GET /v1/news/measures/summary` is not there, is archived or lacks a date |
| 403 | `news_site_not_allowed` | the site is another Team's: its Leaders and YK decide what it shows |
| 409 | `news_pin_limit` | the site has three pinned News already |
| 409 | `news_surface_not_accepted` | YK approves a version none of whose sites accepted it (`field: surfaces`) |
| 409 | `news_not_published` | restricting or unpublishing a News not on the surfaces |
| 409 | `news_archived`, `news_not_archived` | the archive |
| 409 | `news_slug_unavailable` | no free address for the title (fifty tried) |
| 422 | `news_incomplete` | a submission misses a title, summary, body or surface (`field`) |
| 422 | `news_alt_required` | a cover without an alternative text, at submission |
| 422 | `news_change_note_required` | a change of a published News says what changed |
| 422 | `news_note_required` | returning and rejecting say why |
| 422 | `news_not_restrictive` | `/restrict` asked for more than a narrowing |
| 422 | `news_email_not_requested` | YK approves an e-mail the version did not ask for |
| 422 | `news_email_decision_required` | the version asks for an e-mail and the approval does not say whether it goes |
| 422 | `news_email_audience_required` | the request does not say who it goes to |
| 422 | `news_email_audience_not_allowed` | a Leader's own Teams only; a member chooses none |
| 409 | `news_email_already_sent` | the News went, or is about to go, to this audience; or it is too late to take the e-mail back |
| 409 | `news_email_sending` | the e-mail is being handed over, or its answer was lost: it cannot be taken back now |
| 409 | `news_email_off` | `NEWS_MAIL` is off |
| 409 | `news_email_year_unavailable` | the year's members, while today is in no membership year or `CLUB_MEMBERSHIP` is off |
| 409 | `news_email_year_changed` | the year's members, of a year that is not today's: the audience is chosen again |
| 409 | `news_email_no_address` | a test, by an account without a Primary e-mail |
| 429 | `news_email_test_limit` | more than three tests a minute by one person |
| 503 | `news_email_unavailable` | the communication preferences are off (the count), or SkyNotify did not take the test |
| 403 | `news_not_manager` | the consistency check is `news:manage`'s (reading its report: YK, DK) |
| 503 | `news_publisher_off` | no publisher is configured (`NEWS_INSCRIBED_URL`): nothing to compare |
| 503 | `news_inscribed_unavailable` | inscribed could not be read to its end; `report` holds what the check had |

## Transitions

Every transition is decided on the record as it is locked (`FOR UPDATE`) in
its own transaction and writes there its `news_events` row (with the actor,
the basis, the Team the right came from and the News's owner Team), its
notices and the publisher's job: a row that cannot be written undoes the
transition. Each adds one to the record's revision (a site's answer and its pins
do not: they are no part of the News, and whoever edits it goes on) and answers
the News as `GET /v1/news/{id}` does, with its `ETag`. A News of another Team is `404`
to whoever may not read it; DK, who reads every News, is `403` on each.

| Route | Who | From | To | Audit row |
|---|---|---|---|---|
| `POST …/submit` (`If-Match` required; `{note?}`) | whoever writes the draft | a draft that is complete: title, summary, body, a surface, the cover's `alt` (`news.AltRequired`), a duyuru's end still ahead, a `changeNote` once published; its Media checked again (a file the scan rejected since: `422 news_media_rejected`, a Media gone: `422 news_media_invalid`) | a member's: `leader_review`; a Leader's, YK's, ADMIN's: `in_review`. A version waiting is replaced (`withdrawn`; an approval waiting drops). A change of the live News that only narrows it goes live at once when the author may restrict (below) | `submitted` (or `restricted`); `withdrawn` / `approval_dropped` for the replaced one |
| `POST …/withdraw` (`{note?}`) | its submitter, the Team's Leaders, `news:manage`; an approved version waiting for its time: those who restrict | `leader_review`, `in_review`, `approved` | `withdrawn`; the version comes back as the draft | `withdrawn` / `approval_dropped` |
| `POST …/review/forward` (`{versionId, note?, email?: {audience}}`) | the owner Team's Leaders and those above, YK (`news:manage`, `news:approve`) | `leader_review` | `in_review` | `forwarded` |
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
the malware scan, is left out: the draft could not link it; the
transition's answer warns `news_media_left_out` with the count, and a
`media_left_out` audit row names them), and `GET /v1/news/{id}` answers it
as `lastDecided` with its note. A Media a
transition cannot link any more is `422 news_media_invalid`, never a
`500`. A
Leader who stops leading writes no more; what waits for the Team stays and
its Leaders decide ([ADR 0099](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0099-news-is-written-and-approved-in-core-and-core-alone-publishes-it-to-inscribed.md)). With the Team's setting closed again,
a member's draft is not submitted (`403 news_member_authoring_off`); what
already waits for the Leader stays, and its submitter may take it back.

**YK's approval** `{versionId, surfaces?, email?: {approved}, publishAt?,
featuredUntil?, note?}`: the surfaces a non-empty part of those asked
(`422 news_surface_not_allowed` otherwise: YK narrows, never adds); the
e-mail kept or taken off, never added (`422 news_email_not_requested`), and
never passed over in silence (`422 news_email_decision_required`);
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

**Restrictive and expansive** (`news.Classify`): a change of the
live News that only narrows it (a surface off, the end brought earlier or
set, the featuring ended or shortened, the cover, a photo, a body image or
a file taken off, the e-mail request withdrawn) goes live without YK, and an
approval waiting for its time drops; anything else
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
| `GET /v1/news/{id}/versions` | `{items, people}`: every version, the latest first, without its body (number, state, approval, title, change note, its terms' surfaces, who submitted, reviewed and decided, when, the note); `people` names their `createdBy`, `submittedBy`, `leaderReviewedBy`, `decidedBy` |
| `GET /v1/news/{id}/versions/{n}` | the version with its `terms` |
| `GET /v1/news/{id}/diff?from=&to=` | `{from, to, changes: [{field, from, to}], classification: {restrictive, expansive}}`: their terms, field by field |
| `GET /v1/news/{id}/events` | `{items, people}`: the audit rows, oldest first; `people` names their `actorId`s (a system row has none) |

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

The due notices go out in a second loop (`NoticePass`, every 30 seconds),
which also deletes those done 30 days ago: a SkyNotify that does not answer
holds no publication up.

A record whose step fails (its transaction undone) is logged, counted
(`kind="failed"`) and passed over until the next pass; the other records
and the other steps go on. A pass that failed somewhere logs what it did
beside the failure.

Counters at `/v1/metrics` while the switch is on:
`skylab_news_transitions_total{kind}` (published, expired, featured_ended,
reminded, dropped, restricted, unpublished, media_removed, failed) and
`skylab_news_notices_total{kind,outcome}`.

## Publisher

Only core publishes News ([ADR 0099](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0099-news-is-written-and-approved-in-core-and-core-alone-publishes-it-to-inscribed.md)). inscribed's `news` collection is the
one published store; core alone writes it, with its own Keycloak client
(`core-news-publisher`: client credentials, `content:read`,
`content:write`, `aud ∋ skycms`; the collection's write rule allows that
`azp` only).

**The outbox** (`news_publications`). Every transition that changes what
readers get writes a job in its own transaction (`news.PostgresOutbox`):
`upsert` (approved at its time, a restrictive change, the featuring's end),
`archive` (unpublished, expired, archived) with the reason and the version;
the publisher's own reasons are `reapplied`, `refreshed`, `team_changed`
and `media_ready`. A transition and its job commit or roll back together;
the database refuses a job for a version that may not go out (above).

**The worker** (`Service.RunPublisher`, every 10 seconds on every core;
`PublishPass` once). It takes the newest due job of a News (one written
for later, a Team's rename or a file's scan, waits for its time), its News row
locked for the claim (`FOR UPDATE SKIP LOCKED`), and leases it (2 minutes):
one core publishes a News at a time, a newer job waits for the lease. The
News's older jobs, waiting or stopped, are superseded: a job only says the
News changed; the record's state now decides what inscribed gets (the live
version written, or the record taken off). A re-apply a newer job
superseded still holds (the record is written whatever core last wrote),
and what the News's jobs tried to write since inscribed last answered
counts as core's own (an answer lost in a superseded job is no drift).
Each call has 5 seconds, an attempt 90 (well inside its lease).

| Situation | What the publisher does |
|---|---|
| a record core never wrote | `PUT /cms/collections/news/{slug}` with the whole data and no version |
| a record core wrote | `PUT` with the version core last saw (`news.inscribed_version`) |
| the same data as core last wrote | nothing (its digest is `news.inscribed_digest`; a re-apply writes anyway) |
| taken off | `DELETE …/{slug}?version=` (inscribed archives; nothing is deleted) |
| archived there, live in core | `POST …/{slug}/restore`, then `PUT` |
| `409` on the version, or `400` "version required" | read the record: the same data is done (`lost_response`: the answer was lost); a record core wrote whose data is other is **drift**: core's data is written over it with the version read; what was found is kept (its version and digest on the `sync_drift` row, its data in the job's `overwritten`) and YK is told (`news.sync-drift`); a record core never wrote (its `coreId` is not the News) is neither overwritten nor restored: the job stops |
| `409 archived` | restore (`?version=`; a record core never wrote is read first, as above), then `PUT`; a record this attempt restored and could not write is archived again at once, so readers never get the old data back |
| the record gone (inscribed creates it again whatever version is sent) | written again: `sync_recreated` row, alarm |
| gone when taken off (`404`) | nothing to take off: `sync_missing` row, alarm |
| `401` | a new token, once; then the job stops |
| `403`, `404` on the collection, `409 moved`/`alias`/`taken` | the job stops (`stopped`, `sync_stopped` row, alarm): a person fixes it, then a re-apply |
| a timeout, no connection, `5xx` | tried again 1, 2, 5, 10, 30 minutes later, then hourly |

On success core keeps `inscribed_state`, `inscribed_version`, the digest
and `published_slug`, a `synced` (or `sync_archived`) audit row with the
version, and the job keeps the data it wrote and its digest (SHA-256 of
the canonical JSON: sorted keys, no null field). A job that has failed an
hour, or stopped, marks the News `sync_failing_since` (the answer's
`inscribed.failingSince`: the panel's "Yayın bekliyor") and tells YK once
(`news.sync-failing`); success clears it. inscribed down: the transitions
go on, the jobs wait and drain once, in order, when it is back. Done jobs
are kept 30 days.

**The record** is the live version with YK's terms (`Terms`,
`Projection`): `title`, `summary`, `body`, `heroImage`/`heroAlt` (the
cover's `page` address), `gallery` (`url`, `alt`, `caption`),
`attachments` (`url`, `label`, `type`, `sizeBytes`), `links` (`href`,
`label`), `cta`, `tags`, `author` (the owner Team's byline, "SKY LAB" for
the club), `featured`/`featuredUntil`, `kind`, `publishedAt`/`expiresAt`
(UTC `Z`), `ownerTeam`/`ownerTeamName`, `relatedTeams` (codes), `eventId`,
`seasonId`/`seasonName`, `formUrl`, `surfaces`, `audience` (`herkes`),
`canonicalUrl`, `metaTitle`/`metaDescription`/`ogImage`, `credits`,
`coreId`, `coreVersion`. No workflow field and no person (a test). A Media
without a public address is left out: a file still being scanned (the
publisher looks again 2 minutes later, doubling, at most 12 times), one the
scan rejected (never written), one archived or purged.

**A Team renamed or moved** ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md): its code, its display name, its
place) gives every published News a `team_changed` job, due 90 seconds
later (the Team reads core keeps, a minute, have the new name by then);
one whose record reads the same costs no write. The watch sits beneath the
Team audit record (`identity.AuditedDirectory` over it), and only while
the switch is on.

**Configuration.** `NEWS_INSCRIBED_URL` (inscribed's internal base with its
`/cms` prefix, as `ACCOUNT_ERASURE_CMS_URL`), `NEWS_PUBLISHER_CLIENT_ID`
(default `core-news-publisher`), `NEWS_PUBLISHER_CLIENT_SECRET` (an OpenBao
reference, [ADR 0049](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0049-secrets-live-in-openbao-and-services-hold-references.md); read for every token request, rotated with the
others); the token comes from core's realm (`KEYCLOAK_URL`,
`KEYCLOAK_REALM`). With `NEWS_WORKFLOW` off nothing runs. On without
`NEWS_INSCRIBED_URL`, the jobs wait in `news_publications` (startup says
so); a URL without the secret, or without the realm, stops startup naming
the variable. **Order of the opening:** the collection's write rule
narrowed to the publisher (`azp = core-news-publisher`) comes
before the publisher is turned on, so that no one else writes what core
publishes; drift is the alarm if it ever happens.

## Site revalidation

A site that caches its News pages (Next.js' static pages) learns of a change
from core instead of waiting for its cache time. Once inscribed has the
News's new state (written, restored or taken off; not when nothing changed),
core sends one signed `POST` to each of its surfaces' sites:

```http
POST /api/revalidate HTTP/1.1
Content-Type: application/json
webhook-id: 0b8f…
webhook-timestamp: 1798000000
webhook-signature: v1,<base64>

{"surface":"ana-site","slug":"yapay-zeka-atolyesi","kind":"haber","event":"published","path":"/haberler/yapay-zeka-atolyesi"}
```

`event` is `published` (new or changed; the News is on the surface now) or
`removed` (unpublished, expired, archived, or narrowed off this surface).
Both mean the same to the site: read it again. The body carries no content;
the site reads inscribed as before. A surface the News once was on is told
of its later changes too. `path` is the register's; a site also drops its
list pages.

**Turning it on for a site**, in this order:

1. The site serves the address and checks the signature (below).
2. Its surface in `config/news-surfaces.json` gets
   `"revalidateUrl": "https://yildizskylab.com/api/revalidate"`: an address
   under the surface's `url`, no query. `NEWS_SURFACE_ROOTS` moves it with
   the root, so a sandbox tells the sandbox's site.
3. The same secret at both ends: core's `NEWS_REVALIDATE_SECRET_<KEY>`
   (`NEWS_REVALIDATE_SECRET_ANA_SITE`), `whsec_` and 24 to 64 random bytes in
   base64, an OpenBao reference; one per site, so one site cannot sign for
   another. Startup says which surface has an address and no secret (it is
   not told); a malformed secret stops startup, naming the variable only. The
   secret is in no log and no answer.

No surface has a `revalidateUrl` yet: nothing is sent.

**The signature** is [Standard Webhooks](https://www.standardwebhooks.com/)':
`v1,` and the base64 HMAC-SHA256 of `<webhook-id>.<webhook-timestamp>.<body>`
with the secret's bytes. Its libraries check it, and refuse a timestamp more
than five minutes off. In a Next.js route handler
(`app/api/revalidate/route.ts`):

```ts
import { revalidatePath } from "next/cache";
import { Webhook } from "standardwebhooks";

export async function POST(request: Request) {
  const body = await request.text(); // the raw body: it is what was signed
  try {
    new Webhook(process.env.NEWS_REVALIDATE_SECRET!).verify(body, Object.fromEntries(request.headers));
  } catch {
    return new Response(null, { status: 401 });
  }
  const { kind, path } = JSON.parse(body);
  revalidatePath(path);
  revalidatePath(kind === "haber" ? "/haberler" : "/duyurular");
  revalidatePath("/");
  return new Response(null, { status: 204 });
}
```

**Delivery.** The messages wait in `news_revalidations` (migration
`20261223142000`), written in the transaction that records inscribed's
answer; a worker of its own sends them every 10 seconds, so a site that does
not answer never delays a publication. One message per News and surface
waits: a later change replaces it. The site has 5 seconds; anything but a
`2xx` (a redirect too, not followed) is tried again with the same
`webhook-id`: `published` after a minute and after two more, three attempts
in all; `removed`, whose page should no longer be read, after 1, 5, 15 and 40
minutes, five attempts over an hour. Then core gives up, with a log line and
`skylab_outbox_given_up_total{outbox="news_revalidations",reason="expired"}`,
and the page refreshes with the site's own cache time. A site that fails
does not hold up the others. `skylab_news_revalidations_total{outcome}`
counts `sent`, `retried` and `given_up`.

A message may arrive twice, or late: the site only drops its cache, so
neither does harm.

## Consistency

`POST /v1/news/consistency-check` (`{reapply?}`; `news:manage`) and every
night after 04:15 Europe/Istanbul (one core: the night's row is unique):
every record of inscribed's `news`, archived ones included (read with the
publisher's token), against what core expects. The report (`GET
/v1/news/consistency-check`: the latest; YK, DK) is counts, News ids and
slugs: no person, no text. A News whose job still waits is counted
`pending`, not as a difference.

| Kind | What | Then |
|---|---|---|
| `not_written` | core publishes it; core never wrote it and inscribed has none (it went live while no publisher ran) | written at once |
| `stale` | inscribed holds what core last wrote; core would write it otherwise now (a Team or Season renamed, a file's scan ended) | written at once |
| `missing` | core publishes it; inscribed has no record (it had one) | alarm; re-apply |
| `archived_in_inscribed` | core publishes it; inscribed's is archived | alarm; re-apply |
| `live_in_inscribed` | core took it off; inscribed's is live | alarm; re-apply |
| `core_id`, `core_version` | the record's `coreId`, `coreVersion` are not core's | alarm; re-apply |
| `data` | the data is not what core would write, nor what it last wrote | alarm; re-apply |
| `foreign_write` | inscribed's version is not the one core wrote | alarm; re-apply |
| `unknown` | a record whose slug core never gave | reported; never taken off (a person looks) |

`reapply: true` gives every difference core knows a job (`reapplied`, with
a `reapplied` audit row naming who asked): core's state is written over
inscribed's whatever it holds. A check that cannot read inscribed to its
end is `503 news_inscribed_unavailable` with what it had. Reports are kept
90 days.

**Metrics** (`/v1/metrics`, internal only, while the publisher runs):
`skylab_news_publications_total{outcome}` (written, archived, unchanged,
skipped, superseded, retried, stopped, drift, recreated, missing),
`skylab_news_publications_pending`, `…_failing`, `…_stopped`,
`…_oldest_pending_seconds` (the queue), and the last check's
`skylab_news_consistency_differences{kind}`,
`skylab_news_consistency_checked_timestamp_seconds`,
`skylab_news_consistency_failed`.

## E-mail

"Publish and e-mail": a version may ask to be e-mailed; the request is part
of what YK approves, and the e-mail goes once, after inscribed has the
version. SkyNotify writes and sends it (`POST /v1/news_sends/approved`): it
reads the record from inscribed and asks core who the audience is
([news-audience.md](news-audience.md)). core never holds the recipients. To
everyone registered and to the year's members it goes to the current year's
members who have no account too; the panel's count
(`GET /v1/news/{id}/email/count`) says how many (`counts.withoutAccount`).

**The request** (`email` of the version): `requested`, `audience` (one of
`all`, everyone registered; `teamIds`; and `yearMembers` with `seasonId`, the
[membership year](club-membership.md)'s members), `format`, `subject` and `preheader` (left out: the News's own),
and `commercialContentAbsent`, the writer's statement that the e-mail does not
promote anything, without which the version is not submitted
(`422 news_incomplete`, `field: email`). A draft is merge-patched, so a change
from one kind to another clears the first:
`"audience": {"all": true, "teamIds": null, "yearMembers": null, "seasonId": null}`.

| Who | Audience |
|---|---|
| a Leader | the Teams they lead and those below; every one of them, or `422 news_email_audience_not_allowed` |
| YK, ADMIN | any Team, every member, the year's members |
| a member author | none: they ask, and the Leader chooses as they pass the version on (`review/forward` with `email.audience`; kept as the version's `leaderEmail`) |

A Team's audience is its members and those of the Teams below it. A Leader's
edit keeps an audience YK chose, but only YK submits it. YK keeps the request
or takes it off at approval, never adds one, and has to say which: with
e-mails on, an approval without `email` is `422 news_email_decision_required`.
The panel shows the audience beside that choice.

**The year's members** are of the year the writer counted. The capabilities
(`news.email.yearMembers`: `{seasonId, label}`) offer it to YK and ADMIN alone,
and are `null` while there is no year to choose; the count answers its
`seasonId`, and the request carries it. The year is checked as the request is
written, submitted and approved (`409 news_email_year_changed`,
`news_email_year_unavailable`), and by core again as SkyNotify sends it: an
e-mail whose year ended meanwhile is given up (`news_send.year_changed`), and
one asked for while the memberships are switched off waits as for any `503`.
It never goes to everyone instead. An older core that reads such a request
sees no audience, and SkyNotify refuses the e-mail it makes of it.

**Once.** A News goes to an audience once: while an e-mail to the same Teams
(in any order) waits, goes or went, another request for them is
`409 news_email_already_sent`, when written, submitted, passed on and approved. One that failed
or was taken back may be asked for again, by a new version. A new draft of a
published News, and a restored version, ask for none until told to: a
correction is not e-mailed.

**When.** The approval marks the request due (`news_versions.email_due`); the
publisher's job that finds inscribed holding that version writes the
`news_mail_outbox` row in its own transaction. While the publication fails
there is no row, and it is written once, by whichever core finishes the job.
The News off the surfaces (its end, `unpublish`, `archive`) cancels what has
not gone; so does `restrict` with `withdrawEmail`. Another narrowing lets it
go, and so does a site that YK's approval leaves out or that takes the News
off ([Another Team's site](#another-teams-site)): the News is e-mailed once,
as inscribed has it then. When that was its only site, the News is off the
surfaces and the e-mail is cancelled; a version that still waited for its time
takes its request back to the draft. Too late to take back is `409
news_email_already_sent`; while SkyNotify is being asked, or did not answer,
`409 news_email_sending`.

**The hand-over** (`Service.RunMailer`, every 15 seconds, on every core; rows
claimed with `FOR UPDATE SKIP LOCKED` under a two-minute lease): the slug,
inscribed's version of the record, the audience (Teams by Group path, read at
the first try and kept), the format, subject and preheader, who asked and who
approved, under `Idempotency-Key: news:<id>:v<number>:<audience hash>`, the
same on every try.

| SkyNotify answers | core |
|---|---|
| it took the send | `sent`, with its id, the format that went and the counts |
| nothing, `5xx`, `408`, `429`, `401`, `403`, `404`, `409 news_send.cancel_finishing` | tries again: 1 minute, doubling, at most an hour |
| `409 news_send.already_sent` | `sent`: the send it names, made earlier for this audience |
| any other refusal | `failed`, with its code |

A row 24 hours old is `failed` (`expired`), one whose Team is gone too
(`team_gone`). A failure tells the approvers (`mail_failed`,
[Notices](#notices)) and shows on the News.

**What came of it.** `GET /v1/news/{id}` answers `emailSends`, the latest
first: `state` (`waiting`, `pending`, `sent`, `failed`, `cancelled`),
`audience`, `format` as asked and `sentFormat` as it went, `taskId`, `code`, `counts` (`total`,
`alreadyReceived`, …) and `delivery`, which core reads from SkyNotify after a
minute, every five minutes the first day, then hourly for a week or until the
send is over. SkyNotify answers a send somebody scheduled there with its time
still to come (`delivery.status: scheduled`): that one is asked about hourly
however far its time is, and a minute after it when SkyNotify says when it is
(`scheduled_at`; every five minutes while it is late). The day and the week
count from when it no longer waits.

A send paused in SkyNotify, by a person or by itself when too many of its mails
fail (`delivery.stopped: paused`, `delivery.remaining` the people it has yet to
go to), is not over though its `delivery.status` may be `failed`, and nobody is
told that it failed. It is asked about hourly too, and once it is resumed it is
asked about as if it had been handed over then. After 90 days of one pause core stops asking:
nobody is coming back to an e-mail that old, and it is not asked about for ever
(`result_unknown`, below).

One lasting failure makes a send `failed` to SkyNotify while others still wait
for theirs (`delivery.waiting`). It is asked about like one still `sending`, for
as long, until nobody waits; so is a `cancelled_partway` one while mails of it
are under way, whose `remaining` may grow until then. An older SkyNotify that
gives no counts has nobody waiting: `failed` is its end.

`stopped` and `remaining` are left out of a send nobody stopped, by an older
SkyNotify, and for a word core does not know.

One cancelled there before its time ends as `cancelled`, one that could
not go at its time as `failed` (the approvers told), its code SkyNotify's reason
(`fire_error`): `sender_not_allowed`, `audience_unavailable`, `audience_empty`,
`template_unavailable`, `content_invalid`, `content_gone`, `category_unknown`,
`account_erased`, `restored`, `too_late`, `record_archived`,
`membership_year_over`, `not_enabled`, `keycloak_unavailable`,
`preference_unavailable`, `record_unavailable` or `internal_error`, else
`fire_failed`: none given, as by an older SkyNotify, or one core does not know.
Neither reached anybody, and the audience may be asked for again. One cancelled halfway
is `sent` or `failed` to SkyNotify, by its recipients: it stays `sent` here and
keeps its audience, with `delivery.stopped: cancelled_partway` and in `remaining`
how many it did not go to for that, maybe none. They get it by a send from
SkyNotify, not by another from here. (`cancelled_before_time` is the `cancelled`
one above.)

A `sent` one with `code: result_unknown` is one core stopped asking about before
it had its outcome: SkyNotify does not know it, or does not show it to core
(`404`), or a week went by without an answer, or with it still going out, or 90
days with it paused.
`delivery` is then the last answer, if there was one. It is not `failed` and
nobody is told, for it may well have gone; and it keeps its audience, for
somebody would otherwise be offered to send again what most have. Should it not
have gone, it is sent from SkyNotify, which leaves out every address that
already got this News, whichever send it was.

`maybeSent` marks a `cancelled` or `failed` one that may have gone all the
same: a try got no answer. It is not asked about again.

- `waiting` is one of two, told apart by `createdAt`. Without it the version is
  approved for later and the e-mail goes with it: withdraw the version. With it
  the version is published and the sites do not have it yet (inscribed was not
  written): `restrict` with `withdrawEmail` takes the e-mail back.
- `pending` waits for SkyNotify, and can be taken back too, unless `sending`:
  it is being handed over right now, or its last try got no answer. Then
  `withdrawEmail` is `409 news_email_sending`.
- `can.withdrawEmail`: the caller may restrict the News, one of its e-mails can
  be taken back and none is `sending`.
- `emailTeams` names the Teams of every audience in the answer, by id (`{id,
  code, path, displayName}`), for whoever reads the News. A Team is not in it
  when Keycloak no longer has it or does not answer in 3 s (for all of them
  together), or when it is hidden
  ([communication-preferences.md](communication-preferences.md)) and the
  caller neither is in it nor may read `GET /v1/owner-teams`: the audience
  still says its id. Every write's and transition's answer has it too;
  `emailSends` and `can.withdrawEmail` are `GET`'s alone.

| Route | What |
|---|---|
| `GET /v1/news/{id}/email/count?version=&all=&teams=&yearMembers=&seasonId=` | who the e-mail would reach now: the version's audience, or the one asked about (`all=true`, `teams` as ids separated by commas, or `yearMembers=true`, today's year unless `seasonId` names it), which the caller may choose. `audience`, `year` for the year's members, `counts`, `skipped` by reason, `format`, `sentFormat`, `alreadySent` |
| `POST /v1/news/{id}/email/test?version=` | `202 {sentTo, sentFormat}`: the version as its readers would get it, "[Deneme]" before its subject, to the caller's own Primary address and no other. Three a minute |

Both are for whoever writes, reviews or approves the News.

**A summary** needs a page to read on. Until the sites have News pages,
SkyNotify sends the whole text instead (`SKYNOTIFY_NEWS_READ_MORE=home`);
`NEWS_MAIL_SUMMARY=off` says the same to whoever approves: the capabilities'
`news.email.summary`, and `sentFormat` in the count and the test. A summary is
still accepted and kept as asked. Turn both over together
(`SKYNOTIFY_NEWS_READ_MORE=pages`, `NEWS_MAIL_SUMMARY=on`).

**The switch.** `NEWS_MAIL`: `off` (unset too) or `on`; any other value stops
startup. It takes effect with `NEWS_WORKFLOW=on`, a publisher
(`NEWS_INSCRIBED_URL`) and SkyNotify configured. Off, no request is taken
(`409 news_email_off`), and a version that asked before is approved without
its e-mail, with the warning `news_email_off`. A core with the switch off
leaves the rows alone but for those a day old: while one deployment replaces
another, the new one sends them. Turn it on once the panel's approval shows
the audience and sends its answer, SkyNotify takes approved sends
(`SKYNOTIFY_NEWS_SEND=on`) and core's service account has
`skynotify:news:send`.

**Rolling back.** The release before neither reads nor writes the table, so
going back to it needs no down. Down (`20261224610000`) refuses while
`news_mail_outbox` holds a row or an approved e-mail waits for its News:
without them core would e-mail the same audience again, or never.

**Records.** `news_mail_outbox` keeps who asked and who approved; account
erasure empties both, and an account erased, or waiting to be, when its
version is published is not written there (SkyNotify is then told of a deleted user and of nobody),
and a row that ended goes three years later
([retention-sweep.md](retention-sweep.md)). Audit rows: `email_sent`,
`email_failed`, `email_cancelled` (the scheduler's and publisher's as
`system`; `sync.maybeSent` when it may have gone), `email_test`.

## Short link

One short link to the News's page, which everyone who shares the News uses.
The channel is told by the code after it (`skyl.app/<alias>/ig`, `/wa`, `/in`,
`/yt`, `/ma`), so the link itself names none: it goes to the News's canonical
address with `utm_campaign=<slug>` alone.

| Route | Who | Answers |
|---|---|---|
| `GET /v1/news/{id}/short-link` | whoever reads the News | `{alias, shortUrl, url, channels}`, `channels` the codes that may go after `shortUrl` as `{code, source}`, always in the same order; `404 news_no_short_link` when nobody opened one. Opens nothing |
| `PUT /v1/news/{id}/short-link` | the same for the link there is; opening one also takes the right to make short links (`url:create`, `url:access`, ADMIN, YK), else `403 news_short_link_not_allowed` | `200` with the link there is, `201` with the one it opened |

The alias is the News's slug, `-2`, `-3` … after it when the name is taken.
Two requests at once open one link (`urls_current_news_idx`: one active a
News). A disabled link is not answered; the next `PUT` opens another. One is
opened only while the News is published (`409 news_not_published`) and a site
shows its page (`409 news_no_page`).

**The News manages it** (`urls.news_id`), as a form does its own
([form-short-links.md](form-short-links.md)). `/v1/urls` answers it with
`newsId`, among its opener's links too (`source=news`), and refuses to rename
or retarget it to everyone, and to disable or restore it to whoever may not
change other people's links (`409 managed`; `url:moderator`, ADMIN and YK
may). So a printed code outlives the people around it:

- *The News's address changes* (its sites, its slug): the link keeps its name
  and goes to the new page from the moment the publisher has written it there.
  The slug is the one inscribed's record has (`published_slug`), so the link
  never goes ahead of the page.
- *The News is unpublished, expires or is archived:* the link stays and goes
  to the page's last address; published again, it is the same link.
- *The News is deleted:* the link stays, still nobody's to change but a
  moderator's.
- *Its opener's account is erased:* `created_by` empties, nothing else.

**Every link to the page counts for the News** (`urls.page_news_id`), whoever
made it and whatever tags its target has: core compares the target with the
surfaces' pages when a link is made and when its target changes. The links
made before were bound once by the migration. A person's own link stays
theirs and has no `newsId`, even when its target is exactly the shared one's.
The binding empties when the News is deleted.

**The clicks** on them are counted in `news_click_days`, one row per News, day
(Europe/Istanbul) and channel: `clicks`, `scans` (those from a QR code) and
`automated` (link previews and crawlers, not in `clicks`). A click's channel
is its own (the code after the link, `utm_source`, the app it came from), else
the one in the link's target. The count is written in the transaction of the
click's own row (`url_hits`), so there is never one without the other, and
stays when that row is deleted. A click that cannot be written, or takes more
than a second in all (`shorturl.HitBudget`: a connection, the clicker's
account, the link and the News, whichever it waits for), is not counted; the
hop goes on, and `skylab_short_link_clicks_lost_total`
([observability.md](observability.md#metrics)) says so.

**Rolling back.** The release before neither reads nor writes `news_id`,
`page_news_id` or `news_click_days`: clicks it takes are in `url_hits` alone,
and a shared link is its opener's to change while it runs. Down loses the
counts of the clicks whose rows are deleted, and which links are shared; up
counts the rest again.

## Measures

What came of a News after its publication, in counts: never a person, an
address or a link. Whoever reads the News reads them.

| Route | What |
|---|---|
| `GET /v1/news/{id}/measures` | `{newsId, email, links, views, conversion}`; `404` as `GET /v1/news/{id}` |
| `GET /v1/news/measures?ids=` | `{items}`: the same, `links` without its breakdowns, for at most 100 News, ids separated by commas, in the order asked for, each once. One that is not there or not readable is left out. No id, more than 100 or something else than an id: `400 invalid_query` (`param: ids`) |
| `GET /v1/news/measures/summary?season=` | a year's News added up, by Team and month ([A year's measures](#a-years-measures)); `403 news_view_not_allowed`, `404 news_season_not_found` |

How to read an answer, in every section:

| Answer | Means |
|---|---|
| a section `null` | no source, or never read |
| a count `null`, `smallGroup: false` | not known |
| a count `null`, `smallGroup: true` | too few, not given (the rule of ten below) |
| `0` | really none |

`views` and `conversion` have no source yet: `null`.

**The rule of ten** (`internal/smallgroup`, the one place it is written). It
looks at the size of the group: what a group of fewer than ten people did is
not given, nor anything it could be worked out from by subtraction. Of ten or
more a small count is given too (six openers of 41 tracked):

- How many a News went to (`recipients`, `sent`, `undelivered`) is always
  given: it is the News's own number, not a part of it.
- Fewer than ten tracked recipients: `tracked`, `openers` and `clickers` are
  neither given nor kept (`small_group`).
- A breakdown's rows of fewer than ten are added up in `other`. When `other`
  is fewer than ten too, the smallest row left joins it; with no row left
  beside it, the breakdown is not given.
- Counts over time keep their places: a withheld one is `null`, and when the
  withheld ones add up to fewer than ten, the smallest of the others is
  withheld with them.

**`email`** is every e-mail of the News together, those sent on SkyNotify's
own screen too, each address once: `sends` (`0`: never e-mailed),
`recipients`, `sent`, `undelivered` (`null`: not known), `tracked` (the
recipients whose opens and clicks are counted), `openers`, `clickers`,
`smallGroup` and `readAt`. Core reads it from SkyNotify (`GET
/v1/news_sends?slug=`, with the service account and role the sends go with)
into `news_mail_totals`, one row per News inscribed has. Every hour in the
first two days after a publication, and for as long as a mail of the News is
on its way (`settled`) or its opens and clicks are counted
(`tracking_open_until`); otherwise daily, so that a mail sent by hand later is
noticed within a day, for a year after the publication, since by then hardly
anybody sends a News by hand. After the year only a News whose opens and
clicks are still counted is read. A change that is published starts the times
again. One pass, every five minutes, asks about at most 200 News.

SkyNotify deletes the opens and clicks 90 days after a mail and then answers
`null`; the last counts stay here, and so they do when it counts nobody any
more (`tracked` `0`). People who leave the tracking leave the counts with
them: when fewer than ten are left, the last counts go too. The counts change
over time, so after one more mail to a single person two readings may differ
by that person's; who opened or clicked is only in SkyNotify, for those who
may see it there. While it does not answer (down, or without the route) every
count and `readAt` stay as they were, and a News it never answered about has
`email: null`; one without the route (`404`, `405`) is asked again in an hour,
and the log has a line when it stops answering and when it answers again.
`NEWS_MAIL=off` stops the reading, not the answer.

**`links`** are the clicks on every short link of the News ([Short
link](#short-link)), `null` when none goes to it. Clicks, not people: one
person's two clicks are two. `total` (without the automated ones) and
`automated` are always given; `scans` are those from a QR code. In the single
answer alone, `sources` are the clicks by channel (`""`: untagged) and `daily`
those of each day from the first click's on, 90 days at most, `0` for a day
without one. A click after them is in `total` alone, and is withheld with a
day when there are fewer than ten.

**Rolling back.** The release before neither reads nor writes `news_mail_totals`. Down
loses the counts; SkyNotify gives them again for a News of the last 90 days.

### A year's measures

`GET /v1/news/measures/summary?season=` answers `{season, totals, previous,
byTeam, byMonth, top}`: every News for its readers (`news:manage`,
`news:approve`, DK, `global:read`), a Leader's Teams' and those of the Teams
below for them, as `view=team` lists them. Others get `403
news_view_not_allowed`. It adds nothing to what is stored.

**The year** is the one whose days, first and last included and in
Europe/Istanbul, the News was **first** published in. Published again it stays
there; unpublished, expired or archived it still counts; never published it
does not. The `seasonId` a version names is not read. Of two years that share a
day the one that started later has it. A year that is archived or lacks a date
is none.

- `season` absent: the year running now, or else the one that ended last (the
  home page's rule). `season=none`: the News that fall in no year; then, and
  when there is no year at all, `season` is `null` and `byMonth` is empty.
- `previous` is the year that started last before it, `null` when there is
  none. While the year runs, `previous` counts the News first published in as
  many of its days as this one has had, `through` the last of them (its own end
  when it was shorter); beside any other year it counts all of it. Clicks are
  today's totals in both, so the comparison leans a little towards the older
  News, which have had longer to be clicked.

**A row** (`totals`, `previous.totals`, each of `byTeam` and `byMonth`):

| Field | What | `null` |
|---|---|---|
| `haber`, `duyuru` | the News of each kind | |
| `sent` | the e-mails that went out; a person is counted again for every News. While some of the row's News were not read yet it is the sum of those that were, and still grows | the row has News and none of them was read yet |
| `tracked`, `clickers` | the recipients whose clicks are counted, and those of them who clicked: the rate is `clickers / tracked`, never of `sent`. In both a person is counted again for every News | both, when no News of the row has both |
| `excluded` | the News left out of the rate for having fewer than ten tracked | |
| `linkClicks` | the clicks on the short links | |
| `views`, `applications` | no source yet | always |

`byTeam` is by the owner Team, a Sub-team's own row and not its parent's;
`ownerTeamId: null` is the club's, `ownerTeam: null` beside an id a Team that
is gone. `byMonth` has every month of the year by the News's first
publication, not by when it was clicked. Each adds up to `totals`. `top` are
the ten most clicked (`clickers` and `linkClicks` together), under the title
last published.

**The rule of ten here** (`smallgroup.Rate`). Each figure is a sum of what the
same reader sees on each News's own page, and a News goes into the rate whole
or not at all. What came of one with fewer than ten tracked is not even kept,
so a total less its Teams or months leaves nothing of it: only `excluded` says
it is there. `tracked` is therefore `null` or at least ten.

**Cost.** Two queries whatever the number of News (the Seasons, the News with
their counts), and Keycloak once per Team named.

## SkyApp

SkyApp reads published News from inscribed's `news` collection and writes
through the [routes](#routes) above. A draft, or a version waiting for a
decision, is never in inscribed.

### Reading

No sign-in is needed.

| Request | What |
|---|---|
| `GET https://api.yildizskylab.com/api/cms/collections/news?surfaces=uygulama&sort=publishedAt:desc&offset=0&limit=50` | the News that target the app, the latest publication first: `{items, total, offset, limit}` |
| `GET https://api.yildizskylab.com/api/cms/collections/news/{slug}` | one record, whatever surfaces it targets; `404` when there is none, or it was taken off |
| `GET https://api.yildizskylab.com/v1/news/featured?surface=uygulama` | the News featured in the app now, at most five ([Routes](#routes)); the rest of each is its record, by `slug` |

- **Filters** are exact: `surfaces`, `kind` (`haber`, `duyuru`), `tags`,
  `author`, `ownerTeam`, `relatedTeams`, `eventId`, `seasonId`, `featured`,
  `audience` and `coreId`. A list field (`surfaces`, `tags`, `relatedTeams`) matches
  when it contains the value. Several filters are all required. An unknown
  field, or one that is not a filter (`expiresAt`), is `400`.
- **Sort** takes `publishedAt`, `createdAt`, `updatedAt` or `slug`, each with
  `:asc` or `:desc`; without it the list is in `slug` order. `createdAt` is
  when the record was written to inscribed (for an imported News, the day of
  the import), so the date to show and sort by is `data.publishedAt`. The
  parameter has no `data.` prefix: `sort=data.publishedAt:desc` is `400`.
- **Pages**: `limit` is 50 when left out and at most 100 (a larger one is
  taken as 100); `total` counts what the filters match. Filter by `surfaces`
  in the request, not after it: otherwise other surfaces' News fill the page.
- **Cache**: the list and a record are `public, max-age=60,
  stale-while-revalidate=300`. With the publisher's own pass (every 10
  seconds), an approved News may take a minute or more to show. The featured
  ones are `public, max-age=300`: a change there may take five minutes.
- **Taken off** (its end passed, unpublished, archived): the record leaves
  the list and its address is `404`. An imported duyuru is the exception: it
  stays listed after its `expiresAt`, so the app marks a past `expiresAt`
  itself. A signed-in caller with `content:write` still gets an archived
  record by its address, with `isArchived: true`: do not show it as
  published.

An answer (made-up values):

```json
{
  "items": [
    {
      "id": "11111111-1111-4111-8111-111111111111",
      "collectionKey": "news",
      "slug": "bahar-donemi-kayitlari-acildi",
      "data": {
        "title": "Bahar dönemi kayıtları açıldı",
        "summary": "Kayıtlar 5 Mart'a kadar açık.",
        "body": "<p>Kayıtlar açıldı. <a href=\"https://example.com/kayit\">Ayrıntılar</a></p>",
        "kind": "duyuru",
        "author": "SKY LAB",
        "audience": "herkes",
        "publishedAt": "2027-02-20T15:00:00Z",
        "expiresAt": "2027-03-05T20:59:00Z",
        "featured": true,
        "featuredUntil": "2027-02-27T20:59:00Z",
        "heroImage": "https://example.com/kapak.jpg",
        "heroAlt": "Kayıt masasında bekleyen öğrenciler",
        "cta": {"href": "https://example.com/basvuru", "label": "Başvur"},
        "tags": ["kayıt"],
        "surfaces": ["ana-site", "uygulama"],
        "canonicalUrl": "https://yildizskylab.com/duyurular/bahar-donemi-kayitlari-acildi",
        "coreId": "22222222-2222-4222-8222-222222222222",
        "coreVersion": 1
      },
      "version": 1,
      "translationGroupId": "33333333-3333-4333-8333-333333333333",
      "createdAt": "2027-02-20T15:00:08.123456Z",
      "updatedAt": "2027-02-20T15:00:08.123456Z"
    }
  ],
  "total": 1,
  "offset": 0,
  "limit": 50
}
```

`title`, `body`, `kind`, `author`, `audience`, `featured`, `publishedAt`,
`surfaces`, `coreId` and `coreVersion` are in every record core publishes.
Every other field ([Publisher](#publisher), "The record") is left out when it
has no value. Ignore a field you do not know.

`body` is HTML with the tags listed under [Checks](#checks). Plain text made
from it loses its links and images, and must decode HTML entities, numeric
ones included: core writes a double quote as `&#34;` and an apostrophe as
`&#39;`. Links open in the browser.

### Writing

inscribed takes writes to `news` from core's publisher alone. Anyone else who
writes there directly gets:

| Caller | `PUT`, `DELETE` `…/news/{slug}` | `POST …/news/` |
|---|---|---|
| no token, or one inscribed does not accept | `401` | `401` |
| signed in without `content:write` | `403`, no body | `403`, no body |
| signed in with `content:write` (a Site editor) | `403`, `{"title": "Forbidden", "status": 403, "detail": …}` | `400`: the collection takes no generated slugs, which is checked before the right |

None of these is worth a retry. An app that writes News calls core with the
person's own token:

1. `GET /v1/users/me/capabilities` → `news`: show the write button when
   `mode` is `on` and `canManage` is true or `writableTeams` is not empty.
2. `POST /v1/news` for a new News. To edit one, `GET /v1/news/{coreId}` (the
   record's `data.coreId`) and, when `can.write`, `PATCH
   /v1/news/{id}/draft` with `If-Match: "<revision>"`. Only the fields sent
   change. A change of a published News says what changed in `changeNote`:
   without it the submission is `422 news_change_note_required`.
3. `POST /v1/news/{id}/submit` with the new revision in `If-Match`. A
   member's version goes to the Team's Leaders, a Leader's to YK.
4. `POST /v1/news/{id}/approve` `{"versionId": "<pendingVersionId>"}` only
   when `can.approve`. A version that asks to be e-mailed (its `email`) needs
   the answer too, `"email": {"approved": true}` or `false`: without it the
   approval is `422 news_email_decision_required` ([E-mail](#e-mail)). While
   News e-mails are off (`NEWS_MAIL`), an approval without `email` goes
   through, without the e-mail, and its `warnings` say `news_email_off`.

The live News stays as it is until the new version is approved. A Leader's or
YK's change that only takes something off (a surface, an earlier end) goes
live at once, as they submit it ([Transitions](#transitions), [Problem
codes](#problem-codes)).

## Notices

Written with the transition in `news_notices` (kind, News, version,
audience: the owner Team's Leaders, the approvers, or one person) and sent
by the scheduler through `news.Notifier` (Notify, [ADR 0070](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0070-communication-is-one-service-core-says-what-and-to-whom-the-service-picks-the-channel.md)), one
notification per batch:

| Kind | Template key | To | When |
|---|---|---|---|
| `review_requested` | `news.review-requested` | the owner Team's Leaders; another Team's site's | a member's version waits, a version asks for the site; 15 minutes gathered into one |
| `approval_requested` | `news.approval-requested` | `news:approve` | a version waits for YK; 15 minutes gathered |
| `reminder` | `news.reminder` | the Leaders or YK; the sites that did not answer | 48 hours waiting |
| `decided` | `news.decided` | the submitter (not when they decided) | forwarded, approved (`late` when its time had passed), returned, rejected; another Team's site declined or took it off |
| `dropped` | `news.dropped` | the submitter | seven days |
| `published` | `news.published` | the submitter | live at its time; one that goes live as it is approved is told by `decided` alone |
| `restricted` | `news.restricted-digest` | `news:approve` | restrictive changes and unpublishing, gathered until 09:00 Europe/Istanbul |
| `sync_failing` | `news.sync-failing` | `news:approve` | a News's publication failed an hour, or stopped (the failure's class as the decision); once per failure, gathered |
| `sync_drift` | `news.sync-drift` | `news:approve` | the publisher found a News's record written by someone else and wrote core's over it (what it found is kept with the job); gathered |
| `mail_failed` | `news.mail-failed` | `news:approve` | an approved e-mail did not go ([E-mail](#e-mail); why as the decision); gathered |

`internal/newsnotice` sends them with `NEWS_NOTIFICATION=on` (off when unset;
any other value stops startup; it takes effect with `NEWS_WORKFLOW=on` and
SkyNotify configured). Each person is told on their own, through
`POST /v1/notifications` by their subject; SkyNotify reads the address and
picks the channels. Who that is is read when the notice goes:

- **The Leaders**: the Team's `LIDERLER` and `KOORDINATORLER`. Without one who
  can be written to, those of the nearest Team above that has one, else the
  approvers, who may decide there too.
- **The approvers**: whoever core lets approve a News at that moment, by the
  rule their own request would meet, looked for among the holders of
  `news:approve` and the Privileged Groups. DK reads and is not told.
- **The submitter**, unless their account is closed.

Nobody without an active account or a Primary e-mail is told, and nobody is
asked to decide on what they submitted themselves, nor reminded of it (their
other Team's site aside). A version decided or withdrawn before its notice goes
is left out of it; a notice with nothing left, or nobody to tell, ends
`unsent`.

The variables of all ten types:

| Variable | |
|---|---|
| `Items` | up to 20 News: `Title`, `NewsKind` (`duyuru`, `haber`), `TeamName` (empty: the club's), `Change`, `Url` |
| `Count` | how many there are, a number; more than `Items` holds past 20 |
| `Title`, `NewsKind`, `TeamName` | the first one's |
| `Decision` | the first one's `Change`: `forwarded`, `approved`, `returned`, `rejected`, and the Leader's `leader_returned`, `leader_rejected`, another Team's site's `surface_declined`, `surface_removed` (`news.decided`); `restricted`, `unpublished`, `surface_removed` (`news.restricted-digest`); `site` (`news.review-requested` to a site's Leaders); the failure's class (`news.sync-failing`) or code (`news.mail-failed`); the state it waits in, `leader_review` or `in_review` (`news.reminder`) |
| `Late` | `yes` when the version's time had passed (`news.decided`), else empty |
| `Live` | `yes` when the approval itself put the version out, a narrowing since or not (`news.decided` with `approved`), else empty: one that goes out later has `news.published` |
| `Audience` | `leaders`, `approvers` or `person` |
| `Url` | the panel's page: the one News, else the queue, the list or the publisher's health; empty without `PANEL_URL` |

A return's or a rejection's reason stays in the panel.

**Delivery.** A batch keeps its notices (`batch_id`): every try carries the
same ones under the same `Idempotency-Key` for each person, and a notice
written meanwhile goes in the next batch. What SkyNotify does not take is
tried again (1 minute after the try ended, doubling, at most an hour) and
given up a day after it was due (`failed`); what it refuses for good ends at
once. An unknown type is tried again: it may be seeded within the day.

**Turning it on.** With the switch off a notice is logged and ends `unsent`,
ten minutes after it was due. The wait is for a deployment: the core being
replaced leaves a due notice to the new one, which sends within half a
minute. A core from before this switch ends them at once, so deploy it off
first and turn it on in a later deployment, once SkyNotify has the types.

## For the next tickets

- **07 (inscribed's definition v3):** the fields the publisher writes are
  those of [Publisher](#publisher) "The record"; a field the definition
  lacks is `400` and the job retries (alarm after an hour).
- **11 (Media, the rest):** the person mark (`personFocus`,
  `consentConfirmed`) and the Team's media library. The person
  mark is checked at submission (`complete`). "Görseli kaldır" is done
  ([Media](#media)).
- **13 (Notify):** seed the ten types of [Notices](#notices).
- **14, 15 (panel):** `can` (`submit`, `withdraw`, `forward`, `decide`,
  `restrict`, `unpublish`, `archive`, `unarchive`), `publication`,
  `pendingState`, `lastDecided`, the history and audit routes; the
  publisher's `inscribed.failingSince` ("Yayın bekliyor") and the
  consistency check's routes ("core'u yeniden uygula": `reapply`); the
  e-mail's `capabilities.news.email`, count, test, `emailSends`, `emailTeams`,
  `can.withdrawEmail` and the forward's audience ([E-mail](#e-mail)). The
  queues read a list item's `pending` (who submitted, which Leader
  forwarded, since when it waits, the surfaces and e-mail it asks for),
  `publication` and `failingSince`; every person is named by the answer's
  `people` ([People](#people)).

## Retention and erasure

What goes by itself, and when:

| What | Goes | By |
|---|---|---|
| a published version (live or superseded), its Media; the News; inscribed's record | never: as long as the News | |
| a News in the trash (never published), with its versions | 30 days after it was put there | the sweep's `news_trash` |
| a version that came back (`returned`, `rejected`, `withdrawn`, `dropped`) and was never published | a year after its last change | `news_unpublished_versions` |
| a News left without a version | 30 days after its last change | `news_without_versions` |
| a draft | never by age | |
| a Media no version links any more | 7 days | the Media purge ([Media](#media)) |
| `news_events` | three years | `news_events_age` |
| `news_mail_outbox`, once ended | three years | `news_mail_outbox_age` |
| `news_mail_totals` ([Measures](#measures)), `news_click_days` ([Short link](#short-link)) | with their News: no person in them | |
| `news_surface_pins`, once ended | 30 days; at the next pin on the same site | `news_surface_pins_ended`; the pin |
| `news_surface_requests`, `news_media_removals` | with their version, their News | |
| `news_notices`, once done | 30 days | the scheduler |
| `news_publications`, once done or superseded | 30 days; the trail is `news_events` | the publisher |
| `news_consistency_checks` | 90 days | the publisher |

The sweep's rules ([retention-sweep.md](retention-sweep.md)) delete
nothing until `NEWS_RETENTION=apply`: then the daily run does with
`RETENTION_SWEEP_MODE=apply`, and the command's `--apply` whatever that is
(`news_mail_outbox_age` does not follow `NEWS_RETENTION`).

**Account erasure** (`anonymize_core`, `internal/user/news_erasure.go`), in
its one transaction, the affected News locked before the person's row, the
order the publisher holds them in:

- The person's drafts never sent are deleted (`state` `draft`, no
  `submitted_at`, theirs), with a News that was nothing else, but only where it
  is known that nobody else wrote any of it: `news_versions.others_wrote` is
  `false`. It becomes `true`, for good, once somebody other than its maker
  saves the draft, and is `true` from the start when the draft was made from a
  version somebody else made or wrote on (returned to the Leader who sent a
  member's text, taken back, restored, or changed over the live version).
  `NULL` is not known: a version from before migration `20261224900000`, or a
  draft made from one. Such drafts, and an import's, stay without the person.
  An editor open on a deleted draft gets `412`; a News that had been sent
  before keeps the version that came back, to restore from.
- **After a code rollback, before core is upgraded again**, run once:

  ```sql
  UPDATE news_versions SET others_wrote = NULL WHERE others_wrote IS FALSE;
  ```

  The release before does not say it when it copies another's version over a
  draft its maker wrote, so a `false` from before is not certain any more. The
  draft may have been sent since, and a draft made from a version that came
  back takes that version's `false`: every version is meant, not drafts alone.
  They become not known, and such drafts stay without the person.
- Everything sent stays, and what readers see does not change. The person's
  columns become `NULL`: `news` `created_by`, `trashed_by`, `unpublished_by`,
  `archived_by`; `news_versions` `created_by`, `updated_by`, `submitted_by`,
  `leader_reviewed_by`, `decided_by`; `news_events.actor_id` (`reapplied`
  included); `news_media_removals.removed_by`;
  `news_surface_requests.decided_by`; `news_surface_pins.pinned_by`;
  `news_mail_outbox` ([E-mail](#e-mail)). Core answers them left out.
- The notes they wrote go with them (`decision_note`, an audit row's `note`, a
  site's answer, a removal's `reason`), and so does another's note that holds
  their full name or address. A version's own text, its `change_note`
  included, is frozen once sent and stays.
- The notices to them are deleted.
- inscribed is not called: it holds no person (the byline is the Team's).

The proof counts `news_drafts_deleted`, `news_records_deleted`,
`news_rows_anonymized`, `news_events_anonymized`, `news_notices_deleted` and
`news_notes_cleared`, the others' notes that named them
([account-lifecycle.md](account-lifecycle.md)).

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
Team's rights ([ADR 0077](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0077-dk-reads-everything-and-writes-nothing.md), Entra's Global Reader with a separate
group membership).

The workflow: the live version stays while a change waits (Drupal's forward
revision); a scheduled version is published by a job at its time, only once
approved (Contentful's scheduled actions); a restored version is a new draft
that goes to approval again (SharePoint); featuring is bounded and ends by
itself (SharePoint boost, at most ten there, five here); the reviewer is a
group, any member approves (Microsoft Entra access reviews' group
reviewers). Deviations: YK approves its own submission and the record says
so (Contentful's admins skip the workflow instead; [ADR 0099](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0099-news-is-written-and-approved-in-core-and-core-alone-publishes-it-to-inscribed.md)); a
change that only narrows a published News needs no approval (SharePoint's
page approval sends every change; [ADR 0099](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0099-news-is-written-and-approved-in-core-and-core-alone-publishes-it-to-inscribed.md)); YK narrows the
surfaces and the e-mail at approval (Viva Amplify has no partial approval).

The publisher: the transactional outbox (Chris Richardson's pattern; Azure
Architecture Center's "Transactional Outbox pattern with Azure Cosmos DB")
writes the job with the change in one transaction and a relay delivers it
at least once; the write is made idempotent by inscribed's optimistic
concurrency (the version as an entity tag, `409` on a stale one, as Graph's
and Azure's `If-Match`) and by the data's digest, so a lost answer costs no
second write; retries back off (1, 2, 5, 10, 30 minutes, then hourly, as
Stripe retries its webhooks with a growing pause) and a failure a retry cannot mend
stops in a state a person clears (a dead letter, as Service Bus's); the
nightly comparison is a reconcile loop (Kubernetes' controllers: the
desired state written again, level-triggered, not each event replayed).
Deviations: the relay polls the table every 10 seconds instead of reading
the database's log (Debezium's change data capture): one table, a few jobs
a day, no broker to run; the newest job of a News supersedes the older ones
(the relay writes the record's state now, not each change in turn: a
reader only ever sees the latest); a record inscribed holds that core never
wrote is never overwritten, restored or archived, only reported; one core
wrote and someone else changed is written over (core's state wins), what
was found kept and YK told.
