<div align="center">
  <img src="https://raw.githubusercontent.com/skylab-kulubu/skylab-assets/main/logos/skylab/skylab-colored.svg" alt="SKY LAB" width="80" />
  <h1>core-backend</h1>
  <p>
    The club domain API of the SKY LAB platform:<br/>
    <strong>Events, Tickets, the door, Certificates, SkyPass, Teams, News, Media and short links</strong>
  </p>
  <p>
    <img src="https://img.shields.io/badge/Go-1.27-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go 1.27" />
    <img src="https://img.shields.io/badge/Fiber-v3-00ACD7?style=for-the-badge" alt="Fiber v3" />
    <img src="https://img.shields.io/badge/PostgreSQL-18-4169E1?style=for-the-badge&logo=postgresql&logoColor=white" alt="PostgreSQL 18" />
    <img src="https://img.shields.io/badge/RabbitMQ-4.2-FF6600?style=for-the-badge&logo=rabbitmq&logoColor=white" alt="RabbitMQ 4.2" />
    <img src="https://img.shields.io/badge/Keycloak-OIDC-4D4D4D?style=for-the-badge&logo=keycloak&logoColor=white" alt="Keycloak" />
    <img src="https://img.shields.io/badge/GHCR-public-2496ED?style=for-the-badge&logo=docker&logoColor=white" alt="GHCR public images" />
  </p>
  <p>
    <a href="https://github.com/skylab-kulubu/core-backend/actions/workflows/checks.yml"><img src="https://github.com/skylab-kulubu/core-backend/actions/workflows/checks.yml/badge.svg?branch=main" alt="Checks" /></a>
    <a href="https://github.com/skylab-kulubu/core-backend/actions/workflows/ghcr.yml"><img src="https://github.com/skylab-kulubu/core-backend/actions/workflows/ghcr.yml/badge.svg?branch=main" alt="GHCR" /></a>
  </p>
</div>

<br/>

> One Go service and one PostgreSQL database that hold the club's own data. Identity lives in Keycloak,
> mail goes through SkyNotify, forms live in Forms; core is the source of truth for everything in between.
> The whole platform and how its repositories fit together: [e-skylab](https://github.com/skylab-kulubu/e-skylab).

---

## Quick start

The images are public on GHCR and need no login:

| Image | What it is |
|---|---|
| `ghcr.io/skylab-kulubu/core-backend` | the API (this repository's `Dockerfile`) |
| `ghcr.io/skylab-kulubu/core-backend-media-frame` | the video frame service, ffmpeg behind a small HTTP API (`Dockerfile.frame`); optional |
| `ghcr.io/skylab-kulubu/core-pdf-tools` | the PDF service the certificate editor uses (`pdf-tools/`); optional |

| Tag | Points at | Built from |
|---|---|---|
| `vX.Y.Z` | a release; never moves (added to the image `main` built once, not rebuilt) | a published GitHub Release (`surum.yml`) |
| `vX.Y`, `vX`, `latest` | the newest release of that line / the newest stable release | a published GitHub Release |
| `sandbox` | the newest commit on `main` (what the sandbox environment runs); not for outside installs | every push to `main` |
| `production` | what production runs; not for outside installs | every push to `production` (a squash of a tested `main` tree, see [CI](#ci)) |
| `sha-<7>`, `<full 40-character commit SHA>` | exactly that commit | pushes to `main` and `production` |
| `tree-<git tree SHA>` | one source tree, whichever branch built it | pushes to `main` and `production` |

Releases follow SemVer; each is a `vX.Y.Z` GitHub Release with its notes, and the three images carry the same version ([ADR 0103](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0103-products-are-versioned-with-semver-and-a-release-tags-the-image-built-once-on-main.md)). The images are built for linux/amd64 and linux/arm64 (`core-pdf-tools` for linux/amd64 only), each with an SBOM and provenance. Pin a version, a commit or the image digest for anything that must not change under you.

### Run it with Docker Compose

[`examples/docker-compose.yml`](examples/docker-compose.yml) starts PostgreSQL and core from GHCR. Core applies its
migrations on start.

```bash
curl -fsSLO https://raw.githubusercontent.com/skylab-kulubu/core-backend/main/examples/docker-compose.yml
export POSTGRES_PASSWORD=change-me        # letters and digits only: it goes into a URL
docker compose -f docker-compose.yml up -d
curl -i http://localhost:8080/v1/ready    # 204 once core listens and its database answers
```

Stop with `docker compose -f docker-compose.yml down` (add `-v` to delete the database volume).

Without Keycloak (the default in the example) core starts and serves its public routes (health, the public
calendar `/v1/public/events.ics`, certificate verification, short-link redirects), and answers every request that
carries a token `401`. Media is kept in memory and lost on restart. The certificate PDF tools are a profile:
`PDF_TOOLS_URL=http://pdf-tools:8080 docker compose -f docker-compose.yml --profile certs up -d` also starts
`core-pdf-tools` and Gotenberg.

### Required settings

| Variable | Meaning | Example |
|---|---|---|
| `DATABASE_URL` | PostgreSQL connection URL. Core stops without it. | `postgres://core:change-me@postgres:5432/core?sslmode=disable` |
| `SKYPASS_EC_PRIVATE_KEY` | The SkyPass signing key: a P-256 private key in PEM, on one line with `\n` for its line breaks. Every replica and every restart must use the same key. Core stops without it… | `-----BEGIN EC PRIVATE KEY-----\nMHc…\n-----END EC PRIVATE KEY-----` |
| `SKYPASS_EPHEMERAL_KEY` | …unless this is `true`: a random key at every start. Development only (every SkyPass QR and door QR becomes invalid on restart). | `true` |
| `KEYCLOAK_URL`, `KEYCLOAK_REALM` | Keycloak's public base URL and the realm. Unset: no token is accepted. Set: the next two are required too. | `https://e.example.org`, `e-skylab` |
| `KEYCLOAK_CLIENT_ID`, `KEYCLOAK_CLIENT_SECRET` | Core's own confidential client (its service account calls Keycloak's Admin REST). | `core`, `<client secret>` |
| `PORT` | HTTP port. | `8080` (default) |

Make a key with `openssl ecparam -name prime256v1 -genkey -noout | awk 'NF {printf "%s\\n", $0}'`.
Every other setting is optional and off or defaulted when unset: see [Configuration](#configuration) and
[`.env.example`](.env.example).

### Health

| Route | Answers |
|---|---|
| `GET /v1/health` | always `204` (liveness) |
| `GET /v1/ready` | `204`, or `503` while shutting down, when the database does not answer, or (with the account access gate enforced) when the gate's Redis does not |
| `GET /v1/ready?gate=skip` | the same without the gate: what the image's `HEALTHCHECK` asks (`/app/core-backend healthcheck`) |

Keycloak, RabbitMQ, SkyNotify, storage and the PDF services are never part of readiness: their outage fails only
the requests that need them ([docs/health-and-shutdown.md](docs/health-and-shutdown.md)).

### First sign-in

Core is a resource server; it has no login page of its own. A client signs a person in at Keycloak and calls core
with the access token. Core accepts a token when it is signed by the realm, its `iss` is the realm, its `aud`
contains `core` and its `typ` is `Bearer` ([docs/bearer-token-type.md](docs/bearer-token-type.md)). So Keycloak needs:

- a client `core` that the frontends' tokens name as audience (an audience mapper), and that holds core's client
  roles (`event:manage`, `ticket:validate`, … [docs/authz-roles.md](docs/authz-roles.md));
- core's service account (`KEYCLOAK_CLIENT_ID`) with the `realm-management` roles listed in
  [docs/keycloak-admin-permissions.md](docs/keycloak-admin-permissions.md);
- the Group tree core reads membership from (`/UYELER/...`, the Privileged roots `/ADMIN`, `/YK`, `/DK`).

The realm, its clients, roles and mappers are kept as code in
[e-skylab-keycloak](https://github.com/skylab-kulubu/e-skylab-keycloak). Core logs one line at start-up for each set
of roles it expects and cannot find, and starts anyway.

---

## Purpose

core-backend is the single home of the club's domain data: Events with their EventDays and Oturums, Tickets and the
door, Certificates and their templates, Competitions, SkyPass, the local shadow of each User, Teams (read from
Keycloak Groups) and their workspace, News, Media for every product, short links on `skyl.app`, consents and
communication preferences, and the account erasure that runs across services. It succeeds the archived
`super-skylab`, `skyticket-backend` and `skyl-app-backend`
([e-skylab/docs/repositories.md](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/repositories.md)).

## Place in the platform

```mermaid
flowchart LR
  subgraph clients[Clients]
    panel[core-frontend<br/>admin panel]
    app[sky-app<br/>mobile]
    site[skylab-site<br/>yildizskylab.com]
    ac[account-center<br/>my.yildizskylab.com]
  end
  kc[(Keycloak<br/>e-skylab-keycloak)]
  core[core-backend<br/>api.yildizskylab.com]
  pg[(PostgreSQL)]
  mq[(RabbitMQ)]
  forms[forms-backend]
  notify[skynotify-backend]
  mail[skymail-backend]
  cms[inscribed<br/>CMS]
  side[media-frame · pdf-tools · Gotenberg · ClamAV]
  store[(R2 · OpenBao Transit)]

  panel & app & site & ac -->|Bearer token| core
  core -->|JWKS, Admin REST| kc
  kc -->|core.keycloak| mq
  forms -->|core.forms| mq
  mq --> core
  forms -->|service account| core
  core -->|mail, lists| notify
  notify -->|audiences, consents| core
  mail -->|members| core
  core -->|News| cms
  core --- pg
  core --> side
  core --> store
```

| Talks to | Why | How |
|---|---|---|
| Keycloak | verifies tokens, reads and writes Users, Groups and role mappings | JWKS; Admin REST as `service-account-core` |
| SkyNotify | every mail core sends (welcome, tickets, certificates, reminders, …) and Event mail lists | HTTP with core's service-account token, template keys ([docs/skynotify-templates.md](docs/skynotify-templates.md)) |
| Forms | Event forms, form answers that earn Tickets, feedback forms | RabbitMQ `core.forms`, a daily pull, and Forms calling `/v1` with its service account |
| inscribed (CMS) | publishing approved News | HTTP with a publisher client ([docs/news-workflow.md](docs/news-workflow.md)) |
| SkyNotify, SkyMail, Forms, Place, Guessr | read audiences, consents and Members from core | `/v1` routes guarded by application permissions |
| R2 (S3-compatible), CDN | Media blobs, public and private buckets | AWS SDK v2 |
| OpenBao Transit | wraps the data keys of private Media | AppRole |
| media-frame, pdf-tools, Gotenberg, ClamAV | video frames, certificate PDFs, ticket and certificate rendering, malware scan | internal network only |

## Tech stack

| Area | Technology |
|---|---|
| Language | Go 1.27 (`go.mod`; images build with `golang:1.27.5-alpine3.24`) |
| HTTP | Fiber v3 (`gofiber/fiber/v3`) on fasthttp |
| Database | PostgreSQL 18 in production and CI, 17 in `deploy/compose.yaml`; `pgx/v5`, plain SQL |
| Migrations | embedded SQL files in `db/migrations`, applied at start-up by `internal/migrate` |
| Identity | Keycloak (OIDC, JWKS, Admin REST via `gocloak/v13`), `golang-jwt/jwt/v5` |
| Events | RabbitMQ (`amqp091-go`), CloudEvents, AsyncAPI 3.0 contract |
| Cache / gate | Redis 7 (`go-redis/v9`), only for the account access gate |
| Object storage | Cloudflare R2 through `aws-sdk-go-v2/service/s3` |
| PDF and images | Gotenberg 9 (9.14.0), `pdf-tools` (Python 3.15: pypdfium2, pikepdf, fontTools, OTS), `go-qrcode` |
| Video | `media-frame` (ffmpeg on Alpine) |
| HTML sanitising | `bluemonday` |
| Container | multi-stage Docker builds, `linux/amd64`, on GHCR |

## Architecture

```text
cmd/
├── core-backend/        # main: configuration, wiring, workers, the one-off commands (healthcheck, retention-sweep, …)
└── media-frame/         # the video frame service's binary (Dockerfile.frame)
internal/
├── httpx/               # the Fiber app: every route, middlewares in order
├── handlers/            # HTTP handlers: parse, call a service, answer (RFC 9457 problems)
├── middlewares/         # Bearer, group overage, access gate, internal-only
├── authn/ authz/        # token verification; every permission decision
├── identity/            # Keycloak directory (Users, Groups, roles), team tree, caches
├── event/ ticket/ certificate/ competition/ season/ news/ workspace/ media/ shorturl/ skypass/ …
│                        # one package per domain area: service + PostgreSQL store
├── events/ outbox/      # RabbitMQ consumers, retries, outbox metrics
├── account/ erasure/ retention/ subjectrequest/ consent/ commpref/
│                        # account lifecycle, cross-service erasure, periodic destruction
├── mail/ …mail/         # what core asks SkyNotify to send
├── migrate/             # applies db/migrations at start-up (advisory lock)
└── test*/               # Docker test fixtures: testpostgres, testredis, testauth (RabbitMQ: skykit-go testkit/rabbitmq)
db/migrations/           # *.up.sql / *.down.sql, timestamped, embedded in the binary
config/                  # embedded JSON: Media purposes, app assignments, News surfaces
contracts/               # copies of the producers' AsyncAPI documents (Keycloak, Forms), sha256-pinned
asyncapi.json            # what core consumes from RabbitMQ
pdf-tools/               # the Python PDF service, its own image
deploy/                  # local compose (PostgreSQL, Redis, core, Gotenberg, pdf-tools), Redis for the access gate
scripts/                 # CI test planner, tested-tree check, AsyncAPI checks
test/erasure-harness/    # a local end-to-end stack for account erasure
docs/                    # one document per feature (see below)
```

### Dependency direction

```text
cmd/core-backend ──► internal/httpx ──► internal/handlers ──► internal/<domain> ──► PostgreSQL (pgx)
        │                                      │
        └──► workers (outbox, user sync,       └──► internal/authz ──► internal/identity ──► Keycloak
             reminders, retention, consumers)
```

### Layer responsibilities

- **`cmd/core-backend`** reads every setting (a value core cannot read stops start-up with the variable's name,
  never its value), opens the pool, runs the migrations, builds the services, starts the background workers and
  serves. On `SIGTERM` readiness turns `503`, requests drain, then workers stop.
- **`internal/httpx`** declares the routes. Every route is under `/v1`, except `GET /` (the bare `skyl.app` root) and
  `GET /c/{serial}` (the certificate short address).
- **`internal/handlers`** turns HTTP into service calls and errors into `application/problem+json` with a stable
  `code` ([docs/problem-codes.md](docs/problem-codes.md)).
- **Domain packages** hold the rules and their SQL. They never call another service's database.
- **`internal/authz`** is the only place that decides what a caller may do; handlers ask it.

### Main patterns

- **Outbox.** Mails and cross-service calls are written in the same transaction as the change, then sent by a
  worker with retries ([docs/outbox-metrics.md](docs/outbox-metrics.md)).
- **Soft delete.** Most records are archived and restorable; physical deletion is documented where it happens
  ([docs/data-lifecycle.md](docs/data-lifecycle.md)).
- **Feature switches.** New behaviour ships off (`…=off` or unset) and is turned on per environment, same image.
- **Several replicas.** Group cache invalidation goes through PostgreSQL `NOTIFY`; migrations take an advisory lock.

## Key concepts

The vocabulary is the platform glossary,
[e-skylab `CONTEXT.md`](https://github.com/skylab-kulubu/e-skylab/blob/main/CONTEXT.md). The terms core works with
most:

| Term | In core |
|---|---|
| **User** / **Member** | A User is anyone who can sign in; core keeps a local shadow with the same id as Keycloak's `sub`. A Member is a User in the `UYELER` Group tree. |
| **Group**, **Team code**, **Leader** | Keycloak Groups are the Teams; core reads membership from the token and the tree. A Leader is in a Team's `LIDERLER` or `KOORDINATORLER` subgroup. |
| **Privileged**, **Privileged reader** | Membership under `/ADMIN`, `/YK` or `/DK`; DK reads everything and changes nothing. Expressed as client roles of `core` ([docs/authz-roles.md](docs/authz-roles.md)). |
| **Application permission** | A client role of `core` held by another product's service account (`ticket:forms`, `audience:read`, `members:read`, …). |
| **Event**, **EventDay**, **Oturum** | An Event spans EventDays; an Oturum (Session) is a slot on an EventDay. |
| **Owner team**, **Co-organizer** | The Team that owns an Event, and the Teams that manage it with the owner's rights. |
| **Ticket**, **Check-in** | A person's door identity for one Event; a Check-in marks that a Ticket attended an Oturum. |
| **SkyPass** | A Member's club card: SkyPass QR in sky-app or Wallet, or a bound student card. |
| **Certificate** | An immutable issued record with a public verification page (`skyl.app/c/{serial}`). |
| **Media**, **Media purpose** | A file core stores for any product; its purpose decides who may upload, read and how long it stays. |
| **Short link** | A `skyl.app` alias for a URL, created in the panel or for a form. |
| **Account erasure** | After a confirmed deletion request core has every service erase the person, then deletes the Keycloak identity last. |
| **Integration event** | A fact another service publishes through RabbitMQ without knowing who reads it. |

## API

- **Base:** `https://api.yildizskylab.com` (production). About 390 routes, all under `/v1`.
- **Authentication:** `Authorization: Bearer <Keycloak access token>` whose audience contains `core`. Public routes
  (health, `/v1/public/…`, `/v1/go/…`, `/c/{serial}`, the JWKS documents) take none.
- **Errors:** RFC 9457 `application/problem+json` with a `code` extension ([docs/problem-codes.md](docs/problem-codes.md)).
- **Service-to-service calls** use the same public `/v1` routes with a service account token (client credentials).
  What a product may do is an **application permission**: a client role of `core` held by its service account.
  Person tokens are refused on those routes, and a service account never counts as Privileged
  ([ADR 0101](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0101-service-to-service-endpoints-are-public-v1-routes-guarded-by-application-permissions.md),
  [ADR 0059](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0059-authorization-follows-the-microsoft-model.md)).
  There are no `/internal` routes; the one route the edge hides is `GET /v1/metrics` (Prometheus text), which core
  itself also refuses to requests that came through the edge or from outside its own container (only 127.0.0.1
  and ::1 are answered).
- **Reference:** the OpenAPI document is [`internal/openapi/openapi.json`](internal/openapi/openapi.json); a running
  core serves it at `/v1/openapi.json`. The shared API reference page is the root of `https://api.yildizskylab.com`.
  The rules behind the routes are in each area's document under [`docs/`](docs).

| Area | Routes (prefix) | Documents |
|---|---|---|
| Health, metrics | `/v1/health`, `/v1/ready`, `/v1/metrics` | [health-and-shutdown](docs/health-and-shutdown.md) |
| Events | `/v1/events`, `/v1/event-days`, `/v1/sessions`, `/v1/seasons`, `/v1/event-themes`, `/v1/map-regions` | [event-drafts](docs/event-drafts.md), [event-updates](docs/event-updates.md), [co-organizers](docs/co-organizers.md) |
| Tickets and the door | `/v1/events/{id}/applications…`, `/v1/tickets`, `/v1/door`, `/v1/public/tickets/{key}`, `/v1/attendance-displays/{displayKey}/current` | [ticket-page](docs/ticket-page.md), [venue-entry](docs/venue-entry.md), [guest-apply](docs/guest-apply.md) |
| Certificates | `/v1/certificates`, `/v1/certificate-templates`, `/v1/certificate-template-bindings`, `/v1/certificate-assets`, `/v1/certificate-fonts`, `/v1/certificate-batches`, `/v1/public/certificates/{serial}` | [certificate-rule](docs/certificate-rule.md), [mobile-certificates-v2](docs/mobile-certificates-v2.md) |
| Competitions | `/v1/competitions`, `/v1/series`, `/v1/competitors` | [competitions](docs/competitions.md), [mobile-competitions](docs/mobile-competitions.md) |
| SkyPass | `/v1/skypass` (card, QR, verify, wallet, `jwks`), `/v1/door/jwks` | [skypass-card](docs/skypass-card.md), [skypass-google-wallet](docs/skypass-google-wallet.md), [skypass-apple-wallet](docs/skypass-apple-wallet.md) |
| People and Teams | `/v1/users`, `/v1/groups`, `/v1/teams`, `/v1/management-memberships`, `/v1/access-reviews`, `/v1/apps`, `/v1/client-roles`, `/v1/team-audit-records` | [user-accounts](docs/user-accounts.md), [team-delegation](docs/team-delegation.md), [app-assignments](docs/app-assignments.md) |
| Team workspace | `/v1/workspaces` | [team-workspace](docs/team-workspace.md) |
| News | `/v1/news` | [news-workflow](docs/news-workflow.md) |
| Media | `/v1/media`, `/v1/uploads` | [media-lifecycle](docs/media-lifecycle.md) |
| Short links | `/v1/urls`, `/v1/go`, `/c/{serial}` | [form-short-links](docs/form-short-links.md), [short-link-stats](docs/short-link-stats.md) |
| Forms | `/v1/forms/{formId}/responses`, Event form mappings | [form-response-tickets](docs/form-response-tickets.md), [form-mappings](docs/form-mappings.md) |
| Consents and audiences | `/v1/consents`, `/v1/audiences`, `/v1/members` | [contact-consents](docs/contact-consents.md), [news-audience](docs/news-audience.md), [club-members](docs/club-members.md) |
| Account and data | `/v1/users/me…`, `/v1/account-deletion-requests`, `/v1/subject-requests` | [account-self-service](docs/account-self-service.md), [account-self-delete](docs/account-self-delete.md), [shell](docs/shell.md) (apps launcher, `/v1/users/me/shell`) |
| Dashboard | `/v1/dashboard` | [dashboard-summary](docs/dashboard-summary.md), [github-activity](docs/github-activity.md) |
| Public reads | `/v1/public/events.ics`, `/v1/public/…` | [public-events](docs/public-events.md), [public-competitions](docs/public-competitions.md) |

## Events

Core **consumes** Integration events from RabbitMQ ([ADR 0071](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0071-cross-service-events-go-through-rabbitmq-and-core-orchestrates.md)) and **publishes** its own on `core.events`. The
contract is [`asyncapi.json`](asyncapi.json) (AsyncAPI 3.0); the producers' own documents are copied, sha256-pinned,
under [`contracts/`](contracts), and a test runs every producer example through core's decoder.

| Queue / exchange | Producer | What happens |
|---|---|---|
| `core.keycloak` | Keycloak's RabbitMQ provider | core wakes the user sync for the Users and Groups that changed |
| `core.forms` | Forms | core writes the Tickets form answers earn, marks feedback invites answered (own switch `EVENTS_FORMS_ENABLED`) |
| `core.retry` → `core.<queue>.retry.{10s,1m,10m,1h}` | core | delayed retry of a delivery that failed for a passing reason; then `core.<queue>.dlq` |
| `core.events` (exchange) | core | core publishes `core.member.joined/left`, `core.yk.joined/left`, `core.account.erasure_started` and `core.account.disabled/enabled` from a transactional outbox with publisher confirms, plus an hourly pass; first consumer SkyMail (own switch `EVENTS_PUBLISH_ENABLED`) |

Off unless `EVENTS_ENABLED=true`. Core declares nothing on the broker (ops sets up the topology), connects in the
background and never fails readiness because of it. Details: [docs/integration-events.md](docs/integration-events.md)
and, for `core.events`, [docs/core-events.md](docs/core-events.md).

## Local development

| Tool | Version |
|---|---|
| Go | 1.27 |
| Docker with Compose | for the databases and the tests' containers |
| Node.js | 22 (only for `scripts/asyncapi`, the contract check) |
| ffmpeg / ffprobe | 6.1 (only for the `internal/mediaframe` and `internal/faststart` tests) |

```bash
make data-up      # PostgreSQL 17 and Redis 7 from deploy/compose.yaml (creates the super_skylab database)
export DATABASE_URL='postgres://super_skylab:postgres@localhost:5432/super_skylab?sslmode=disable'
export SKYPASS_EPHEMERAL_KEY=true
make run          # go run ./cmd/core-backend, on :8080
make stack-up     # or: core built from source in Docker (profile core)
make data-down
```

Core does not read a `.env` file itself. [`.env.example`](.env.example) documents every variable; if you load it
into your shell, note that it sets `KEYCLOAK_URL`, which then requires `KEYCLOAK_CLIENT_ID` and
`KEYCLOAK_CLIENT_SECRET`.

### Configuration

The full list (about 170 variables, each with a comment) is [`.env.example`](.env.example). The groups:

| Variables | Default | Meaning | Document |
|---|---|---|---|
| `DATABASE_URL`, `PORT` | –, `8080` | database, port | – |
| `DATABASE_MIGRATIONS_MODE`, `DATABASE_MIGRATIONS_URL` | `apply`, `DATABASE_URL` | migrations at start-up or only in the migration job | [Migrations](#migrations) |
| `KEYCLOAK_URL`, `KEYCLOAK_REALM`, `KEYCLOAK_CLIENT_ID`, `KEYCLOAK_CLIENT_SECRET`, `KEYCLOAK_ADMIN_URL`, `KEYCLOAK_JWKS_URL` | unset | token verification and Admin REST | [keycloak-admin-permissions](docs/keycloak-admin-permissions.md) |
| `AUTHZ_ROLE_MODE`, `AUTHZ_PRIVILEGED_ROOTS`, `AUTHZ_PRIVILEGED_READER_ROOTS` | the six Privileged roots | how permissions are read | [authz-roles](docs/authz-roles.md) |
| `TRUSTED_PROXY_RANGES` | the edge proxy and loopback | whose `X-Forwarded-For` is believed | [client-ip-trust](docs/client-ip-trust.md) |
| `SKYPASS_*`, `DOOR_QR_*`, `GUEST_SELF_CHECKIN_MODE`, `ATTENDANCE_DISPLAY_URL`, `TICKET_QR_*` | see above | SkyPass, door and Ticket QR keys, attendance displays | [skypass-card](docs/skypass-card.md), [guest-self-check-in](docs/guest-self-check-in.md), [attendance-display](docs/attendance-display.md) |
| `R2_*`, `CDN_BASE`, `MEDIA_*` | in-memory storage, private Media off | Media storage, limits, scan, video frames, private Media | [media-lifecycle](docs/media-lifecycle.md), [memory-limit](docs/memory-limit.md) |
| `SKYNOTIFY_URL`, `SKYNOTIFY_*_TEMPLATE_KEY` | seeded keys | mail through SkyNotify | [skynotify-templates](docs/skynotify-templates.md) |
| `EVENTS_ENABLED`, `RABBITMQ_*`, `EVENTS_FORMS_ENABLED`, `FORMS_INTERNAL_URL` | off | Integration events, Forms pulls | [integration-events](docs/integration-events.md), [form-pulls](docs/form-pulls.md) |
| `GOTENBERG_URL`, `PDF_TOOLS_URL`, `PUBLIC_API_ORIGIN`, `PUBLIC_VERIFY_ORIGIN`, `CERTIFICATE_*` | `http://gotenberg:3000`, unset | PDFs and public addresses | [certificate-pdf-address](docs/certificate-pdf-address.md) |
| `ACCOUNT_ACCESS_GATE_MODE`, `ACCOUNT_ACCESS_REDIS_*` | `off` | the account access gate | [account-access-gate](docs/account-access-gate.md) |
| `ACCOUNT_ERASURE_*`, `ACCOUNT_DELETION_*`, `RETENTION_SWEEP_MODE`, `NEWS_RETENTION`, `CLUB_MEMBERSHIP_RETENTION`, `PERIODIC_DESTRUCTION_INTERVAL` | off | erasure and periodic destruction | [account-lifecycle](docs/account-lifecycle.md), [retention-sweep](docs/retention-sweep.md) |
| `COMMUNICATION_PREFERENCE_PHONE` | `off` | the phone's switches for memberships, account security and team tasks | [communication-preferences](docs/communication-preferences.md#phone-notifications) |
| `CONTACT_CONSENT_*`, `COMMUNICATION_*`, `APP_PREFERENCE_CLIENTS` | off while the key is unset | consents and preferences | [contact-consents](docs/contact-consents.md), [communication-preferences](docs/communication-preferences.md) |
| `ACCESS_REVIEWS_MODE` | `off` | Access reviews | [access-reviews](docs/access-reviews.md) |
| `TEAM_DELEGATION*`, `TEAM_WORKSPACE*`, `TEAM_NOTICES`, `TEAM_*_NOTIFICATION`, `NEWS_*`, `MANAGEMENT_TERMS_*`, `APP_ASSIGNMENTS` | off | Team features and News | [team-delegation](docs/team-delegation.md), [team-workspace](docs/team-workspace.md), [news-workflow](docs/news-workflow.md) |
| `TEAM_INVITATIONS`, `TEAM_INVITATION_TTL` | `off`, `336h` | Inviting an e-mail address to a Team | [team-invitations](docs/team-invitations.md) |
| `ACCESS_REQUESTS` | `off` | Asking to join a Team, and approving it | [access-requests](docs/access-requests.md) |
| `CLUB_MEMBERSHIP` | `off` | Yearly club memberships: recording payments, the years, a person's own membership, linking a record to the account that proves its address | [club-membership](docs/club-membership.md) |
| `PUBLIC_COMPETITIONS`, `PUBLIC_COMPETITIONS_CACHE_TTL`, `PUBLIC_COMPETITIONS_LIVE_TTL` | off, 60s, 10s | The published competition results and the open tables for anyone, how long an answer is kept in memory, and how long a live table is | [public-competitions](docs/public-competitions.md) |
| `COMPETITION_SUBMISSIONS` | off | The links and files an entrant hands in for a competition's stage | [competition-submissions](docs/competition-submissions.md) |
| `COMPETITION_JUDGING` | off | Judges who score what the entrants handed in; needs `COMPETITION_SUBMISSIONS=on` | [competition-judging](docs/competition-judging.md) |
| `COMPETITION_METRIC` | off | Files of predictions core scores against an answer key; needs `MEDIA_PRIVATE_ENABLED=true` | [competition-predictions](docs/competition-predictions.md) |
| `COMPETITION_TEAM_SIGNUP` | off | Teams that competitors open themselves and join with their captain's code | [competition-team-signup](docs/competition-team-signup.md) |
| `COMPETITION_CTF`, `COMPETITION_FLAG_KEY` (secret) | off, unset | Tasks entrants solve by their flags, and the key the flags are stored with; off without it | [competition-flags](docs/competition-flags.md) |
| `PROBLEM_REPORTS`, `PROBLEM_REPORT_IMAGES`, `PROBLEM_REPORT_TEAM_NOTICES` | off | Problem reports from the apps, their screenshots and the notice to the owner team | [problem-reports](docs/problem-reports.md) |
| `SECURITY_NOTIFICATION` | `off` | telling a person that their password, a key or an e-mail address changed | [account-security-notices](docs/account-security-notices.md) |
| `RECORD_NOTIFICATION` | `off` | telling a person what others did to their own records | [record-notices](docs/record-notices.md) |
| `COMPETITION_RESULT_NOTIFICATION` | `off` | telling the people in a Competition that its result was published | [competitions](docs/competitions.md#telling-the-competitors) |
| `CLUB_MEMBERSHIP_NOTIFICATION` | `off` | telling a person that their yearly club membership was recorded or cancelled, while `CLUB_MEMBERSHIP` is on | [club-membership](docs/club-membership.md#mails) |
| `CLUB_MEMBERSHIP_RENEWAL_MAIL` | `off` | the mail that asks last year's members to renew, sent by whoever manages the memberships, while `CLUB_MEMBERSHIP` is on | [club-membership](docs/club-membership.md#the-renewal-mail) |
| `TICKET_*`, `EVENT_*_NOTIFICATION`, `ATTENDANCE_MAIL`, `DOOR_STAFF_MAIL`, `CO_ORGANIZER_MAIL`, `FEEDBACK_NOTIFICATION` | `off` | Event and Ticket mails | the matching document below |
| `MODULES_FILE` | unset | the versions of the admin panel's runtime modules on this deployment | [shell](docs/shell.md#runtime-modules) |
| `GITHUB_ACTIVITY_*`, `MAP_*` | unset | GitHub activity, Event maps | [github-activity](docs/github-activity.md), [event-map](docs/event-map.md) |

A value core cannot parse stops start-up and names the variable (a wrong `MODULES_FILE` only leaves the modules out). In deployments secrets are OpenBao references, not
values ([ADR 0049](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0049-secrets-live-in-openbao-and-services-hold-references.md)).

### Migrations

`db/migrations/<timestamp>_<name>.up.sql` and `.down.sql`, embedded in the binary. Core applies the missing `up`
files at start-up, under a PostgreSQL advisory lock so replicas starting together migrate one after the other,
before it listens. Each `up` file has a matching `down` file. Each file starts with `SET LOCAL lock_timeout = '5s';`
so a migration that waits for a lock fails fast instead of holding the table's reads and writes behind it
(`internal/migrate` tests every file newer than 20261206160000). Such a file leaves nothing behind and the release
before goes on serving: run the release again, it applies what is missing.

**Verify file.** Each new migration comes with `db/migrations/<timestamp>.verify.sql`, one statement,
`SELECT CASE WHEN <condition> THEN 1 ELSE 0 END;`: 0 before the migration, 1 after it and after the later ones of
the same release. The release asks the files of all the migrations it brings before the first of them runs, so a file
also says 0, without an error, while the earlier migrations of its release are missing. When one migration creates
`notes` and the next adds a column to it, `'public.notes'::regclass` in the second file fails before the table is
there and stops the release; `to_regclass('public.notes')` is NULL then and the file says 0:

```sql
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM pg_catalog.pg_attribute
    WHERE attrelid = to_regclass('public.notes') AND attname = 'pinned' AND NOT attisdropped)
THEN 1 ELSE 0 END;
```

`internal/migrate/verify_pg_test.go` asks every file before every earlier migration, back to the oldest one that has a
file. A file that cannot say 0 without an earlier migration (it looks for a dropped column, or reads a table's rows)
waits until that migration is in production, then its test's `needsReleased` names the two with the reason. A
migration that drops what a released file looks for is named in `removedLater`: a released file never changes.

**Migration job.** `core-backend migrate`, from the same image, applies the migrations and exits; the release runs it
in a one-off container before the deploy ([ADR 0050](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0050-secrets-rotate-nightly-and-database-logins-alternate.md), [ADR 0105](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0105-production-changes-go-through-an-approved-github-pipeline-and-a-pull-agent-applies-them-on-the-server.md)). It opens no port, starts
no worker and reads only the database address: `DATABASE_MIGRATIONS_URL` (the role that owns the schema; only the
job has it), else `DATABASE_URL`. Same lock and rules as at start-up; it waits for the lock until a stop signal, and a
migration under way is not cut off. Exit 0 applied (or nothing to apply), 1 failed, 2 usage or configuration. The
last line on stdout is the report, one JSON object:
`{"event":"migrations","ok":true,"from":…,"to":…,"latest":…,"applied":[…],"recorded":[…],"ahead":false,…}` (`from`
and `to` the newest recorded version before and after, `recorded` the versions found already in the schema and only
recorded, `ahead` a database newer than the image); on failure `"ok":false` and `"error"`.
`DATABASE_MIGRATIONS_MODE=off` starts the server without touching the schema; `apply` (the default, unset) migrates at
start-up as before. With the job, the server runs with `off` and a role that only reads and writes.

**An older image on a newer schema.** After a release is taken back the database keeps its migrations.
A database newer than the image does not stop it: the image applies nothing, changes no row and serves
(`"ahead":true` in the report). The release relies on it to go back to the image before. It says that the image
starts, not that each query of it still works: a migration that drops or renames what the image before reads waits
for a later release.

### Commands

The same binary runs one-off commands: `core-backend <command> [flags]`, for example `healthcheck`, `migrate`,
`retention-sweep`, `replay-from-backup`, `erasure-manual-step`, `team-structure-report`, `map-check`,
`media-scan-selftest`, `import-instagram`, `import-team-history`. Each is documented beside its feature.

## Tests

```bash
make test         # go test ./...
```

- The database tests start a PostgreSQL container per package (`postgres:17-alpine`; `CORE_TEST_POSTGRES_IMAGE`
  changes it), or use the server `CORE_TEST_POSTGRES_URL` names. Each test has a database of its own:
  `testpostgres.StartMigrated` copies a template the migrations ran on once for the package, `Start` gives an
  empty one (for the tests of the migrations).
- Redis, RabbitMQ, OpenBao, ClamAV and S3 (Garage) tests start their own containers; without Docker they skip (CI fails on a skip).
- `pdf-tools/` has its own pytest suite, run inside its image (`pdf-tools/README.md`).
- `test/erasure-harness/run.sh` brings up a whole local stack and runs the account erasure scenarios end to end.

## CI

Two workflows ([docs/ci.md](docs/ci.md)):

- **Checks** (`checks.yml`). A pull request into `main` runs the **fast** size: `lint` (gofmt, go vet, the
  AsyncAPI contract, both binaries build) and the tests of the packages the change can affect. Pushes to `main` and
  `production`, the nightly run (02:17 UTC), pull requests labelled `full-ci` and release PRs run the **full** size:
  every package, sharded, each shard with one PostgreSQL 18 server, `go test -race`. `pdf-tools` has its own job.
  The one required check is **`gate`**.
- **GHCR** (`ghcr.yml`, e-skylab's shared workflow, [ADR 0103](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0103-products-are-versioned-with-semver-and-a-release-tags-the-image-built-once-on-main.md)). On `main`: builds the three images once for both
  platforms (`sandbox`, `sha-<7>`, commit, `tree-…`; SBOM, provenance, Trivy scan) and deploys sandbox. On
  `production`: waits until a fully green full Checks run has tested the same tree, then re-tags `main`'s image of
  that tree as `production`, `sha-<7>` and the commit (same digest, no rebuild); the release wizard deploys
  production by digest. A hotfix tree that `main` never had is tested and built on its own.
- **Release** (`surum.yml`): a published GitHub Release `vX.Y.Z` adds `vX.Y.Z` (and `vX.Y`, `vX`, `latest`) to the
  three images of its commit; it never builds. **PR title** (`pr.yml`): Conventional Commits, from which the notes
  and the next version are computed. **Image scan** (`tarama.yml`): weekly Trivy scan of `production` and
  `latest`.

## Deployment

- Images go to GHCR; Dokploy runs them. The core sandbox image is deployed by a Dokploy hook from the GHCR workflow;
  production's image is pinned by digest and deployed by the release wizard; the frame and PDF services are deployed
  separately by ops.
- **Branches:** `main` is sandbox. `production` is production, and each release is **one squash commit** of a
  tested `main` tree, merged through a release PR into `production`. A hotfix is a branch from `production`.
- One container, port `8080`, health check built into the image. Start-first updates: the old task serves until
  the new one is healthy ([docs/health-and-shutdown.md](docs/health-and-shutdown.md)).
- Set the container's memory limit; core sets Go's soft limit under it ([docs/memory-limit.md](docs/memory-limit.md)).
- Whole-platform installation (Keycloak, the other services, the network): [e-skylab](https://github.com/skylab-kulubu/e-skylab).

## Security and personal data

- **Tokens.** Only Keycloak access tokens (`typ: Bearer`, audience `core`) are accepted; ID tokens, refresh tokens
  and DPoP-bound tokens get `401`. Signing keys are cached ten minutes and refetched at most once every ten seconds
  for an unknown key id. Core is stateless towards callers: no cookies, no server-side sessions.
- **Permissions** are decided in one package (`internal/authz`) from Keycloak Groups and client roles; a service
  account never counts as Privileged.
- **Client addresses** come from `X-Forwarded-For` only when the peer is a trusted proxy. Core stores an address only
  where a feature needs it, such as short-link clicks and opens of private Media; periodic destruction empties those
  fields on their schedule ([docs/retention-sweep.md](docs/retention-sweep.md)). A setting core cannot read stops
  start-up naming the variable, never its value.
- **Private Media** (form answer files, certificate assets) is encrypted with a data key wrapped by OpenBao Transit,
  kept in a non-public bucket and opened only through five-minute signed links; uploads that need it are scanned by
  ClamAV first.
- **Retention and erasure.** Records are archived before they are deleted; personal fields past their retention
  period are emptied by the daily destruction run; a confirmed account deletion erases the person in every service
  and deletes the Keycloak identity last ([docs/account-lifecycle.md](docs/account-lifecycle.md),
  [ADR 0051](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0051-core-orchestrates-cross-service-erasure.md),
  [ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md)).
- **Reporting a vulnerability:** please do not open a public issue. Contact the SKY LAB maintainers privately
  (the club's contact address is on [yildizskylab.com](https://yildizskylab.com)).

## Contributing

- Branch from `main`, open a pull request into `main`; `gate` must pass. Merges into `main` reach sandbox at once.
- Commit and PR titles follow Conventional Commits with a Turkish description, e.g.
  `feat(etkinlik): …`, `fix(hesap): …`, `docs: …`; `!` marks a breaking change.
- Code owners ([`.github/CODEOWNERS`](.github/CODEOWNERS)) review changes to the Media purpose catalogue
  (`config/media-purposes.json`) and its ceilings (`internal/media/ceilings.go`).
- A behaviour change updates its document under `docs/` in the same pull request; a new setting goes into
  `.env.example` (and `deploy/compose.yaml` when it matters locally).
- Platform decisions are ADRs in [e-skylab/docs/adr](https://github.com/skylab-kulubu/e-skylab/tree/main/docs/adr).

## Detailed documents

**Accounts and identity**
[account-access-gate](docs/account-access-gate.md) ·
[account-erasure-command](docs/account-erasure-command.md) ·
[account-lifecycle](docs/account-lifecycle.md) ·
[account-security-notices](docs/account-security-notices.md) ·
[account-self-delete](docs/account-self-delete.md) ·
[account-self-service](docs/account-self-service.md) ·
[bearer-token-type](docs/bearer-token-type.md) ·
[console-audit](docs/console-audit.md) ·
[guest-account-links](docs/guest-account-links.md) ·
[keycloak-admin-permissions](docs/keycloak-admin-permissions.md) ·
[record-notices](docs/record-notices.md) ·
[user-accounts](docs/user-accounts.md) ·
[user-sync](docs/user-sync.md)

**Permissions, Teams and Groups**
[access-reviews](docs/access-reviews.md) ·
[app-assignments](docs/app-assignments.md) ·
[authz-roles](docs/authz-roles.md) ·
[club-members](docs/club-members.md) ·
[group-deletion](docs/group-deletion.md) ·
[management-membership-terms](docs/management-membership-terms.md) ·
[privilege-change-mail](docs/privilege-change-mail.md) ·
[access-requests](docs/access-requests.md) ·
[team-audit](docs/team-audit.md) ·
[team-codes](docs/team-codes.md) ·
[team-delegation](docs/team-delegation.md) ·
[team-history-import](docs/team-history-import.md) ·
[team-invitations](docs/team-invitations.md) ·
[team-membership-mail](docs/team-membership-mail.md) ·
[team-page-consent](docs/team-page-consent.md) ·
[team-structure-report](docs/team-structure-report.md) ·
[team-workspace](docs/team-workspace.md) ·
[sky-app-team-workspace](docs/sky-app-team-workspace.md)

**Events**
[co-organizers](docs/co-organizers.md) ·
[competitions](docs/competitions.md) ·
[dashboard-summary](docs/dashboard-summary.md) ·
[event-cancel](docs/event-cancel.md) ·
[event-capacity](docs/event-capacity.md) ·
[event-copy](docs/event-copy.md) ·
[event-drafts](docs/event-drafts.md) ·
[event-location](docs/event-location.md) ·
[event-mail-list](docs/event-mail-list.md) ·
[event-map](docs/event-map.md) ·
[event-registration-closure](docs/event-registration-closure.md) ·
[event-reminder](docs/event-reminder.md) ·
[event-theme](docs/event-theme.md) ·
[event-updated-notification](docs/event-updated-notification.md) ·
[event-updates](docs/event-updates.md) ·
[github-activity](docs/github-activity.md) ·
[instagram-import](docs/instagram-import.md) ·
[public-events](docs/public-events.md) ·
[raffle](docs/raffle.md)

**Tickets, the door and SkyPass**
[attendance-display](docs/attendance-display.md) ·
[attendance-mail](docs/attendance-mail.md) ·
[attendee-export](docs/attendee-export.md) ·
[attendee-import](docs/attendee-import.md) ·
[door-staff-mail](docs/door-staff-mail.md) ·
[door-staff-stats](docs/door-staff-stats.md) ·
[guest-apply](docs/guest-apply.md) ·
[guest-self-check-in](docs/guest-self-check-in.md) ·
[offline-door](docs/offline-door.md) ·
[skypass-card](docs/skypass-card.md) ·
[skypass-google-wallet](docs/skypass-google-wallet.md) ·
[skypass-apple-wallet](docs/skypass-apple-wallet.md) ·
[ticket-access-key-and-code](docs/ticket-access-key-and-code.md) ·
[ticket-cancellation](docs/ticket-cancellation.md) ·
[ticket-created-notification](docs/ticket-created-notification.md) ·
[ticket-image](docs/ticket-image.md) ·
[ticket-note](docs/ticket-note.md) ·
[ticket-page](docs/ticket-page.md) ·
[ticket-qr](docs/ticket-qr.md) ·
[ticket-resend](docs/ticket-resend.md) ·
[ticket-search](docs/ticket-search.md) ·
[ticket-status-mail](docs/ticket-status-mail.md) ·
[venue-entry](docs/venue-entry.md) ·
[walk-in](docs/walk-in.md)

**Certificates**
[award-certificates](docs/award-certificates.md) ·
[certificate-event-templates](docs/certificate-event-templates.md) ·
[certificate-fonts](docs/certificate-fonts.md) ·
[certificate-mail](docs/certificate-mail.md) ·
[certificate-pdf-address](docs/certificate-pdf-address.md) ·
[certificate-rule](docs/certificate-rule.md) ·
[certificate-template-errors](docs/certificate-template-errors.md) ·
[mobile-certificates-v2](docs/mobile-certificates-v2.md) ·
[mobile-competitions](docs/mobile-competitions.md) ·
[competition-submissions](docs/competition-submissions.md) ·
[pdf-tools](pdf-tools/README.md)

**Forms and short links**
[event-feedback](docs/event-feedback.md) ·
[form-mappings](docs/form-mappings.md) ·
[form-pulls](docs/form-pulls.md) ·
[form-respondents](docs/form-respondents.md) ·
[form-response-tickets](docs/form-response-tickets.md) ·
[form-short-links](docs/form-short-links.md) ·
[short-link-miss-page](docs/short-link-miss-page.md) ·
[short-link-stats](docs/short-link-stats.md)

**News, mail and preferences**
[app-preferences](docs/app-preferences.md) ·
[communication-preferences](docs/communication-preferences.md) ·
[contact-consents](docs/contact-consents.md) ·
[news-audience](docs/news-audience.md) ·
[news-workflow](docs/news-workflow.md) ·
[skynotify-templates](docs/skynotify-templates.md)

**Media**
[media-lifecycle](docs/media-lifecycle.md)

**Data lifecycle**
[data-lifecycle](docs/data-lifecycle.md) ·
[retention-sweep](docs/retention-sweep.md) ·
[subject-requests](docs/subject-requests.md)

**Integration events**
[integration-events](docs/integration-events.md) ·
[mail-outbox](docs/mail-outbox.md) ·
[outbox-metrics](docs/outbox-metrics.md)

**Operations and CI**
[ci](docs/ci.md) ·
[client-ip-trust](docs/client-ip-trust.md) ·
[health-and-shutdown](docs/health-and-shutdown.md) ·
[memory-limit](docs/memory-limit.md) ·
[problem-codes](docs/problem-codes.md) ·
[deploy/account-access-redis](deploy/account-access-redis/README.md)
