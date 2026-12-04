# OpenAPI document (`GET /v1/openapi.json`)

core's routes are described in one OpenAPI 3.1 document, served at
`GET /v1/openapi.json` (public, no sign-in, a budget per client,
`Cache-Control: no-cache` with an ETag). The API reference at the root of
`api.yildizskylab.com` reads it at run time (ADR-0102); there is no copy
elsewhere.

## How it is built

The document is generated from swag annotations on the route handlers and
committed:

```bash
make docs
```

swag (`go tool swag`, v2, OpenAPI 3.1 output) reads the general annotations in
`internal/openapi/openapi.go` and every handler's `@Router` block;
`internal/openapi/cmd/openapi` then writes `internal/openapi/openapi.json`
(relative server `/v1`, `security: []` for a route without sign-in, the
`Problem` body as `application/problem+json`, `x-` extensions on the
operation). The binary embeds that file. At start the OAuth addresses get the
realm core verifies tokens against (`KEYCLOAK_URL` and `KEYCLOAK_REALM`), so
sandbox serves its own.

## The contract

Every operation has an `@ID` (operationId: camelCase verb + noun, unique;
changing it is a breaking change), at least one Turkish `@Tags`, and a
`@Security` line: `keycloak` for a person's routes, `keycloakApp[<role>]` with
`@x-badges [{"name":"Uygulama izni (yalnız servis hesabı)"}]` and the sentence
"Kişinin token'ı rolü taşısa da 403 alır" for a service-to-service route
(ADR-0101), and an empty `@Security` for a route that takes no sign-in. Errors
are `openapi.Problem`. CI's `openapi` job checks all of this (`docs/ci.md`).

## Route coverage

`internal/httpx`'s `TestEveryRouteIsDocumentedOrPending` reads the route
table of an app with every route group `server.go` can mount (the switched
ones too: News on, the team workspace on, management membership terms in
apply mode, raffles, the ticket image): every route is in the document, hidden
on purpose (`/v1/metrics` only), or listed in
`internal/httpx/testdata/openapi-pending.txt`. The pending list holds the
routes not documented yet. It only shrinks: document a route, run
`make docs`, delete its line and lower `openAPIPendingCeiling` to the list's
length in the same change (the test is red while they differ); a new route
cannot be added to it. It reaches zero with the last part of the work (api-belge
tickets 07–10).

`TestPublicOperationsAreTheRoutesAheadOfBearer` keeps the document honest
about sign-in: an operation is documented with `security: []` exactly when its
route is listed in `routesAheadOfBearer` (`route_bearer_test.go`).
