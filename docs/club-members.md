# Club members for SkyMail

SkyMail gives a club address (`ad.soyad@yildizskylab.com`) to any Member,
lists YK for its Addresses screen, lets YK find a Member by name to give
an address to, and every hour checks the owners of active addresses
([ADR 0100](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0100-skymail-gives-yk-members-a-club-address-as-an-alias-of-info-and-runs-as-its-own-product.md)). It asks core three
questions with its own service account: reading users is a platform service
any product may call ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)). Core decides nothing with the answers and writes nothing.

- **Member**: one of the person's Groups is `/UYELER` or under it
  (CONTEXT.md, Member).
- **YK**: one of the person's Groups is a YK root or under one: the
  Privileged roots (`AUTHZ_PRIVILEGED_ROOTS`) whose last segment is `YK`,
  `/YK` and `/UYELER/YK` by default. A Group merely named `YK` elsewhere
  (`/UYELER/ARGE/WEBLAB/YK`) is not.
- **enabled**: Keycloak's flag. A disabled person is still answered
  (SkyMail keeps their address).

Read now from Keycloak with core's service account (the person, their
direct Groups; for YK the roots' trees), and core's account state from its
rows. Nothing is cached.

## Who a person is

```
POST /v1/members/resolve
{"subs": ["<sub>", …]}          1–100 lower-case ids, each once
→ {"results": [
    {"sub": "…", "found": true, "erasing": false, "member": true, "yk": false,
     "enabled": true, "firstName": "Ayşe", "lastName": "Yılmaz"},
    {"sub": "…", "found": true, "erasing": false, "member": false, "yk": false,
     "enabled": true},
    {"sub": "…", "found": true, "erasing": true, "member": false, "yk": false,
     "enabled": false},
    {"sub": "…", "found": false}
  ]}
```

- One result per subject, in the order asked.
- `found: false` and nothing else: Keycloak does not know the subject, it
  is a service account, the deleted-user placeholder, or core has erased
  the person (an anonymized row, or a deletion marker with no row). The
  account is gone: SkyMail releases the address.
- `erasing: true`: core is erasing the person (a deletion request is open,
  or the row is deletion pending) and has not finished. `member`, `yk` and
  `enabled` are `false` and no names: core shows nobody it is erasing
  (`GET /v1/users/{id}` answers them as erased) and their access is already
  closed, so it reads neither Keycloak nor a last known value for them. The
  erasure is not done, so this is not `found: false`: SkyMail keeps the
  address and marks it; the account deletion (the Erasure command,
  [ADR 0051](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0051-core-orchestrates-cross-service-erasure.md)) releases it.
- `firstName` and `lastName` only for a Member or YK not being erased (an
  address is suggested from them). Never an address, a Group path or a count.

## Who is in YK

```
GET /v1/members/yk?after=<sub>&limit=<1–200, default 100>
→ {"members": [{"sub": "…", "firstName": "…", "lastName": "…", "enabled": true}],
   "next": "<sub>" | null}
```

- Everyone in a YK root's tree, each once, ordered by subject (string
  order of the lower-case id). Ask again with `after=<next>` until `next`
  is `null`.
- A disabled account is listed with `enabled: false`; a person core is
  erasing or has erased and service accounts are left out. A YK root
  Keycloak does not have lists nobody.

## Which Members a name finds

```
GET /v1/members?q=<text>&limit=<1–20, default 10>
→ {"members": [{"sub": "…", "firstName": "Ayşe", "lastName": "Işık", "yk": false,
                "schoolEmail": "a***@std.yildiz.edu.tr"}]}
```

- For YK choosing whom to give an address (SkyMail's `GET /v1/members`,
  manage only): the **enabled Members** whose given and family names hold
  every word of `q`, by family name, given name and subject, at most
  `limit`. A word is a run of letters and digits; the rest only separates
  them.
- **Typed with or without the Turkish letters**: `kivanc`, `KIVANC` and
  `Kıvanç` find the same person (`ı`, `I`, `İ` → `i`; `ç` → `c`; `ğ` → `g`;
  `ö` → `o`; `ş` → `s`; `ü` → `u`; `â`, `î`, `û` → `a`, `i`, `u`).
- Candidates come from two places, at most 25 from each, for the longest
  word:
  1. core's own rows whose given or family name, folded, **starts** with
     the word folded (`user.SearchNames`; Postgres `core_name_fold` and two
     indexes on the active rows, migration `20261206160000`, read as a
     range so every search has the same plan);
  2. Keycloak's user search for the word **as written**, anywhere in a name
     (Keycloak does not fold). This finds a person core has no row for yet;
     such a person is found only as their name is written.
  Every candidate's name, as Keycloak has it now, must then hold every word,
  folded. One only core's rows found is read from Keycloak first: a row
  whose name changed since, or whose account is disabled, is not answered.
- Only the name is matched, never an e-mail, a username or a number: a
  person Keycloak found by their e-mail alone is not answered.
- `schoolEmail`: the school e-mail core holds, **masked** (the first letter
  and the domain, as the panel's people picker shows it), to tell two
  people of the same name apart; left out when core holds none. Never an
  address in full.
- Not answered: a person outside the `/UYELER` tree (YK at the top alone
  included), a disabled account, a service account, a person core is
  erasing or has erased. Never a Group path or a count.
- `q` is at most 64 characters with a word of at least 2; else, and for a
  `limit` out of range, `400 members_invalid` with `minQuery`, `maxQuery`
  and `maxLimit`, before anything is read.
- One search reads the candidates' account state from core's rows and
  their direct Groups from Keycloak, four at a time, until `limit`
  Members are found.

## Callers, errors, budget

- **Permission (application):** a **service account** token with core's
  client role `members:read` (SkyMail's `skymail-service` alone), as
  Microsoft Graph's application permissions. A person's token is
  `403 members_service_only` whatever it carries; any other service account
  `403 members_role_missing`. `members:read` is an admin-class role
  (`authz.AdminRoles`): never mapped to a Group.
- A bad question (no `subs`, more than 100, one twice, not a lower-case id,
  the nil id, an unknown field; a page size or `after` out of range) is
  `400 members_invalid` with `maxSubs` and `maxPage`, before anything is
  read.
- Keycloak or core's rows that cannot be read: `503
  members_directory_unavailable` with `Retry-After: 30`, never a partial
  answer; SkyMail then changes nothing. Without Keycloak (`KEYCLOAK_URL` unset)
  the routes are `503 members_unavailable`: the in-memory directory would
  answer everyone `found: false`. Neither the answer nor the log names a
  subject, even when Keycloak's error does.
- **Budget**: 60 requests a minute per service client (`azp`), for the
  three routes together, in each core process; past it `429 members_rate_limited`
  with `Retry-After`. One question reads at most 100 people, four at a
  time.
- Public `/v1` routes ([ADR 0101](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0101-service-to-service-endpoints-are-public-v1-routes-guarded-by-application-permissions.md)): SkyMail still calls core over the Docker
  network ([ADR 0016](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0016-ingress-vs-internal-dns.md)), but the routes answer through the public edge too,
  where no token is `401`. `Cache-Control: no-store` on every answer.
- Logs carry counts only: `{"event":"members_resolve","client",…,"asked",
  "found","erasing","member","yk","disabled"}`, `{"event":"members_yk","client",
  "listed","more"}` and `{"event":"members_search","client","listed"}`
  (never the search's text).

## Keycloak

The client role `members:read` on the `core` client, in the role scope of
`skymail-service` (it has `fullScopeAllowed=false`) and assigned to
`service-account-skymail-service`: e-skylab-keycloak's service roles step,
like `audience:read` for SkyNotify. The default `roles` scope then puts
`core` in the token's audience. Nothing else changes. The search is the
same permission (as Microsoft Graph's `User.ReadBasic.All` reads, lists and
searches): one holder, the same people, the same fields.

Code: `internal/identity/club_members.go` (`Resolve`, `YK`, `Search`), the routes
`internal/handlers/club_members.go`.

Core's member events ([core-events.md](core-events.md)) read people with
the same answer: an event tells SkyMail whom to ask again.
