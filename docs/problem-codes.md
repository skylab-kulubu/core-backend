# Problem codes

Core answers every error as an RFC 9457 problem (`application/problem+json`:
`type`, `title`, `status`, `detail`, `instance`). The extension member
`code` says why, in a word a client can switch on; the title is for people
and may change. A client reads `code` first and falls back on the status only
when there is none. Extension members next to `code` (`param`, `fields`,
`max`, `registrationUrl`, …) say what to fix.

Existing codes and statuses do not change; a new code goes on an answer that
had none. That is still a change for a client that gives a codeless answer a
meaning of its own (a bare `409` read as "already in", a title read instead
of a code): such clients are updated first, then the code ships. The
panel's door (core-frontend#187) reads `already_checked_in` and
`ambiguous_match`; sky-app reads a bare `409` from Apply as "already
registered", so that answer stays codeless. Codes of other areas are listed
in their own documents (for example docs/certificate-template-errors.md,
docs/attendee-import.md, docs/event-capacity.md). This document grows area by
area.

## Any route

The general error handler and the server itself answer with these, on any
path.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `request_malformed` | | the server could not read the request at all |
| 404 | `route_not_found` | | no route has this path |
| 405 | `method_not_allowed` | | the path has a route, for another method |
| 409 | `user_conflict` | | the person's record could not be written: a value that must be unique is another person's, or too many people registered at once |
| 413 | `body_too_large` | `max`: bytes | the body is larger than the route, or the server, takes |
| 429 | `rate_limited` | `retryAfterSeconds` where the budget is a route's own | too many requests |
| 431 | `headers_too_large` | | the headers are larger than 16 KB |
| 500 | `internal_error` | `correlationId` | core failed |

An answer whose reason has no code of its own carries the code of its
status, which says no more than the status does:

| Status | `code` |
|---|---|
| 400 | `bad_request` |
| 401 | `token_missing` when the request has no `Authorization` header, `unauthorized` when it has one |
| 403 | `forbidden` |
| 404 | `not_found` |
| 500 | `internal_error` |
| 503 | `service_unavailable` |

A client that falls back on the status does the same for these.

**`correlationId`.** Every 5xx carries it: the request's `X-Request-Id`,
which is the `request_id` of that request's log lines
(docs/observability.md). A 5xx never answers with the error's own text; a
person who reports the `correlationId` gives enough to find it.

**Answers without a code.** A `409` whose reason has no code stays without
one, because released clients read a bare `409` as "already there". So do the
other statuses not named above, and the routes that hide themselves with an
empty 404 (docs/guest-apply.md).

## The caller

The gates before a route. A client renews the session on `token_missing` and
`token_invalid`; `account_blocked` and `token_subject_unknown` do not go away
with a new token.

| Status | `code` | `WWW-Authenticate` | Meaning |
|---|---|---|---|
| 401 | `token_missing` | | no bearer token |
| 401 | `token_invalid` | | the token did not verify: expired, malformed, or issued for someone else |
| 401 | `account_blocked` | `Bearer error="invalid_token"`, or none when the block is seen while core opens the person's record | the account is blocked or being deleted |
| 401 | `token_subject_unknown` | `Bearer error="invalid_token"` | Keycloak does not know the token's person |
| 503 | `account_check_unavailable` | | whether the account is blocked could not be read (`Retry-After`) |
| 503 | `groups_unavailable` | | the person's Groups could not be read (`Retry-After`) |

## Own profile

`/v1/users/me` and its picture.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `profile_invalid` | `field`: `firstName` or `lastName` | the profile was sent without it |
| 400 | `file_required` | | no file in the form's `image` or `file` field |
| 400 | `file_unreadable` | | the file could not be read |
| 400 | `media_invalid` | | the picture was refused without a more exact reason |
| 401 | `account_blocked` | | as above |

## Accounts, Groups and assignments

`/v1/users`, `/v1/groups`, `/v1/apps` and `/v1/team-audit-records`, with
`invalid_id`, `invalid_body` and `invalid_query` (below).

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `field_required` | `field` | the body leaves the field out, or empty |
| 400 | `display_name_too_long` | `field`, `max` | `displayNameTr` or `displayNameEn` is too long |
| 400 | `not_a_team` | | the Group is not a Team, and only a Team takes this |
| 400 | `parent_id_invalid` | | a move's `parentRef` is not a Group id |
| 400 | `leader_kind_invalid` | | `kind` is not one of the two kinds of Leader |
| 400 | `parent_is_leader_group` | | nothing is created under a Leader group |
| 400 | `team_settings_empty` | | the settings change sets nothing |
| 400 | `team_setting_invalid` | `field` | the setting has no such value |
| 400 | `problem_report_access_not_owned` | | the Team owns no product, so it has no problem report access to set |
| 400 | `query_too_short` | `min` | a people search needs more characters |
| 400 | `app_role_unknown` | | the assignment list's `role` is not a role of the app |
| 400 | `target_type_invalid` | | `type` is not `group` or `user` |
| 400 | `target_id_invalid` | | the target's `id` is not a UUID |
| 400 | `role_unknown` | | the client has no such role |
| 400 | `email_kind_invalid` | | the address `kind` is not one the account has |
| 400 | `identity_conflict` | | Keycloak refused the write: the value (an e-mail, a username, a Group name) is in use |
| 400 | `identity_invalid` | | refused without a more exact reason |
| 409 | `user_conflict`, `account_blocked` | | as above |
| 503 | `account_erasure_disabled` | `correlationId` | deleting accounts is off on this server |
| 503 | `account_access_unavailable` | `correlationId` | the account's access could not be closed |

## The request's shape

Any route, before a service reads the request.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `invalid_id` | `param`: the path segment (`eventId`, `sessionId`, `id`, …) | a path segment that must be an id is not a UUID |
| 400 | `invalid_body` | | the body is not the route's JSON |
| 400 | `invalid_query` | `param`: the query parameter (`status`, `include`, `use`, `notify`, `kind`, …) | a query parameter has a value the route does not take |

The Tickets and door, account and Group routes use these codes. Event edits (`PUT` and `PATCH`
on `/v1/events/{id}`), cancellation and its reversal (`POST` on the same
path with `/cancel` or `/uncancel`) use `invalid_id` with `param: "id"`
and `invalid_body`. Both POST routes still accept an omitted body. The other
Event routes answer the same way: reading, archiving, restoring, publishing
and unpublishing, organizers, image and video lists, a video's poster
(`param` `id` or `mediaId`; a missing or zero `posterId` is `field_required`
with `field`), the Ticket image, the form mapping and the respondents. Event
lists name `lifecycle` or `drafts`, and `/v1/events/places` names `limit`,
in `invalid_query`.

When the request is well formed but the service refuses it without a more
precise reason, the code names the record: `event_invalid`,
`ticket_request_invalid` or `certificate_invalid` (400).

## Event creation and copying

`POST /v1/events` and `POST /v1/events/{id}/copy` return `invalid_body`
when the request cannot be decoded. Copying also uses `invalid_id` with
`param` set to `id` for a malformed source path.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `field_required` | On creation, `field` names the missing or empty `name` or `location`. |
| 400 | `event_status_invalid` | A new Event can be `draft` or `published`. An empty or omitted status defaults to `published`. |
| 400 | `feedback_mode_invalid` | Creation accepts the feedback modes below. An empty mode defaults to `event`. |
| 400 | `entry_mode_invalid` | Creation accepts the entry modes below. |
| 400 | `event_dates_invalid` | `endDate` is before `startDate`. |
| 400 | `copy_fields_required` | A copy needs a nonzero `id`, a nonblank `name` and a `startDate`. |
| 400 | `door_staff_invalid` | On creation, `userId` names a door staff with no active account; `reason` is `inactive_person` ([door-staff.md](door-staff.md)). |

## Event edits and cancellation

The service checks visibility and edit rights before validating the fields
of a parsed request. An omitted field keeps its previous value. An invalid
edit leaves the Event unchanged. The response names the field or limit
without repeating the submitted value.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `field_required` | `field` | `name`, `location` or `ownerTeam` was null, empty or only whitespace |
| 400 | `field_not_nullable` | `field` | a field listed below was explicitly set to null |
| 400 | `feedback_mode_invalid` | | `feedbackMode` must be `event`, `per_session` or `event_with_sessions` |
| 400 | `entry_mode_invalid` | | `entryMode` must be `per_session`, `venue` or null (automatic) |
| 400 | `event_dates_invalid` | | the edit changes a date and `endDate` would be before `startDate` |
| 409 | `event_changed` | | other edits kept changing the Event while this one was being checked; nothing was written: read the Event again and send the edit again ([event-updates.md](event-updates.md#two-edits-at-once)) |
| 400 | `cancel_reason_too_long` | `max`: 500 | `reason` on cancellation or `cancelReason` on edit exceeds 500 Unicode code points after trimming surrounding whitespace |
| 400 | `door_staff_invalid` | `userId`, `reason`: `inactive_person` | a person new to `doorStaffIds` has no active account ([door-staff.md](door-staff.md)) |

The fields that reject null with `field_not_nullable` are `ranked`,
`registrationClosed`, `feedbackMode`, `feedbackAutoSend`,
`attendanceAutoFinalize`, `waitlistEnabled`, `attendanceWelcomeMail`,
`attendanceRecordedMail`, `attendanceSummaryMail`, `notifyTicketHolders` and
`formResponsesAutoTicket`.

Creating or updating a Session with `feedbackAutoSend` set to null also
returns `field_not_nullable` with `field` set to `feedbackAutoSend`.
`POST /v1/sessions` returns `invalid_body` when the body cannot be decoded.
`PUT /v1/sessions/{id}` does the same and uses `invalid_id` with `param`
set to `id` for a malformed path.
When creating an Event, a null or omitted `feedbackAutoSend` defaults to true.

## Event certificate rules and Session marks

`GET` and `PUT /v1/events/{id}/certificate-rule` use `invalid_id` with
`param` set to `id`. A malformed PUT body returns `invalid_body`. The
following 400 responses include a fixed `reason`. Rule validation also
applies when creating or editing an Event. The flags apply both to the
rule's Session list and to individual Session writes.

| `code` | `reason` | Meaning |
|---|---|---|
| `certificate_rule_invalid` | `unknown_rule` | The rule must be `none`, `once` or `count`. A blank rule on the Event itself still defaults to `none`. |
| `certificate_rule_invalid` | `min_count_too_low` | The `count` threshold, when set, must be at least 1. |
| `certificate_rule_invalid` | `ratio_read_only` | Only an Event edit may keep an existing `ratio` rule unchanged. |
| `certificate_rule_invalid` | `ratio_out_of_range` | A retained ratio must be greater than 0 and at most 1. |
| `certificate_flags_invalid` | `missing_flag` | The rule needs both `counted` and `required` for each listed Session. On a Session write, `certificateCounted` and `certificateRequired` may be omitted but cannot be null. |
| `certificate_flags_invalid` | `required_not_counted` | A required Session must be counted. |
| `session_list_invalid` | `id_required` | A listed Session needs a nonzero UUID. |
| `session_list_invalid` | `duplicate_id` | Each Session may appear only once. |
| `session_list_invalid` | `invalid_session` | The list must contain only current Sessions of this Event on current days. The response omits their identities and ownership. |

## Event mail list

`POST /v1/events/{eventId}/mail-list` with no body synchronizes the full
Event list. A request with a body creates a separate list for the selected
Tickets ([event-mail-list.md](event-mail-list.md)). The existing titles and
HTTP statuses stay the same.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `invalid_id` | `param` is `eventId`. The path value is not a UUID. |
| 400 | `invalid_body` | The body must contain a `ticketIds` array with 1 to 1000 UUIDs. |
| 422 | `no_mail_recipients` | None of the selected Tickets yields a recipient. |
| 502 | `mail_upstream_refused` | SkyNotify returned an unexpected HTTP status. |
| 503 | `mail_unavailable` | SkyNotify or storage for selected lists is unavailable. |

The 502 detail gives only SkyNotify's HTTP status. The list client has no
verified application code to supply as `upstreamCode`. The response omits
that field, the remote path and the remote body. A permission refusal by
SkyNotify still returns 403.

## Certificate issue and attendance finalization

`POST /v1/events/{eventId}/certificates/issue` checks the request shape
before looking up the Ticket. Only an authorized issuer can reach the
Ticket check.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `invalid_id` | The path value is not a UUID. The response includes `param: "eventId"`. |
| 400 | `invalid_body` | The body cannot be decoded, including a malformed `ticketId` UUID. |
| 400 | `ticket_id_required` | The decoded request has no `ticketId`, a null value or the all-zero UUID. |
| 400 | `ticket_invalid` | This Ticket cannot be used for the request. The response includes no Ticket, Event or owner details. |

The existing `justification_required` and `justification_too_long` codes
still apply. A missing Ticket still returns 404. A Ticket with an active
certificate still returns 409 without a code. A draft or cancelled Event
keeps its own 409 code.

Once finalization is open under `/v1/events/{eventId}/certificates`,
`POST /finalize` and its older name `POST /recompute` return 400
`attendance_rule_required` when the attendance rule is `none`.

## Certificate request parameters and mail retries

These routes check authentication before parsing a path ID. A malformed
path ID takes precedence over a malformed body.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `invalid_id` | `param` is `eventId` on the Event's certificate routes, including `/finalize`, `/recompute`, `/certificate-batches` and `/certificate-template`. |
| 400 | `invalid_id` | `param` is `id` on routes for an individual batch, template, asset or font. |
| 400 | `invalid_query` | On `GET /v1/certificate-templates`, a nonempty `eventId` must be a UUID. The response includes `param` set to `eventId`. |
| 400 | `invalid_query` | On `GET /v1/certificate-fonts` and `GET /v1/certificate-assets/{id}/text`, a nonempty `template` must be a UUID. The response includes `param` set to `template`. |
| 413 | `body_too_large` | The body of `POST /v1/certificate-assets/{id}/text-conversion` is over 256 KiB; `max` is the limit in bytes. |
| 400 | `invalid_body` | The JSON for template creation, editing, preview, a font, a text conversion or an Event mail retry cannot be decoded. A preview still accepts an omitted sample. |
| 400 | `invalid_query` | On `GET /v1/certificate-assets/{id}/preview`, `max` must be a number from 16 to 4000. The response includes `param` set to `max`. |
| 400 | `resend_scope_invalid` | On `POST /v1/events/{eventId}/certificates/mail/resend`, `scope` must be `failed` or `all`. |
| 400 | `request_key_too_long` | On `POST /v1/certificates/{serial}/mail/resend`, the `Idempotency-Key` is longer than 128 characters. |
| 429 | `certificate_resend_rate_limited` | On `POST /v1/certificates/{serial}/mail/resend`, the certificate was sent again three times in the last hour or six in the last 24 hours. `Retry-After` is the seconds until one may go; `detail` says which. |

An unavailable mail queue still returns 503 `certificate_mail_unavailable`
before the service checks the scope. Repeating an `all` request within
the cooldown still returns 429 `resend_too_soon`.

## Certificate template selection

`POST /v1/events/{eventId}/certificate-template` and
`PUT /v1/certificate-template-bindings` use `invalid_body` for an
undecodable body. The last two scope checks also apply to
`DELETE /v1/certificate-template-bindings/{scope}/{scopeKey}`.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `template_from_invalid` | The starting template's `from` must be empty, `blank`, `current` or a UUID. |
| 400 | `template_id_required` | The binding needs a nonzero `templateId`. |
| 400 | `template_binding_invalid` | The chosen template cannot be bound here. The response omits the template's owner. |
| 400 | `template_award_title_missing` | A template bound to an Award or a Competition needs an `awardTitle` layer ([award-certificates.md](award-certificates.md#the-template)). |
| 400 | `binding_scope_invalid` | The scope must be `event`, `ownerTeam`, `competition` or `award`. PUT also accepts `club`. |
| 400 | `binding_scope_key_invalid` | An Event, a Competition and an Award need a UUID key and an Owner team needs a nonblank key. |

Existing `owner_team_invalid`, `template_event_scoped` and
`template_event_exists` responses keep their meanings. An unavailable
source template selected by UUID still returns 404.

## Competitors

The Competitor routes use `invalid_id` with `param` set to `id`, `eventId`,
`userId` or `seasonId`. An invalid `lifecycle` on `GET /v1/competitors`
returns `invalid_query` with that parameter name. An update returns
`invalid_body` when the body cannot be decoded and keeps `userId` and
`eventId` when omitted.

| Status | `code` | Meaning |
|---|---|---|
| 410 | `competitors_closed` | `POST /v1/competitors`, for any signed-in caller and any body: no old record is added any more. A person enters one of the Event's Competitions with `POST /v1/competitions/{id}/entrants`. |
| 409 | `competitor_exists` | The person already has an entry in the target Event, including a withdrawn entry. |
| 409 | `account_not_active` | Update or reinstatement was refused because no active account has the entry's `userId`: it never existed, its deletion is pending, or it was deleted. An update of a pending deletion's entry is refused even when only the score changes. |
| 409 | `event_archived` | The Event must be restored before reinstating a Competitor. |

Reinstating an entry without a user link still returns 409 without a
code. The response makes no claim about account state. The existing
`own_competitor` (403), `event_not_published` and `event_cancelled` codes
keep their meanings and status codes.

## Competitions

The Competition routes use `invalid_id` with `param` set to `eventId`,
`id`, `entrantId`, `entryId`, `adjustmentId`, `advancementId`, `awardId`, `stageId`, `itemId`, `importId` or `version`. An invalid `lifecycle` on
`GET /v1/events/{eventId}/competitions` and an invalid `checkedIn` on
`GET /v1/competitions/{id}/entrant-candidates` return `invalid_query` with
that parameter name, as does an invalid `withEmail` on
`GET /v1/competitions/{id}/leaderboard.csv` and an invalid `stageId` there and
on `GET /v1/competitions/{id}/leaderboard`. The routes that read a body return `invalid_body`
when it cannot be decoded. A `stageId` that is not a Stage of the Competition
is `unknown_stage` (400). `401` is `unauthorized`, `403` is `forbidden`
(or `own_entrant`) and `404` is `not_found`. The Series routes do the same;
`GET /v1/series/{id}/leaderboard` returns `invalid_query` with `season` for
one that is not a UUID or comes with a `period`.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `competition_invalid` | `reason`: one of the values below; `index` of a refused period in the list sent; `fields`: the refused settings of a Stage or an Item, by their path (`config.preset`) | An input the organizer can correct. `detail` is a fixed Turkish sentence for `reason`; it never repeats the input. |
| 409 | `competition_conflict` | | Another write got there first: the score row is already revoked (or, to restore one, is not), or the database refused a write that collided with a parallel one. On a copy: its `id` is another Competition's. Reload the Competition and check the latest change. |
| 409 | `event_cancelled` | | The Event a Competition is created in, copied into or, archived and not cancelled itself, restored in is cancelled. |
| 409 | `entrant_status` | | The Entrant's status does not allow the change: withdraw needs `active`, disqualify `active` or `withdrawn`, reinstate one of the two that are out, a penalty, bonus or tiebreak `active`. Reload the Entrants. |
| 409 | `entrant_ticket_inactive` | | The Entrant's Ticket was cancelled while it was out; it cannot be reinstated. |
| 409 | `entrant_mode` | | The Competition's `entrantMode` does not take a person, or a team. |
| 409 | `entrants_exist` | | `entrantMode` does not change once the Competition has an Entrant, one that is out included. |
| 409 | `team_name_taken` | | Another team of the Competition has the name, case aside, `İ`, `I`, `ı` and `i` being the same. |
| 400 | `team_import_refused` | `errors`: `[{line, code}]` | A list of teams with rows that cannot be written; nothing is ([competitions.md](competitions.md) "Teams from a list"). `import_empty` and `import_unreadable` (400), `import_too_large` and `import_too_many_rows` (413) are the attendee import's. |
| 409 | `submissions_not_taken` | | The Stage takes no submissions ([competition-submissions.md](competition-submissions.md)). This and the next four are `submitRefusal` in the Entrant's own view too, as is `competition_status`: the Competition is neither open nor running. |
| 409 | `submission_not_open` | | The Stage takes submissions, but not yet. |
| 409 | `submission_closed` | | The Stage's close has passed, by core's clock. |
| 409 | `submission_disqualified` | | The Entrant's last submission was disqualified; it sends no other. |
| 409 | `submission_limit` | | The Entrant sent 20 versions for the Stage, the most their own people may. An organizer still sends one for them. |
| 422 | `file_invalid` | | A file handed in is neither in the Entrant's versions for the Stage nor one the caller uploaded as `competition_submission` (for a prediction or an answer key: `competition_prediction`, `competition_answer_key`), expired, or is in use elsewhere. The answer does not say which. |
| 404 | `submission_not_found` | | The submission an organizer decides on or empties is not the Stage's. |
| 409 | `predictions_not_taken` | | Files of predictions do not score the Stage, or it has no answer key for its metric ([competition-predictions.md](competition-predictions.md)). This and the next three are `submitRefusal` in the Entrant's own view too. |
| 409 | `predictions_not_open` | | The Stage has not started, by core's clock. |
| 409 | `predictions_closed` | | The Stage has ended, by core's clock. |
| 409 | `prediction_daily_limit` | | The Entrant sent its files of the day, or 20 that could not be scored. |
| 409 | `predictions_exist` | | The Stage has a prediction that is queued or scored: its answer key, strategy, metric and `publicFraction` stay. |
| 404 | `prediction_not_found` | | One of the predictions to choose is not the Entrant's in the Stage, or failed. |
| 422 | `metric_key_invalid` | `reason`, `line?` | The file cannot be an answer key: `unreadable` (no CSV of UTF-8 text with two columns), `columns`, `row_count`, `row_twice` or `value`, on that line. |
| 409 | `submission_changed` | `lastVersion`, `lastStatus?` | The submission is not the Entrant's last any more, its content is gone (a disqualified one may still go back to `pending`), its status is not `basedOnStatus`, or the last version is not `basedOnVersion`. The fields are the last version's now: 0 and no status when there is none. Reload it. To its judge also, without `lastVersion` and `lastStatus`: an organizer took it out, or its Entrant is out. |
| 409 | `flags_not_taken` | | No flags score the Stage ([competition-flags.md](competition-flags.md)). This and the next two are `tryRefusal` in the Entrant's own view too, as is `competition_status`. |
| 409 | `flags_not_open` | | The Stage has not started, by core's clock. |
| 409 | `flags_closed` | | The Stage has ended, by core's clock. |
| 409 | `task_not_ready` | | The task has no flag, or one of another key: an organizer sets its flags again. |
| 409 | `already_solved` | | The Entrant solved the task: it takes no flag, and opens no hint, any more. |
| 409 | `flag_attempt_limit` | | The Entrant tried as many wrong flags as the task takes (`maxAttempts`). |
| 429 | `flag_rate_limited` | `retryAfterSeconds` | The Entrant tried `wrongPerMinute` wrong flags in the Stage within a minute, or one person asked more than 100 times in one, counted per server instance. The flag was not compared. The `Retry-After` header gives the same wait. |
| 409 | `hint_cost_not_covered` | | The hint costs more than the Entrant's score. |
| 404 | `hint_not_found` | | The task has no hint with that id. |
| 409 | `hint_opened` | | A hint an Entrant opened is changed or left out. |
| 403 | `competes_here` | | An organizer decides nothing about the submissions of a Competition they are an Entrant of, nor leaves a judge's scores out; and until the first result is published they get no table, file, preview, advancement by rank or score or tiebreak made of what judges gave, nor the table of an earlier moment when they did. Another organizer does it. |
| 400 | `import_refused` | `refused`: `[{code, source, item?, line, rows}]` | A file of external results with rows that cannot be written; nothing is ([competitions.md](competitions.md) "Importing results" says when each `code` is given, `verdict_changed` and `revoked_before` among them). Send `skipRefused=true` to leave them out. |
| 400 | `file_required`, `file_unreadable` | | The import has no `file`, or it broke off. `import_empty` and `import_unreadable` (400) are the attendee import's; a file with a NUL byte (UTF-16) is `import_unreadable` too. |
| 400 | `missing_field` | | The import has no `basedOn`. Ask for the preview first. |
| 413 | `import_too_large`, `import_too_many_rows`, `import_too_many_columns` | `maxBytes`, `maxRows`, `maxColumns` | The file of an import is over 5 MiB (its `mapping` over 256 KiB) or 10 000 results, or a row of a CSV one has more than 100 cells. |
| 409 | `import_changed` | | The import would write something other than its preview (`basedOn`). Nothing is written; show the new preview and ask again. |
| 409 | `nothing_to_import` | | The ledger already has every result of the file that can be written. |
| 404 | `import_not_found` | | The Competition has no such import. |
| 409 | `import_reverted` | | The import is taken back already. |
| 409 | `not_tied` | | A tiebreak for an Entrant that shares its rank with nobody. Reload the leaderboard. |
| 409 | `tie_changed` | `aheadOf`: the Entrant ids tied with it now | A tiebreak whose `aheadOf` is not who is tied now. Nothing is written; show the new list and ask again. |
| 409 | `result_changed` | | The result is not the one the caller previewed (`basedOn`): a score, an adjustment, an Entrant's status, an Award or the published version changed. Nothing is written; show the new preview and ask again. |
| 409 | `slug_taken` | | Another Competition, or another Series, has the `slug`. |
| 409 | `series_owner_mismatch` | | The Event is not of the Series' Owner team nor of one of its Sub-teams. |
| 409 | `series_changed` | | The Series changed after the `basedOn` of a list of periods. Nothing is written; reload the Series. |
| 404 | `series_not_found` | | The Series named in the body does not exist or is archived. |
| 409 | `stage_changed` | | The Stage or one of its questions changed after the `configVersion` or the `basedOn` of an edit. Nothing is written; reload the Competition and its questions. |
| 404 | `stage_not_found` | | The Competition has no Stage with that id, or it is archived. |
| 409 | `stage_overlap` | | A Stage would start before the one ahead of it ends. |
| 409 | `first_stage` | | The first Stage is not archived. |
| 409 | `stage_advanced` | | The Stage has an advancement that is not taken back: a second one, archiving the Stage, or taking back the advancement to it is refused. Take that one back first. |
| 409 | `stage_has_weight` | | The Stage counts in a weighted sum of more than two Stages, so it is not archived. Give it the weight 0 first. |
| 409 | `no_next_stage` | | An advancement from the last Stage. Add a Stage first. |
| 409 | `nobody_advances` | | Nobody in the Stage meets the rule. |
| 409 | `advance_changed` | `entrantIds`: who meets the rule now | An advancement whose `entrantIds` is not who meets the rule now. Nothing is written; show the new list and ask again. |
| 404 | `item_not_found` | | The Stage has no question with that id, or it is archived and the request changes something else of it. |
| 404 | `period_not_found` | | The Series has no period with that `slug`. |
| 404 | `award_not_found` | | The Competition has no such Award, or it is archived and the write needs a live one. |
| 409 | `award_published` | | The Award is in a published result, so it is not deleted. Archive it. |
| 400 | `owner_team_invalid` | `reason` | A new Series' `ownerTeam` is no Team, as on an Event. |
| 409 | `slug_fixed` | | The `slug` no longer changes: a result is published. |
| 409 | `nothing_to_publish` | | The places, scores, awards and names are the last published version's (an erased or hidden name is no difference), or there is no scored Entrant for a first one. |
| 409 | `last_stage_empty` | | A publication while nobody advanced to the last of several Stages. Advance Entrants to it or archive it. |
| 409 | `idempotency_conflict` | | The person already used this `Idempotency-Key` for another adjustment, or on the bulk score write, a verdict or an import for something else, of the Competition. |
| 409 | `staff_assigned` | | The person already is the Competition's staff. |
| 409 | `staff_expired` | | The Event ended more than 30 days ago, so staff of its Competitions have no right any more and nobody is assigned. Correct the Event's date if it is wrong. |
| 404 | `staff_not_found` | | The person is not the Competition's staff now. |
| 429 | `staff_search_rate_limited` | `retryAfterSeconds` | More than 30 searches for a person to assign in a minute, counted per server instance. The `Retry-After` header gives the same wait. |
| 409 | `judge_assigned` | | The person already judges the Competition ([competition-judging.md](competition-judging.md)); or a judge's scores are to be left out who was not taken off; or a judge opens or joins a team of it. |
| 404 | `judge_not_found` | | The judge is not the Competition's, or was taken off. |
| 409 | `judging_ended` | | The Event ended more than 30 days ago: nobody is assigned to judge its Competitions, and no judge scores any more. Correct the Event's date if it is wrong. |
| 409 | `result_published` | | A judge's score or recusal, or their scores left out or taken back in, once a result of the Competition is published. |
| 403 | `judges_here` | | An organizer who judges a Stage asks for its table or file, the preview of a result it is part of, an advancement from it by rank or score, or a tiebreak in it, with a submission left to score. They score it, recuse themselves from it, or leave the judges. |
| 409 | `pick_taken` | | The judge gave that place to another submission of the Stage. They take that one back first (`pick: null`). One that is not in their queue any more had its content removed and keeps the place: they give another. |
| 404 | `invite_not_found` | | The code opens no team of the Competition ([competition-team-signup.md](competition-team-signup.md#the-code)). The answer does not say whether it is wrong, ended, was taken back or is another's. |
| 409 | `team_limit` | | The person opened five teams in the Competition, the most one may. |
| 409 | `team_full` | | The team has as many members as the Competition's `teamMax`, or 100. An organizer still adds one. |
| 409 | `team_scored` | | The team has something in the ledger; nobody joins it with a code. An organizer puts them in. |
| 409 | `not_in_team` | | The caller is in no team of the Competition. |
| 409 | `team_by_organizer` | | An organizer made the team; its members do not leave it on their own. |
| 403 | `not_team_captain` | | Only the team's captain gives its code and takes it back. |
| 403 | `own_entrant` | | Whoever may change the Competition, or read it as its organizers do, does not leave their team in it on their own. |
| 429 | `team_signup_rate_limited` | `retryAfterSeconds` | More than 10 requests of one person in a minute. The `Retry-After` header gives the same wait in seconds. |
| 503 | `directory_unavailable` | | Core could not read who is a Member, on the staff and judge search and an assignment of staff; or what a person may do, on opening, joining and leaving a team. Nothing was written. With `Retry-After`. |
| 400 | `request_key_too_long` | | The `Idempotency-Key` is longer than 128 characters. |

`POST /v1/competitions/{id}/scores/bulk` adds `errors` to a refusal of its
items: `[{index, code, current?}]`, every refused item with its own code
(`own_entrant`, `missing_field`, `invalid_points`, `duplicate_entrant`,
`unknown_entrant`, `entrant_not_in_stage`, `reason_required`,
`score_changed`). The answer's `code`
is one of them ([competitions.md](competitions.md) "Writing several scores").
`duplicate_entrant` (400) is this route's and an advancement by hand's: an
Entrant is named twice.

| `reason` | Routes | Meaning |
|---|---|---|
| `name_required` | create, copy, `PATCH`, add a Stage, Stage | The name is empty after trimming. |
| `name_too_long` | create, copy, `PATCH`, add a Stage, Stage | The name is longer than 200 characters. |
| `description_too_long` | create, `PATCH` | The description is longer than 5000 characters. |
| `team_size_invalid` | create, `PATCH` | `teamMin` or `teamMax` is not 1–100, or the least is above the most. |
| `entrant_mode_invalid` | create, `PATCH` | `entrantMode` is not a known mode. |
| `reason_too_long` | cancel, score write (single and bulk), adjustment, revoke, revert an import, restore, Entrant status, publication, name hiding, edit a team, Stage, question, archive a Stage, advancement, composite, leave a judge's scores out | The reason is longer than 1000 characters. |
| `entrant_kind_invalid` | add Entrants | `kind` is not `individual` or `team`, or `teamName` comes without `kind: team`. |
| `team_name_required` | add a team, edit a team | The team's name is empty after trimming. |
| `team_name_too_long` | add a team, edit a team | The team's name is longer than 100 characters. |
| `team_name_invalid` | add a team, edit a team | The team's name has a control character. |
| `import_columns_missing` | import teams | The list's first row does not name a team column and a `ticketId` or e-mail one. |
| `import_format_unknown` | import results | `format` is not `csv`, `ctfd` or `codeforces_gym`. |
| `import_format_stage` | import results | The format has totals and the Stage is scored by questions, or the other way round. |
| `import_result_columns_missing` | import results | The first row lacks a column the format needs. |
| `import_columns_ambiguous` | import results | The first row names two columns for one thing core reads, such as `puan` and `score`. |
| `import_mapping_invalid` | import results | `mapping` cannot be read, or has an account twice or with nobody, or two columns for one thing. |
| `import_mapping_required` | import results | A Codeforces file without a `mapping`. |
| `team_empty` | edit a team, reinstate | Nobody would be left in a team that is not withdrawn, or a team to reinstate has no member. |
| `entrant_not_team` | edit a team | The Entrant is a person. |
| `ticket_not_member` | edit a team | A Ticket to take out is not in the team. |
| `ticket_list_empty` | add Entrants | `ticketIds` is empty. |
| `too_many_tickets` | add Entrants, edit a team | More than 500 Tickets. |
| `ticket_id_required` | add Entrants, edit a team | A Ticket id is the zero UUID. |
| `duplicate_ticket` | add Entrants, edit a team | The same Ticket is listed twice. |
| `ticket_invalid` | add Entrants, edit a team | A Ticket is not an active Ticket of the Competition's Event, or its account is deleted (or being deleted), or its guest's name was erased. |
| `stage_not_manual` | score write (single and bulk), restore | The stage does not take manual scores, or the row is not one. |
| `adjustment_kind_invalid` | adjustment | `kind` is not `penalty`, `bonus` or `tiebreak`. |
| `adjustment_points_invalid` | adjustment | A penalty or bonus without `points`, or with one that is not above zero. |
| `tiebreak_points` | adjustment | A tiebreak with `points`. |
| `ahead_of_not_tiebreak` | adjustment | A penalty or bonus with `aheadOf`. |
| `score_list_empty` | bulk score write | `items` is empty. |
| `too_many_scores` | bulk score write | `items` has more than 500 scores. |
| `strategy_unknown` | Stage | `strategy` is not a known way to score, or is `rubric` while judging is off, `metric` while files of predictions are, or `ctf` while flags are. |
| `stage_config_invalid` | Stage | The strategy does not take the setting; `fields` names what is wrong. |
| `stage_dates_invalid` | Stage | `endsAt` is not after `startsAt`. |
| `stage_start_required` | Stage, verdict, restore | The setting counts from the Stage's start (`icpc`, `atcoder`, `decay`) and there is no `startsAt`. |
| `stage_dates_exclude_verdicts` | Stage | A live verdict is outside the new dates. |
| `stage_visibility_unknown` | Stage | `visibility` is not `hidden`, `live`, `frozen` or `participants`. |
| `stage_visibility_judged` | Stage | The judges score the Stage, so its `visibility` is `hidden`. |
| `stage_freeze_required` | Stage | `visibility` is `frozen` and there is no `freezeAt`. |
| `stage_freeze_invalid` | Stage | `freezeAt` is outside the Stage's dates, or the table does not freeze. |
| `too_many_stages` | add a Stage | The Competition has ten Stages. |
| `entrant_not_in_stage` | score write, verdict, adjustment, restore, advancement by hand | The Entrant did not advance to the Stage. In a bulk score write and an import it is the item's or the row's own `code`. |
| `advance_rule_invalid` | advancement | `rule` is not `top_n`, `threshold` or `manual`. |
| `advance_n_invalid` | advancement | `top_n` without an `n` of 1–10000, or `n` with another rule. |
| `advance_threshold_invalid` | advancement | `threshold` without a score, or a score with another rule. |
| `advance_entrants_required` | advancement | `manual` without `entrantIds`. |
| `composite_kind_invalid` | composite | `kind` is not `last_stage`, `weighted_sum` or `rank_points`. |
| `composite_needs_stages` | composite | Another kind than `last_stage` for a Competition with one Stage. |
| `normalization_invalid` | composite | `weighted_sum` without `none`, `max` or `minmax`, or a normalization with another kind. |
| `normalization_required` | composite, add a Stage, Stage | `weighted_sum` would add up the points of Stages with different strategies, or different presets or normalizations of one, as they are; or a Stage is scored by an error (`rmse`, `mae`) or by the judges' `zscore` and the normalization is not `minmax`. |
| `stage_weights_invalid` | composite | The weights are not one for each Stage, 0–100, with a sum of 100, or they come with another kind. |
| `rank_points_invalid` | composite | `rank_points` without 1–100 points, none below 0, or points with another kind. |
| `stage_takes_no_items` | questions, verdict | The Stage's strategy has no questions. |
| `item_key_invalid` | questions | `key` is not 1–32 letters (a–z), digits, `-` and `_`, or starts with one of the two. |
| `item_key_taken` | questions | Another live question of the Stage has the `key`. |
| `item_name_invalid` | questions | `name` is longer than 200 characters or has a NUL character. |
| `item_config_invalid` | questions, Stage | The strategy does not take the question's setting; `fields` names what is wrong. |
| `flag_type_invalid`, `flag_invalid` | flags, trying one | The flag is neither `static` nor `regex`; or it is empty, over 500 characters or no text. |
| `flag_pattern_invalid` | flags | The pattern is not one Go (RE2) reads, it matches the empty text, or it is longer than 1000 with its repetitions written out. |
| `too_many_flags`, `too_many_hints` | flags, hints | More than 10 on a question. |
| `hint_invalid` | hints | A hint's text is empty or over 2000 characters, its cost is not 0–1 000 000, or its `id` comes twice. |
| `item_position_invalid` | questions | `position` is not a place in the list. |
| `too_many_items` | questions | The Stage has 100 questions, the archived ones included. |
| `unknown_item` | verdict, restore | `itemId` is not a live question of the Stage. |
| `verdict_invalid` | verdict | `verdict` is not `accepted`, `rejected` or `compile_error`. |
| `verdict_subtasks_invalid` | verdict | `subtasks` is not what a `rejected` submission can have got from the question's subtasks, or the Stage's rules have none (`ioi` has). |
| `verdict_outside_stage` | verdict, restore | `occurredAt` is before the Stage's `startsAt` or after its `endsAt`. |
| `verdict_in_future` | verdict | `occurredAt` is more than 5 minutes ahead. |
| `verdict_time_required` | verdict | No `occurredAt`, in a Stage without an `endsAt` or a closed Competition. |
| `attendance_scope_invalid` | Entrants from attendance | `scope` is not `checked_in` or `all`. |
| `slug_invalid` | `PATCH`, Series, periods | `slug` is not `a-z`, digits and single dashes, or is longer than 100 characters. |
| `candidate_query_too_long` | entrant candidates | `q` is longer than 100 characters. |
| `judge_no_account` | assign a judge | The person never signed in to core, or their account is being deleted. |
| `judge_stages_invalid` | assign a judge | `stageIds` names a Stage that is not the Competition's, or one twice. |
| `judge_scores_invalid` | a judge's score | Not points for every criterion of the Stage once, each within its scale; or `scores` where the judges pick. |
| `judge_pick_invalid` | a judge's score | `pick` is not a place the judges give, or the Stage has criteria to score. |
| `judge_comment_too_long` | a judge's score | `comment` is longer than 2000 characters. |
| `staff_query_too_short` | staff and judge candidates | `q` has fewer than 3 characters, or no word of 2. |
| `staff_query_too_long` | staff and judge candidates | `q` is longer than 64 characters. |
| `staff_not_member` | assign staff | The person is not a Member, or their account is closed. |
| `staff_no_account` | assign staff | The person never signed in to core, or their account is being deleted. |
| `owner_team_required` | create a Series | `ownerTeam` is empty. |
| `entrant_person_unknown` | hide a name in a Series | The Entrant is a team, or its Ticket has neither an account nor an e-mail, so its person cannot be found in the other rounds. Hide the name in its own Competition's result. |
| `aggregation_invalid` | Series | `aggregation` is not a known rule. |
| `tie_rule_invalid` | Series | `tieRule` is not `shared` or `more_rounds`. |
| `series_needs_rank_points` | Series, put into a Series, Stage, add or remove a Stage, composite | The Series adds scores up (`sum`, `best_n`) and the Competition's result comes from the judges' `zscore` or from predictions scored by `rmse` or `mae`, so its scores may be below 0. Choose `rank_points` (or `count_awards`) for the Series. |
| `best_n_invalid` | Series | `bestN` is not 1–100, or is missing with `best_n`. |
| `rank_points_invalid` | Series | `rankPoints` has more than 100 points or a negative one, or is empty with `rank_points`. |
| `too_many_score_presets` | Series | `scorePresets` has more than 20 scores. |
| `too_many_periods` | periods | More than 100 periods. |
| `period_dates_invalid` | periods | A day is missing or not a date, or the last is before the first. |
| `period_overlap` | periods | The period shares a day with another. |
| `period_slug_taken` | periods | Two periods have the same `slug`. |
| `award_title_required` | Awards | `title` is empty. |
| `award_title_too_long` | Awards | `title` is longer than 200 characters. |
| `award_kind_invalid` | create an Award | `kind` is not `rank_range` or `manual`. |
| `award_ranks_invalid` | Awards | A `rank_range` Award without `rankFrom`, outside 1–10000 or with `rankTo` before `rankFrom`; or a `manual` one with either. |
| `award_position_invalid` | Awards | `position` is not a place in the list. |
| `award_not_manual` | an Award's recipients | The Award goes by its range, not by hand. |
| `too_many_awards` | create an Award | The Competition has 100 already, archived ones included. |
| `submission_empty` | hand in | Neither `links` nor `files`. |
| `submission_too_many_links` | hand in | More than 5 `links`. |
| `submission_link_invalid` | hand in | A link is not an `https` address with a host, names a user, has a space or an invisible character, or is longer than 500 characters. |
| `submission_links_not_taken` | hand in | The Stage takes no links. |
| `submission_too_many_files` | hand in | More `files` than the Stage takes, or than 10. |
| `submission_duplicate_file` | hand in | A Media is named twice. |
| `submission_files_not_taken` | hand in | The Stage takes no files. |
| `submission_file_type_not_taken` | hand in | A file's type is not one the Stage takes. |
| `submission_file_too_big` | hand in, prediction | A file is bigger than the Stage takes. |
| `too_many_selected` | choosing predictions | More predictions than the Stage's `finalSelections`. |
| `submission_status_invalid` | decide on a submission | `status` is not `pending`, `accepted`, `rejected`, `hidden` or `disqualified`. |
| `submission_window_invalid` | submission settings | No `closesAt`, or `opensAt` is not before it. |
| `submission_takes_nothing` | submission settings | Neither `acceptsLinks` nor `acceptsFiles`. |
| `submission_max_files_invalid` | submission settings | `maxFiles` is not 1–10. |
| `submission_max_file_size_invalid` | submission settings | `maxFileMib` is not 1–50. |
| `submission_file_types_invalid` | submission settings | `fileTypes` is empty or names a type submissions do not take. |
| `invalid_input` | any | Fallback for an input error without its own reason. |

Character limits count characters, not bytes. The existing
`competition_status`, `ticket_taken`, `score_changed` (409), `own_entrant`
(403), `reason_required`, `invalid_points`, `missing_field`,
`unknown_entrant` and `unknown_stage` (400) codes keep their meanings and
status codes.

## Team invitations

[Team invitations](team-invitations.md). The membership decision's own
refusals (`protected_group`, `group_tree_mismatch`, `protection_unverified`)
are answered as on the member routes.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `invitation_target` | | The Group is no Team or Sub-team: a Leader group, a Privileged root, an area, a permission package; or a protected Group, which takes no invitation. |
| 400 | `invitation_email` | | Not an address core takes, or one on the club's own domain. |
| 409 | `invitation_team_full` | | 50 invitations already wait in the Team. |
| 409 | `invitation_closed` | | The invitation is finished. |
| 410 | `invitation_void` | | To the invited: the inviter may no longer add to the Team, the Team is protected now, or it is not there. |
| 410 | `invitation_expired` | | To the invited: the last day has passed. |
| 429 | `invitation_rate` | | A limit on invitations or resends is reached; the answer does not say which. |
| 503 | `invitation_unavailable` | | Something the answer rests on could not be read; nothing changed. `Retry-After`. |

## Attendance displays

[Attendance display links](attendance-display.md), besides the door's own
codes (`event_closed` with `reason`, `invalid_id`, `invalid_body`).

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `attendance_display_invalid` | `fields` | `label` is not 1–80 characters, `ttlSeconds` is not 60–180, or `sessionId` is not a live Session of the Event. |
| 400 | `session_times_required` | | The Session to pin has no start or no end time. |
| 400 | `event_dates_required` | | The Event has no date, so the link would never die. |
| 429 | `attendance_display_rate_limited` | `retryAfterSeconds` | The link's screens asked more than 20 times this minute. |

## Access requests

[Access requests](access-requests.md). The membership decision's and the
add's own refusals (`group_tree_mismatch`, `team_code_not_unique`,
`group_limit`, `rate_limited`, `protection_unverified`) are answered as on the
member routes and leave the request waiting.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `access_request_target` | | The Group takes no request: no Team, not publicly listed, protected, or not there. |
| 400 | `access_request_justification` | | Longer than 500 characters, or not plain text. |
| 403 | `access_request_own` | | The caller's own request; somebody else decides it. |
| 409 | `access_request_member` | | The person is in the Team already, or a Leader over it. |
| 409 | `access_request_open` | | Their request for this Team already waits. |
| 409 | `access_request_closed` | | The request is finished. |
| 410 | `access_request_void` | | The Team is protected now or gone, or the person's account is not active. |
| 429 | `access_request_limit` | | 3 of the person's requests already wait. |
| 429 | `access_request_rate` | | 5 requests in 24 hours. |
| 429 | `access_request_cooldown` | | The Team denied the person less than 30 days ago. |
| 503 | `access_request_unavailable` | | Something the answer rests on could not be read; nothing changed. `Retry-After`. |

## Problem reports

[Problem reports](problem-reports.md) require a personal bearer token.
A missing or invalid token gets `401`.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `problem_report_invalid` | `fields` | Names of fields to correct, including an invalid `id` or list filter. `body` covers malformed JSON, invalid types, nulls, extra or repeated fields and the wrong content type. |
| 400 | `problem_report_app_unknown` | | The app is absent from the register. |
| 403 | `problem_report_forbidden` | | The caller cannot act as a person on this account or lacks access to the selected reports. |
| 404 | `problem_report_not_found` | | No visible report with this ID exists, or the screenshot is not one of its readable images. With the feature off the route itself returns a plain 404 problem. |
| 409 | `idempotency_conflict` | | The person already used this key for different content. |
| 409 | `problem_report_changed` | | The PATCH revision is stale. Read the current detail before editing again. |
| 413 | `body_too_large` | `max` | The POST body exceeds 256 KiB or the PATCH body exceeds 1 MiB. |
| 429 | `problem_report_rate_limited` | `retryAfterSeconds` | Five submissions in the last 24 hours. The `Retry-After` header gives the same wait in seconds. |
| 429 | `problem_report_image_status_rate_limited` | `retryAfterSeconds` | More than 60 screenshot scan states asked for by one person in a minute, counted per server instance. The `Retry-After` header gives the same wait in seconds. |
| 503 | `problem_report_unavailable` | | Core could not verify access, resolve the configured owner or reach the report store. `PUT /v1/groups/{id}/settings` returns it too, with `Retry-After`, when it cannot read the owner team for `problemReportAccess`. |

The [screenshot](problem-reports.md#screenshots) routes also answer the
private Media codes `media_link_invalid`, `media_link_expired`,
`private_media_disabled` and `private_media_unavailable`
([media-lifecycle.md](media-lifecycle.md#refusals-1)).

## Team profile

`PATCH /v1/groups/{groupId}/profile`
([team-delegation.md](team-delegation.md#team-profile)). The logo's codes are
also those of `PATCH /v1/groups/{groupId}` when it changes `logo_media_id`.
The delegated writes' other codes are in the same document.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `invalid_body` | | `PATCH /v1/groups/{groupId}/profile`: the body is not JSON, or has a field that is not the profile's |
| 400 | `team_profile_invalid` | `field`; `reason`: `too_long` (with `max`) or `invalid_characters` | a name or a description cannot be stored |
| 400 | `group_attribute_too_long` | `attribute`, `max` | `PATCH /v1/groups/{groupId}` only: an attribute value is longer than Keycloak stores (255 characters) |
| 422 | `media_not_linkable` | `mediaId`, `role` | the logo does not exist, is archived or expired, or someone else uploaded it |
| 422 | `media_purpose_mismatch` | `mediaId`, `role`, `purpose` | the caller's own upload, but not a `team_logo` |
| 422 | `media_not_square` | `mediaId`, `role` | the logo is not as wide as it is high |

## Team status and club overview

`GET` and `POST /v1/workspaces/{groupId}/status-updates`,
`GET /v1/club/workspaces` and `GET /v1/club/workspaces.csv`
([team-workspace.md](team-workspace.md#team-status)). The workspace's other
routes answer 403 and 404 without a code.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `invalid_body` | | the body is not the route's JSON or has an unknown field |
| 400 | `field_required` | `field` | `status` is missing or empty |
| 400 | `field_invalid` | `field` | `status` is none of `on_track`, `at_risk`, `off_track` |
| 400 | `field_too_long` | `field`, `max` | `note` is over 2 000 characters |
| 400 | `invalid_query` | `param` | `season` or `area` is no id, or `weeks` is not 1 to 53 |
| 400 | `area_invalid` | | `area` is no area of the members' tree |
| 403 | `workspace_forbidden` | | the caller may not read or write here; a service account never may |
| 404 | `workspace_not_found` | | the Group is no top Team, or its workspace is not open |
| 413 | `body_too_large` | `max` | the body is over 16384 bytes |
| 503 | `directory_unavailable` | | Keycloak could not be read; `Retry-After` gives 30 seconds |
| 503 | `club_overview_timeout` | | the overview was not ready within 15 seconds; `Retry-After` gives 30 seconds |
| 503 | `audit_unavailable` | | the Team audit record could not be opened, so there is no file |

## Event messages

The [Event message routes](event-messages.md) use the request codes above.
An unseen draft or archived Event returns 404. Missing permission returns
403. An unavailable audit record blocks a write with 503.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `event_message_invalid` | `fields` lists invalid names among `title`, `body`, `audience` |
| 400 | `event_message_statement_required` | `aboutThisEvent` must be true |
| 400 | `request_key_too_long` | The trimmed Idempotency-Key exceeds 128 bytes |
| 409 | `event_not_published`, `event_cancelled`, `event_ended` | The Event is a draft, cancelled or at least seven days past its end |
| 409 | `event_message_no_recipients` | The selected audience is empty |
| 409 | `event_message_already_sending` | The minute to undo has ended or the message is no longer queued |
| 413 | `body_too_large` | `max` is 16384 bytes on either POST |
| 429 | `event_message_rate_limited` | Five messages in 24 hours for this Event. Retry-After gives whole seconds, rounded up |
| 503 | `audit_unavailable` | The Team audit record could not be opened |
| 503 | `event_message_directory_unavailable` | The verified address directory could not be read to decide who a message reaches. Retry-After gives 30 seconds |

## Raffles

`POST /v1/events/{id}/raffles` ([raffle.md](raffle.md)).

| Status | `code` | Extension | When |
|---|---|---|---|
| 400 | `raffle_invalid` | | the title, a criterion or a number of places is not one the raffle takes |
| 400 | `request_key_too_long` | | the `Idempotency-Key` is longer than 128 characters |
| 409 | `raffle_too_few_candidates` | `eligible` | fewer eligible Tickets than winners |
| 409 | `idempotency_conflict` | | the person already used this `Idempotency-Key` for another draw of the Event |

A replay of an `Idempotency-Key` is no refusal: `201` and the raffle the first
request drew, as it is now.

## The year's members as an audience

The rest of these routes' codes are in [news-audience.md](news-audience.md)
and [news-workflow.md](news-workflow.md).

| Status | `code` | Route | Meaning |
|---|---|---|---|
| 409 | `audience_year_not_set` | `POST /v1/audiences/resolve` | today is in no membership year |
| 409 | `audience_year_changed` | the same | `seasonId` is not today's year |
| 503 | `audience_year_members_off` | the same | `CLUB_MEMBERSHIP` is off |
| 503 | `audience_year_members_unavailable` | the same | the year or its members' records could not be read. Retry-After gives 30 seconds |
| 409 | `news_email_year_unavailable` (`field: email`) | a News's draft, submission, approval, count and test | there is no year to e-mail the members of |
| 409 | `news_email_year_changed` (`field: email`) | the same | the audience's year is not today's: choose it again |

## Short links

`/v1/urls` and `/v1/go`. `invalid_id`, `invalid_body` and
`invalid_query` (`lifecycle`, `days`) say what the request got wrong.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `short_url_invalid` | `reason`: `alias_invalid` (a character or length an alias cannot have), `alias_reserved` (a path skyl.app keeps for itself), `url_required`, `url_invalid` (not an http(s) address with a host), `url_other_form` (a form's link that does not lead to the form), `days_out_of_range`, `token_subject_invalid` (a service account's own list) | the link cannot be written, or read, like this |
| 400 | `qr_content_invalid` | | the link with its tags cannot be drawn as a QR code |
| 401 | `account_blocked` | | a signed-in click, or the caller, whose account is blocked or being deleted (`WWW-Authenticate`) |
| 409 | `slug_taken` | | another link has, or had, the alias |
| 503 | `attribution_unavailable` | | whether the click may be written to the person could not be read (`Retry-After`) |

`managed` (409) and `event_managed` (403) are unchanged.

## Days, Sessions and Seasons

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `field_required` | `field`: `eventId` of a day; `eventDayId`, `title`, `speakerName` or `sessionType` of a Session | the field is missing or empty |
| 400 | `session_times_invalid` | | the Session ends before, or when, it starts |
| 400 | `season_invalid` | `reason`: `name_required`, `active_null`; none when the Event refused | the Season cannot be written like this |
| 409 | `season_has_memberships` | | club memberships are recorded in the Season, so it is not archived ([club-membership.md](club-membership.md)) |
| 409 | `membership_year_overlap` | | the Season's membership year shares a day with another Season's, so it does not come back from the archive |

`?at=` and `?lifecycle=` answer `invalid_query`.

## SkyPass

| Status | `code` | Meaning |
|---|---|---|
| 400 | `skypass_invalid` | the scanned value is not a pass, a card or a Wallet code core reads; which one is wrong is not told |
| 409 | `skypass_conflict` | the card is another person's, or the Wallet pass ended while it was being made |
| 410 | `skypass_apple_pass_revoked` | the scanned Apple Wallet pass is revoked; ask the person to open the QR in SkyApp ([skypass-apple-wallet.md](skypass-apple-wallet.md)) |
| 503 | `skypass_apple_wallet_off` | Apple Wallet is off, or its certificate expired ([skypass-apple-wallet.md](skypass-apple-wallet.md)) |

`skypass_qr_expired`, `skypass_wallet_code_used`,
`skypass_wallet_rate_limited`, `skypass_wallet_link_rate_limited` (both
Wallets), `skypass_google_wallet_off` and
`skypass_google_wallet_unavailable` are unchanged.

## Media

| Status | `code` | Meaning |
|---|---|---|
| 400 | `file_required` | the form has no `file` |
| 400 | `file_unreadable` | the form's file could not be read |
| 400 | `media_invalid` | the file or the request is refused without a more exact reason (docs/media-lifecycle.md has the exact ones) |
| 409 | `media_purge_in_progress` | the Media is being removed for good |
| 410 | `media_purged` | the Media was removed for good |

## Management membership terms

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `invalid_query` | `param`: `season`, `role` or `status` | the list's filter has a value the route does not take |
| 400 | `ends_at_invalid` | | `endsAt` is not a day, or not in the future |
| 400 | `field_required` | `field`: `userId` | a handover to nobody |
| 400 | `term_invalid` | | a handover to the person who holds the term, or in an unknown `mode` |

## Club memberships

`/v1/memberships…`, `/v1/seasons/{id}/membership`, `/v1/users/{id}/memberships`
and `/v1/users/me/membership` ([club-membership.md](club-membership.md)).

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `membership_invalid` | `field`: `seasonId`, `person`, `userId`, `name`, `email`, `method`, `receivedBy`, `receivedOn`, `startsOn`, `endsOn`, `feeKurus` or `paymentNote`; `reason`: `required`, `format`, `ascii` (`email`: a letter outside ASCII), `too_long`, `range` or `account` (not an active one) | a field cannot be written |
| 400 | `query_too_short` | `min` | the people search needs more letters |
| 400 | `request_key_too_long` | | the `Idempotency-Key` is over 128 characters |
| 409 | `membership_exists` | `membership`: `id`, `name`, `receivedOn`, `recordedAt`, `recordedBy` (`id`, `name`) | the person has a membership in this year, by account or by a verified address of it |
| 409 | `membership_address_has_account` | `person`: `id`, `name` | the address is an account's: record the payment on it (`userId`) |
| 409 | `membership_already_cancelled` | | the record is cancelled |
| 409 | `membership_not_unlinked` | | the record is on an account, repeats another, or has no address any more: its mail is not sent again |
| 409 | `membership_mail_limit` | | the record's three mails went |
| 409 | `membership_year_closed` | | the year is over, or would be with this last day |
| 409 | `membership_year_has_payments` | | the year has a record, so its first day does not move later |
| 409 | `membership_year_overlap` | | another year has one of these days |
| 409 | `idempotency_conflict` | | the key was used for another payment |
| 422 | `membership_year_not_started` | | the year has not begun |
| 422 | `membership_received_outside_year` | | the money was received outside the year, or after today |
| 422 | `membership_year_not_set` | | the Season has no membership year |
| 422 | `membership_address_refused` | | the address is on the club's own domain |
| 409 | `membership_renewal_already_sent` | `lastSent`: `sentAt`, `people` | the renewal mail was sent after the `lastSentAt` of the body |
| 422 | `membership_renewal_no_year` | | today is in no membership year |
| 422 | `membership_renewal_no_previous_year` | | no membership year ended before this one |
| 422 | `membership_renewal_no_recipients` | | nobody is left to send the renewal mail to |
| 429 | `membership_record_limit` | | the caller recorded 300 payments in 24 hours |
| 429 | `membership_mail_too_soon` | | the record's last mail was asked for less than 24 hours ago, or still waits |
| 503 | `membership_unavailable` | | the accounts' addresses cannot be read now (`Retry-After`) |
| 503 | `audit_unavailable` | | the year's change could not be written to the audit record |

A replay of an `Idempotency-Key` is no refusal: `200`, `replayed: true` and the
record as it is now, `state: cancelled` when it was cancelled since.

## Team workspace

The meetings, tasks and assignments of a Team (docs/team-workspace.md, which
has their other codes; docs/sky-app-team-workspace.md for the app).

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `invalid_body` | | the body is no JSON object, or has a field the route does not know |
| 400 | `invalid_query` | `param`: `from`, `to`, `season`, `series`, `status` or `scope` | a list's filter has a value the route does not take |
| 400 | `workspace_invalid` | `field`: the body's field (`title`, `dueAt`, `score`, `links`, …), absent when the change of an assignment changes nothing | the field breaks its rule: missing, too long, out of range, or not for this kind of task |

A path id that is no UUID is `404` here, as a record that is not there.

## Access reviews

The [access review routes](access-reviews.md#routes) use `invalid_id` with
`param` `reviewId`, `invalid_query` with `scope`, `groupId`, `state`,
`cursor` or `limit`, and `invalid_body`: for the decisions also when there
are none, more than 200, one item twice or an unknown `decision`. With
`ACCESS_REVIEWS_MODE=off` every route answers a plain 404.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `review_period` | | `opensAt` is in the past or more than 30 days ahead, or the review would not last 3 to 60 days, both days counted |
| 403 | `self_review` | `items` | Among the items is the caller's own membership or assignment. Nothing was written. `items` names every item the caller may not answer, as `itemId` and `code` (`self_review` or `forbidden`) |
| 403 | `forbidden` | `items` | The caller may not answer one of the items: they do not manage its Team, or they are no Privileged writer. Nothing was written |
| 409 | `review_not_open` | | The review has no items yet: its first day has not come, or Keycloak could not be read whole |
| 409 | `review_closed` | | The review takes no more answers, or is already closed or closing |
| 409 | `review_running` | | Another review has not closed yet; one runs at a time |
| 409 | `review_trial` | | The review is a trial, or core runs in `dry-run`: its answers take nobody out |
| 409 | `review_busy` | | Core's own job is at work on the reviews. Nothing was changed; try again in a moment |
| 503 | `directory_unavailable` | | Keycloak could not be read, so core could not tell who may answer or what still exists. Nothing was written. Retry-After gives 30 seconds |

## Tickets and door

Apply, Guest apply, the Ticket lists, Session check-ins (desk, scan, the
guest's and the member's own), the Event's door, cancel, resend, the
attendee import and the forms service's report.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `guest_fields_required` | `fields`: the missing ones of `firstName`, `lastName`, `email` | Guest apply without a first name, last name or e-mail |
| 400 | `email_or_ticket_key_required` | | the guest's check-in (`check-in/guest`) with neither an e-mail nor a ticket key |
| 400 | `door_query_required` | | the desk (`check-in/resolve`, `entries/resolve`) with neither `personId` nor `query` |
| 400 | `door_target_invalid` | | the desk's `personId` is not a UUID |
| 400 | `entry_date_invalid` | | the Event door's `?date=` is not a `YYYY-MM-DD` day |
| 400 | `session_not_in_event` | | the Session belongs to another Event than the Ticket |
| 400 | `cancel_reason_too_long` | `max`: 500 | the cancel reason is longer than 500 characters |
| 400 | `request_key_too_long` | | the `Idempotency-Key` is longer than 128 characters |
| 400 | `ticket_query_required` | | the Ticket list (`GET /v1/tickets`, `POST /v1/tickets/search`) with neither an e-mail nor a person |
| 400 | `user_id_invalid` | | a person id that is not one: the list's `userId`, a zero `userId` in a report or for Apply for other |
| 400 | `token_subject_invalid` | | the token's subject is not a person's id (a service account on a person's route) |
| 400 | `form_id_required` | | the forms service's report for the zero form id |
| 400 | `form_status_invalid` | | the report's `status` is not `accepted`, `pending` or `declined` |
| 400 | `guest_name_required` | | the report's `guest` has an e-mail but no first or last name |
| 400 | `door_qr_static_off` | | the static attendance QR (`door-qr?use=static`) while `DOOR_QR_STATIC=off` (docs/guest-self-check-in.md) |
| 400 | `session_times_required` | | the static attendance QR for a Session without a start or an end time |
| 400 | `email_invalid` | | a Walk-in's e-mail does not look like a mailbox (docs/walk-in.md) |
| 400 | `phone_invalid` | | a Walk-in's phone number is neither a Turkish number nor `+` and 8 to 15 digits |
| 400 | `grade_invalid` | | a Walk-in's `grade` is not one of `prep`, `1`–`4`, `masters`, `phd`, `graduate`, `other` |
| 400 | `guest_name_too_long` | `max`: 100 | a Walk-in's first or last name is longer than 100 characters |
| 400 | `guest_field_invalid` | `fields`: the ones of `firstName`, `lastName`, `university`, `department` holding a control character | a Walk-in's name or text field holds a tab, a line break or another control character |
| 400 | `university_too_long`, `department_too_long` | `max`: 200 | a Walk-in's university or department is longer than 200 characters |
| 429 | `walk_in_rate_limited` | `retryAfterSeconds` | more Walk-ins than the subject's budget (60 in ten minutes, 300 a day) |
| 404 | `guest_ticket_not_found` | `registrationUrl` while the Event takes registrations | the guest's check-in: no Ticket for this e-mail or key on the Session's Event |
| 409 | `already_checked_in` | | the Ticket already has this Session's Check-in |
| 409 | `ambiguous_match` | | the desk's name or e-mail matches more than one Ticket (title "Ambiguous Match", unchanged) |
| 500 | `internal_error` | | Guest apply's answer when the error could not be written |

Already there before, unchanged: `ticket_cancelled`, `ticket_waitlisted`
(409, docs/ticket-cancellation.md), `already_entered` (409,
docs/venue-entry.md), `event_full` (409, docs/event-capacity.md),
`event_closed`, `session_closed` (403), `door_qr_required`,
`door_qr_invalid`, `door_qr_expired`, `door_qr_used_up` (403,
docs/guest-self-check-in.md), `guest_check_in_rate_limited`,
`ticket_resend_rate_limited` (429), `ticket_notification_off`,
`ticket_holder_erased`, `ticket_checked_in`, `ticket_in_competition`,
`ticket_cancel_closed`, `event_ended`, `event_cancelled`,
`event_not_published`, `registration_closed` (409), the `import_*` codes
(docs/attendee-import.md).

A `401`, `403` or `404` that the status already explains (no token, not
allowed, no such Ticket, Event or Session) carries the status's own code; a
`409` of a Ticket that is already there has none ("Any route").
