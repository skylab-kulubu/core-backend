# OpenAPI document (`GET /v1/openapi.json`)

core's routes are described in one OpenAPI 3.1 document, served at
`GET /v1/openapi.json` (public, no sign-in, a budget per client,
`Cache-Control: no-cache` with an ETag). The API reference at the root of
`api.yildizskylab.com` reads it at run time ([ADR 0102](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0102-the-api-reference-lives-at-the-api-root-and-each-service-serves-its-own-openapi-document.md)); there is no copy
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
([ADR 0101](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0101-service-to-service-endpoints-are-public-v1-routes-guarded-by-application-permissions.md)), and an empty `@Security` for a route that takes no sign-in. A
route after Bearer that also answers without a token gets `@Security keycloak`
and an empty `@Security` under it (`[{keycloak: []}, {}]`). The description
names the role or Group a route asks for. Errors are `openapi.Problem` (it
takes extension members such as `code`). CI's `openapi` job checks all of this
(`docs/ci.md`).

swag v2 (rc6) writes some things wrong, and `openapi.Build` fixes them or
refuses them:

- a request body is `@Param body body <Type> true "…"`; a multipart form is a
  struct with `@Accept multipart/form-data` (a file field is `[]byte` with
  `swaggertype:"string" format:"binary"`); a `formData` parameter is refused;
- a file answer is `@Success 200 {file} binary` with the type in `@Produce`;
- a route outside `/v1` (`/c/{serial}`) carries `@x-servers [{"url":"/"}]`,
  written as its path's own servers.

A `fiber.Map` answer is described by a named type in the handler's file that
carries the same keys (`} //	@name	PascalName`); a type the document names
is in the handlers package or a domain package.

## Route coverage

`internal/httpx`'s `TestEveryRouteIsDocumented` reads the route table of an
app with every route group `server.go` can mount (the switched ones too: News
on, the team workspace on, management membership terms in apply mode,
raffles, the ticket image): every route is in the document or hidden on
purpose (`hiddenFromOpenAPI`: `/v1/metrics`; `/`, skyl.app's bare root,
since `api.yildizskylab.com/` is the API reference itself; and skyl.app's two
files for the mobile app, which only the phones read, `docs/app-links.md`), and every
documented operation is a route. A new route is documented in the change that
adds it.

`TestPublicOperationsAreTheRoutesAheadOfBearer` keeps the document honest
about sign-in: an operation is documented with `security: []` exactly when its
route is listed in `routesAheadOfBearer` (`route_bearer_test.go`).

The sample tests (`internal/httpx/openapi_samples_*_test.go`) call routes for
real and check each answer against the document with `documentedResponse`
(`openapi_schema_test.go`): the status and content type are documented and a
JSON body has no field the schema does not name, nor a value of another type.
