# The header of every product: apps launcher and profile picture

`GET /v1/users/me/shell` answers what the top of every product shows (Yönetim, Forms, Notify, Mail, Hesap merkezi): the apps the person may open, for the product name's menu (skylcn-ui `SidebarBrand consoles`), and their profile picture, for the user menu (`Avatar src`). Each product's server calls it with the person's own token and keeps the answer 60 s per session. It answers the same whichever product's token it gets.

```json
{
  "apps": [
    {"id": "admin", "name": "Yönetim", "description": "Kişiler ve etkinlikler", "icon": "shield-check", "url": "https://admin.yildizskylab.com"},
    {"id": "mail", "name": "Mail", "description": "Kulüp e-postası", "icon": "mail", "url": "https://mail.yildizskylab.com"},
    {"id": "account", "name": "Hesap merkezi", "description": "Profil, giriş ve güvenlik", "icon": "circle-user", "url": "https://my.yildizskylab.com"}
  ],
  "profilePicture": {"url": "https://cdn.yildizskylab.com/images/…/card.jpg"}
}
```

- **Who.** A person's token whose `aud` has `core` (any client: `azp` is not read), `401` without one, `403` for a service account. The route is ahead of JIT and the Group overage step: it neither opens nor syncs the person's core record from the token's claims, so a product token without `school_email` or `sky_number` changes nothing. A blocked account is refused by the account access gate as everywhere.
- **apps.** The apps of the catalogue the person may open, in the catalogue's order, at this deployment's address. The ones they may not open are not listed. Only a hint for the launcher: every app decides every request from the person's token.
- **incomplete.** `true` when the rule of one or more apps could not be read (below, "Failure"), absent otherwise. An app missing from such an answer may still be the person's: do not treat it as one they may not open, and ask again after about ten seconds.
- **profilePicture.** The picture of the person's core record: its card size (400 px), or the picture itself when core has no card size of it; `null` when the record has no picture, there is no record, or the account is being deleted. The address is on the public CDN like everywhere the picture shows (profile pictures are public, [media-lifecycle.md](media-lifecycle.md)). A new picture gets a new key, so another product shows it within a minute at most.
- **Cache.** `Cache-Control: private, max-age=60`, `Vary: Authorization`; an incomplete answer is `private, no-store`.

## The catalogue

`config/shell-apps.json`, carried in the binary and checked at startup: an app needs a unique id (`[a-z][a-z0-9-]*`), a name, a description, an icon name (lucide, kebab-case; a product that does not know it shows the initial), an absolute http(s) address without credentials, query or fragment on at least one deployment, and exactly one access rule: `panel`, `everyone`, or `client` with its `roles` (none listed: any role of the client), to which `clubEmail` (a Club e-mail is enough too) and `leaders` (a person in a Team's Leader group is enough too) may be added. An app may also name its runtime module (below). A catalogue that breaks any of these stops core. Adding an app (Place, SkyCloud) is one entry, by PR.

| id | Rule (`access`) | |
|---|---|---|
| `admin` | `{"panel": true}` | has a page in the admin panel (below) |
| `forms` | `{"client": "forms", "roles": ["skyforms:access"]}` | the Forms seat |
| `notify` | `{"client": "skynotify", "roles": ["skynotify:access"], "leaders": true}` | `skynotify:access`, or a Team's Leader (Notify's team seat) |
| `mail` | `{"client": "skymail", "roles": ["skymail:use", "skymail:manage", "skymail:read", "skymail:addresses"], "clubEmail": true}` | a SkyMail role, or a Club e-mail ([ADR 0100](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0100-skymail-gives-yk-members-a-club-address-as-an-alias-of-info-and-runs-as-its-own-product.md)) |
| `account` | `{"everyone": true}` | everyone signed in; `"sandbox": null`, so not on the sandbox |

**Deployment.** The addresses are the deployment's that `KEYCLOAK_REALM` names: a realm ending in `-sandbox` (`e-skylab-sandbox`) is the sandbox, any other production. No variable of its own; startup logs `apps launcher: N apps on production|sandbox`.

## Runtime modules

The admin panel can load a product's admin pages at run time, as a module the product builds and releases on its own. Core tells the panel which modules a person gets, by the same rule as the app itself. An app of the answer then carries one more member:

```json
{"id": "notify", "name": "Notify", "description": "E-posta ve bildirim gönderimi", "icon": "send", "url": "https://notify.yildizskylab.com",
 "module": {
   "prefix": "/notify",
   "contract": 1,
   "version": "sha-1b2c3d4",
   "entry": "/_mf/notify/sha-1b2c3d4/remoteEntry.js",
   "integrity": "sha384-oqVuAfXRKap7fdgcCY5uykM6+R9GqQ8K/uxy9rx7HNQlGYl1kPzQho1wx4JwY8wC"
 }}
```

`module` is there only when the person may open the app **and** the app's version is pinned on this deployment; otherwise the member is absent (not `null`) and the answer is what it was before modules. A person who may not open the app does not get the app, so they learn neither the module's version nor its address. Like the whole answer it is a hint: the product's API decides every request itself.

It has two halves:

**In the catalogue** (`config/shell-apps.json`, reviewed with core's code, the same on every deployment, beside the rule that says who sees the app): `"module": {"prefix": "/notify", "contract": 1}`. `prefix` is the panel's path the module's pages live under: one segment, `/[a-z][a-z0-9-]*` of at most 40 characters after the slash, unique, and none of the panel's own first segments (`/events`, `/users`, `/api`…; `reservedPrefixes` in `internal/shell/modules.go`, to which a new page of the panel is added). `contract` is the major version of the panel's module contract. A mistake here stops core, as elsewhere in the catalogue.

One app has a module: `notify`, SkyNotify's admin pages under `/notify`. Who gets it is Notify's own rule above (`skynotify:access`, or a Team's Leader), the same two ways in that SkyNotify's `GET /v1/me/access` names (`entry` `roles` and `team_seat`); which pages and buttons they see inside is that answer's.

**The module and the app's own address.** With no pin (`MODULES_FILE` unset, the file missing, empty or `{"modules": []}`) the answer and the panel are what they were before the module: no section in the panel's menu, and Notify opens at its own site from the switcher. With a pin the app gains `module` and keeps `url`: the other products open Notify by it, and SkyNotify's own site goes on working. Core cannot leave it out for the panel alone (it does not read which product asks, and the panel skips an app without an address), so not showing both is the panel's part: an app whose module is in the menu is not in the switcher too, and it is back there for as long as the panel refuses the module or shows that it could not load.

**In the file `MODULES_FILE` names** (one per deployment, read-only for core): the version that deployment loads.

```json
{
  "modules": [
    {"id": "notify", "version": "sha-1b2c3d4", "entry": "/_mf/notify/sha-1b2c3d4/remoteEntry.js", "integrity": "sha384-…"}
  ]
}
```

| Member | Must be |
|---|---|
| `id` | an app of the catalogue with a `module` and an address on this deployment, once in the file |
| `version` | the build id of the module's `main` build, the same as its image tag: `sha-` and 7 lowercase hex digits. A release tag given to that build later changes neither the build nor its path, so it is not used here |
| `entry` | exactly `/_mf/<id>/<version>/remoteEntry.js`, compared character by character: a scheme, a host, `..`, an escape, a query or another file name is refused |
| `integrity` | one `sha384-` value: the base64 of 48 bytes. A row without it is wrong like any other |

An optional `_comment` is allowed beside `modules`; any other member is not. The file is at most 64 KiB.

**A wrong file never stops core.** A row that is wrong leaves its module out, an id pinned twice is left out altogether (also when one of the two rows is wrong), and a file that is missing or is not this document pins nothing. The app itself stays in the answer. Core logs one `WARN` line per content (`WARN: panel modules: 1 pinned, the rest left out (MODULES_FILE): module 2: integrity is not one sha384 value`), which names rows by number and never quotes the file. Without `MODULES_FILE` nothing is read or logged.

**Changing a pin.** Core opens the file again, by its path, when an answer needs it and the last read is ten seconds old; no restart and no signal. An answer waits for that read 100 ms at most: when the disk hangs, answers go on with the pins read last (one `WARN` line) until the read ends, for five minutes at most; after that they carry no module (one more `WARN` line) until it does. The pins are not part of the answer kept per person, so a change reaches a new request within 10 s and a browser within the answer's `max-age` more (70 s at most). To go back, pin the previous version; `{"modules": []}` or removing the file takes the modules away.

- *Mount the directory, not the file* (`/etc/skylab/modules` read-only, `MODULES_FILE=/etc/skylab/modules/modules.json`). A bind mount of a single file is tied to that file's inode: after a deploy step renames a new file over it, the container goes on seeing the old one until it is recreated. In a mounted directory the path leads to the new file.
- *Replace it by rename* (write beside it on the same file system, then `mv`), so that core never reads half a file. Half a file is refused, which would leave the modules out until the next read.
- *Readable by uid 10001*, which core runs as.

Why the path is opened again rather than watched or signalled: file events are tied to the inode or the mount and can be lost across a rename or a bind mount, and a signal has to reach every replica; opening a few kilobytes every ten seconds has neither problem, and each replica gets there by itself.

## The rules

Core reads every rule with its own service account, never from the token, so a SkyMail token answers what the panel's does: the person's effective roles on each app's client (`GET /users/{id}/role-mappings/clients/{client}/composite`: directly, through their Groups and the Groups above them, through composite roles: the roles a token for that client carries), their Groups (`GET /users/{id}/groups`, read once for the panel and the Leader rule) and, for Mail without a SkyMail role, their `clubEmail` attribute (`GET /users/{id}`). A client or person Keycloak does not know holds nothing.

**The admin panel** (`panel`) is the panel's own menu (core-frontend `src/lib/navigation/sidebar-nav.ts`, `src/lib/auth/groups.ts`): a person has a page when they are

- in a Privileged root or under it (`/ADMIN`, `/YK`, `/DK` and the same under `/UYELER`, anchored);
- in a Leader group (`LIDERLER`, `KOORDINATORLER`);
- holding a `core` role that opens a page by itself: any `url:*` (Kısa link), `certificate:issue` or `certificate:revoke` (Etkinlikler), `certificate:template:manage` or `certificate:binding:manage` (Sertifika şablonları), `users:read` (Kullanıcılar). Other `core` roles (`global:read`, `event:manage`, service roles…) open nothing there alone, so they do not show Yönetim either;
- let in by core to KVKK başvuruları, Harita bölgeleri or Üyelik, the pages the panel draws from core's capabilities (`can["subjectRequest.manage"]`, `can["media.delete"]`, `can["membership.read"]`) rather than from a Group: decided as the capabilities do (read through them, so the `both` mode's disagreement count stays the count of real requests), so with `AUTHZ_ROLE_MODE` `roles` or `both` the roles `subject-request:manage` and `media:manage` show Yönetim to a person in no Privileged root, and `membership:record` does in every mode while `CLUB_MEMBERSHIP` is on;
- a member of a Team whose members edit its Events (GECEKODU, the Event policy's `EventPermissions`), in its Group or under it;
- with a Team workspace open to them (`TEAM_WORKSPACE` pilot or on, the capabilities' `workspace.teams`);
- writing, approving, managing or reading every News (`NEWS_WORKFLOW` on, the capabilities' `news`).

**Deviations.**

- *Door staff.* People named on one Event's door staff (the panel's Kapı page) are not read: they open the panel from the Event's link and the mail that names them, and do not see Yönetim in the launcher.
- *Notify's team seat.* A Team's Leader without `skynotify:access` sees Notify, where the team seat lets them send to their Teams. Whether Team mail is on is Notify's setting, which core does not know: where it is off, such a Leader sees Notify in the launcher and gets Notify's "Erişimin yok" screen. No setting of core's follows it.
- *Who is a Leader.* The launcher counts every Leader group by its name (`LIDERLER`, `KOORDINATORLER`), as the panel does: an area's coordinators (`/UYELER/ARGE/KOORDINATORLER`) see Notify too, though Notify's team seat asks core for the Teams they lead and finds none there (an area is no Team), so they get "Erişimin yok".

## Cache, failure, logs

- **Cache.** One answer per person (`sub`) is kept 60 s in the core process; requests of one person that arrive together share one read; each Keycloak read is made once per answer however many apps need it. An answer with a failure is kept 10 s.
- **Failure.** It never fails the answer. An app whose rule cannot be read (Keycloak unreachable, any status but success, or not read within 1.4 s for all apps together; a request waits 1.5 s, so the apps already decided come back inside the products' 2 s) is left out and the answer says `"incomplete": true`, also while it is kept; when Keycloak is down only Hesap merkezi is left. A core record that cannot be read answers `profilePicture: null`. Without Keycloak configured only the apps everyone opens are answered.
- **Logs.** Each read (not a remembered answer) writes `{"event":"shell_apps","correlation_id":…,"outcome":"fetched"|"unavailable","apps":N}`, with an `error` that names nobody when some app could not be read; a record that cannot be read writes `{"event":"shell_profile_picture",…,"outcome":"unavailable"}`. No `sub`, app list or token is logged.
- **Keycloak permissions.** Nothing new: `view-clients`/`query-clients` and `view-users`, which `service-account-core` holds ([keycloak-admin-permissions.md](keycloak-admin-permissions.md#apps-launcher)).

## Products

A product's token reaches core only with `core` in its `aud`: the `core` audience mapper on its client (the panel and Hesap merkezi have it; SkyMail and Notify get it in e-skylab-keycloak). Until then core answers `401` and the product shows what it showed before: no launcher, the initial. The products' side (the same in each): call on the server with the person's token, keep 60 s per session, time out at about 2 s; on any failure no launcher and the initial, never an error page, and nothing about the person in the logs. Add its own row when the list leaves it out; with one row, no menu. Do not call `GET /v1/users/me` for the picture: it syncs the record from the token's claims.

Compared with Microsoft 365: the same in that the apps assigned to a person are listed and the others are not (Entra "assignment required"), the list comes from the server and every app shows the same one (the suite header), the photo comes from one place, initials without one, and the identity provider's sign-in pages have neither. Deviations: a menu on the product's name instead of the waffle button (skylcn-ui's `SidebarBrand`); the catalogue is code reviewed by PR, not an admin portal; no pinning, recents or "all apps"; the photo's address is in the same answer, not a `/me/photo` of its own (it is public already); the product's token carries `core` in its audience instead of a token of its own for core; the door staff deviation above.
