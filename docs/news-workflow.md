# News workflow (foundation)

News (haber and duyuru) is written, versioned and approved in core; its
published form lives in inscribed's `news` collection, the one place the
sites, SkyApp and Notify read (ADR 0099 in e-skylab). A draft, and a version
waiting for a decision, never leaves core. This document covers the
foundation (sky_lab_genel `.scratch/icerik-platformu` ticket 08): the
records, who writes them, the Team setting, the draft routes. The
transitions and the audit route (ticket 09), the publisher (ticket 10), the
Media purposes (ticket 11) and retention and erasure (ticket 18) build on
it.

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

The version states are `draft` (the one being written), `leader_review`,
`in_review`, `approved`, `live`, `superseded`, `returned`, `rejected`,
`dropped` and `withdrawn`; only `draft` is written here. A News's `state` in
an answer is `trashed`, else its latest version's (the draft, else the one
waiting, else the live one). Down refuses while a News or an audit row is
kept.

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
| `news:approve` (ADMIN, YK) | nothing more (approving is ticket 09's) | every News |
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
| `PATCH /v1/news/{id}/draft` | A JSON merge patch (RFC 7396) over the draft with `If-Match`: a field left out keeps its value, `null` clears it, an object merges, a list is replaced whole. Without `If-Match` (or with `*` or a weak tag) `428 news_if_match_required`; any other tag than the current revision's `412 news_version_conflict`. `kind` and `ownerTeamId` are `422 news_kind_immutable`; an unknown field `400 invalid_body`. With no draft (the last version submitted or live, ticket 09) the patch starts a new draft from it; the live version stays live. Autosave writes over the one draft and writes no audit row. |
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

The spec's `news.alt_required`, `news.not_pending` and
`news.featured_limit` are ticket 09's, in this spelling.

## For the next tickets

- **09 (workflow):** `news.Access` already answers `LeaderReview` and
  `Approve`; the version states, the workflow columns, the `pending` pointer
  and `view=review|queue` are in place. Each transition writes its
  `news_events` row in its transaction (`insertEvent`), bumps `revision`,
  fixes the slug (`Slugify` + `SlugTaken`). A submitted version's content
  must not change afterwards: add the guard (a trigger) with the first
  transition.
- **10 (publisher):** `Projection` is the shape to map to inscribed's
  record (spec §4.2); `news.inscribed_*` and `published_slug` are its
  columns; the outbox `news_publications` is its migration.
- **11 (Media):** done, see [Media](#media). For 09: call
  `news.AltRequired` at submission; a `news_file` still `scanning` may be
  submitted and approved, but the publisher (10) sends only a file whose
  address is served (`MediaRef.URL`). Not here yet: the "Görseli kaldır"
  route, the person mark (`personFocus`, `consentConfirmed`) and the Team's
  media library (spec §10.6, ticket 11's first draft).
- **18 (retention and erasure):** never-published versions a year after
  their last change; trashed News (with their Media) after 30 days;
  `news_events` three years; account erasure sets `news.created_by`,
  `trashed_by`, `unpublished_by`, `archived_by`, the versions' `*_by`
  columns and `news_events.actor_id`/`note` to `NULL` ("Silinmiş
  kullanıcı"), deletes the person's never-submitted drafts, and leaves
  inscribed alone (no person there).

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
