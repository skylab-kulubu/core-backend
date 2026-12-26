# Privileged as roles, and what the caller may do

[ADR 0059](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0059-authorization-follows-the-microsoft-model.md) (e-skylab) splits what being Privileged (a member of one of the Privileged roots `ADMIN`, `YK` or `DK`, or of a subgroup of one) allows into per-resource client roles of core's Keycloak client `core`. Keycloak maps the roles once to whichever of the six Privileged group paths exist (`/ADMIN`, `/UYELER/ADMIN`, `/YK`, `/UYELER/YK`, `/DK`, `/UYELER/DK`; e-skylab-keycloak, `KEYCLOAK_RECONCILE_ONLY=core-roles`), and subgroups inherit them; from then on the SKY LAB admin UI owns the mappings. Tokens carry the roles in `resource_access.core.roles`. Leader and Owner team decisions stay on group paths ([ADR 0014](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0014-cms-per-client-access.md)).

Every Privileged check is in `internal/authz` and goes through `authorizer.privileged(p, role)`, or for short links and form links, whose roles are read on their own, `authorizer.privilegedGroupOnly`. No other code reads a Privileged Group from a token.

**Service accounts.** A client's service account token (client credentials, `client_id` claim) never holds a role of the table: no role makes it Privileged, in any mode. Its own paths are unchanged: `url:forms` and `url:moderator` on form links, `media:attach` for a product, the short-link roles read below the Privileged shortcut. `ticket:forms` lets the forms service report its answers, so that core writes the Tickets they earn; it is read in every mode and only from the forms service account's token ([form-response-tickets.md](form-response-tickets.md)). The contact consent roles `consent:record` (Forms, Place, Guessr) and `consent:audience:read` (SkyNotify) are service-account roles too, read in every mode and only from a service account's token ([contact-consents.md](contact-consents.md)). So is `audience:read` (SkyNotify): who a News send goes to ([news-audience.md](news-audience.md)). So is `members:read` (SkyMail): who is a Member, in YK and enabled ([club-members.md](club-members.md)).

## Privileged roots (AUTHZ_PRIVILEGED_ROOTS)

Core's Privileged Group test (`privilegedGroup`) reads fixed root paths, not names: a person is in a Privileged Group when one of their group paths **is** a root or lies **under** one (`path == root` or `path` starts with `root + "/"`). By default the roots are the six paths Keycloak maps the roles to: `/ADMIN`, `/YK`, `/DK`, `/UYELER/ADMIN`, `/UYELER/YK`, `/UYELER/DK`. A Group named `ADMIN`, `YK` or `DK` anywhere else is an ordinary Group: a member of `/UYELER/ARGE/YK` or `/UYELER/ARGE/WEBLAB/ADMIN` is not Privileged in any mode, nor is a member of `/YKX` or `/UYELER/ADMIN-ESKI` (whole segments only). Matching the name anywhere in the tree would let anyone who may name a Group make it Privileged.

`AUTHZ_PRIVILEGED_ROOTS` replaces the six with a comma-separated list of paths (blanks around each are ignored). Each starts with `/`, does not end with one, has no empty segment and appears once; anything else stops startup with an error that names the variable. Unset or blank is the six roots: a release changes nothing for the members of those paths. The same roots decide everywhere core reads a Privileged Group: the decisions here, the membership mail ([team-membership-mail.md](team-membership-mail.md): no team under a root; a root and its subgroups get the role mail) and the Group name rule ([team-codes.md](team-codes.md)).

A path under a root names no Owner team either: its members are Privileged, which every team decision reads first, and in the `roles` mode they hold roles. So `GET /v1/users/me/capabilities` lists no `teams` from it.

At startup core logs `authz privileged roots: <roots> (AUTHZ_PRIVILEGED_ROOTS)` and, with Keycloak configured, looks each root up by its path with core's service account (`GET /group-by-path/{path}`, a Group read it already does) and logs one line: `authz privileged roots (AUTHZ_PRIVILEGED_ROOTS) on Keycloak: found /ADMIN (<group id>), …; missing /YK, …`. It never stops core: a missing root makes nobody Privileged through it until a Group is created at its path. If Keycloak cannot be read the line says `could not be checked` and why. Paths and Group ids only, nobody named.

A member of a Group outside the roots that used to be Privileged by its name loses that.

## Privileged readers (DK)

DK, the supervisory board, reads everything in the panel and the Team audit record and **changes nothing**. Before, the three roots were equal and DK could do whatever ADMIN and YK could.

**`AUTHZ_PRIVILEGED_READER_ROOTS`** names the reader roots: a comma-separated list, each one of `AUTHZ_PRIVILEGED_ROOTS` and named once, never an `ADMIN` root, and not every root (someone must still write); anything else stops startup with an error that names the variable. Unset or blank is those of `/DK` and `/UYELER/DK` that are roots; `none` is no reader root, so DK writes again (the way back; redeploy). Core logs `authz privileged reader roots: … (AUTHZ_PRIVILEGED_READER_ROOTS)` at startup.

A reader root's members, and its subgroups', stay Privileged for everything that names a Privileged Group: a Group under it is a Protected group, gets the `role` membership mail and the privilege-change mail, and its name is reserved. Only the decisions change:

- **Reads** (`Read`, `List`, `ReadFull`) of every check below take the reader as Privileged: Groups and their members and role mappings, Users with the full card (phone and student card UID included: "DK reads everything"), every Team's applicants, competitors, competitions, certificates and templates, the Media library, core's private Media, GitHub activity, everyone's short links and form links (the Group shortcut in the `groups` and `both` modes, `global:read` in the `both` and `roles` modes).
- **Reads that write** need a write decision: `POST /v1/events/{id}/mail-list` (it creates the Event's SkyNotify list and puts the applicants on it) needs reading the applicants **and** updating the Event or assigning its Tickets, so DK and `global:read` get 403.
- **The KVKK md. 11 register** (`/v1/subject-requests`, [subject-requests.md](subject-requests.md)) is the one read a reader does not make: it names people who wrote to the club about their data, and the board (YK) answers them. Every action on it is decided as a write, so DK and `global:read` get 403 in every mode.
- **Writes** (every other action) never, **whatever roles the token carries, in every mode**: a person in a reader root and in no writer root ("reader only", read from the token's Groups, which every mode carries) is refused every Privileged write even when Keycloak still maps them the write roles, `url:moderator` included (defence in depth: the code does not rely on Keycloak taking DK's roles off). What is the person's own stays: their own personal short links (`url:create`, `url:access`; a form's or an event's link they created is managed in Forms or on the Event, and only `url.moderateWrite` deletes or restores it here), their profile, a Leader's Team. Group create/update/delete, members, role mappings, user create/update/erasure/extra roles/logout, Events, Seasons, Ticket assignment, door check-in, Media delete and uploads, certificates, templates, competitors, competitions, short links and form links answer 403.
- **Team delegation:** a reader manages no Team as Privileged. Their managed tree (`GET /v1/users/me/managed-groups`) lists every Team with `group.read` and no write; a DK member who also leads a Team keeps that Team's Leader decisions, as anyone outside the roots would.
- **DK's membership** is changed by ADMIN and YK (`groups:manage`); no DK member changes DK or any Group. Each change mails ADMIN and DK's members (privilege-change mail, rule 2).
- A person in DK and in YK writes through YK.

**`global:read`** (core client role, Entra's Global Reader): in the `both` and `roles` modes, every Privileged check that only reads also accepts it, whatever role it stands for. It never allows a write, a service account never holds it, and in the `groups` mode it allows nothing (as every new role). Keycloak maps it, with `audit:read`, to DK; in the `roles` mode DK's reads come from it alone. It is not `audit:read`: the Team audit record stays that role's.

`GET /v1/users/me/capabilities` answers a reader every write key `false` and every read key `true` (`url.create` follows the person's own `url:access`; `url.moderate` is a read, so a reader sees everyone's links, and `url.moderateWrite` is `false`), and `permissions` is `["global:read"]`: in the `groups` mode the reader root stands for it, and only a reader holds it (ADMIN and YK read everything too but are no readers, so it is not in theirs).

**Microsoft Entra.** DK is Global Reader ("can read everything that a Global Administrator can, but not update anything") plus Reports Reader (audit and sign-in reports): here `global:read` plus `audit:read`. Matches: a read-only directory role, reads every admin surface, and audit reading as a separate role. Deviations:

1. **DK's membership is changed by YK too**. In Entra only a Privileged Role Administrator or Global Administrator assigns Global Reader; a supervised board does not choose its supervisors. Here the supervised board (YK) may change the supervisor's (DK) membership. Every change is visible: the privilege-change mail to ADMIN and DK's members, and the membership mail to the person.
2. **DK is a governing body** ("above YK"); Entra's reader has no standing above anyone. Core only decides what it may read and change.
3. **Not a separate account or a separate role assignment:** DK's read-only standing comes from its Group root (and the role Keycloak maps to it), not from an assignment per person.
4. **Forms:** DK reads every form and answer in Forms (Global Reader's scope). That is forms-backend's decision (a read-only `forms` role), not core's.

Keycloak (e-skylab-keycloak, not this release): map `global:read` and `audit:read` to `/DK` and `/UYELER/DK`, and take DK's write roles (the 12 roles of the table above `global:read`, and `url:moderator`) off once, after an operator's approval (role cleanup). `url:access` stays on DK: it is one's own short links, not management, so a DK member keeps managing their own links (Writes above). Core no longer relies on it: a reader writes nothing whatever its token carries. In the `both` mode a read by a holder of `global:read` is no disagreement of the short-link and form-link roles (`url:moderator`, `url:access`): `global:read` allows that read in the `roles` mode, so DK's reads do not cloud the counter that gates `roles`. Before the release, list such Groups and either rename them or map them the roles in the admin UI.

## Roles

The names are a contract with Keycloak: the role list in e-skylab-keycloak's reconciler. Whoever renames a role changes it there first. In code: `authz.PermissionRoles()`.

| Role (`core`) | Check sites (`internal/authz/authorizer.go`) | Requests behind them (examples) |
|---|---|---|
| `event:manage` | `allowEvent`: Create, Update, Delete of `TypeEvent`, `TypeEventDay`, `TypeSession` for every Owner team and none; `Assign` (door staff; also the Owner team's Leaders, [co-organizers.md](co-organizers.md)) | `POST/PUT/DELETE /v1/events…`, `/v1/event-days…`, `/v1/sessions…`; Event media uploads (upload rule `event_editor`); Guest apply trust (Event update); `GET /v1/owner-teams` (the Owner team pickers: also a Team's Leader, a member where the Event permission table lets members create, and `groups:manage` or a Privileged reader; [co-organizers.md](co-organizers.md#the-owner-team)) |
| `season:manage` | `Allow` `TypeSeason`: every action but Read | `POST/PUT/DELETE /v1/seasons…`, restore, archived Seasons (assigning an Event to a Season is the Event update decision) |
| `ticket:manage` | `allowTicket`: Read and Assign | `GET /v1/events/{id}/tickets`, `GET /v1/events/{id}/assignable-users`, `POST …/applications/users/{id}`, dashboard summary scope, Guest apply trust (Ticket assign) |
| `ticket:validate` | `allowDoorCheckIn` (`Validate`) | door check-in routes, guest door QR (`/v1/sessions/{id}/door-qr`), `POST /v1/skypass/verify`, `GET /v1/skypass/card` |
| `competitor:manage` | `allowCompetitor`: every action | `/v1/competitors…` |
| `competition:manage` | `allowCompetition` (`TypeCompetition`): every action for every Owner team and none; `allowCompetitor` too. No role is needed for the staff of one Competition ([competitions.md](competitions.md#staff)) | `/v1/events/{id}/competitions`, `/v1/competitions…` ([competitions.md](competitions.md)) |
| `media:manage` | `allowMedia`: List, Delete | `GET /v1/media`, `DELETE /v1/media/{id}` |
| `media:private:read` | `TypeMediaReadLink` Read, people only | a private core Media opened by an admin (certificate assets) |
| `certificate:manage` | `allowCertificate` (Read; Issue/Revoke), `allowCertificateTemplate` (every action) for every Owner team and none | `/v1/events/{id}/certificates…`, `/v1/certificate-templates…`, `/v1/certificate-template-bindings…`; certificate template media uploads |
| `users:manage` | `TypeUser`: every action (`users:read` still reads the limited card; `ReadFull`, the full card, is this role's or a reader's) | `/v1/users…` incl. `DELETE /v1/users/{id}` (account erasure request), user client roles; dashboard Members with every team |
| `groups:manage` | `TypeGroup`: every action | `/v1/groups…` incl. group members and group client-role mappings; `GET /v1/owner-teams` |
| `github:activity:read` | `TypeGithubActivity` Read, people only | `GET /v1/dashboard/github-activity` |
| `subject-request:manage` | `TypeSubjectRequest`: every action, a read too, decided as a write (never a Privileged reader, never `global:read`), people only | `/v1/subject-requests…` ([subject-requests.md](subject-requests.md)) |
| `workspace:manage` | `TypeWorkspace`: every action but Read and List, people only (Read and List: Privileged readers too) | every Team's workspace managed as its Leaders manage it: meeting series, meetings ([team-workspace.md](team-workspace.md)) |
| `news:manage` | `TypeNews`: every action but Read, List and Approve, people only (Read and List: Privileged readers and `news:approve` too) | every Team's and the club's News written as its Leaders write theirs ([news-workflow.md](news-workflow.md)); the workflow's archive |
| `news:approve` | `TypeNews` Approve, people only; Read and List of every News | YK's decision on a News version, and every News's list and record ([news-workflow.md](news-workflow.md)) |
| `membership:manage` | `TypeMembership`: every action, people only (Read and List: Privileged readers too; Read: `membership:record` too) | the membership years, cancelling a record, who is a member on every Team's list (List), and everything of `membership:record` ([club-membership.md](club-membership.md)) |
| `membership:record` | `TypeMembership` Read and Create, people only, in **every** mode | the years, records and people search of `/v1/memberships…`, recording a payment, a person's memberships ([club-membership.md](club-membership.md)) |
| `global:read` | every check above that only reads (Read, List, ReadFull); never a write; not the Team audit record, not the data subject requests | DK's reads ([Privileged readers](#privileged-readers-dk)) |
| `url:moderator` (existed) | `allowURL` (with `url:access`), `TypeFormLink` | everyone's short links; form links |
| `url:access` (existed) | `allowURL` (with `url:moderator`) | one's own short links |

Short links and form links have no new role: `url:moderator` and `url:access`, read below the Privileged shortcut as before, together allow every short-link action (Create, ReadMe, Read, Update, Delete) and `url:moderator` every form-link action. The shortcut itself is the Privileged Group in the `groups` and `both` modes and nothing in the `roles` mode. The team-bound certificate roles (`certificate:issue`, `certificate:revoke`, `certificate:template:manage`, `certificate:binding:manage`), `url:create`/`url:get`/`url:update`/`url:delete`, `url:forms`, `users:read`, `media:attach` and `ticket:forms` are unchanged and read in every mode.

**Renaming `competitor:manage` to `competition:manage`** ([ADR 0068](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0068-competitions-belong-to-an-event-and-score-through-strategies.md)). The competition module replaces the old competitors, and its role takes the new name. While Keycloak moves the role (e-skylab-keycloak), core reads either name as both (`renamedRoles` in `roles.go`): a holder of one of them is allowed what both grant, in the `both` and `roles` modes, and is listed with both in `permissions`. Order: release core; Keycloak creates `competition:manage`, maps it where `competitor:manage` is mapped and drops the old one; one release later core drops `competitor:manage` from the table. Until Keycloak has it, the startup check lists `competition:manage` as missing; nobody loses anything meanwhile.

`groups:manage` lets its holder change group role mappings, so it can grant every role here. Map it as narrowly as `ADMIN` is today.

## AUTHZ_ROLE_MODE

Where a Privileged decision comes from while the roles roll out. Core refuses to start on any other value.

| Mode | A Privileged check allows when | Disagreements |
|---|---|---|
| `groups` (default, unset) | the person is in a Privileged Group. A new role alone allows nothing. Exactly the decisions before this change. | not counted |
| `both` | the Group **or** the role allows | every check where the two differ is counted and logged |
| `roles` | the role allows. A Privileged Group alone allows nothing. | not counted |

`url:moderator` and `url:access` existed before the roles, so they allow in every mode, and holding one outside the Privileged Groups is no disagreement. So does `membership:record`: it is given to people outside the Privileged Groups, who would have nothing by it in the `groups` mode.

Order:

1. Release core. Nothing changes.
2. Keycloak creates and maps the roles in production.
3. Finish narrowing the full-scope login clients (`frontend-main`, `frontend-arge`, `skynotify`, `skyforms`). A full-scope client's tokens carry every core role of the person; a role mapped to a group for one purpose then shows up wherever that client's tokens reach core.
4. Before setting `both`, list the role holders per role in Keycloak and make sure each one is meant to have it: `both` already lets a role holder through. Set `AUTHZ_ROLE_MODE=both` on the core application.
5. Watch the counter per `client`, both sides: `granted_by="group"` is a Privileged member who would lose the action in `roles` (missing mapping, or a client whose tokens lack core's roles); `granted_by="role"` is someone who has it only through a role (a new mapping, or a full-scope client carrying a role nobody meant for that client). Each must be explained before going on.
6. `AUTHZ_ROLE_MODE=roles` once no `granted_by="group"` disagreement is left and every `granted_by="role"` one is intended.

Going back is setting the previous value and redeploying.

Before `roles`, every Keycloak client whose people's tokens reach core must carry core's roles in its tokens (full scope, or a scope mapping with `core`'s roles, as the `admin` client has). The `client` label of the counter names the client of every disagreeing token, so `both` shows which client still lacks them (for example the `skyforms` client of forms-frontend, which reads `/v1/groups` and `/v1/users`, or `sky-app` for the door).

### Metrics and logs

On `/v1/metrics`, no person named, and a route only by its pattern:

- `skylab_authz_role_mode{mode="groups"|"both"|"roles"}`: 1 for the running mode, 0 for the others.
- `skylab_authz_role_checks_total{outcome,client}`: in the `both` mode, every Privileged check by outcome (a write check by a person only in a reader root, `DK`, is refused before either side is asked and is not counted): `both` (the Group and the role allow), `group_only` and `role_only` (the two disagreements below), `role_preexisting` (`url:moderator` or `url:access` held outside the Privileged Groups, as before the roles: no disagreement) and `neither`. It is the denominator of the measurement: a week with no disagreement and no `both` check proves nothing. The short-link and form-link shortcut counts only when a Privileged Group allows.
- `skylab_authz_role_disagreements_total{permission,granted_by,client,group,route}`: in the `both` mode, Privileged checks where the Group and the role disagreed. `granted_by="group"`: the person is in a Privileged Group but lacks the role, and loses this in the `roles` mode. `granted_by="role"`: the person holds the role outside the Privileged Groups, and keeps it. A read by a holder of `global:read` is never counted: it allows every read in the `roles` mode. `client` is the token's `azp` (`none` when absent; past 32 distinct clients, `other`). `group` is the class of the person: the Privileged root that allowed, by its last segment (`ADMIN`, `YK` or `DK` for the default roots), `none` for `granted_by="role"`. `route` is the method and pattern of the route that checked (`DELETE /v1/events/:id`, never the path asked for), `none` for a check outside a request (a background job) and for one whose caller was built without the request's route (`identity.PrincipalFor`, the person reads of `GET /v1/users/me/shell`, whose workspace and news answers count as `neither` for most members); past 128 distinct patterns, `other`.

Both counters count checks, not requests: one request can check several times. `GET /v1/users/me/capabilities` is not counted. They live in the process: a restart or a new task starts them at 0, and every task counts its own (read them per task, `skylab-core-metrics --per-task production skylab_authz_role_`, and add the increases).

Logs: one JSON line per permission, side, group, client and route a minute, `{"event":"authz_role_disagreement","mode":"both","permission":"event:manage","granted_by":"group","group":"YK","client":"admin","route":"DELETE /v1/events/:id"}`. No `sub`, e-mail or path.

At startup (Keycloak configured), core reads whether the roles exist on the `core` client, the one tokens carry them for, whatever `KEYCLOAK_CLIENT_ID` says (`GET /clients` and `GET /clients/{id}/roles`, the certificate role check's calls; no new Keycloak permission) and logs one line naming the missing ones and what that means in the running mode. It does not stop core.

## GET /v1/users/me/capabilities

What the caller may do, for the admin panel to decide which menus and buttons to show without reading the token ([ADR 0059](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0059-authorization-follows-the-microsoft-model.md)). Every value is the answer `authz.Authorizer.Allow` or `Permitted` gives the caller's real requests, in the running mode; there is no second copy of a rule (`authz.Capabilities`). Bearer as for every route; 401 without one. `Cache-Control: no-store`.

```json
{
  "permissions": ["event:manage", "season:manage"],
  "can": {"season.write": true, "group.read": false, "...": false},
  "teams": [
    {"team": "WEBLAB", "levels": ["LEADER", "MEMBER"], "can": {"event.create": true, "...": true}}
  ],
  "otherTeams": {"can": {"event.create": true, "...": false}},
  "noOwnerTeam": {"can": {"event.create": true, "...": false}},
  "editableSites": [
    {"clientId": "frontend-artlab", "name": "ARTLAB", "url": "https://artlab.yildizskylab.com"}
  ],
  "managedTeams": [
    {"id": "7d1c…", "path": "/UYELER/ARGE/WEBLAB", "code": "WEBLAB", "displayName": {"tr": "Web Geliştirme"}}
  ],
  "expiredManagementMemberships": [
    {"termId": "3b9e…", "groupId": "a2f0…", "groupPath": "/UYELER/YK", "role": "board", "endsAt": "2027-05-31T20:59:59Z", "expiredAt": "2027-06-01T06:12:00Z"}
  ],
  "features": {"attendanceWelcomeMail": false, "attendanceRecordedMail": false, "attendanceSummaryMail": false, "accessReviews": false, "accessReviewsTrial": false, "competitionCopy": true, "clubOverview": true, "teamNotices": false}
}
```

- `permissions`: the roles of the table the caller holds as the mode reads them, in table order. In the `groups` mode a Privileged member holds them all.
- `can`: decisions that name no Owner team. Every key is always present, but for `problemReport.read` and `problemReport.manage`, which are there while `PROBLEM_REPORTS` is on, and `competition.judge`, while `COMPETITION_JUDGING` is on: whether the caller judges a Competition now ([competition-judging.md](competition-judging.md#judging)); `false` when it cannot be read. **A hint**, as no role gives it.
- `teams`: the Owner teams the caller is a member or Leader of, by name: every segment of their group paths, `LIDERLER`/`KOORDINATORLER` aside and paths under a Privileged root left out, exactly the teams core's decisions consider (so `UYELER` and `ARGE` appear for `/UYELER/ARGE/WEBLAB`). `levels` are `LEADER` and/or `MEMBER`: `MEMBER` for a group path with a segment equal to the team, `LEADER` for a path whose last segment is `LIDERLER` or `KOORDINATORLER` right under the team's (whole segments: `…/WEBLAB/LIDERLER-ESKI` leads nothing, `/UYELER/ARGE/WEBLAB2` is no member of `WEBLAB`). With `TEAM_DELEGATION=on` a Leader of a Team above is `LEADER` too, and the Sub-teams below the Teams the caller leads are listed with `levels: ["LEADER"]` ([team-delegation.md](team-delegation.md) "Owner team inheritance").
- `otherTeams`: the decisions for a record of any Owner team not in `teams`. Use it for a record whose team is not listed.
- `noOwnerTeam`: the decisions for a record without an Owner team.
- `editableSites`: the sites whose CMS the caller may edit (CONTEXT "Site editor"), for the panel's "Düzenle" links. **A hint for the UI, not an authorization** (ipucu, yetki değil): the CMS decides every edit from the person's own token, and the site shows its editor only to a holder of `cms:access`. See [Editable sites](#editable-sites).
- `managedTeams`: the Teams the caller is a Leader of (directly in their `LIDERLER` or `KOORDINATORLER`), for the panel's "Ekiplerim" menu. Read from Keycloak's current membership with core's service account, by Group id, never from the token; in path order. `[]` with `TEAM_DELEGATION=off`, for a service account and when Keycloak cannot be read. Kept 60 s per person, a failed read 10 s, a read waits 3 s at most, as `editableSites`; each read logs `{"event":"managed_teams",…,"teams":N}`. **A hint**: core decides every Group request. See [team-delegation.md](team-delegation.md).
- `expiredManagementMemberships`: the caller's YK, DK and Team Leader memberships whose term has expired while they are still in the Group, for the panel's banner ([management-membership-terms.md](management-membership-terms.md)). `[]` unless `MANAGEMENT_TERMS_MODE=apply`, for a service account and when the terms cannot be read. **A hint**: an expired term changes no decision; the person keeps the Group's rights until someone removes them, or until core does 30 days after the end with `MANAGEMENT_TERMS_AUTO_REMOVE=apply`.
- `accessReview`: the open access review the caller answers in ([access-reviews.md](access-reviews.md)): `id`, `closesAt`, `trial` (its answers take nobody out) and `pendingItems`, how many unanswered items wait for them (their own item is never among them). `null` with `ACCESS_REVIEWS_MODE=off`, when no review is open, for someone who answers nothing (a reader such as DK included), for a service account and when it cannot be read. **A hint**: every answer is decided again.
- `pendingAccessRequests`: how many waiting [access requests](access-requests.md) the caller may decide, for the panel's badge. Absent while `ACCESS_REQUESTS` is off; `0` for a Privileged reader, a service account and when they cannot be read. Kept 30 s per person. **A hint**: the decision is made again.
- `workspace`: the team workspace ([team-workspace.md](team-workspace.md#capabilities)): `mode` (`off`, `pilot`, `on`), `teams` (the caller's workspaces, each with `role` `leader`, `subteam_leader` or `member`) and `clubOverview` (ADMIN, YK and DK: the club's overview). **A hint**: every workspace request is decided again.
- `features`: what is on, the same for every caller. `accessReviews`: whether `ACCESS_REVIEWS_MODE` is not `off`, a review open or not, so that whoever starts or reads reviews finds the page while `accessReview` is `null`; `accessReviewsTrial`: whether a review started now would be a trial (`dry-run`). `competitionCopy`: whether this core serves `POST /v1/events/{eventId}/competitions/copy` ([competitions.md](competitions.md) "Copying a Competition"), so that the panel offers it only then; absent on an older core, which reads as `false`. Who may copy is `competition.manage`, not this. `clubOverview`: whether this core serves `GET /v1/club/workspaces` ([team-workspace.md](team-workspace.md#capabilities)), so that the panel shows the club's board only then; absent on an older core, which reads as `false`. Who may read it is `workspace.clubOverview`, not this. `teamNotices`: whether the open workspaces have notices (`TEAM_NOTICES`, [team-workspace.md](team-workspace.md#notices)); absent on an older core, which reads as `false`. `attendanceWelcomeMail` and `attendanceRecordedMail`: whether a scan queues the door's welcome and receipt mails, `attendanceSummaryMail` whether the day's summary is planned ([attendance-mail.md](attendance-mail.md) "Switches"); `false` while `ATTENDANCE_MAIL` is off, SkyNotify is not configured or the kind's template key is empty (the summary also while `ATTENDANCE_SUMMARY_MAIL` is off), and an Event's own switch then sends nothing. **A hint**: it decides nothing.

Look-up for a record of Owner team `t`: `teams.find(x => x.team === t)?.can ?? (t ? otherTeams.can : noOwnerTeam.can)`.

`can` keys: `season.write` (Season create/update/delete), `group.read`, `group.write` (Groups, members, group role mappings), `user.read`, `user.readFull` (the full user card and every Team's members on the dashboard: Privileged, a reader included), `user.write` (profile, extra roles, logout), `user.create`, `user.delete` (erasure request), `media.list`, `media.delete`, `media.readPrivate`, `media.uploadEventMedia`, `membership.read`, `membership.record`, `membership.manage` (the yearly club memberships: reading, recording a payment, and the years and cancellations; all `false` while `CLUB_MEMBERSHIP` is off, [club-membership.md](club-membership.md)), `membership.mail` (sending a membership's mail again: true for who may call `POST /v1/memberships/{id}/resend-mail`, `false` for everyone while `CLUB_MEMBERSHIP` or `CLUB_MEMBERSHIP_NOTIFICATION` is off), `membership.renewalMail` (sending the mail that asks last year's members to renew: who has `membership.manage`, `false` for everyone while `CLUB_MEMBERSHIP` or `CLUB_MEMBERSHIP_RENEWAL_MAIL` is off), `media.uploadCertificateTemplateMedia`, `media.uploadCertificateFont` (a team's or the club's certificate font: who may create a certificate template for some team, or a club-wide one; not an Event's editor alone, [certificate-fonts.md](certificate-fonts.md)), `url.create`, `url.listMine`, `url.moderate` (reading everyone's links: `Read` on `TypeURL`, so a reader holds it), `url.moderateWrite` (editing, deleting or restoring someone else's link: the `Update` decision on a link with another creator, which `allowURL` answers alike for `Delete`; ADMIN, YK and `url:moderator` yes, a reader no in every mode; it is also what deleting (disabling) or restoring a form's or an event's link through the generic URL endpoints needs, even for its creator: anyone else, a reader deleting or restoring their own form link included, gets `409` `managed`; renaming or retargeting such a link there is `409` `managed` for everyone), `formLink.read`, `formLink.write`, `githubActivity.read`, `subjectRequest.manage` (the KVKK md. 11 register: ADMIN and YK, `false` for a reader in every mode), `audit.read` (the Team audit record; the `audit:read` role itself in every mode, so a Privileged Group without the role reads `false`; Keycloak maps it to ADMIN, YK and DK), `apps.read` and `apps.assign` (the app assignments, [app-assignments.md](app-assignments.md): `false` for everyone while `APP_ASSIGNMENTS` is off; on, the `group.read` and `group.write` decisions of a person).

Team keys (in `teams[].can`, `otherTeams.can`, `noOwnerTeam.can`): `event.create`, `event.update`, `event.message` ([Event messages](event-messages.md)), `event.delete`, `event.assignDoorStaff`, `ticket.read` (applicant list), `ticket.assign`, `door.checkIn`, `competitor.read`, `competitor.create`, `competitor.update`, `competitor.delete`, `competition.manage` (the team's Competitions: a Leader of the team or `competition:manage`; a member of the team only while its setting `competitionManagers` is `members`, [team-delegation.md](team-delegation.md) "Team settings"), `competition.publish` (publishing a Competition's result: who has `competition.manage`), `competition.archive` (archive, restore and hiding a published name: the organizers only, never a member through the setting), `competition.assignStaff` (who has `competition.archive`; [competitions.md](competitions.md#staff)), `series.manage` (opening a Series of the team, its settings, periods, archive and hiding a person's name in it: who has `competition.archive`), `certificate.read`, `certificate.issue`, `certificate.revoke`, `certificateTemplate.read`, `certificateTemplate.create`, `certificateTemplate.update`, `certificateTemplate.assign` (bindings).

`door.checkIn` is the team's answer without the Event's own door staff and with Team door scan off; a person on an Event's door staff, or a member of a team with Team door scan on, may still check in there (`GET /v1/door/events` lists the caller's Events).

### Editable sites

`editableSites` lists the configured Site clients (`CMS_SITES`) on which the caller holds the client role `cms:access`, in the configured order. Each item is `{"clientId", "name", "url"}`: the site's Keycloak client, the name to show and the site's address without a trailing slash; the editor's sign-in is `<url>/api/signin`. It is always present and is `[]` for a person who edits no site, for a service account, when `CMS_SITES` is unset, and when Keycloak cannot be read.

It is the same rule as the CMS: core reads, with its own service account, the client roles the person holds in effect on each site client (`GET /users/{id}/role-mappings/clients/{client}/composite`: directly, through their Groups and the Groups above them, and through composite roles), which are the roles a token for that site carries. Nothing comes from the caller's token, so Full scope stays off on every client ([ADR 0058](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0058-admin-panel-keeps-tokens-on-its-server.md)/0059). Privileged Groups and the Leader groups that [ADR 0056](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0056-cms-is-stock-inscribed-cms-backend-is-retired.md) grants `cms:access` get their sites; a plain member gets `[]`.

- **In core it decides one thing:** who may upload a CMS image (`cms_image`, [media-lifecycle.md](media-lifecycle.md#upload-rules)). So `CMS_SITES` must name every site whose editors upload images to core; an editor of a site it leaves out, and of no other, is refused.
- **Only a hint for clients.** Never decide anything from it. A site missing from the list may still accept the person (a failed read, a grant made less than a minute ago); a site in it may still refuse (a grant removed less than a minute ago). The CMS answers `403` then.
- **Cache.** One answer per person (`sub`) is kept 60 s in the core process; requests of one person that arrive together share one read. An answer with a failure is kept 10 s. It stays a failure while it is kept: a CMS image upload answered from it is told core cannot tell, not that the person edits no site.
- **Failure.** It never fails the capabilities answer. A site whose roles cannot be read (Keycloak unreachable, a timeout of 3 s for all sites together, any status but success) is left out; when Keycloak is down the list is `[]`. A site client the realm does not have yet is left out quietly.
- **Logs.** Each read (not a cached answer) writes one JSON line: `{"event":"editable_sites","correlation_id":…,"outcome":"fetched"|"unavailable","sites":N}`, with an `error` that names nobody when some site could not be read. No `sub`, site list or token is logged.
- **Configuration.** `CMS_SITES` is a JSON list, e.g. `[{"clientId":"frontend-main","name":"Ana site","url":"https://yildizskylab.com"},{"clientId":"frontend-arge","name":"Ar-Ge","url":"https://arge.yildizskylab.com"}]`. Unset or empty: no site, no Keycloak call. A value core cannot read (not a list, unknown field, a bad client id, an empty name, a duplicate client, a URL that is not an absolute http(s) address or carries credentials, a query or a fragment) stops startup with an error that names `CMS_SITES`. Keycloak permissions: [`keycloak-admin-permissions.md`](keycloak-admin-permissions.md#editable-sites).

### The admin panel's rules today and their answer here

From core-frontend `src/lib/auth/groups.ts` and its callers (origin/main, 2026-10-03). "scope(t)" is the look-up above.

| Panel rule today | Answer |
|---|---|
| `isPrivileged` → Users page / user card (full card shown with `user.readFull`, editing with `user.write`), add user, roles | `can["user.readFull"]`, `can["user.write"]`, `can["user.create"]`, `can["user.delete"]` |
| `isPrivileged` → Groups, Teams menu | `can["group.read"]`, `can["group.write"]` |
| `isPrivileged` → Seasons (`canWriteSeason`) | `can["season.write"]` |
| `isPrivileged` → Event form `showSeason` | `scope(t).can["event.update"]` (core lets whoever may update the Event assign its Season, Leaders too) |
| `isPrivileged` → Media page actions | `can["media.list"]`, `can["media.delete"]` |
| `isPrivileged` → dashboard GitHub activity | `can["githubActivity.read"]` |
| `isPrivileged` → Event form `ownerOptional`, `lockOwner`, directory people | `noOwnerTeam.can["event.create"]`, `otherTeams.can["event.update"]`, `can["user.read"]` |
| `isPrivileged` → Event form `assignDoorStaff` | `scope(t).can["event.assignDoorStaff"]` |
| `isPrivileged` → Announcements (News) | not core's decision: the CMS decides (`news:write`) |
| `canManageHandoffTargets` (`/ADMIN`) | not core's decision: Keycloak's sky-handoff admin API answers 403 |
| `isLeader`, `leaderOwnerTeams`, `ownerLevels` | `teams[].levels` |
| `canWriteEvent(t, action)`; "Yeni etkinlik" | `scope(t).can["event.<action>"]`; any of `teams[].can`, `noOwnerTeam.can` `event.create` |
| `canCheckInForTeam(t)`, `canCheckInForEvent`, `canDeskCheckIn` | `scope(t).can["door.checkIn"]`, or the caller on the Event's door staff |
| Competition tab, archive button | `scope(t).can["competition.manage"]`, `scope(t).can["competition.archive"]` (`competition.manage` follows the Team setting; `competition.archive` does not: the organizers only). A Series' settings: `scope(t).can["series.manage"]`. On an Event the panel reads `viewer.can` first ([co-organizers.md](co-organizers.md)) |
| `canManageCompetitors(t)` | `scope(t).can["competitor.update"]` (who manages the Event's Competitions, as `competition.manage`: Leaders and coordinators, a Leader above, members while "Yarışmaları kim yönetir" says all members, and `competitor:manage`; editing the Event is not enough; a plain member enters and withdraws only themselves: [team-delegation.md](team-delegation.md) "Team settings") |
| `canListEventTickets(t)`, `canAssignEventTicket(t)` | `scope(t).can["ticket.read"]`, `scope(t).can["ticket.assign"]` |
| `canReadCertificates`, `canIssueCertificates`, `canRevokeCertificates` (t) | `scope(t).can["certificate.read" / "certificate.issue" / "certificate.revoke"]` |
| `canBindCertificateTemplates(t)` | `scope(t).can["certificateTemplate.assign"]` |
| `canEditCertificateTemplateForTeam(t)` | `scope(t).can["certificateTemplate.update"]` (`noOwnerTeam` for the club default) |
| `canManageCertificateTemplates`, `canUseCertificates`, `canUseCertificateWorkspace` | any scope with a `certificate.*` / `certificateTemplate.*` key true |
| sidebar certificate children (Şablonlar, Varsayılanlar, Verilenler, Üretim İşleri) | any scope's `certificateTemplate.read`, `certificateTemplate.assign`, `certificate.read`, `certificate.issue` |
| `canUseUrls`, `canModerateUrls` | `can["url.create"]` or `can["url.listMine"]` or `can["url.moderate"]`; `can["url.moderate"]` |
| edit/delete buttons on someone else's short link | `can["url.moderateWrite"]` (absent from an older core: `can["url.moderate"]`) |
| Users menu (`privileged \|\| users:read`) | `can["user.read"]` |
| `canSeeSchedulingNav`, Competitors/Media menus (`privileged \|\| leader`) | `can["media.list"]`, any `LEADER` level, or any scope's `event.create` |
