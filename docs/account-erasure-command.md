# Account erasure command

This is the canonical contract for the **Erasure command**. Core sends it to one service to erase one person's data for one deletion request. SkyNotify, CMS, Forms and SkyMail implement it and link here. The CMS runs inscribed and implements a reduced form of the contract, set out in [§9](#9-cms-inscribed). Forms keeps no receipt either and leaves its short-lived share links to expire ([§10](#10-forms)). SkyMail, the club's shared mailbox, checks the block with core instead of the account-access Redis ([§11](#11-skymail)). Core's side (saga order, where the addresses come from, registry, configuration, retries, watchdog, completion proof) is in [`account-lifecycle.md`](account-lifecycle.md#service-erasure-steps). Where the erasure arrives as an event instead, the service reads the person's addresses back from core's claim check ([§12](#12-claim-check-erasure-event)).

## 1. Endpoint

`PUT {SERVICE_INTERNAL_URL}/v1/account-erasures/{request_id}` (SkyNotify, SkyMail)
`PUT {SERVICE_INTERNAL_URL}/internal/v1/account-erasures/{request_id}` (CMS, Forms)

- **Path** starts at the service root, independent of its public API prefix. SkyNotify and SkyMail expose public `/v1` routes. They require the `core-erasure` service account with the erase role and reject personal tokens. SkyNotify's old `/internal` path is gone. The CMS and Forms keep theirs under `/internal` (core's registry, `internal/erasure/config.go`, `CommandPath`).
- **Network:** the call comes over the internal Docker DNS (ADR-0016). There is one server, so the traffic is plain HTTP on the internal network.
- **Public ingress (CMS, Forms):** a request that arrives through Traefik gets `404`. The service chooses how to tell: the `X-Forwarded-*` headers Traefik adds, or not routing the path in Dokploy. Core's calls carry none of `X-Forwarded-*`, `Forwarded` or `X-Real-Ip`.
- **Network location is not authorization:** the ingress guard is an optional second layer. Any container on the platform's shared internal network reaches the endpoint without passing Traefik, so the absence of proxy headers proves nothing. The token checks of §5 and, where §5 requires it, the blocked-subject check are mandatory on every request.
- **Acceptance test:** a `PUT` with no proxy header and no token gets `401`. Example: SkyNotify's `account_erasure_routes_test.go:274` (`TestErasureRouteRefusesWhoeverIsNotCoreErasure`, subtest "no token is 401").
- **Why PUT:** the caller chooses the identifier and the operation is idempotent. Repeating the same `PUT` also serves as the status query; there is no separate `GET`.

Headers: `Authorization: Bearer <token>`, `Content-Type: application/json`. There is no `Idempotency-Key` header; the key is `request_id`.

## 2. Body

```json
{
  "request_id": "0b6f2a3e-…",
  "subject_id": "3f1c9d70-…",
  "emails": ["ad.soyad@std.yildiz.edu.tr", "kisi@example.com"]
}
```

- `request_id`: must equal the value in the path, otherwise `400`.
- `subject_id`: the person's Keycloak `sub`, which is core's `users.id`. A canonical UUID.
- `emails`: 0–3 addresses, the union of the School e-mail, the Personal e-mail and the Primary e-mail. Core trims them, lower-cases them and drops repeats and blanks. At most 254 characters per address. SkyMail keeps no data under the addresses and gets an empty list ([§11](#11-skymail)).
- An unknown field gets `400`. The body is at most 4 KB.
- **`subject_id` and the addresses live only in the body.** They are never in the URL, a header, the outbox, a log, an error message, a metric or a durable store. Core reads them again on every attempt.

## 3. Idempotency

- The service keeps a receipt table in its own database (optional for the CMS and Forms, §9 and §10): `account_erasure_receipts(request_id UUID PK, completed_at TIMESTAMPTZ, counts JSONB)`. The table holds neither `subject_id` nor any address.
- If a receipt exists, the service does not repeat the work and returns the stored `200` body unchanged.
- If there is no receipt, the erasure and the receipt write happen in **one transaction**. The transaction takes an advisory lock on `request_id`, so two concurrent `PUT`s do the work once.
- Parts outside the transaction, such as Redis (drafts), are deleted before the transaction. That step is idempotent too: when nothing is left to delete, it does nothing.
- The erasure logic is idempotent even without the receipt: a second run finds nothing to change.
- Because the receipt holds no `subject_id`, the service cannot tell a different subject arriving under the same `request_id`. In core, `request_id` and `subject_id` are bound one to one (both are UNIQUE), which is enough.

## 4. Responses

Errors use RFC 7807 (ADR-0010) and carry a fixed `code`. No response writes back any value from the body.

| Case | HTTP | Body | What core does |
|---|---|---|---|
| Done (a repeat included) | `200` | `{"request_id","status":"completed","completed_at","counts":{…}}` | Writes the checkpoint and the `counts`, moves on |
| In progress | `202` + `Retry-After` | `{"request_id","status":"in_progress"}` | Repeats the same `PUT` later (deferred retry) |
| Transient failure | `429`, `500`, `502`, `503`, `504`, timeout, connection failure | problem | Deferred retry |
| Token refused | `401` | problem | Drops the cached token, ordinary retry (spends an attempt) |
| Permanent failure | `400 invalid_erasure_command`, `403 erasure_forbidden`, `404` (no endpoint), `409 subject_not_blocked` | problem | The request goes to `manual_intervention` at once. The error code is `erase_<service>_rejected_<http>`, for example `erase_cms_rejected_403`. A `403` also drops the cached token, so the retry after the fix uses a new one |

- **`counts`:** keys the service chooses, snake_case, non-negative integers, at most 32 keys. For example `{"recipients_deleted":1,"queue_rows_cleared":12,"actor_columns_replaced":3}`. No personal data.
  SkyNotify's include `tracking_events_deleted` and `tracking_links_cleared` (open and click tracking; [communication-preferences.md](communication-preferences.md#tracking)), `suppressions_deleted` (the person's addresses on the suppression list), and `inbox_items_deleted` and `inbox_items_naming_deleted` (the in-app inbox: the person's items, and anyone else's whose text names them; skynotify-backend #88), 17 keys in all.
- **Deferred retry:** core's existing `RetryAt` path (`internal/account/worker.go`). The attempt is refunded.
  - The wait comes from `Retry-After` and is clamped between 30 seconds and 15 minutes. Without the header it is 5 minutes.
  - The horizon is the existing `DeferredRetryHorizon` (48 hours by default, counted from the request's creation). After the horizon the ordinary budget applies: 8 attempts × 30 seconds, then `manual_intervention` and the alarm.
  - This window comfortably outlasts the nightly 03:30 secret rotation (ADR-0050).
- A **permanent failure** is a configuration or contract fault: an endpoint not deployed, a missing marker, a token without the erase grant (for SkyNotify and SkyMail no audience or no role, for the CMS and Forms the audience kept and the role missing). An operator fixes it, and the existing retry path then returns the request to `pending`. An endpoint that is not deployed yet cannot be fixed that way: the operator carries out the service's part by hand and records it with `core-backend erasure-manual-step` ([account-lifecycle.md](account-lifecycle.md#service-erasure-steps), A service without its endpoint).
- **A missing erase role.** The `account-erase-<service>` scope is bound to the service's erase role, so when `service-account-core-erasure` lacks that role Keycloak leaves the scope, and with it the service's audience, out of the token. What the service answers depends on how it checks the token:
  - **SkyNotify and SkyMail** verify the token themselves (local JWKS, §5): a token that is genuine but names no audience or role of theirs is a grant problem, `403 erasure_forbidden`. Core drops the token and sends the request to `manual_intervention` at once under `erase_<service>_rejected_403`.
  - **The CMS and Forms** (ASP.NET JwtBearer) refuse a token without their audience as unauthenticated, `401`. Core treats that as a refused token: it drops the token and retries as usual, and after 8 attempts (about 4 minutes) the request goes to `manual_intervention` with `erase_<service>_failed` (local harness, account-erasure ticket 10). There `erase_<service>_rejected_403` appears only when the token keeps the audience and loses the role.
  - `403` going to manual intervention at once is right: a missing role is a configuration fault no retry fixes, and the watchdog's alarm comes sooner than after 8 attempts. The `403` dropped the token, so the retry after the fix asks for a new one.
  - For either code the operator first checks `core-erasure`'s roles: the dry run of e-skylab-keycloak's `config/create-erasure-client.sh --admin-user <admin>` (inside the Keycloak image, without `--apply`) changes nothing and prints what is missing. `would assign role <client>/<role> to service-account-core-erasure` is this case; the same run with `--apply` gives the role back, and the retry then asks for a new token. The script knows SkyNotify, the CMS and Forms; SkyMail's role and scope come with the e-skylab-keycloak change that adds SkyMail to its lists (and to the reconciler's SkyMail role list). Do not add them by hand: the script's `--apply` takes an optional scope it does not know off `core-erasure`, and the reconciler stops on it.

## 5. Authentication

Core takes the token from a separate Keycloak client, `core-erasure`.

- **Client:** confidential, service account only (no other flow), `fullScopeAllowed=false`.
- **Token request:** `grant_type=client_credentials`, `scope=openid account-erase-<service>`. Core caches the token per service until `exp − 30 s`. A failure of the token endpoint counts as transient.
- **Token claims:** `azp=core-erasure`, the service's resource client in `aud`, its erase role in `resource_access`, and `sub` (the service account's), which the client's `basic` default scope adds. Core asks for no other scope.
- **Why a separate client:** a token for one service must not carry another service's erase role. Otherwise the service that receives the token could replay it to another service and have it erase arbitrary addresses.
  - Core's own client (`core`) has `fullScopeAllowed` on. Turning it off would affect core's current tokens (SkyNotify sends, Admin REST).
  - The precedent is Keycloak's mail client (`keycloak-mailer`, K5).

| Service | Resource client (`aud` must contain it) | Role (`resource_access.<client>.roles`) | Current check | Added on the erase endpoint |
|---|---|---|---|---|
| SkyNotify | `skynotify` | `skynotify:account:erase` | The token is checked with `userinfo`; no `aud`/`azp` check | Local JWKS verification (signature, `iss`, `exp`), then a service account (`client_id` = `azp`), `azp`, `aud` and the role |
| CMS (inscribed) | `skycms` | `cms:account:erase` | JwtBearer, `Auth__Audience=skycms`, tenant from `azp`, roles from the flat `roles` claim | The role is read from `resource_access.skycms.roles` (not from `roles` or the tenant), plus an `azp` check; the route is not tenant-scoped (§9) |
| Forms | `forms` | `skyforms:account:erase` | JwtBearer, `aud` ∋ `forms`, `skyforms:*` roles | `azp` and the role |
| SkyMail | `skymail` | `skymail:account:erase` | Local JWKS verification, `aud` ∋ `skymail`, `azp` = `skymail` (its BFF), then its account access gate | Local JWKS verification (signature, `iss`, `exp`), then a service account (`client_id` = `azp`), `azp` = `core-erasure`, `aud` and the role, before the `/v1` group's person check |

Rules shared by the services:

1. `azp` must be exactly `core-erasure`.
2. The subject must be blocked (SkyNotify and Forms; SkyMail asks core instead, §11; not the CMS, §9): the service reads the marker of `subject_id` in the account-access Redis (`SHA-256(issuer + NUL + subject)`, the existing reader ACL `get`/`mget`). No marker: `409 subject_not_blocked`. Redis unreachable: `503`. A compromised caller therefore cannot have the data of someone who never asked for deletion erased.
3. The existing check on the caller's own marker does not change. The `core-erasure` service account is not blocked.

## 6. Timeouts

- **Core:** a 15-second HTTP timeout per call. Core's step timeout in production is 20 seconds.
- **Service:** answers within 10 seconds. If the work takes longer, it commits what it has done and returns `202`. Example: a queue row that is being sent (`processing`).

## 7. Logs and personal data

- The body of this route is not logged. The request logger writes only the method, the path (which holds only `request_id`), the status and the duration.
- Error logs carry `request_id`, the step and a fixed code. `subject_id`, addresses and names are not written. The HTTP client does not write the body even in debug mode.
- Metrics are unlabelled.
- Both sides' tests capture the log output and check that the test addresses and the subject do not appear.

## 8. Common erasure rules on the service side (ADR-0042, ADR-0051)

- **Silinmiş kullanıcı:** the fixed sub `00000000-0000-4000-8000-000000000000`, display name `Silinmiş kullanıcı`. The same for everyone; there is no per-person pseudonym.
  - Every actor column in a service that names the person takes this value.
  - Nullable columns take it too, because NULL can mean something else. Example: in SkyNotify `actor_sub IS NULL` means "SkyNotify itself".
  - Name columns get `Silinmiş kullanıcı`. E-mail columns become NULL, or `''` when NOT NULL.
  - An interface that asks core to resolve a name for this value shows `Silinmiş kullanıcı` instead. Core answers it too: `GET /v1/users/00000000-0000-4000-8000-000000000000` returns `status: "deleted"` and `displayName: "Silinmiş kullanıcı"`, the same answer as for any erased person ([account-lifecycle.md](account-lifecycle.md#reading-a-person)).
  - A service that still holds an erased person's own sub (it missed the Erasure command, or reads a row it keeps) gets the same answer from core for that sub; it shows `displayName` and does not rely on a `404`.
  - Core keeps its current behaviour (NULL) in its own columns.
- **Free text and rendered bodies:** a field that contains the person's address, or the full name the service holds for the person, is deleted **whole**; there is no partial masking.
  - The match is a case-insensitive substring search.
  - Single-word names are not used for the search. Also deleting the body of a namesake is an accepted over-deletion.
  - A text field that cannot be empty gets the fixed `[silindi]`.
- **Relationship rows** (list membership, collaborator, recipient row) and **transient data** (drafts, tokens, queue residue) are hard-deleted.
  - Exception: a token that expires on its own within one hour may be left to expire instead (Forms' response share links, §10).
- The records themselves, their dates and their counts stay.

## 9. CMS (inscribed)

The CMS is stock inscribed (ADR-0056) in `Auth__Mode=External`. It keeps no accounts, sessions, addresses or request logs. The one personal datum it holds is the editor's Keycloak `sub` in `UpdatedBy` of `content_blocks`, `collection_items` and `collection_definitions` (account-erasure spec §3.2). The endpoint inscribed adds follows this contract with these differences:

- **Path:** `ACCOUNT_ERASURE_CMS_URL` may end in a path prefix, for example `http://<inscribed>:5000/cms`; core appends `/internal/v1/account-erasures/{request_id}` to it.
- **Work:** one transaction replaces `UpdatedBy = subject_id` in the three tables with `00000000-0000-4000-8000-000000000000`, archived rows included, without changing `Version` or `UpdatedAt`. `emails` is accepted and not used. Content (`Data`, News `author` and `body`) and Redis drafts are left alone; the drafts expire within 7 days.
- **Idempotency:** the work is idempotent by nature, so a receipt table and an advisory lock are optional. Without a receipt, a repeat answers `200` with the counts of that run (`0`). If the first `200` is lost and core repeats the command, core's proof therefore records the repeat's counts: for the CMS, `actor_columns_replaced` in the proof is a lower bound, not an exact count.
- **Counts:** `{"actor_columns_replaced": n}`.
- **No `409 subject_not_blocked`:** inscribed has no access gate and does not read the account-access Redis. Instead core waits (below).
- **Authentication:** JwtBearer as today (`aud` ∋ `skycms`, issuer, signature, lifetime). The route also requires `azp=core-erasure` and `cms:account:erase` in `resource_access.skycms.roles`. The token's `azp` is not an inscribed client, so the route must not resolve a tenant from it; it changes rows of every client. Missing `azp` or role: `403 erasure_forbidden`.
- **Token window:** inscribed still accepts an access token issued before Keycloak disabled the person until it expires (Keycloak's 300-second default lifespan plus inscribed's 30-second clock skew). An edit made with it would write the `sub` back. So core sends `erase_cms` no earlier than six minutes after the identity was closed: the latest of the platform block and the `disable_identity` and `logout_sessions` checkpoints. Until then the step is deferred under `erase_cms_waiting` without spending an attempt, also past the deferral horizon, and comes back when the wait ends; the other services are called as usual ([account-lifecycle.md](account-lifecycle.md#service-erasure-steps)).
- **Until the endpoint ships:** core's call gets `404` and the request goes to manual intervention under `erase_cms_rejected_404`, after the six-minute wait, so the token window has closed by then. The operator runs the transaction under **Work** by hand in inscribed's database and records it with `core-backend erasure-manual-step --service cms --counts '{"actor_columns_replaced":n}'` ([account-lifecycle.md](account-lifecycle.md#service-erasure-steps)). Nothing changes in core when the endpoint ships.

## 10. Forms

Forms follows this contract in full, with these exceptions (agreed in the reviews of forms-backend#23):

- **Idempotency:** as for the CMS (§9), the work is idempotent by nature, so Forms keeps no receipt table and takes no advisory lock. The work and its counts commit in one transaction. A repeat answers `200` with the counts of that run, which are `0` once the first run has committed. If the first `200` is lost (core gave up after 15 seconds, while Forms finished within its own 90-second budget), core's proof records the repeat's zeros: for Forms, the counts in the proof are a lower bound, not an exact count.
- **Share links:** response share links live for at most one hour, so Forms does not search Redis for the ones the person created; they expire on their own (§8 exception). Response and form drafts live for up to 7 days and are still deleted, before the transaction.
- **No name search:** Forms deletes free text only for the addresses in `emails`; it does not search for the person's full name (§8 exception).
- **Guest records:** Forms does not tie a guest record to the account. A guest address is not verified, so nobody knows who typed it. Forms only removes the verified addresses core sends, wherever they appear; the rest of a guest record stays.
- **Counts:** there is no `share_links_deleted`. Core expects no fixed keys.
- **503 codes:** besides the shared contract's, Forms answers `503 subject_block_unverifiable` when it cannot read the block (its gate is off: `Retry-After: 300`; the marker cannot be read: `Retry-After: 30`) and `503 erasure_store_unavailable` when the work failed and rolled back (`Retry-After: 30`). Core treats every `503` as a transient failure (§4); the codes are for the operator only.

**Forms obligation (forms-backend#23): queued form-response reports.** The Erasure command also deletes the person's form-response reports that Forms' outbox still holds for `POST /v1/forms/{formId}/responses` ([form-response-tickets.md](form-response-tickets.md)) and counts them as `notifications_cleared`. For a guest report it only removes a verified address (above). Why: `erase_forms` (step 9) runs before `anonymize_core` (step 11), which clears core's guest data of the person's addresses ([account-lifecycle.md](account-lifecycle.md)). A report still queued after step 9 could arrive after step 11 and write the guest Ticket again, with the name and e-mail the person typed; core cannot tell it from a new answer. After step 9, no report that still arrives carries a verified address.

## 11. SkyMail

SkyMail (`skymail-backend`) follows this contract in full. The [shared mailbox policy and its December 3 addendum](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0100-skymail-gives-yk-members-a-club-address-as-an-alias-of-info-and-runs-as-its-own-product.md) explain the service-specific rules below.

- **Block check:** SkyMail reads no account-access Redis. It keeps an account access gate of its own (`account_blocks`, `ACCOUNT_ACCESS_GATE_MODE`, `enforce` by default): `core.account.erasure_started` blocks the person on its `/v1`, and so does this command once core has said it is erasing them, before anything is erased, so a token issued before the person was disabled gets no further there and core sends the command without a wait. Before it erases anything it asks core with its own service account (`POST /v1/members/resolve`, `members:read`; [club-members.md](club-members.md)): `erasing: true` (a deletion request is open) or `found: false` (core erased the person already, as in a replay after a restore) lets it go on; `found: true, erasing: false` is `409 subject_not_blocked`; core unreachable is `503 subject_block_unverifiable` (`Retry-After: 30`, `300` without its `CORE_URL`). The check uses a second identity: a stolen `core-erasure` secret alone cannot have a live person's mail state erased.
- **Work** preserves all messages in the club's archive. SkyMail first deletes the person's drafts from `info@` through Graph, outside the transaction (`202` with `Retry-After: 30` while some remain, about seven seconds per call). It performs the remaining work in one transaction with the receipt. SkyMail releases the person's club addresses and marks their Club e-mail for removal from the account. The command completes without waiting for Keycloak. It removes their view of the mail, its state, their signature, assignments and reassignments. Mail that no one else sees passes to the team as unowned. Columns naming the person as an actor receive the shared placeholder. SkyMail stores no data under the person's addresses, so core sends it `emails: []` and does not read the addresses for it; SkyMail still accepts a non-empty list (a replay after a restore) and ignores it.
- **Counts:** `addresses_released`, `addresses_cancelled`, `addresses_anonymized`, `address_periods_cleared`, `access_rows_deleted`, `messages_given_to_team`, `assignments_deleted`, `reassignments_deleted`, `signatures_deleted`, `drafts_deleted_from_mailbox`, `drafts_forgotten`, `sends_cleared`, `actor_columns_replaced`, `audit_lines_changed`.
- **503 codes:** besides the shared ones, `mailbox_unavailable` (Graph did not take a draft's deletion) and `token_keys_unavailable` (the realm's keys could not be read).
- **Ordering:** a core image with this registry entry refuses to start while the worker is on and `ACCOUNT_ERASURE_SKYMAIL_URL` is missing (§ configuration in [account-lifecycle.md](account-lifecycle.md#service-erasure-steps)). So, in each environment, before that image: SkyMail answers this route, Keycloak has `skymail:account:erase` on `skymail`, the `account-erase-skymail` scope (the role in its scope, an audience mapper for `skymail`) as an optional scope of `core-erasure` and the role on `service-account-core-erasure`, and core's environment has the URL (SkyMail's internal base URL, `http://<service>:<port>`). Without the scope Keycloak refuses the token request (`invalid_scope`): every request then waits in `erase_skymail_failed` (deferred) and goes to manual intervention after the deferral horizon.

## 12. Claim check (erasure event)

Core can ask a service with an event on RabbitMQ instead of the HTTP command ([§13](#13-erasure-event), [decision](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0106-account-erasure-reaches-services-over-rabbitmq-as-an-event-with-a-claim-check-and-core-tracks-their-replies.md)). The event `core.account.erasure_requested` carries only `request_id` and `sub`: no address goes through the broker, its queues or its dead-letter queues. A service that keeps data under the person's addresses reads them back here when the event arrives ("claim check").

`GET /v1/account-erasures/{request_id}` on core's public `/v1`, over the internal Docker network like every service-to-service call.

- **Who:** an application permission. The caller's token is a service account's (client credentials, `client_id` = `azp`) with core's client role `account-erasures:read`, and its client is the one core's registry names for the service (`ClientID` in `internal/erasure/config.go`): `skynotify-backend` (SkyNotify) and `forms` (Forms). A person's token, a service account without the role and any other client get `403 erasure_forbidden`. SkyMail and the CMS need no addresses and have no client here.
- **Live request:** the service is asked with the event (`ACCOUNT_ERASURE_TRANSPORTS`), core has published it for the request and that service, the request is not finished and the caller's own step is not checkpointed. Then `200`:

  ```json
  {"request_id": "0b6f2a3e-…", "subject_id": "3f1c9d70-…", "emails": ["ad.soyad@std.yildiz.edu.tr"]}
  ```

  `emails` has the shape of §2 (0–3 addresses, read afresh from Keycloak and core's row on every call, as the saga reads them). The service uses them for this erasure only and writes them nowhere: not to a table, a queue, a log line or a metric.
- **Not live:** `410 erasure_not_live`. The request is finished, the caller's step is already checkpointed, core has not published the event for it, or the service is back on HTTP. The service has nothing to do: it acknowledges the event and sends no reply.
- **Unknown request:** `404 erasure_not_found` (also for an id that is not a lower-case UUID). Permanent for the consumer: the event goes to its dead-letter queue.
- **Addresses unreadable now** (Keycloak unreachable, more than three addresses): `503 erasure_addresses_unavailable` with `Retry-After: 30`. Transient for the consumer.
- **Budget:** 60 calls a minute per client; past it `429 erasure_rate_limited` with `Retry-After`. Transient for the consumer.
- Errors are RFC 9457 problems with a fixed code; no body echoes a value. Core's log line carries the request id, the client and the outcome, never the subject or an address.

## 13. Erasure event

The same instruction over RabbitMQ ([decision](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0106-account-erasure-reaches-services-over-rabbitmq-as-an-event-with-a-claim-check-and-core-tracks-their-replies.md)). Core publishes one event for a deletion request, each service erases the person and says so with an event of its own, and core's saga waits for every reply. The messages are in [`asyncapi.json`](../asyncapi.json).

**Transport.** `ACCOUNT_ERASURE_TRANSPORTS` says how each registry service is asked. Unset, every service gets the HTTP command and nothing below happens. Set, it names every service exactly once, or core does not start: `skynotify=event,skymail=event,forms=http,cms=manual`.

| Transport | Core sends | The step is confirmed by |
|---|---|---|
| `http` | the command (§2) | its `200` |
| `both` | the event and the command | whichever comes first; a later reply is recorded (`reply_received_at`) and its counts compared |
| `event` | the event | the service's reply |
| `manual` | nothing | an operator (`erasure-manual-step`) |

`event` and `both` need `EVENTS_ENABLED=true` and `EVENTS_PUBLISH_ENABLED=true`, and a service with a consumer of the event (`EventSource` in the registry: SkyNotify, SkyMail, Forms). A service's URL is required only for `http` and `both`, the `core-erasure` client only while a service uses one of them.

**Order of a switch.** The service's consumer and its publisher go live first, then `both` for one test deletion, then `event`. Back is `http`: the worker sends the command for every open request whose service has not confirmed, and the service answers a repeated request from its receipt. A reply that was already on its way is still taken.

**Core → services:** `core.account.erasure_requested` on `core.events`, `data` `{"request_id", "sub"}` and nothing else. Core writes it to its outbox in the transaction that records the publishing (`account_deletion_dispatches`), once the identity is closed, core's own first steps are done and the addresses can be read. One event asks every service on `event` or `both`.

**A service** checks the envelope, checks with core that the person is being erased, blocks them, answers from its receipt when it has one, otherwise reads the addresses it needs (§12) and erases. It writes its reply to its own outbox in the transaction of the erasure. A transient failure goes through its wait queues and then its dead-letter queue; it never replies to say that it failed.

**Services → core:** `<service>.account.erasure_completed` on the service's own exchange, read from `core.erasure`; `data` `{"request_id", "completed_at", "counts"}` with the counts of §4. The id is a UUIDv5 of `<request_id>/<id of the event>` in the service's namespace, so a redelivery repeats it and a second publishing does not.

**What core takes as a confirmation.** The routing key names the service; the envelope's `source` and `type` must be that service's, and core must have published an event for that request and that service. Anything else confirms nothing and goes to `core.erasure.dlq`, except a reply of a service whose step is confirmed already: every service hears the one event, one asked over HTTP too, and its answer is acknowledged. The first confirmation of a step stays: a repeated reply changes nothing.

**No reply.** The wait spends no attempt. `ACCOUNT_ERASURE_REPLY_TIMEOUT` (`48h`) after the latest publishing the request goes to `manual_intervention` under `erase_<service>_reply_timeout`; core's own data and the identity stay until the service confirms. See [account-lifecycle.md](account-lifecycle.md#service-erasure-steps).
