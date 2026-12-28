# Core's Keycloak Admin REST permissions

Core calls Keycloak Admin REST with the client-credentials token of its own client (`KEYCLOAK_CLIENT_ID`, `core`), i.e. as `service-account-core`. That service account holds `realm-management` roles for users and groups and only **read** roles for clients: `view-clients` and `query-clients`. It does not hold `manage-clients`. [ADR 0048](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0048-skyapp-to-web-handoff-lives-in-keycloak.md) rejected that role for core because it lets core rewrite every client's redirect URIs and secrets.

## Where the calls go (`KEYCLOAK_ADMIN_URL`)

Admin REST and the client-credentials token core sends with it go to `KEYCLOAK_ADMIN_URL` when it is set, and to `KEYCLOAK_URL` when it is not (the behaviour before the variable existed). It is a base URL like `KEYCLOAK_URL`: scheme, host, port and an optional context path, e.g. `http://<keycloak service>:8080` inside the Docker network. Trailing slashes and a `/realms/<realm>` suffix are dropped; a value that is not an absolute `http`/`https` URL, carries credentials, a query or a fragment, or already holds `/admin` or `/realms` stops startup (and the commands below exit 2) with an error that names the variable, not the value. The realm still comes from `KEYCLOAK_REALM` / `KEYCLOAK_URL`.

Everything else stays on `KEYCLOAK_URL`: the issuer every bearer token is checked against, the JWKS (unless `KEYCLOAK_JWKS_URL` says otherwise), the sudo proof's introspection, and the realm tokens for SkyNotify and the Erasure command. Keycloak names its public address (`KC_HOSTNAME`) in `iss` whichever address issued a token, so a token fetched through the internal address is the same token; core never verifies the Admin REST token itself, Keycloak does.

It covers every Admin REST call in this table, the server's startup role check, and the commands that run beside the server (`group-count-report`, `team-structure-report` ([team-structure-report.md](team-structure-report.md)), `ytu-backfill`, `media-legacy-report`). At startup the server logs `keycloak admin REST: KEYCLOAK_ADMIN_URL <base>` when it is set. If the base cannot be reached, the role check right after logs `certificate client roles could not be checked …` and `authz permission roles could not be checked …`.

The point is to let the public edge refuse `/admin` on Keycloak's public name (Keycloak's reverse proxy guide: `/admin/` is not exposed) without breaking core.

## Calls by resource (`internal/identity/keycloak.go`)

| Resource | Calls | Needs |
| --- | --- | --- |
| Clients | `GET /clients` (by `clientId` and list), `GET /clients/{id}/roles`, `GET /clients/{id}/roles/{role}/users`, `GET /clients/{id}/roles/{role}/groups` | `view-clients` / `query-clients` (role holders also `query-users` / `query-groups`) |
| Users | `GET /users`, `GET /users/{id}`, `POST /users`, `PUT /users/{id}`, `DELETE /users/{id}`, `GET /users/{id}/groups`, `PUT`/`DELETE /users/{id}/groups/{group}`, `POST /users/{id}/logout` | `manage-users` |
| Role mappings | `GET /users/{id}/role-mappings`, `GET /users/{id}/role-mappings/clients/{client}/composite`, `POST`/`DELETE /users/{id}/role-mappings/clients/{client}`, `GET /groups/{id}/role-mappings`, `POST`/`DELETE /groups/{id}/role-mappings/clients/{client}` | `manage-users` |
| Groups | `GET /groups`, `GET /groups/{id}`, `GET /groups/{id}/children`, `GET /group-by-path/{path}`, `GET /groups/{id}/members`, `POST /groups`, `POST /groups/{id}/children`, `PUT /groups/{id}` | `manage-users` / `query-groups` |
| Person card accounts ([user-accounts.md](user-accounts.md)) | `GET /users/{id}/credentials`, `GET /users/{id}/federated-identity`, `GET /users/{id}/sessions`, `GET /attack-detection/brute-force/users/{id}`, `GET /users?email=…&exact=true`, `GET /users?q=schoolEmail:…` / `q=personalEmail:…`, the roles held in effect (`GET /users/{id}/role-mappings/realm/composite`, `GET /users/{id}/role-mappings/clients/{client}/composite` per client; `GET /clients` kept ten minutes) | `view-users` (`view-clients` for the client list) |
| Person card writes | `PUT /users/{id}` (`enabled` alone; `emailVerified` / `requiredActions` alone; or the whole profile with the e-mail, names and attributes), `PUT /users/{id}/reset-password`, `PUT /users/{id}/execute-actions-email`, `PUT /users/{id}/send-verify-email`, `DELETE /users/{id}/credentials/{credential}`, `DELETE /users/{id}/federated-identity/{provider}`, `DELETE /attack-detection/brute-force/users/{id}` | `manage-users` |
| Sign-in events | `GET /events?user={id}&type=LOGIN&type=LOGIN_ERROR…&max=10` | `view-events` (granted by e-skylab-keycloak's service-roles step; without it the card says the events cannot be read, nothing fails) |
| The password an account's update set ([console-audit.md](console-audit.md#an-accounts-update)) | `GET /users/{id}/credentials`, `GET /events?user={id}&type=UPDATE_CREDENTIAL&dateFrom=…&max=20` | `view-users`, `view-events` |

Core never writes under `/clients`.

## Certificate roles

Certificate authorization (`internal/authz`) reads four client roles of core's client from tokens: `certificate:template:manage`, `certificate:binding:manage`, `certificate:issue` and `certificate:revoke`. Keycloak owns them. The operator script `config/identity-guardrails.sh` of e-skylab-keycloak creates missing ones (runbook `docs/v2-identity-reconcile-runbook.md` §8). The same run removes `manage-clients` from `service-account-core`, but only after it has confirmed that all four roles exist.

At startup core only checks them (`MissingClientRoles`, GET only). When a role is missing, or the roles cannot be read, core logs one line that starts with `certificate client roles` and names the missing roles and the operator command, then starts normally. Until the roles exist and are granted, certificate actions that need them are denied. A clean startup logs nothing about certificate roles.

## Permission roles

The roles that stand for the Privileged Groups (`event:manage`, `season:manage`, … ; [ADR 0059](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0059-authorization-follows-the-microsoft-model.md)) are also Keycloak's: e-skylab-keycloak creates them and seeds their group mappings once (`KEYCLOAK_RECONCILE_ONLY=core-roles`). At startup core checks them with the same two reads as the certificate roles and logs one line that starts with `authz permission roles` when some are missing. Which mode reads them (`AUTHZ_ROLE_MODE`) and what each grants: [`authz-roles.md`](authz-roles.md).

Right after, core looks up each Privileged root (`AUTHZ_PRIVILEGED_ROOTS`) by its path (`GET /group-by-path/{path}`, the Group read above, nothing new) and logs one line that starts with `authz privileged roots`: the roots found with their Group ids and the missing ones ([`authz-roles.md`](authz-roles.md#privileged-roots-authz_privileged_roots)).

## Dashboard summary

The Members section of `GET /v1/dashboard/summary` reads the `UYELER` tree: `GET /group-by-path/UYELER`, then `GET /groups/{id}/children` and `GET /groups/{id}/members` for each Group in it, about `1 + 2 × G` requests for `G` Groups. One read serves every caller for 5 minutes, runs one at a time with a 5 s limit, a failure stops new reads for 30 s, and only people who may read people trigger it. Nothing new is needed: these are the Group reads of the rosters. See [`dashboard-summary.md`](dashboard-summary.md).

## Editable sites

The upload rule of a CMS image (`cms_editor`, [`media-lifecycle.md`](media-lifecycle.md#upload-rules)) reads the same answer, from the same cache.

`editableSites` in `GET /v1/users/me/capabilities` ([`authz-roles.md`](authz-roles.md#editable-sites)) reads, for each site of `CMS_SITES`, the client's id (`GET /clients?clientId=`, kept for the life of the process) and the person's effective roles on it (`GET /users/{id}/role-mappings/clients/{client}/composite`): `1 × S` requests per person a minute for `S` sites, plus one `GET /clients` per site once. Keycloak authorizes the first with `view-clients` or `query-clients` and the second with `view-users`; `service-account-core` holds both, so nothing new is needed. If they are ever taken away the calls answer `403`, the sites are left out, the capabilities answer is still `200`, and the log line says `"outcome":"unavailable"` with the status.

## Apps launcher

`GET /v1/users/me/shell` ([`shell.md`](shell.md)) reads, for a person at most once a minute: their effective roles on each client the catalogue names and on `core` (`GET /users/{id}/role-mappings/clients/{client}/composite`, the client's id from `GET /clients?clientId=`, kept for the process), their Groups (`GET /users/{id}/groups`) and, for Mail without a SkyMail role, their representation (`GET /users/{id}`, for `clubEmail`); with `TEAM_WORKSPACE` or `NEWS_WORKFLOW` on, the reads those make for the capabilities. `view-clients`/`query-clients` and `view-users` cover them all: nothing new is needed. Without them the reads answer `403`, the apps are left out and the answer is still `200`, with `"incomplete": true`.

## Team delegation

With `TEAM_DELEGATION=on` ([`team-delegation.md`](team-delegation.md)) core reads, for a Leader's request: the person's Groups (`GET /users/{id}/groups`), each of their Leader groups and the target Group with every Group above it by id (`GET /groups/{id}`, whose `parentId` gocloak does not carry, so core reads the representation itself), the role mappings of those Groups (`GET /groups/{id}/role-mappings` and `GET /groups/{id}/role-mappings/realm/composite`: Keycloak leaves realm roles out of the first, and out of a role's composites, for a caller without `view-realm`, which `service-account-core` does not hold; the second answers the Group's effective realm roles, those inside client composites too), the composites of each mapped client role (`GET /roles-by-id/{id}/composites`) and the clients they belong to (`GET /clients/{id}`, kept for the process), the realm's Groups for the duplicate-name check (`GET /groups` and children, once a minute) and, for the managed tree, `GET /groups/{id}/children` and `GET /groups/{id}/members`. Writes are the member routes' `PUT`/`DELETE /users/{id}/groups/{group}`. `view-clients`, `query-groups` and `view-users` cover them all: nothing new is needed (checked on Keycloak 26.7.4 with exactly production's six `realm-management` roles, 2026-10-12). With `off` none of them is made for a Leader.

**`view-clients` is load-bearing.** Without it Keycloak answers `/groups/{id}/role-mappings` with no client mappings and no error, so every Group would read as unprotected. Core does not trust that silently: before a delegated write it checks that a Privileged root reads as protected (the canary, [`team-delegation.md`](team-delegation.md)); if none does, every delegated write is `503 protection_unverified` and an `ERROR` line is logged. Removing `view-clients` from `service-account-core` therefore switches delegation off in effect.

## Team invitations

With `TEAM_INVITATIONS=on` ([`team-invitations.md`](team-invitations.md)) the invited person's routes read their own account (`GET /users/{id}`), the Team (`GET /groups/{id}`) and, when they join, the inviter's account, Groups and effective roles on `core` (`GET /users/{id}`, `GET /users/{id}/groups`, `GET /users/{id}/role-mappings/clients/{client}/composite`) and the person's Groups; the add is the member route's. `query-groups` and `view-users` cover the reads: nothing new is needed.

## Access requests

With `ACCESS_REQUESTS=on` ([`access-requests.md`](access-requests.md)) the target list reads the realm's Groups (`GET /groups`) and each Team's role mappings, kept a minute; the person's Groups and the add are the member route's. `query-groups`, `view-users` and `view-clients` cover them: nothing new is needed.

## Role rules

Before a Privileged member add or remove ([`team-delegation.md`](team-delegation.md#role-rules)), core reads, for the Group and every Group above it by path (`GET /group-by-path/{path}`), the `realm-management` roles it holds in effect: `GET /groups/{id}/role-mappings/clients/{realm-management}/composite`, which expands composite roles, a realm role's included; the client's id comes from `GET /clients?clientId=realm-management`, kept for the process. Before a role mapping write it reads the Group's client role mappings (`GET /groups/{id}/role-mappings`) and children (`GET /groups/{id}/children`), and for each role it adds (and a direct role) the role (`GET /clients/{id}/roles`) and its composites at any depth (`GET /roles-by-id/{id}/composites`, `GET /clients/{id}` for their clients), as the protection read does. A rename of a Group with client roles reads its mappings. The user read core already does (`GET /users/{id}`) carries `serviceAccountClientId`. `view-clients`, `query-groups` and `view-users` cover them all: nothing new is needed.

## Group count report

`core-backend group-count-report` measures how many Group paths each user carries in a token, for the Group overage threshold of [ADR 0059](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0059-authorization-follows-the-microsoft-model.md) (30 paths). It runs instead of the server, inside the running core container, whose environment already holds core's service account. It only reads: `GET /users`, then `GET /users/{id}/groups` for every enabled user. Disabled users get no token and are only counted.

It counts each user's direct memberships with their full paths, which is what Keycloak's Group Membership mapper writes into the `groups` claim. The report goes to standard output: the number of users, how many users have each number of paths, the most paths any user has, how many users are above 30, the size of the largest `groups` claim, and the average path length with the size a 30-path claim of that length would have. A claim's size is its JSON (`"groups":["/A","/B"]`: each path's UTF-8 bytes in quotes, commas between them) and about four thirds of that in the token, whose payload is base64url. Against Keycloak 26.7.4 with a full-path Group Membership mapper, the JSON size matched real access tokens byte for byte (2 and 105 paths, 2026-09-29).

By default the report names nobody and prints no Group path. `-list-overage` adds the users above 30 paths by `sub` (their Keycloak id); that part is personal data.

A user whose Groups cannot be read is not counted as a user without Groups: the report says how many could not be read, the first error goes to standard error (it names nobody), and the command exits 1. A user deleted between the listing and the lookup is left out. Missing settings exit 2.

```sh
docker exec <core container> ./core-backend group-count-report
docker exec <core container> ./core-backend group-count-report -list-overage
```

## Group overage

A person in more than 30 Group paths gets tokens without a `groups` claim ([ADR 0059](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0059-authorization-follows-the-microsoft-model.md)). SKY LAB's Keycloak mapper writes Microsoft's marker instead: `"_claim_names": {"groups": "src1"}` and `"_claim_sources": {"src1": {"endpoint": …}}`. Core looks only at whether `_claim_names` names `groups`; it never reads or calls the endpoint. A token with the marker has no Group paths of its own in core, even if it also carries a `groups` or `group` claim.

For such a token core reads the person's Groups with `GET /users/{id}/groups`, the call of the user card and the group count report, and decides from them exactly as from a `groups` claim. This happens after Bearer verification, the account access gate and the short-link hops (`/v1/go/…`, which use no Group), and before JIT and every other route. Tokens with their `groups` claim never cause a call.

- **Cache.** The answer is kept 60 s per person (`sub`), in the core process. The token is not part of the key: a person's Groups do not depend on which token asks, and the minute already bounds how old an answer can be. Requests of one person that arrive during a read share it. A read gives up after 5 s and is not cancelled by the request that started it.
- **Core's own writes.** Adding or removing a member (`POST /v1/groups/{id}/members`, `DELETE /v1/groups/{id}/members/{userId}`) forgets that person at once; renaming a Group (`PATCH /v1/groups/{id}` with a new name) forgets everyone, since every path under it changes. A read that started before such a write is not kept.
- **Other core processes.** The forget reaches every core process: the writing process sends `NOTIFY identity_groups_changed` (payload: the process's random id and the person's Keycloak id, or `*` for everyone) and every process `LISTEN`s on a Postgres connection of its own (one per task). While that connection is down a process hears nothing, so each time it listens again it forgets everyone first. A NOTIFY that cannot be sent is logged (`ERROR group cache: …`); the other processes then catch up when their minute is up. The same words also reach what the identity service keeps beside it (team delegation, the Owner team tree, seat search, app counts): a membership write forgets the person there too, and a write that this process forgets only some of those for (a Team's settings, a Group's role mappings, an app assignment) tells `*`.
- **Freshness.** A change made through any core process is seen on the person's next request, in another process once the NOTIFY arrives (milliseconds). A change made elsewhere (Keycloak's console) is seen within 60 s. A `groups` claim is as old as its token (the access token lifetime, 5 minutes today), so for a person in Group overage core is fresher than for everyone else, not staler.
- **Failure.** When Keycloak cannot be reached, times out or answers anything but success, the request gets `503` problem+json with `Retry-After: 1` and `Cache-Control: no-store`. The failure is not kept, and the person is never treated as having no Groups or someone else's. A subject Keycloak does not know gets `401` with `WWW-Authenticate: Bearer error="invalid_token"`. Without the cache wired (`httpx.Deps.GroupOverage`), every marked token gets `503`. So a person in Group overage cannot use core while Keycloak is unreachable; everyone else can.
- **Logs.** Each read writes one JSON line: `{"event":"group_overage","correlation_id":…,"outcome":"fetched"|"unavailable"|"unknown_subject","paths":N}`, with an `error` that names nobody on failure. Answers from the cache are not logged. No `sub`, path or token is logged.
- **Metrics** (`/v1/metrics`, unlabelled): `skylab_group_overage_requests_total` (requests with the marker), `skylab_group_overage_cache_hits_total`, `skylab_group_overage_lookups_total` (calls to Keycloak), `skylab_group_overage_lookup_failures_total`, `skylab_group_overage_unknown_subjects_total`, and the gauge `skylab_group_overage_people`: people whose Groups are cached now, that is, people in Group overage who used core in the last minute.
- **Permissions.** Nothing new: `service-account-core` already holds `view-users` and `manage-users`. Keycloak leaves out of each page the Groups the caller may not view, and these roles view every Group. If they are ever taken away, the call answers `403` and marked tokens get `503`; a narrower fine-grained permission could instead answer fewer Groups than the person has.

Nothing changes until the mapper is switched on for a client whose tokens reach core (the `admin` client first). Until then no token carries the marker.

## News audience

`POST /v1/audiences/resolve` ([`news-audience.md`](news-audience.md)) reads the Group tree (`GET /groups`, `GET /groups/{id}/children`), the direct members of every Group under `/UYELER` in full representation (`GET /groups/{id}/members?briefRepresentation=false`, for `emailVerified` and `serviceAccountClientId`). Nobody is read one by one. One read serves 30 s. Nothing new is needed: these are the Group and user reads above.

## Recipients

`POST /v1/audiences/recipients/resolve` ([`news-audience.md`](news-audience.md#recipients)) reads the realm's accounts page by page in full representation (`GET /users?briefRepresentation=false&first=…&max=500`, the read `YTUAttributes` already makes) and the accounts linked to the YTÜ identity provider (`GET /users?idpAlias=<KEYCLOAK_YTU_IDP_ALIAS>&briefRepresentation=true`). For `member` it then reads the Group tree (`GET /groups`, `GET /groups/{id}/children`) and the direct members of every Group that makes its people Members, four at a time (`GET /groups/{id}/members?briefRepresentation=false`): the Teams with their Sub-teams and Leader groups, and the Privileged roots with the Groups under them. All of it at most once in 5 minutes and only when a question comes, one directory read at a time. Nobody is read one by one. Nothing new is needed: `view-users` covers the accounts, and the Group reads are those above.
