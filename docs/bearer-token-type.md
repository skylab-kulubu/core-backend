# Which tokens are a Bearer

Core's Bearer is a Keycloak access token: signature (RS256, JWKS), `iss`,
`aud` containing `core`, and the `typ` claim `Bearer` (any case: Keycloak
writes `Bearer` on every access token, sign-in, a service account's client
credentials and token exchange alike, and `bearer` for a client set to lower
case its token response).

An ID token (`typ: ID`) of the same realm is signed by the same key and, for
a client whose audience names core, differs only in `typ`; it answers `401`,
as do a refresh token, a DPoP-bound token (core checks no proof) and a token
with no `typ`. Keycloak does not write RFC 9068's `at+jwt` header, so the
claim is the check. The self-deletion intake's proofs keep their own rules
([account-self-delete.md](account-self-delete.md)).

## Signing keys

Core reads Keycloak's signing keys (JWKS) itself and keeps them for 10
minutes; older keys are read again, so a key Keycloak dropped stops being
trusted. A token naming a key id core does not hold also has them read
again, but at most once in 10 seconds, counted from the end of the last
fetch: a stream of made-up key ids, a Keycloak that is down or one that
hangs until the 10-second timeout fetches nothing more. A token whose key
is not held in that gap is answered `401`. At most 1 MiB of Keycloak's
answer is read.
