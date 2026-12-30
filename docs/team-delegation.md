# Team delegation

A Leader manages their Team and every Sub-team below it through core
([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md)): they read its Groups and rosters, add and remove members, open
and delete Sub-teams ([Team structure](#team-structure); a Sub-team's code
is YK's to change unless `TEAM_DELEGATION_LEADER_CODES=on`), name the
Leaders of the Sub-teams below theirs ([Leaders](#leaders)) and move
Sub-teams between the Teams they manage ([Moving a Team](#moving-a-team)).
Editing a Team's profile comes later. Keycloak is only ever called by core's service account; the decision
is made in `internal/authz` (`Policy.Manages`, `ManagesStrict`,
`ManagesMembership`), from what core reads from Keycloak, never from the
caller's token.

## Switch: TEAM_DELEGATION

`TEAM_DELEGATION=off|on`, `off` when unset; any other value stops startup.

- **off**: no delegated way. Every Group route is Privileged's, exactly as
  before: a Leader gets the same 403, nothing is read for them and no row is
  written. `managedTeams` is `[]`; `GET /v1/users/me/managed-groups` answers
  `[]` to everyone but Privileged. [A person's Teams](#a-persons-teams)
  still answers: it reads, and decides nothing in Keycloak.
- **on**: a person who is not Privileged for Groups reaches the routes
  below for a Group they manage.
  It also turns on the Owner team inheritance below.

Turn it on only after Privileged comes only from the fixed root paths ([authz-roles.md](authz-roles.md)) and the Team code check ([team-codes.md](team-codes.md)) are in production and the tree report
([`team-structure-report`](team-structure-report.md)) shows no duplicate codes and no names with a `/` (security
review of #227), and after the report's `-seed-retired` has written to
`retired_team_codes` the codes the CMS's Teams and the sites' `TEAM_META`
name without a Group (Forms stores none) (review of #227): core reads
none of those systems, so a Sub-team code is checked against them only
through that table ([team-codes.md](team-codes.md) rule 3). Read the report's (e) too: a
protected `/UYELER` or area leaves every Team under it to Privileged, and
the startup canary only proves the opposite (a Privileged root reads as
protected). Roll back with `off` and a redeploy; the changes made
stay in Keycloak and in the audit record.

## Who manages what

- **Leader**: directly in a Team's `LIDERLER` or `KOORDINATORLER`,
  as Keycloak says now (`GET /users/{id}/groups`, then each such Group by id
  for its parent). A token issued before the person left the Group grants
  nothing.
- **Team**: a Group at least three deep under `/UYELER`, not under a
  Privileged root, not a Leader group (`authz.TeamOf`). `/UYELER` and its
  areas (`/UYELER/ARGE`) are no Team.
- `Manages(G)`: Privileged (`groups:manage`), or delegation on, G a Team or
  a Team's Leader group, and the caller a Leader of G's Team or of a Team
  above it.
- `ManagesStrict(G)`: G a Sub-team whose parent the caller manages. A Leader
  never changes their own Team's Leaders.
- **Membership** of G: `Manages(G)` for a Team; `ManagesStrict` of its Team
  for a Leader group, refused with `leader_group_needs_parent` when the
  caller manages the Team but not strictly. Nobody makes themselves a
  Leader, names a co-Leader or leaves their Team without one.
- **Protected group**: the Group or a Group above it holds a **realm
  role** in effect that is not let through (see [Realm roles](#realm-roles);
  mapped, or inside a client composite: Keycloak hides a composite's realm
  roles from core's service account, so they are read as the Group's
  effective realm roles), or maps a client role that is **no app role**
  (see [Role classes](#role-classes)), or a composite app role that holds,
  at any depth (8 levels; deeper counts as protected), a realm role or a
  client role that is no app role. Only Privileged manages it:
  `403 protected_group`. A protection that cannot be read refuses the
  write. Core logs each protected Group with its reason
  (`team delegation: group <id> is protected (realm role …)`), and ticket
  03's report lists the mappings (section (e)). A membership or structure
  write reads protection fresh; a read keeps each Group's answer 60 s. The
  team workspace and the News workflow decide their writes from the cached
  reads too (the workspace Group is kept a minute on top of the protection's
  minute), so a mapping change reaches them in at most about two minutes.
- **Look-alike names**: a Group whose name, blanks trimmed and case
  folded, starts with `LIDERLER` or `KOORDINATORLER` without being one
  (`LIDERLER-ESKI`, `LIDERLER `, `liderler`) is managed by Privileged only,
  as is everything under it: paths read by substring elsewhere could take
  its members for Leaders.

The target is read by its **Keycloak id** (`GET /groups/{id}` with its
`parentId`), and every Group above it the same way. The chain must agree
with the paths: each path is its parent's plus its own name, and no name
holds a `/`. Otherwise the request is `409 group_tree_mismatch` and logged
(ids and depth only). A Group named by its path or name is the Privileged
tool's shortcut: delegated, it is 403.

### Role classes

Roles are classed as in Microsoft Entra ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md)). A client role is classed by its **(client, role) pair**, never by
its name alone (`authz.ClassifyRole`):

- **App roles** (Entra's app roles): what they grant is bound to the
  holder or to the holder's Teams, so a Leader may hand them out by
  changing a Group's membership. The list (`authz.AppRoles`):

  | Client | Roles |
  |---|---|
  | `core` | `certificate:issue`, `certificate:revoke`, `certificate:template:manage`, `certificate:binding:manage` |
  | `core` | `url:create`, `url:get`, `url:update`, `url:delete`, `url:access` |
  | `forms` | `skyforms:access`, `skyforms:form:manage`, `skyforms:response:manage`, `skyforms:feedback:manage` (screens only: forms-backend decides each form by its collaborators or `skyforms:*`) |
  | `skynotify` | `skynotify:access`, `skynotify:templates:read` |
  | `frontend-main`, `frontend-arge`, `frontend-artlab`, `frontend-yildizjam`, `frontend-skydays` (the Site clients) | `content:read` |

  The broker's `read-token` left the list: no app reads it. `skycloud:access` stays
  unclassified until it is known whether it opens other people's files.
  The admin panel assigns exactly these roles from Uygulamalar
  ([app-assignments.md](app-assignments.md)).

- **Admin roles** (Entra's directory roles): every other client role. A
  Group that maps one, or under a Group that does, is a Protected group.
  The known ones (`authz.AdminRoles`): core's permission roles but
  `url:access`, `audit:read`, `users:read` and its service roles;
  `client:admin`, `content:write`, `cms:access` and `schema:sync` on any
  client; every role of `realm-management`; Forms' `skyforms:*`,
  `skyforms:feedback:*`, `skyforms:read-all` (DK's read-only role: every
  form and answer), `skyforms:account:erase`; SkyNotify's
  `templates:write`, `lists:*`, `mails:*`, `system-mails:read`,
  `announcements:send`, `account:erase`; Place's `place:admin` and
  `place:moderator`; `skycms`'s `cms:account:erase`. A pair on both lists
  is an admin role. `cms:access` is named on its own, so a Site editor's
  Group stays protected even if Keycloak answered its composites without
  `content:write`.
- **Unclassified**: a role on neither list counts as an admin role
  (fail-closed). Each protection read that meets one logs
  `team delegation: client role <client>:<role> is unclassified and counts
  as an admin role …` and counts it on `/v1/metrics` as
  `skylab_team_delegation_unclassified_roles_total{role="<client>:<role>"}`
  (role names only, at most 64, the rest as `other`).

A composite app role is delegable only when every role it holds is too.
The same role name on another client is another pair: `content:read` on
the panel's `admin` client, or `skyforms:access` on the old `dotnet`
client, is unclassified. Either list changes only by a deliberate, separate change; a new
role stays protected until then. Keycloak roles flow down to subgroups
(Entra's app roles do not), so an ancestor's mapping protects the Groups
under it.

### Realm roles

Core never opens a realm role (its service account holds no `view-realm`):
it reads the realm roles a Group holds in effect, the Groups above it
included, each with Keycloak's own `composite` flag
(`GET /groups/{id}/role-mappings/realm/composite`). A realm role protects
unless `authz.DelegableRealmRole` lets it through, which needs both:

- it **holds nothing** (`composite` false; an answer without the flag
  counts as composite), and
- it is **everyone's** (`USER`, `offline_access`, `uma_authorization`:
  production's default role gives every account all three, so a Group
  that maps one hands nobody a role they lack; [ADR 0076](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0076-permissions-come-only-from-groups-and-the-console-uses-separate-master-accounts.md)'s
  `everyonesRealmRoles`), or a Java-era **membership mirror**: the name of
  the area or the top Team on the Group's path (`/UYELER/<area>/<top
  Team>`: `WEBLAB` on `/UYELER/ARGE/WEBLAB` and every Group below it). A
  mirror names a Group the person is in already, so a Leader adding someone
  hands them nothing the membership does not. A Sub-team's name is no
  mirror: Leaders open Sub-teams, so a Sub-team could be named after any
  role.

Everything else protects, whatever its name: `ADMIN`, `YK`, `DK`, a `YK_`
or `DK_` role, any name holding "admin" (`Skymail-Admin`,
`Skynotify-Admin`, Turkish `İ` read as `I`), `<TEAM>_LEADER`, a leader
subgroup's name, another Team's name, a Sub-team's name (`FRONT` mapped
on `WEBLAB` protects `WEBLAB/FRONT` too), a name no area or top Team on
the path has (`SKYDEVOPS` on `/UYELER`), and every composite realm role (`<TEAM>_LEADER` holds Forms'
seat and `skycloud:access`; core cannot see what a composite holds, the
reason the 2026-10-12 exemption was taken back). Privileged roots and the
Groups under them are no Team (`authz.TeamOf`), so no realm role opens
them to a Leader.

Production (Keycloak drift alarm, 2026-12-03) holds `USER` on `/UYELER`
and top Teams' own names on them: with this rule they no longer shut every
Team. The role cleanup still takes every Java-era realm role off the
groups; until then a Team whose
chain holds one that protects stays Privileged's, and the report's (e)
names it with the role. `authz.ClassifyRealmRole` answers `admin` for every
realm role, for callers that name a role's class (the membership notice).

## Owner team inheritance (Events)

A Leader of a Team leads the Teams below it too ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md)): with `TEAM_DELEGATION=on`,
a person directly in a Team's Leader group is a Leader (`LEADER`, not
`MEMBER`) of every Owner team below that Team. Every Owner team decision
reads it from `ownerLevels`: Events, Event days and Sessions, drafts, the
applications and tickets of the Event, door check-in, competitions,
competitors, certificates and certificate templates. With delegation off
nothing changes.

- The token names the caller's Groups, not where the Owner team sits, so
  core reads the realm's Groups with its service account
  (`identity.TeamTree`, `ListGroups`) and finds the one Group named after
  the Owner team, compared without case; the decision then matches the
  name exactly, as before. No Group or more than one: no inheritance.
- Both ends are Teams as delegation reads them (`authz.TeamOf`): an area's
  `KOORDINATORLER`, `/UYELER`'s Leaders and a Group under a Privileged root
  lead nothing below them. A Sub-team's Leader stays a `MEMBER` of the Team
  above; a sibling Team's Leader gets nothing.
- The tree is read only for a caller in some Team's Leader group whose own
  Team is not the Owner team. A failed read (Keycloak down, 5 s) answers no
  inheritance for 10 s: the Leader leads only their own Team, as before.
- `GET /v1/users/me/capabilities` lists those Sub-teams in `teams` with
  `levels: ["LEADER"]`, so the panel finds their decisions.
- More people read an Event's applicants (participants' personal data).
  The Team audit record does not cover Event decisions; whether it should
  is open ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md) "Açık").

## Team settings

`PUT /v1/groups/{id}/settings` `{"competitionManagers": "leaders" |
"members", "newsMemberAuthoring": "leaders" | "members",
"problemReportAccess": "leaders" | "members",
"meetingLateMinutes": 0–240, "absenceNoticeExcused": true | false,
"memberResources": true | false}` writes a Team's own settings as its Group's attributes and
answers the applicable settings (the last three are the team workspace's, taken and
answered only on a top Team whose workspace is open:
[team-workspace.md](team-workspace.md#team-settings)). A field left out keeps its value; at least one is
given; an unknown field or value is `400`, so the attributes that stay
Privileged's (`public_listing`, `public_leaders`, `team_door_scan`) are not
written here. The other attributes stay as they are. The Team's
Leader, a Leader of a Team above (delegation on, `Manages`) and Privileged
write them; a protected Group is Privileged's; only a Team takes them (a
Leader group, an area or a root: `400`). Each change is a
`group.attributes` row with the old and new value, a refusal a `denied`
row, as every delegated write. The panel reads the values from the Group's
attributes (`GET /v1/groups/{id}`).

- `problemReportAccess` determines who on the app's Team may read, answer
  and close problem reports. The default, `leaders`, covers the Team's
  Leaders and coordinators. Only an explicit `members` opens access to the
  whole Team. This choice does not change who receives notifications.
  The setting follows the manager and protected Group rules above.
  `PROBLEM_REPORTS` defaults to `off`. Setting this field requires `on`
  and the app's owner Team. Otherwise the whole change is rejected (400).
  When Core cannot read the owner Team at that moment, nothing is written
  and the request returns `503 problem_report_unavailable`.
  Omitting it keeps the choice, skips the owner lookup and leaves this
  field out of the response.
  [The app register](../config/problem-report-apps.json) maps `skyapp` to
  `MOBILAB`. Core checks the file at startup and resolves the code to the
  single Group at `/UYELER/ARGE/MOBILAB` when saving the choice.
  The Group attribute is `team_problem_report_access`. Missing, ambiguous
  or invalid values mean `leaders`. Creating or editing a Group through
  the general routes cannot set or clear this choice.

- **Retired: `membersManageCompetitors`** (`members_manage_competitors`,
  retired 2026-11-23: any member could add anyone under any name). It let every member of the Owner team add, edit
  and remove anyone as a competitor, on by default. core no longer reads it
  and the route takes it no more (`400`); a value an older core wrote stays
  on the Group, unread and harmless, until someone removes it (Privileged,
  as any other attribute). Who writes someone else's competitor now is who
  manages the Event's Competitions, the Competition module's rule
  ([competitions.md](competitions.md) "Who"): Privileged
  (`competitor:manage`, the old name of `competition:manage`), the Owner
  team's Leaders and coordinators and a Leader of a Team above, and the
  members while `competitionManagers` is `members`. Editing the Event is
  not enough: the members the Event policy lets edit the Team's Events
  (`GECEKODU`) withdraw only themselves, as any member. A
  person still withdraws themselves as a competitor (`DELETE` of their own
  row; nobody is added, `POST /v1/competitors` is `410 competitors_closed`)
  and brings back (`reinstate`) only a row
  they withdrew themselves: one the managers withdrew comes back only
  through a manager. Nobody writes the score or the win of their own
  competitor, a Leader and Privileged included (`403 own_competitor`, as the
  Competition ledger's `own_entrant`). Members still read the competitors.
  The capabilities' `competitor.create/update/delete` say the same.
- `competitionManagers` (`team_competition_manage`, "Yarışmaları kim
  yönetir"; the Team's own Leader turns it on): who manages the Team's Events' Competitions. `leaders`, the
  default, is the organizers: the Team's Leaders, Leaders of a Team above
  and Privileged. `members` lets all the Owner team's members, its
  Sub-teams' members included, manage them too, except archiving and
  restoring ([competitions.md](competitions.md) "Who"). The attribute is
  `true` for `members`, `false` for `leaders`; only `true` (case and blanks
  aside) opens it. It **widens** what the members may do (their
  Competitions and their Events' competitors), and still is the manager's,
  not only Privileged's: [ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md) keeps widening attributes Privileged's and
  makes this one the exception (as Teams' "Who can manage tags", which a
  team owner sets). The decision reads the Owner team's own Group from the
  realm's Groups kept a minute (`identity.TeamTree`); core's own write
  forgets them (a read already running then is not kept, and the next
  decision reads again), and so does another core process's, told through
  Postgres (`identity_groups_changed`,
  [keycloak-admin-permissions.md](keycloak-admin-permissions.md) "Other core
  processes"); a write in the Keycloak console is seen within the minute.
  It **fails closed**: a tree that cannot be read, or a code that is not one
  Group's, is `leaders`. Leaders lose nothing by it.
- `newsMemberAuthoring` (`team_news_member_authoring`, "Haber
  yazabilenler: Liderler ve koordinatörler / Tüm üyeler"; [ADR 0099](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0099-news-is-written-and-approved-in-core-and-core-alone-publishes-it-to-inscribed.md) karar
  6, [news-workflow.md](news-workflow.md)): who writes the Team's News.
  `leaders`, the default, is the Team's Leaders and coordinators, a Leader
  of a Team above, and `news:manage`; `members` lets the Team's members
  (its Sub-teams' members included) write their own drafts too, whose
  versions then go to a Leader before YK. The attribute holds
  the word itself; only `members` (case and blanks aside) opens it, and an
  unknown or missing value is `leaders`. Each Team has its own: a Team
  above does not open its Sub-teams. Like `competitionManagers` it
  **widens** and still is the manager's ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md)'s exception, written in
  [ADR 0099](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0099-news-is-written-and-approved-in-core-and-core-alone-publishes-it-to-inscribed.md)): the Team's Leader, a Leader of a Team above and Privileged;
  a protected Group Privileged's alone. The News decisions read it from
  the Team's own Group by id, kept a minute and forgotten by core's own
  write, as the team workspace reads its Groups. Taken and answered only while
  `NEWS_WORKFLOW` is on (as the workspace's two follow `TEAM_WORKSPACE`):
  off, a body of it alone is `400` and the answer leaves it out.

## Team profile

`PATCH /v1/groups/{id}/profile` writes what a Team's page and lists say of
it, as its Group's attributes:

| Field | Attribute | Rule |
|---|---|---|
| `displayNameTr`, `displayNameEn` | `display_name_tr`, `display_name_en` | at most 64 characters |
| `descriptionTr`, `descriptionEn` | `description_tr`, `description_en` | at most 255 characters, what Keycloak stores of a Group attribute |
| `logoMediaId` | `logo_media_id` | a `team_logo` Media the caller uploaded |

```
PATCH /v1/groups/{id}/profile
{"displayNameTr": "Web Laboratuvarı", "descriptionTr": "…", "logoMediaId": "6e1f…"}
→ 200 {"displayNameTr": "Web Laboratuvarı", "displayNameEn": "Web Lab", "descriptionTr": "…",
       "descriptionEn": "", "logoMediaId": "6e1f…", "logoUrl": "https://…",
       "logoSizes": {"card": {"url": …}, "page": {"url": …}}}
```

- **Who.** As the [Team settings](#team-settings): the Team's Leader, a
  Leader of a Team above (delegation on, `Manages`; the managed tree's
  `can["team.settings"]` says so for both) and Privileged. A protected
  Group is Privileged's. Only a Team has a profile: a Leader group, an
  area or a root is `400`.
- **Which fields.** Only those above. A field left out keeps its value;
  `null` or `""` clears it (`logoMediaId: null` removes the logo); at least
  one is given. Any other field is `400 invalid_body` and nothing is written, so the
  attributes that stay Privileged's (`public_listing`, `public_leaders`,
  `team_door_scan`) are never written here.
- **How.** Keycloak writes a Group's attributes as a whole. The Group is
  read, the change merged in and the whole written back under the Team code
  lock every other Group write of core takes, so the attributes the request
  does not name keep the value they have at that moment.
- **Texts** are plain text: blanks around them are dropped, and a line
  break, a control character, one that turns the writing direction or an
  angle bracket is `400 team_profile_invalid` (`field`, `reason`
  `invalid_characters`), as is a text past its length (`reason` `too_long`,
  `max`). A text sent as it is stored is not checked and stays as it is, so
  an older value that breaks a rule does not refuse a change of another
  field. A Sub-team is still opened with a name of up to 80 characters
  ([Team structure](#team-structure)); such a name stays until someone
  changes it here.
- **Record.** A change is a `team.profile` row with the old and new values
  (the logo as its Media id), a refusal a `denied` row. A request that
  changes nothing writes neither.

### Logo

The logo is uploaded first, with `POST /v1/media` and `purpose=team_logo`:
a PNG or WebP of at most 1 MiB, never an SVG, public
([media-lifecycle.md](media-lifecycle.md)). Anyone signed in uploads one;
what matters is who links it:

- Only the caller's **own** upload is linked, Privileged's included. Someone
  else's is answered as one that does not exist (`422 media_not_linkable`).
  The logo the Team already has may be sent again by anyone who manages it,
  so a form that sends the whole profile works.
- Another purpose is `422 media_purpose_mismatch`, an image that is not
  square `422 media_not_square`.
- `PATCH /v1/groups/{id}` (Privileged's) still replaces the attributes as a
  whole; a `logo_media_id` it changes passes the same check, and one it
  leaves out removes the logo.

The attribute names the logo; a Media attachment (owner `group`, role
`team_logo`) keeps the Media from being purged. The two are in two systems:
core links the Media before it writes the attribute and unlinks the
previous logo after, and a list shows a logo only while both name the same
Media. A replaced or removed logo, and a deleted Team's, is detached and
purged 30 days later like any other Media. A Group deleted in Keycloak's own
console keeps its logo's Media.

`GET /v1/teams` and the rosters (`GET /v1/teams/{team}/members`,
`/leaders`) answer `logoUrl` and `logoSizes`, left out for a Team without a
logo. The panel reads the current values from the Group's attributes
(`GET /v1/groups/{id}`) and an unlisted Team's logo from
`GET /v1/media/{logo_media_id}`.

## Role rules

The role cleanup ("Microsoft gibi"): access comes through Groups, and a role is mapped only where the rule allows it. These hold for every caller, Privileged included.

- **No direct role on a person.** `POST /v1/users/{id}/client-roles` for a person answers `403 direct_role_not_allowed`, with a `detail`. A client's service account (Keycloak's `serviceAccountClientId`) still takes one, from someone in the ADMIN root (403 `service_account` for anyone else). `DELETE /v1/users/{id}/client-roles` stays: the direct roles given before are taken off with it. Switch: `DIRECT_USER_ROLES=off|on`, `off` when unset (refused); any other value stops startup; `on` gives the route back as it was, as the way back. Both routes change a privileged person's roles, and `DELETE` a service account's, only for someone in the ADMIN root (403 `privileged_target`, `service_account`; [user-accounts.md](user-accounts.md#who)). Both write a `user.roles` row in the Team audit record, a refusal a `denied` one ([team-audit.md](team-audit.md)).
- **Role placement.** `PUT /v1/groups/{id}/client-roles` adds a client role only to:
  - a Privileged root itself (`/ADMIN`, `/UYELER/YK`, …), not a Group under one (a YK duty group);
  - a top Team's Leader group (`/UYELER/<area>/<team>/LIDERLER` or `KOORDINATORLER`), not a Sub-team's;
  - a top Team itself (`/UYELER/<area>/<team>`), an **app role only** (the app roles list above: Forms' seat `skyforms:access`, SkyNotify's `skynotify:access` and `skynotify:templates:read`, …; [ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md)). Every member of the Team and its Sub-teams gets it, and the Team stays delegable. An admin role or an unclassified one there is `409 role_placement` with `reason` `top_team_admin_role`: it would make the Team Protected. The class is read by the role's name;
  - a role group: a leaf right under `/ROLLER` (`/ROLLER/<APP>-<ROLE>`).

  Anywhere else the write is `409 role_placement`, with a `reason` member and a `detail`: `members_root` (`/UYELER`), `area`, `team` (a Sub-team), `top_team_admin_role`, `sub_team_leader_group`, `privileged_subgroup`, `roles_root` (`/ROLLER` itself), `roles_group_not_leaf` (a role group with Groups under it), `roles_nested`, `outside_role_places` (any other Group). Only an add is refused: a write that keeps or takes off mappings made before the rule goes through, so they can be cleaned. When the Group's mappings cannot be read, every role counts as an add. One exception: with `APP_ASSIGNMENTS=on`, a write that adds or takes off an app role of a Team, a Sub-team or a Leader group is `409 role_placement` with `reason` `use_app_assignments`, before the other rules; those app roles are the Uygulamalar page's ([app-assignments.md](app-assignments.md)), and a mapping read that fails refuses the write. Realm roles are not this route's.
- **No Keycloak administration through core.** A role mapping write (`PUT /v1/groups/{id}/client-roles`) or a direct role (`POST /v1/users/{id}/client-roles`, a service account included) that adds a `realm-management` role, or a client role that holds one as a composite at any depth (8 levels; deeper counts as one), is `403 keycloak_admin_role`, before the placement rule. A composite that holds a realm role counts as one too: core cannot read into realm roles (no `view-realm`), so it fails closed. Keycloak administration is given in Keycloak's console only. Core's Keycloak layer refuses a `realm-management` add on its own as well.
- **Role groups stay leaves, and roles stay in place on a rename.** `POST /v1/groups` under a role group (`/ROLLER/<X>`) is `409 role_placement` (`roles_group_not_leaf`). A rename that would move a Group's client roles from an allowed place to a refused one (a top Team's `LIDERLER` renamed into a Team) is `409 role_placement` with the new place's reason; a Group mapped against the rule from before renames as before. Core has no Group move route; Keycloak's console stays outside these rules (the console audit watches it, [console-audit.md](console-audit.md)).
- **No membership change in a Keycloak administration Group.** A Privileged add or remove in a Group that holds a `realm-management` role, or under one, mapped or inside a composite (a client role's or a realm role's), is `403 keycloak_admin_group`: such a Group is changed in Keycloak's console only, by its writers. While no e-skylab Group holds a `realm-management` role this never happens; it is defence in depth against the `manage-users` → administration Group escalation. A delegated request never reaches such a Group: its role is an admin role, so it is `protected_group` first. A Group that cannot be read fails the change.

Errors are RFC 9457 problems with `code` (and `reason` for placement). The panel (core-frontend) drops "ekstra rol ekle" and shows `detail` on a refusal.

**Microsoft Entra.** Matches: access through groups (group-based assignment), administrative roles only on dedicated groups (role-assignable groups), app roles handed out by group membership, and a directory's admin roles kept off ordinary groups. Deviations:

1. **No direct app role on a person through these routes.** Entra lets an app role be assigned to a user or a group; here only to a Group (a service account aside). The panel's app assignments ([app-assignments.md](app-assignments.md), `APP_ASSIGNMENTS`) give an app role, and only an app role, to a Team, a Sub-team, a Leader group or a person, with an audit row each, as Entra's "Users and groups" does; these routes and their rules stay as they are.
2. **Placement is by place in the tree, not by a group flag.** Entra marks a group role-assignable when it is created (`isAssignableToRole`) and the mark cannot change; here the rule reads the Group's path (Privileged root, top Leader group, `/ROLLER` leaf). A Group moved or renamed into a place gets its rights; core's name rule ([team-codes.md](team-codes.md)) reserves `ROLLER` for `/ROLLER` itself and keeps the roots from being moved or made by a rename.
3. **Keycloak roles flow down to subgroups** (Entra's do not), so a role on a Group with Groups under it is refused, and a Leader group takes roles only at the top Team. A top Team takes app roles on purpose: one mapping reaches the whole Team tree (Entra's nested groups would not get it).
4. **The administration blocks are ours.** Entra keeps directory roles off non-role-assignable groups by itself; Keycloak does not, so core refuses mapping administration roles and changing membership where they are, and the console's writers keep them.

## Forms' people picker

`GET /v1/users?q=…&clientId=forms&role=skyforms:access` is Forms' people picker (forms-frontend `useUser.js`, with the person's own `skyforms` token). The answer stays a plain array of the safe card (`id`, `email`, `firstName`, `lastName`, `profilePictureUrl`, `profilePictureSizes`, `status`, `displayName`).

- **With `users:read` or Privileged** (`users:manage`, a reader root): as before, every seat holder who matches, the full card for a full reader.
- **A member without `users:read`**: a person (no service account, no product token) whose token's `groups` name a member's Group: a Team, a Sub-team or a Leader group (`/UYELER/<area>/<team>…`), or a Privileged root or a Group under one. `/UYELER` itself (where an account that signed itself up lands), an area, `/ROLLER` and anything else are no member: `403`, as is a token without `groups` (or an overage core could not read). For them:
  - only `role=skyforms:access` (any other role `403`); no `role` stays `403` (never the whole list);
  - `q` of at least three letters; a shorter one answers `200 []` without reading anything;
  - at most ten people, sorted by last and first name; matched by the names only, so a part of an address finds nobody; a query that is a whole address answers its holder with the address unmasked; every other answer masks the address (`a***@example.com`), as the candidate search does;
  - only members: a seat holder through a member's Group or a role group (`/ROLLER/FORMS-ACCESS`), or one whose own Groups make them a member (a seat through the default roles alone, on an account in `/UYELER` only, is not found);
  - 30 searches a minute per person, then `429 rate_limited` with `Retry-After: 60`.

  Switch: `SEAT_SEARCH_MEMBERS=on|off`, `on` when unset; `off` answers such a member `403` as before; any other value stops startup.
- **Every seat search**: the holders through a direct mapping (on a person, or on a Group and every Group under it, Keycloak's inheritance) are read whole and kept a minute, so a short query finds every one of them, not only those in Keycloak's first 50 matches. They are matched by core's profile names (a name changed in core only is found), Turkish letters folded (`ı`, `I`, `İ`, `i` match each other, so do `ş`/`s`, `ğ`/`g`, `ü`/`u`, `ö`/`o`, `ç`/`c`). People who may hold the seat through a composite or the default roles are found as before through Keycloak's search (its first 50) and core's profile search, and the first 50 of them that match have their effective roles read (kept a minute). A membership or role mapping written through core drops what is kept at once; one made in Keycloak's console shows within the minute.

**Microsoft Entra.** Entra lets a member enumerate every user and read their public properties; a guest cannot. Here a member finds only the seat holders who are members, ten at a time, by name, with the address masked, and an account outside the Teams (Entra's guest) finds nobody: stricter than Entra.

## Routes

| Route | Delegated rule | Notes |
|---|---|---|
| `GET /v1/users/me/capabilities` | everyone | `managedTeams` (docs/authz-roles.md), `can["audit.read"]` |
| `GET /v1/users/me/managed-groups` | everyone | the tree below |
| `GET /v1/groups/{id}` | `Manages` | the Group and its attributes |
| `GET /v1/groups/{id}/members` | `Manages` | the roster with Source groups; a Leader sees id, names, e-mail, profile picture |
| `GET /v1/groups/{id}/member-candidates?q=` | `Manages` | below |
| `POST /v1/groups/{id}/members` `{userId}` | membership of the Group | an active account; limits below |
| `DELETE /v1/groups/{id}/members/{userId}` | `Manages` of the Group, membership of the Source group | the person leaves the Group they sit in |
| `PUT /v1/groups/{id}/settings` | `Manages` (a Team only) | the Team's own settings, below |
| `PATCH /v1/groups/{id}/profile` | `Manages` (a Team only) | the Team's names, short description and logo ([Team profile](#team-profile)) |
| `POST /v1/groups/{id}/children` `{code, displayNameTr, displayNameEn?}` | `Manages` of the Team | a Sub-team ([Team structure](#team-structure)) |
| `PUT /v1/groups/{id}/code` `{code}` | Privileged only; `ManagesStrict` with `TEAM_DELEGATION_LEADER_CODES=on` (`Policy.ChangesTeamCode`) | the Sub-team's code |
| `DELETE /v1/groups/{id}` | `ManagesStrict` | the Sub-team and every Group under it, all empty |
| `GET /v1/groups/{id}/leaders` | `Manages` | the Team's Leaders and Coordinators ([Leaders](#leaders)) |
| `POST /v1/groups/{id}/leaders` `{userId, kind?}` | `ManagesStrict` | names a Leader; opens the Leader group |
| `DELETE /v1/groups/{id}/leaders/{userId}` | `ManagesStrict` | `{lastLeader}` |
| `GET /v1/groups/{id}/move-preview?parentId=` | as the move | what the move would do ([Moving a Team](#moving-a-team)) |
| `POST /v1/groups/{id}/move` `{parentId}` | `ManagesStrict` of the Team, `Manages` of the new parent | the Team with everything under it |
| `GET /v1/team-audit-records` | none: a Leader is `403` | the `audit:read` role only ([team-audit.md](team-audit.md#get-v1team-audit-records)) |

`GET /v1/groups`, `POST /v1/groups`, `PATCH /v1/groups/{id}` and the
client-role routes stay Privileged's (Forms reads the list).

### Writes

A delegated write has 10 s in all (past that it is 503), one at a time per
person (a second is `429` with `Retry-After: 1`; the minute's budget
answers `Retry-After: 60`). Before anything else it checks the **canary**:
a Privileged root that exists must read as protected (its core role
mappings). Keycloak answers a service account without `view-clients` an
empty role mapping with no error, so without it core would read every Group
as unprotected. When no root reads as protected, every delegated write is
`503 protection_unverified` and core logs an `ERROR team delegation:
protection cannot be verified …` line; a pass is kept 60 s. Core runs the
check at startup too when delegation is on. The caller's Groups,
the target and its protection are read fresh and decided first, outside
any lock: a caller who may not write (most often one who leads no Team of
the Group, or whose own account is no longer active) is refused there and
never waits for the lock or holds a database connection for it. Then the
write runs under the Team code lock (`teamcode.Ledger`, the advisory lock
creates and renames hold), with everything read fresh again inside it. A
core takes the lock for one request at a time: the others wait in the
process holding no connection, so queued writes never use up the pool;
the wait for another core's lock is bounded too (`lock_timeout` 10 s). Its refusals (`forbidden`,
`protected_group`, `leader_group_needs_parent`, `group_limit`,
`group_tree_mismatch`, `team_code_not_unique`, `team_code_privileged_only`) are recorded as `denied` rows
([team-audit.md](team-audit.md)); a change is recorded as Privileged's are,
with `actor_basis` `leader` and the Team that grants it. No row, no change:
503 `audit_unavailable`.

- `409 group_limit`: the add would put the person directly in more than
  `TEAM_DELEGATION_GROUP_LIMIT` Groups (25, so the token stays small). A repeat
  add of a member is no new Group.
- `409 team_code_not_unique`: a Group on the way to the target (Leader
  groups aside) shares its name, without case, with another Group of the
  realm, so the member would also count in the other Team (Owner team
  decisions read names). Only Privileged writes there. The realm's names
  are read once a minute.
- `429 rate_limited` (`Retry-After: 60`): more than
  `TEAM_DELEGATION_WRITES_PER_MINUTE` (60) delegated writes of one person in
  a minute. Privileged has no budget.
- `404`: the person is no active account of core (erased, being erased,
  never signed in).

The team membership mail goes as before; its `LeaderName` ("İşlemi yapan")
is now whoever made the change, a Leader too.

### Deciding for someone who is not the caller

An Invitation accepted days after it was sent, an Access request approved,
an Access review applied at the window's end: each writes as a person who
is not the caller at that moment, and must not write what that person may
no longer do. `identity.Service.PrincipalFor` reads the person's authority
now, the way their token would carry it, with core's service account:

- **Groups:** every Group they are in (`GroupsForUser`, full paths), so a
  person in more Groups than a token carries (the Group overage,
  [ADR 0059](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0059-authorization-follows-the-microsoft-model.md)) is read whole.
- **Roles:** core's client roles they hold in effect
  (`EffectiveClientRoles` of `core`: direct, through their Groups and the
  Groups above them, the default roles and composites). This is what a
  token's `resource_access.core.roles` carries; the Groups' own role
  mappings alone would miss a role mapped to the person directly or held
  through a composite.
- **Account:** an active account of core (not erased or being erased) and
  enabled in Keycloak; otherwise `ErrForbidden`.

The result goes to the same decisions as a token's
(`MembershipWriteDecision`: Privileged writer, Privileged reader, Leader,
Protected group), which read the Leader groups fresh anyway. A read that
fails is `ErrPrincipalUnavailable` with the zero Principal, which no write
allows: fail-closed. Nothing is cached. Code:
`internal/identity/principal_for.go`.

### Team structure

Leaders open, rename and delete Sub-teams ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md)). The same three routes serve Privileged on
every Team (top Teams included) and a Leader with delegation on; every
check and the Keycloak write run under the Team code lock, the Groups read
again **by id** inside it (a Group named by a path or a name is 404 for
Privileged, 403 for a Leader). A refusal of a Leader is a `denied` row with
its code; a change is a `team.create`, `team.code` or `team.delete` row.

- **Open a Sub-team**: `POST /v1/groups/{id}/children`
  `{code, displayNameTr, displayNameEn?}` under a Team (an area, a root, a
  Leader group or a Group outside `/UYELER` is `400`). The code passes the
  name rule ([team-codes.md](team-codes.md)) and must be free everywhere;
  `LIDERLER`, `KOORDINATORLER` and every name that starts like them
  (`LIDERLER-ESKI`) are `422 reserved_name` here for everyone: a Leader
  group is made only by naming a Leader (review of #227).
  The display names (Turkish required, at most 80 characters each) are
  written as `display_name_tr`/`display_name_en` in the same Keycloak write.
  Answers `201` with the Group.
- **Change a code**: `PUT /v1/groups/{id}/code` `{code}`, a Team only
  (`400` otherwise). **Only Privileged (YK) by default**: a code is the key the CMS, the sites, Forms' template match
  and door scanning hold (the table in [team-codes.md](team-codes.md#when-a-path-or-a-code-changes)),
  so a Leader who manages the Sub-team strictly gets
  `403 team_code_privileged_only` (a `denied` `team.code` row with
  `leader` and their Team); the refusals that come first keep their own
  answers (`403` for their own Team, `403 protected_group`).
  `TEAM_DELEGATION_LEADER_CODES=off|on` (`off` when unset; any other value
  stops startup) is the one switch that opens it: on, a Leader changes the
  code of a Sub-team they manage strictly, never their own Team or a top
  Team. The same name rules for everyone. While core's
  records name the old code it is `409 code_in_use` with `records`, the
  kinds (`event`, `certificate`, `certificate_template`,
  `certificate_template_binding`, `event_co_organizer`, `certificate_font`,
  `problem_report_app` for the problem report app register), never a
  record. The old code is retired
  (`renamed`); every Group under the Team moves with it; every kept Group
  read (Group overage, delegation, the Owner team tree) is forgotten. The
  same code is a no-op `200`.
- **Delete**: `DELETE /v1/groups/{id}`, for a Team, takes every Group under
  it too (delegation on; off, a Team with any Group under it is `409
  not_empty` as before), once all of them are Sub-teams or Leader groups, nobody is in any
  of them (Leader groups included: `409 not_empty` with `members` and
  `children`), none maps a role (`403 group_delete_protected`) or is
  protected, and core's records name none of their codes
  (`409 code_in_use` with `records`). Every code given up is retired
  (`deleted`), Leader groups' aside. The rest is [group-deletion.md](group-deletion.md).
- **Limits** (every caller, Privileged too): at most
  `TEAM_SUBTEAM_DEPTH_LIMIT` (2) levels of Sub-teams below a top Team and
  paths of at most `TEAM_PATH_LENGTH_LIMIT` (128) characters, a code
  change's longer paths below included (`409 depth_limit`); at most
  `TEAM_SUBTEAMS_LIMIT` (20) Sub-teams per Team, Leader groups aside
  (`409 children_limit`).

The managed tree's `can` says it per Team: `subteams.write` (`Manages`),
`team.delete` (`ManagesStrict`) and `code.write` (`ChangesTeamCode`: a
Leader's is `false` unless `TEAM_DELEGATION_LEADER_CODES=on`).

### Leaders

A Leader names the Leaders of the Teams below theirs, but no co-Leader of their own Team ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md)).
Privileged on every Team, a Leader (delegation on) on a Team they manage
strictly: the Leaders of the Sub-teams below their own. A top Team's
Leaders are Privileged's alone, and nobody changes the Leaders of their own
Team (adds a co-Leader, makes themselves one, leaves).

- `GET /v1/groups/{id}/leaders` (`Manages`): `[{…person, kind, groupId}]`,
  `LIDERLER` first, then `KOORDINATORLER`, each by username. A Leader sees
  the person's id, names, e-mail address and profile picture.
- `POST /v1/groups/{id}/leaders` `{userId, kind?}`, `kind` `LIDERLER` (the
  default) or `KOORDINATORLER` (anything else `400`), a Team only (`400`
  otherwise). When the Team has no such Leader group, core opens it right
  under the Team, under the Team code lock (a `team.create` row): **the only
  way a Leader group is made once delegation is on**. With delegation on,
  `POST /v1/groups` and a rename through `PATCH /v1/groups/{id}` refuse a
  leader subgroup's name (`422 reserved_name`), Privileged's too, and no
  Group is created under a Leader group (`400`); off, they work as before
  (the Team code check's exception). The person is an active account (`404`
  otherwise); a delegated add keeps them within `TEAM_DELEGATION_GROUP_LIMIT`
  (`409 group_limit`) and never reaches a protected Leader group
  (`403 protected_group`). A repeat add changes nothing. `204`.
- `DELETE /v1/groups/{id}/leaders/{userId}`: the person leaves every Leader
  group of the Team they are directly in (`404` when none). Answers
  `{"lastLeader": true}` when the Team has no Leader or Coordinator left;
  the panel warns, and the Team stays managed by the Team above.

Each change is a `leader.add` or `leader.remove` row on the **Team** (its id
and path) with the person and `kind` in `after` or `before`; a refusal of a
Leader is a `denied` row. The team membership mail goes as for a member
(`Role` `leader` or `coordinator`, from the Leader group).

### Moving a Team

A Leader moves a Team only between Teams they manage ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md); GitHub's "maintainer of both teams" rule). A Leader
moves a Sub-team they manage strictly under a Team they manage: in effect
under their common upper Leader. Privileged moves any Team, a top Team to
another area too. `parentId` is a Keycloak id only (a name or path is
`400`). Every rule is checked under the Team code lock, both Groups and
the Groups above them read again by id; each refusal has its own code:

| Code | When |
|---|---|
| `403` (`protected_group`) | a Leader who does not manage both sides; a protected new parent |
| `409 privileged_root` | a Privileged root, a Group under one or above one moves, the new parent is one or under one, or the move would make one (a Group named `ADMIN` moved under `/UYELER`): **for every caller** (review of #227) |
| `409 invalid_move_source` | the Group is no Team (an area, `/UYELER`, a Leader group, a Group outside `/UYELER`); a Leader moves Sub-teams only |
| `409 cycle` | the new parent is the Group or under it (by path and by the parent ids) |
| `409 leader_group_target` | the new parent is a Leader group |
| `409 invalid_move_target` | the new parent is no Team (Privileged: nor an area) |
| `409 same_parent` | the Group is right under it already |
| `409 depth_limit`, `409 children_limit` | the Team or a Group under it would break the structure limits |
| `409 role_placement` | the Team or a Group under it maps a client role the placement rule refuses at the new path (a top Team's app role under another Team), as a rename (#324 review 07-2) |

The move is Keycloak's own (`POST /groups/{parentId}/children` with the
existing Group's id; its id, members and role mappings stay), a `team.move`
row with the path and parent id before and after; every kept Group read is
forgotten. Delegation follows at once: the new parent's Leaders manage the
Team, the old ones no longer do.

`GET /v1/groups/{id}/move-preview?parentId=` takes the same decision (the
write permission: a Privileged reader, DK, previews as a Leader or is 403) and
answers, without a change: `allowed` and the `refusal` code of a rule the
move breaks; `oldPath`, `newPath`; `members`, the people in the Team and
every Group under it, each once; `rolesGained` and `rolesLost`, the client
roles (`client:role`) the Groups above give it after and before the move;
`newParentLeaders`. What else a move changes is in
[team-codes.md](team-codes.md#when-a-path-or-a-code-changes).

### Member candidates

`q` is at least 3 characters (400 otherwise, checked after the caller is
allowed). Core's active accounts whose first name, last name or full name
holds `q` (with or without the Turkish letters), at most 10, ordered by name, with the address masked
(`a***@example.com`). An address matches only whole: a `q` that is a whole
address answers only the accounts with that address, unmasked, and a part
of an address matches nothing, so the mask cannot be read back one letter
at a time. The school address, Sky number and username are never searched.
A Leader has 30 searches a minute (`429 rate_limited`); Privileged has no
budget. Each item is
`{id, firstName, lastName, email, profilePictureUrl?, alreadyMember}`;
`alreadyMember` is a direct membership of the Group.

### Managed tree

`GET /v1/users/me/managed-groups` answers a list of Team nodes:
`{id, code, path, displayName, memberCount, leaderCount, protected, can,
children}`. `can` has `group.read`, `members.write`, `leaders.write`
(`ManagesStrict`: the Team's Leader groups), `subteams.write`, `code.write`
`team.delete` ([Team structure](#team-structure)), `team.move` (the
Team's side of a move) and `team.settings` (`Manages`: [Team
settings](#team-settings)). Privileged gets every top Team
of every area with everything below; a Leader (delegation on) the Teams
they lead, each once (a Sub-team they also lead sits under the Team above);
anyone else `[]`. Walked down by id; kept 60 s per person and dropped by
core's own membership writes.

## A person's Teams

`GET /v1/users/{sub}/teams` tells another service which Teams a
person is in and which they lead, **with `TEAM_DELEGATION` on or off**: the
answer changes nobody's rights in Keycloak, so the switch does not gate it
(Team mail, [ADR 0067](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0067-news-and-announcements-are-mailed-through-skymail-and-core-picks-the-audience.md); a form's owner team, [ADR 0075](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0075-domain-services-do-not-know-each-other-core-decides-notifications-and-forms-mail-moves-to-core.md)). The decisions in Keycloak stay closed
with delegation off; this route opens no write and no managed tree.

```
GET /v1/users/{sub}/teams
→ {"teams": [
    {"id": "…", "path": "/UYELER/ARGE/WEBLAB", "code": "WEBLAB",
     "displayName": {"tr": "Web Lab", "en": "…"}, "role": "member"},
    {"id": "…", "path": "/UYELER/ARGE/WEBLAB/FRONTEND", "code": "FRONTEND",
     "displayName": {"tr": "…"}, "role": "leader"}
  ]}
```

- **`leader`**: a Team whose Leader group (`LIDERLER` or `KOORDINATORLER`)
  the person is directly in, and every Sub-team below it. The rule is
  [Who manages what](#who-manages-what)'s: read now from Keycloak by id,
  the Leader group right under its Team by id and by path, a Privileged
  root no Team. A Sub-team's Leader leads only their own subtree.
  Protection does not matter here.
- **`member`**: a Team the person is in (its Group or a Group under it,
  a parent roster being that tree) and does not lead, with every Team
  above it. A Group that only looks like a Leader group makes them a
  member of nothing.
- Each Team once, in path order; `leader` wins. The tree is in the paths:
  a row's parent is the row with the longest path above it. Areas
  (`/UYELER/<area>`), the members' tree and Privileged roots never appear.
- No other person, no address, no count. An unknown `sub` is `{"teams":
  []}`.
- **Callers (application permission)**: a **service account** token with core's client role
  `audience:read` (SkyNotify's alone), or Forms' service account (its
  client in `MEDIA_SERVICE_CLIENTS`) with `users:read`; both already hold
  theirs, nothing new in Keycloak. `users:read` is shared (profile reads),
  so another product's service account holding it is refused. A person's
  token is `403 person_teams_service_only` whatever it carries; any other
  service account `403 person_teams_role_missing`. A `sub` that is no
  id is `400 person_teams_sub_invalid`.
- A public `/v1` route ([ADR 0101](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0101-service-to-service-endpoints-are-public-v1-routes-guarded-by-application-permissions.md)): the callers still reach core over the
  Docker network ([ADR 0016](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0016-ingress-vs-internal-dns.md)); through the public edge no token is `401`.
  600 requests a minute per service client (`azp`) in each core process,
  past it `429 person_teams_rate_limited` with `Retry-After`.
  `Cache-Control: no-store` on every answer.
- Keycloak that cannot be read is `503 person_teams_directory_unavailable`
  with `Retry-After: 30`, never a partial answer; no Team reads configured
  is `503 person_teams_unavailable`.
- **SkyNotify** lets a person send Team mail (Mail onayı) to the `leader`
  rows and counts the recipients itself; **Forms** offers both kinds as a
  form's owner team. Each service decides with the answer; neither copies
  the rule.

Code: `internal/identity/person_teams.go` (`PersonTeams`), the route
`internal/handlers/person_teams.go`. No table, no migration.

## Caches

| What | Kept | Dropped by |
|---|---|---|
| a caller's Leader groups (reads) | 60 s | core's membership writes of that person, renames, role mapping writes |
| a Group's protection (reads only) | 60 s | renames, role mapping writes |
| the realm's names (`team_code_not_unique`) | 60 s | renames, Sub-team creates, code changes, deletions |
| `managedTeams` | 60 s (a failure 10 s) | core's membership writes of that person |
| a managed tree | 60 s | every core membership write |
| a person's Teams (`/v1/users/{sub}/teams`) | 60 s (a failure is not kept) | every core membership write, renames, role mapping writes |
| the realm's Groups (Owner team inheritance, Team settings) | 60 s (a failure 10 s) | core's renames, attribute writes and Team settings writes |
| a Group by id with its chain, a person's direct Groups (the team workspace, [team-workspace.md](team-workspace.md#who)) | 60 s (a failure is not kept) | core's membership writes of that person, renames, role mapping writes |

Writes never use a kept caller, target or protection: they read all three
fresh.
