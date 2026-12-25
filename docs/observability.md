# Observability: JSON log, request id, trace context, HTTP metrics

Core follows SKY LAB's shared observability contract through
[skykit-go `obs`](https://github.com/skylab-kulubu/skykit-go/tree/main/obs) (v0.5.0): the same log line, request id,
W3C Trace Context and HTTP metrics as the other Go services.

## Log

- One JSON object per line on **stdout** (before: text on stderr): `time` (RFC 3339, UTC, ms), `level`
  (`debug|info|warn|error`), `msg`, `service` (`OTEL_SERVICE_NAME`, else `core-backend`). A line written in a
  request's context also has `request_id`, `trace_id` and `span_id`.
- Core's existing lines (`log.Printf`, `*log.Logger`) go through `internal/obslog`'s bridge:
  - a JSON line with an `"event"` member keeps its members as they were, unescaped and in order, after the four
    above; `msg` is the event. `"event":"x"` still finds it. Its `"level"` (`warn`, …) becomes the line's level.
    A member named `time`, `level` (not a level), `msg` or `service` is kept as `line_<name>`.
  - any other line is `msg` as it was, at `info`; `error` when it starts with `ERROR`, `warn` with `WARN` or
    `WARNING` (readiness's "not ready" line is one).
  - `obslog.Fatal`/`Fatalf` (every start-up stop in `cmd/core-backend`) write at `error`, then exit 1.
  - `http error` (the error handler) is `error` for a 5xx, `info` otherwise.
- The handlers' and the gates' lines are written with the request's context (`obslog.Print`), so they carry its
  `request_id` and `trace_id`. Their `correlation_id` member stays (the same value as `request_id`).
- The integration events consumer and the `consumed_events` cleanup write slog records: `msg` is the event's name
  (`events_handled`, …), with the consumer span's `trace_id` and `span_id`; these lines have no `"event"` member
  any more.
- Each HTTP request ends with one access line (`msg` `http request`): `method`, `route` (the template, never the
  path or the query), `status`, `duration_ms`, `request_id`, `trace_id`; `error` for a 5xx. `/v1/health`,
  `/v1/ready` (the container's check, `?gate=skip`) and `/v1/metrics` write none.
- The one-off commands (`core-backend <command>`) still write text. Serving writes no Fiber start-up banner.

## Request id

`X-Request-Id`: a caller's value is kept only when it matches `^[A-Za-z0-9._-]{1,128}$`, else core makes a new
one (a UUID). It is on the response and in the request's context (`obs.RequestID`); the audit rows' and log
lines' `correlation_id` is this id. Fiber's `requestid` middleware is gone.

## Trace context

- A caller's `traceparent` is the parent of the request's server span. `tracestate` and `baggage` are not
  carried.
- Calls to our own services carry `traceparent` and `X-Request-Id` (`obs.Transport`): Keycloak (admin REST,
  introspection, JWKS, tokens), SkyNotify, Forms, inscribed, the erasure targets, Gotenberg, pdf-tools and
  media-frame. Calls to third parties
  (Cloudflare, Google Wallet, GitHub, map and transit sources) are not wrapped: no request id leaves for them.
  The exception: team delegation's read of the realm's Groups is shared by the requests that wait for it, so it
  carries none's `traceparent` or `X-Request-Id`; its failure is one log line of its own.
- An event written to `core_event_outbox` keeps the writer's `traceparent` in its CloudEvents body; the relay
  publishes the body as it is.
- Spans leave the process only when `OTEL_EXPORTER_OTLP_ENDPOINT` is set (OTLP/HTTP; `OTEL_TRACES_EXPORTER=none`
  turns it off again). Without it nothing connects anywhere; the ids still reach the log and the next service.
  Other standard variables: `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES`
  (`deployment.environment.name=production`), `OTEL_TRACES_SAMPLER` (default `parentbased_always_on`). None is
  required. At shutdown the last spans get up to 2 s.

## Metrics

`/v1/metrics` (internal only) adds `http_server_request_duration_seconds{method,route,status_code}`,
`http_server_active_requests`, and the Go runtime's and the process's families (`go_*`, `process_*`), beside
core's own. A request no route serves is labelled `unmatched`.

`skylab_short_link_clicks_lost_total{reason}` counts the clicks on skyl.app that no count has, because the hop does
not wait for them: `timed_out` when writing one took longer than a second (`shorturl.HitBudget`: many people on one
link at once, or a lock), `not_written` for any other failure. The person got to the target. It says nothing of the
link or the person, and no log line goes with it. A steady rise of `timed_out` means that a link's row is too busy or
held too long.
