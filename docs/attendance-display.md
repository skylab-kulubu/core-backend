# The attendance display link

The rotating attendance QR ([guest-self-check-in.md](guest-self-check-in.md))
is minted for somebody who may take check-ins at the Event's door. The
computer behind the projector, or OBS, has nobody signed in, and a sign-in
there runs out in the middle of the Event. An attendance display link is an
address that shows the QR without one: door staff make it in the panel, open
it on the screen, and take it back when they want.

> **Never put it in a live stream or a recording.** Whoever opens the link,
> or sees the QR on a stream, can check in from anywhere. It belongs on the
> screen in the room. If it got out, revoke the link and make a new one.

The page itself is the club site's (`ATTENDANCE_DISPLAY_URL`). Core makes the
link and answers what the page shows now.

## Settings

`ATTENDANCE_DISPLAY_URL` is the page's address, `https`, with `{key}` once and
no query: `https://yildizskylab.com/ekran/{key}`. Anything else stops core at
start-up. **Unset (the default) turns the feature off:** every route below is
`404`. Set it once the site serves the page; unset it to close every link at
once.

## Routes

| Route | Who | Answer |
|---|---|---|
| `POST /v1/events/{id}/attendance-displays` `{label, sessionId?, ttlSeconds?}` | whoever may show a door QR | `201` the link, with its `url`, this once |
| `GET /v1/events/{id}/attendance-displays` | the same, and whoever reads the Event's Tickets (DK) | `200` `{items}`, latest first, revoked ones too, never an address |
| `DELETE /v1/events/{id}/attendance-displays/{displayId}` | whoever may show a door QR | `204`, also for one already revoked, and in a closed Event |
| `GET /v1/attendance-displays/{displayKey}/current` | no sign-in: the key is the right | `200` what the screen shows now |

"Whoever may show a door QR" is the door's own rule: the Event's door staff,
a Leader of an organizing Team, Privileged people, a Co-organizer person, and
the members of a Team whose `team_door_scan` is on. Making a link needs an
open Event, as the Event's door does ([venue-entry.md](venue-entry.md)): a
draft, a cancelled, an archived one or one that ended over a day ago is `403
event_closed` with its `reason`. Revoking does not: such an Event may open
again, and its links with it.

- `label` (1–80 characters) names it in the panel's list.
- `sessionId` pins the link to one Session of the Event, for halls that run at
  the same time. Without it the screen follows the clock. The Session needs a
  start and an end time (`400 session_times_required`), as for the static QR.
- `ttlSeconds` (60–180, default 60) is how long each QR lives. Raise it when
  the room sees the screen through a stream with a delay.

The key is 128 random bits. Core keeps only its SHA-256, so a lost address
cannot be shown again: revoke the link and make another. A log line holds the
key's first four characters at most.

**When somebody leaves the door staff, revoke the links they made.** A link
works for whoever has it, not for its maker, so taking the person off the
list does not close it. The list says who made each link (`createdBy`,
`createdByName`).

The link dies 12 hours after its Event ends, and moves with the Event's end.
An Event without a date takes none (`400 event_dates_required`).

## What the screen shows

```json
{
  "state": "active",
  "sessionId": "<uuid>",
  "sessionTitle": "Açılış",
  "startsAt": "2026-12-23T15:00:00Z",
  "url": "https://yildizskylab.com/kapi/<sessionId>?dq=v1.t3kq8g.AbCdEfGh.a.0123456789abcdef",
  "svg": "<svg …>",
  "expiresAt": "2026-12-23T15:01:00Z",
  "refreshAfterSeconds": 15
}
```

| `state` | When | QR |
|---|---|---|
| `active` | the Session takes check-ins | yes |
| `between_sessions` | a gap in the schedule; `sessionTitle` and `startsAt` are the next one's | no |
| `overlap_pick_needed` | several Sessions at once: make a link pinned to the hall's Session | no |
| `not_started` | before the first Session (named when there is one), or a pinned one's window | no |
| `ended` | after the last Session or the pinned one's window; or the Event is over, cancelled or archived | no |
| `revoked` | the link was taken back | no |

- **By the clock**, as everywhere at the door ([ADR 0027](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0027-oturum-check-in-bind-and-ratio-edges.md)):
  the Session whose start and end hold now. Cancelled Sessions and ones
  without both times are left out. The QR is there from the Session's start to
  its end, not before or after.
- **Pinned**, the QR is there for the whole Session window (from 12 hours
  before the start to 12 hours after the end, `DOOR_QR_SESSION_GRACE`), so
  the hall can be set up ahead and a Session that runs late still takes
  check-ins.

`refreshAfterSeconds` says when to ask again, in every state: a quarter of
the QR's lifetime while active (15 seconds at the default), 30 seconds
otherwise, less just before a Session starts. A screen whose request fails
keeps its last QR until `expiresAt`. `svg` is black on white with the
standard four-module margin; the page only scales it. Every answer is
`no-store`, `no-referrer` and `noindex`.

The QR is the one `door-qr?use=display` mints: `check-in/me` and
`check-in/guest` take it, up to `ATTENDANCE_QR_MAX_USES` (400) people each.

## Limits

- 20 requests a minute per link (`429 attendance_display_rate_limited`,
  `Retry-After`): a screen asks four times a minute at the default lifetime,
  so the projector, OBS and a preview share one link. The page waits the
  `Retry-After` out and keeps its QR.
- 120 a minute per client address, as the other public pages.
- An unknown key is `404 not_found`, whatever its shape.
- Revoking stops new QRs at the screen's next request. The last one it showed
  is taken until its own expiry, at most `ttlSeconds`.

## Metrics and data

`/v1/metrics`, no Event or link named, per core process:
`skylab_attendance_display_mints_total` (QRs minted for screens) and
`skylab_attendance_displays_open` (links whose screen asked in the last two
minutes).

Migration `20261223141000_attendance_displays` adds `attendance_displays`: the
label, the Session, the lifetime, the key's digest, who made and revoked it,
when, and when its screen last asked (once a minute). The rows go with their
Event. Erasing an account clears who made or revoked a link. The down
migration refuses while a link is there.

## Compared with common practice

Matches: a presenter link that needs no sign-in, opened as a browser source
(as live polling products do); a bearer key kept only as a digest and shown
once, as API keys are; short-lived QRs.

Deviation: the key is in the address, so whoever sees the address bar has the
link. The screen has nowhere else to keep it. It is bounded by the Event's
end and by revocation, and the QR it gives is the one the whole room already
sees.
