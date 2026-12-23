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
registered", so that answer stays codeless. Codes of other areas are listed in their own documents
(for example docs/certificate-template-errors.md,
docs/attendee-import.md, docs/event-capacity.md). This document grows area by
area; the Tickets and door section is the first.

## The request's shape

Any route, before a service reads the request.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `invalid_id` | `param`: the path segment (`eventId`, `sessionId`, `id`, …) | a path segment that must be an id is not a UUID |
| 400 | `invalid_body` | | the body is not the route's JSON |
| 400 | `invalid_query` | `param`: the query parameter (`status`, `include`, `use`, `notify`, `kind`, …) | a query parameter has a value the route does not take |

The Tickets and door routes use these codes. Event edits (`PUT` and `PATCH`
on `/v1/events/{id}`), cancellation and its reversal (`POST` on the same
path with `/cancel` or `/uncancel`) use `invalid_id` with `param: "id"`
and `invalid_body`. Both POST routes still accept an omitted body.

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
| 400 | `copy_fields_required` | A copy needs a nonzero `id`, a nonblank `name` and a `startDate`. |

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
| 400 | `cancel_reason_too_long` | `max`: 500 | `reason` on cancellation or `cancelReason` on edit exceeds 500 Unicode code points after trimming surrounding whitespace |

The fields that reject null with `field_not_nullable` are `ranked`,
`registrationClosed`, `feedbackMode`, `feedbackAutoSend`,
`attendanceAutoFinalize`, `waitlistEnabled`, `attendanceWelcomeMail`,
`attendanceRecordedMail`, `notifyTicketHolders` and `formResponsesAutoTicket`.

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
Tickets. The existing titles and HTTP statuses stay the same.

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
| 400 | `invalid_body` | The JSON for template creation, editing, preview or an Event mail retry cannot be decoded. A preview still accepts an omitted sample. |
| 400 | `resend_scope_invalid` | On `POST /v1/events/{eventId}/certificates/mail/resend`, `scope` must be `failed` or `all`. |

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
| 400 | `binding_scope_invalid` | The scope must be `event` or `ownerTeam`. PUT also accepts `club`. |
| 400 | `binding_scope_key_invalid` | An Event needs a UUID key and an Owner team needs a nonblank key. |

Existing `owner_team_invalid`, `template_event_scoped` and
`template_event_exists` responses keep their meanings. An unavailable
source template selected by UUID still returns 404.

## Competitors

The Competitor routes use `invalid_id` with `param` set to `id`, `eventId`,
`userId` or `seasonId`. An invalid `lifecycle` on `GET /v1/competitors`
returns `invalid_query` with that parameter name. Creation and update
return `invalid_body` when the body cannot be decoded. Creation also
requires nonzero `userId` and `eventId` values. An update keeps either
ID when omitted.

| Status | `code` | Meaning |
|---|---|---|
| 409 | `competitor_exists` | The person already has an entry in the target Event, including a withdrawn entry. |
| 409 | `account_not_active` | Creation, update or reinstatement was refused because no active account has the entry's `userId`: it never existed, its deletion is pending, or it was deleted. An update of a pending deletion's entry is refused even when only the score changes. |
| 409 | `event_archived` | The Event must be restored before reinstating a Competitor. |

Reinstating an entry without a user link still returns 409 without a
code. The response makes no claim about account state. The existing
`own_competitor` (403), `event_not_published` and `event_cancelled` codes
keep their meanings and status codes.

## Competitions

The Competition routes use `invalid_id` with `param` set to `eventId`,
`id`, `entrantId`, `entryId`, `adjustmentId`, `stageId`, `itemId` or `version`. An invalid `lifecycle` on
`GET /v1/events/{eventId}/competitions` and an invalid `checkedIn` on
`GET /v1/competitions/{id}/entrant-candidates` return `invalid_query` with
that parameter name. The routes that read a body return `invalid_body`
when it cannot be decoded. `401` is `unauthorized`, `403` is `forbidden`
(or `own_entrant`) and `404` is `not_found`. The Series routes do the same;
`GET /v1/series/{id}/leaderboard` returns `invalid_query` with `season` for
one that is not a UUID or comes with a `period`.

| Status | `code` | Extension | Meaning |
|---|---|---|---|
| 400 | `competition_invalid` | `reason`: one of the values below; `index` of a refused period in the list sent; `fields`: the refused settings of a Stage or an Item, by their path (`config.preset`) | An input the organizer can correct. `detail` is a fixed Turkish sentence for `reason`; it never repeats the input. |
| 409 | `competition_conflict` | | Another write got there first: the score row is already revoked (or, to restore one, is not), or the database refused a write that collided with a parallel one. Reload the Competition and check the latest change. |
| 409 | `entrant_status` | | The Entrant's status does not allow the change: withdraw needs `active`, disqualify `active` or `withdrawn`, reinstate one of the two that are out, a penalty, bonus or tiebreak `active`. Reload the Entrants. |
| 409 | `entrant_ticket_inactive` | | The Entrant's Ticket was cancelled while it was out; it cannot be reinstated. |
| 409 | `not_tied` | | A tiebreak for an Entrant that shares its rank with nobody. Reload the leaderboard. |
| 409 | `tie_changed` | `aheadOf`: the Entrant ids tied with it now | A tiebreak whose `aheadOf` is not who is tied now. Nothing is written; show the new list and ask again. |
| 409 | `result_changed` | | The result is not the one the caller previewed (`basedOn`): a score, an adjustment, an Entrant's status or the published version changed. Nothing is written; show the new preview and ask again. |
| 409 | `slug_taken` | | Another Competition, or another Series, has the `slug`. |
| 409 | `series_owner_mismatch` | | The Event is not of the Series' Owner team nor of one of its Sub-teams. |
| 409 | `series_changed` | | The Series changed after the `basedOn` of a list of periods. Nothing is written; reload the Series. |
| 404 | `series_not_found` | | The Series named in the body does not exist or is archived. |
| 404 | `stage_not_found` | | The Competition has no Stage with that id. |
| 404 | `item_not_found` | | The Stage has no question with that id, or it is archived and the request changes something else of it. |
| 404 | `period_not_found` | | The Series has no period with that `slug`. |
| 400 | `owner_team_invalid` | `reason` | A new Series' `ownerTeam` is no Team, as on an Event. |
| 409 | `slug_fixed` | | The `slug` no longer changes: a result is published. |
| 409 | `nothing_to_publish` | | The places, scores and names are the last published version's (an erased or hidden name is no difference), or there is no scored Entrant for a first one. |
| 409 | `idempotency_conflict` | | The person already used this `Idempotency-Key` for another adjustment, or on the bulk score write or a verdict for something else, of the Competition. |
| 400 | `request_key_too_long` | | The `Idempotency-Key` is longer than 128 characters. |

`POST /v1/competitions/{id}/scores/bulk` adds `errors` to a refusal of its
items: `[{index, code, current?}]`, every refused item with its own code
(`own_entrant`, `missing_field`, `invalid_points`, `duplicate_entrant`,
`unknown_entrant`, `reason_required`, `score_changed`). The answer's `code`
is one of them ([competitions.md](competitions.md) "Writing several scores").
`duplicate_entrant` (400) is only this route's: an Entrant is named twice.

| `reason` | Routes | Meaning |
|---|---|---|
| `name_required` | create, `PATCH` | The name is empty after trimming. |
| `name_too_long` | create, `PATCH` | The name is longer than 200 characters. |
| `description_too_long` | create, `PATCH` | The description is longer than 5000 characters. |
| `team_mode_unavailable` | create | `entrantMode` is `team` or `both`; only `individual` is available. |
| `entrant_mode_invalid` | create | `entrantMode` is not a known mode. |
| `reason_too_long` | cancel, score write (single and bulk), adjustment, revoke, restore, Entrant status, publication, name hiding, Stage, question | The reason is longer than 1000 characters. |
| `ticket_list_empty` | add Entrants | `ticketIds` is empty. |
| `too_many_tickets` | add Entrants | `ticketIds` has more than 500 Tickets. |
| `ticket_id_required` | add Entrants | A Ticket id is the zero UUID. |
| `duplicate_ticket` | add Entrants | The same Ticket is listed twice. |
| `ticket_invalid` | add Entrants | A Ticket is not an active Ticket of the Competition's Event. |
| `stage_not_manual` | score write (single and bulk), restore | The stage does not take manual scores, or the row is not one. |
| `adjustment_kind_invalid` | adjustment | `kind` is not `penalty`, `bonus` or `tiebreak`. |
| `adjustment_points_invalid` | adjustment | A penalty or bonus without `points`, or with one that is not above zero. |
| `tiebreak_points` | adjustment | A tiebreak with `points`. |
| `ahead_of_not_tiebreak` | adjustment | A penalty or bonus with `aheadOf`. |
| `score_list_empty` | bulk score write | `items` is empty. |
| `too_many_scores` | bulk score write | `items` has more than 500 scores. |
| `strategy_unknown` | Stage | `strategy` is not a known way to score. |
| `stage_config_invalid` | Stage | The strategy does not take the setting; `fields` names what is wrong. |
| `stage_dates_invalid` | Stage | `endsAt` is not after `startsAt`. |
| `stage_start_required` | Stage, verdict, restore | The setting counts from the Stage's start (`icpc`, `atcoder`, `decay`) and there is no `startsAt`. |
| `stage_dates_exclude_verdicts` | Stage | A live verdict is outside the new dates. |
| `stage_takes_no_items` | questions, verdict | The Stage's strategy has no questions. |
| `item_key_invalid` | questions | `key` is not 1–32 letters (a–z), digits, `-` and `_`, or starts with one of the two. |
| `item_key_taken` | questions | Another live question of the Stage has the `key`. |
| `item_name_invalid` | questions | `name` is longer than 200 characters or has a NUL character. |
| `item_config_invalid` | questions, Stage | The strategy does not take the question's setting; `fields` names what is wrong. |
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
| `owner_team_required` | create a Series | `ownerTeam` is empty. |
| `aggregation_invalid` | Series | `aggregation` is not a known rule. |
| `tie_rule_invalid` | Series | `tieRule` is not `shared` or `more_rounds`. |
| `best_n_invalid` | Series | `bestN` is not 1–100, or is missing with `best_n`. |
| `rank_points_invalid` | Series | `rankPoints` has more than 100 points or a negative one, or is empty with `rank_points`. |
| `too_many_score_presets` | Series | `scorePresets` has more than 20 scores. |
| `too_many_periods` | periods | More than 100 periods. |
| `period_dates_invalid` | periods | A day is missing or not a date, or the last is before the first. |
| `period_overlap` | periods | The period shares a day with another. |
| `period_slug_taken` | periods | Two periods have the same `slug`. |
| `invalid_input` | any | Fallback for an input error without its own reason. |

Character limits count characters, not bytes. The existing
`competition_status`, `ticket_taken`, `score_changed` (409), `own_entrant`
(403), `reason_required`, `invalid_points`, `missing_field`,
`unknown_entrant` and `unknown_stage` (400) codes keep their meanings and
status codes.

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

Not yet coded: `401`, `403` and `404` that the status already explains
(no token, not allowed, no such Ticket, Event or Session), and a `409` of a
Ticket that is already there; the general error handler gives them a code
next.
