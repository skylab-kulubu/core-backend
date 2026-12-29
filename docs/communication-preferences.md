# Communication preferences

A communication preference is a person's choice of which News (duyuru,
haber) reaches them on which **channel**: the Duyuru tercihi of [ADR 0067](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0067-news-and-announcements-are-mailed-through-skymail-and-core-picks-the-audience.md)
(`skylab-kulubu/e-skylab`), kept per channel so the one communication
service (SkyNotify growing into e-mail, in-app inbox, push and SMS; the
iletişim servisi decision, option B) reads one record. E-mail is News' only
channel today.

The same record keeps which notifications of their own Events a person gets
on the phone: [Event notifications](#event-notifications), and whether a
Team's work reaches them by e-mail: [Team work](#team-work). A deployment may
also open the phone to a person's memberships, their account's security and
their Teams' tasks: [Phone notifications](#phone-notifications). They are not News,
and none of the rules on News below is theirs.

It is not a contact consent ([`contact-consents.md`](contact-consents.md)).
Member News needs no consent box: club-wide News and a
person's own teams are on until they turn them off, and every such mail
carries a one-click link that turns its own categories off.

**Transactional mail never reads it**: sign-in codes,
tickets, certificates, team membership, Mail onayı and contact consent
confirmations go whatever the preferences say. Only News sends (the News
audience, [`news-audience.md`](news-audience.md)) and, since [ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md), every
duyuru-stream mail SkyNotify sends to recipients a sender chose (the recipient
question, [`news-audience.md`](news-audience.md#recipients)) are filtered by
it. The recipient question counts every default as on: only the person's
own "off" holds such a mail back.

Code: `internal/commpref`. Table: `communication_preferences`. The open and
click tracking switch lives in the same table ([Tracking](#tracking)).

## Channels

| Channel | State |
|---|---|
| `email` | News' only one today (the table's CHECKs and `commpref.Channels`), and the organizers' messages' |
| `push` | the Event notifications and its master switch ([Event notifications](#event-notifications)) and, where they are on, the [phone notifications](#phone-notifications); no News goes on it |
| `inbox`, `sms` | not yet: each joins by widening the CHECKs and the list together, when it ships |

Every switch below exists once per channel, the master switch included
("no push at all" is a different switch from "no e-mail at all"). The same
`channel` column and CHECK pattern as `contact_consents`.

## Categories

A category is a **source** times a **kind**, plus one master switch per
channel:

| Text form | Meaning |
|---|---|
| `all` | the channel's master switch: off, no duyuru or haber on that channel at all |
| `club:duyuru`, `club:haber` | club-wide mail (the "all Members" audience) |
| `team:<groupId>:duyuru`, `team:<groupId>:haber` | one team's mail; the team is its Keycloak Group id, so renaming or moving it keeps the choice |

A team is a Group `teammail.TeamOf` calls a team's own Group: at least
`/UYELER/<area>/<team>`, not a leader subgroup (`LIDERLER`,
`KOORDINATORLER`), not under a Privileged root.

## Event notifications

What the Events a person has to do with tell them: their own switches, beside
the News ones, with their own channels.

| Category | Which notifications | `email` | `push` |
|---|---|---|---|
| `event:updates` | the Ticket, its cancellation, a place off the waiting list, a changed, cancelled or reinstated Event, door duty, Co-organizers, a published competition result | no switch: the mail always goes | yes |
| `event:reminders` | the Event's reminder, the feedback request and its reminder | no switch: the mail always goes | yes |
| `event:messages` | what the Event's organizers write to its Ticket holders | yes | yes |

- **On until turned off**, for everyone with an account, a Member or not. A row
  is only a person's own choice.
- **Master switches.** `all` on `push` turns every push off; the choices stay
  and are back when it is on again. `all` on `email` is News' and turns no
  Event notification off, an organizer's message neither.
- **The inbox has no switch:** what is sent is always there.
- **No Keycloak read:** no team or membership decides them. A `PUT` of these
  switches alone (push's master switch included) is written while Keycloak does
  not answer; the answer is then `200` with `"partial": true`: `events`,
  `master.push` and `tracking` are read, the teams and the News switches are
  empty. A `PUT` with a News item beside them needs the team tree as before and
  writes all or nothing.
- A combination the table does not have (`event:updates` on `email`, a News
  category on `push`) is `400 communication_preference_invalid`; the database's
  checks refuse it too.
- No unsubscribe link or News audience takes these categories or `push`. The
  recipient question takes the three categories for `push` alone.

**On each send attempt** core reads the preferences for up to 1000 people in
one query (`commpref.Service.EventChannels`). This works without
`COMMUNICATION_PREFERENCE_KEY`. If the read fails, the queue tries again later.
SkyNotify asks again before it sends a push that waited in its own queue
([recipient question](news-audience.md#recipients), `channel: "push"`): the same
switches decide, so the answer is the same.

For the categories above, each recipient of `POST /v1/notifications` gets
`allowed_channels`. The default is `["email", "push"]`. Required e-mail stays
on even when push is off. An organizer's message can have an empty list
(`[]`). Joining the waiting list, a full registration and attendance notices
omit the field. Guest mail goes by address as before.

The key stays the same on a retry. If a preference changed after SkyNotify
accepted the first request, `422 notification.idempotency_key_reused` counts
as sent.

Migration `20261219120000_event_notification_preferences` widens the table's two
checks. The release before reads the new rows and passes over them (its screen,
audience and links are the same with and without them), so an image rollback
needs nothing. The down migration refuses while a person has such a choice.

## Team work

`team:<groupId>:calisma` on `email`: what the Team's workspace tells its own
people: its [tasks](team-workspace.md#task-notifications) and
[the rest of its work](team-workspace.md#work-notifications). It is no News
kind, though it stands beside them on the Team's row.

- **On until turned off**, on the top teams the person is in (a sub-team's
  member is in the team above it). A sub-team has no switch of its own: the
  workspace is the top team's.
- **The e-mail master switch leaves it alone**, and nobody follows a Team by it:
  turning it on or off for any other team is
  `400 communication_preference_team_unknown`. A choice left behind by a former
  member shows the team nowhere; forgetting it (`null`) is always allowed.
- **The inbox has no switch.** Another channel (but `push` for the tasks,
  where [phone notifications](#phone-notifications) are on) is
  `400 communication_preference_invalid`; the database's check refuses it too.
- **On each send** core reads the choice in one query, without Keycloak and
  without `COMMUNICATION_PREFERENCE_KEY` (`commpref.Service.TeamWorkChannels`).
  A read that fails is tried again; nobody's answer is guessed.
- No unsubscribe link, News audience or recipient question on `email` takes it.

Migration `20261222120000_team_task_notices` widens the category check. The
release before runs on it and writes no such row. The down migration refuses
while a person has such a choice.

## Phone notifications

Three more switches, on `push` alone, while `COMMUNICATION_PREFERENCE_PHONE=on`:

| Category | Which notifications go to the phone |
|---|---|
| `account:membership` ("Üyelik ve yetki") | a Team, Group or management membership opened or ended, the warning before the person's own term ends, an app role given or taken |
| `account:security` ("Hesap güvenliği") | a password, passkey, authenticator app, sign-in account or e-mail address changed |
| `team:<groupId>:calisma` | the Team's tasks: assigned, returned, reviewed, due soon, changed |

`event:updates` then also takes the certificate, the award certificate, a
revoked certificate and an entry in a Competition added or removed.

Off (unset), nothing here is there: the screen has no `account` and no
`calisma.push`, a `PUT` or a [recipient question](news-audience.md#recipients)
that names one is `400` as any unknown switch, and every notification is sent
with the body it had. Choices made while it was on stay in the table and are
back when it is on again.

- **On until turned off**, under push's master switch, as the
  [Event notifications](#event-notifications)' push is. Their e-mail and inbox
  item have no switch here; a Team's work keeps its own on `email`.
- `account:*` belongs to everyone with an account and is written without
  Keycloak: while it does not answer, the `PUT` is `200` with `"partial": true`,
  and `account` is there beside `events` and `master.push`.
  `team:<groupId>:calisma` belongs to the Team's own people, on either channel,
  and needs the team tree: while Keycloak does not answer, the `PUT` is
  `503 communication_preference_teams_unavailable` and writes nothing.
- **On each send** the person's switch is read as an Event notification's is,
  and `push` is added to the channels only where it allows it. A read that fails
  is tried again. A security alert keeps its `["email", "inbox"]` and adds
  `push` to it.

**Never on the phone**, whatever a person chooses; `phonePreferences` in
`internal/mail/phone_preference.go` names each, and a test refuses a new type that
is in neither map:

| Notification | Why |
|---|---|
| `account.primary-email-changed` | goes to the address the account no longer has |
| `club.management-term` about somebody else, its lists; `club.privilege-change` | somebody else's change, told to those who watch over it |
| `core.guest-items-linked` | the inbox alone |
| `club.membership-*` | the yearly membership's mails |
| `club.access-review`, `app.problem-reported`, `app.problem-answered` | work, or an answer, that waits in the inbox |
| `news.*` | the News workflow, told by e-mail and inbox |
| `team.meeting.*`, `team.poll.*`, `team.notice.posted`, `team.leader.weekly-digest`, `team.status.reminder` | of a Team's work only the tasks go |
| mails by address alone | no notification |

The joined waiting list, a full registration and the attendance notices are
Event notifications without a push
([Event notifications](#event-notifications)).

**Before turning it on:**

1. Both migrations below are in the database.
2. SkyNotify sends a push of these types, asks the recipient question with these
   categories for one that waited, and its types carry `push`. Until then it
   drops the push, and the switches would promise what does not come.
3. Hesap Merkezi shows the switches: nobody is given a push they cannot turn off.
4. SkyApp's maintainers know of `account` and `calisma.push` in the answer, and
   the app passes over them or shows them.
5. What a task's push says on a locked screen is settled: its title is free text.

To take it back: `COMMUNICATION_PREFERENCE_PHONE=off`. New notifications carry no
`push` for these from then on. A push SkyNotify already has goes while it is less
than a minute old; an older one is asked about first, and core answers `400` for
`account:*` and `team:<groupId>:calisma`: it is not sent, and is over in SkyNotify
by the time it expires (three days at most). One under `event:updates`, a certificate's say,
still goes by the person's own switch. E-mail and the inbox are not touched.

Migration `20261229100000_phone_notification_preferences` widens the category
check and `20261229100100_phone_notification_preferences_validate` validates it. The
release before passes over such rows and writes none, so an image rollback needs
nothing. The down migration refuses while a person has such a choice.

## Values

Only a person's explicit choices are rows. The value of a News category on a
channel is, computed on the Keycloak team tree of the moment and from that
channel's choices only:

1. the channel's master switch off: off (the other rows stay; turned on
   again, every earlier choice is back);
2. else, for a team, the most specific explicit choice of that kind, from
   the team up through the teams above it: a choice on a team covers its
   sub-teams, and a sub-team may be turned off on its own;
3. else the default:

| Source | Default |
|---|---|
| club-wide | on for a Member (anyone in `/UYELER`), off otherwise |
| a team the person is in, a team above one they are in (`TeamOf`'s subtree rule), and every team below those | on |
| any other team | off: following it is the person's own choice |

The default inherits like a choice (Y1: a team's subscriber gets its
sub-teams' News). A WEBLAB member, also one who is in WEBLAB only through
its sub-team FRONT, gets the News of WEBLAB's sub-team BACK by default
(`origin: default`, `from: <WEBLAB's id>`), and may turn BACK off on its
own. An explicit choice on a team above beats a default below it: turning
WEBLAB off turns FRONT off too, unless FRONT has its own choice.

**Hidden teams.** A team is *listed* when its own `public_listing` is
`true`, or, when it has none, when the nearest team above with one says
`true`; a team with `public_listing=false`, or with none anywhere above it,
is *hidden*. A hidden team is off for everyone who is not in it (or in a
team below it), whatever is chosen above it: a WEBLAB member's default, or
a follower's explicit choice on WEBLAB, does not reach a hidden
WEBLAB/PROJEX. Its own members get it on by default like any other team.
It is not shown to anyone else (below), and nobody else can turn it on or
off.

A team that is no longer in the tree is off. A moved sub-team takes its new
parent's choices and defaults and keeps its own choices.

**The tree** is read from Keycloak (one admin call per Group) at most once
a minute and shared by the screen, its changes and the unsubscribe page
(concurrent reads share one). A renamed, moved, re-listed or deleted
team shows within that minute. The daily cleanups read Keycloak afresh.

## Rows

`communication_preferences(user_id, channel, scope, group_id, news_kind, enabled, source, updated_at)`,
one row per `(user_id, channel, scope, group_id, news_kind)` (a unique
constraint with `NULLS NOT DISTINCT`: the master switch and club rows have
NULLs). An Event notification's row is `scope` `event`, its kind (`updates`,
`reminders`, `messages`) in `news_kind`; a phone notification's is `scope`
`account` with `membership` or `security`, or the Team's `calisma` row on `push`.
`source` is where the choice was made: `account_center`,
`unsubscribe_link` or `admin` (no route writes `admin` yet). No address, no
name. `user_id` is the Keycloak subject; it needs no core `users` row (a
Member who never signed in to a core app can still use the link), but a
person being erased or erased gets no new row (a trigger refuses it under
the subject lock account deletion takes).

**Erasure.** Account erasure deletes every row of the person in its own
step, `erase_communication_preferences`, right after `erase_skypass_wallet` and
before the services ([account-lifecycle.md](account-lifecycle.md#durable-erasure-flow)).
No suppression list is kept ([ADR 0051](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0051-core-orchestrates-cross-service-erasure.md)). The step runs whether
preferences are on or off, and a repeat finds nothing.

**Deleted teams.** Once a day (and at startup), core deletes the rows of
every Group id Keycloak no longer has. Each such Group is read again by its
id, and only a "not found" deletes its rows; any other answer stops the run
with nothing deleted. A run deletes nothing, and counts it in
`skylab_communication_preference_team_cleanup_refused_total{reason}`, on a
list it cannot trust: a list without `/UYELER` or one that missed a branch
(a Group's children answered 404 while it was read, or a Group the list did
not hold is still there by its id: `incomplete_list`), or more teams gone
than a quarter of those with rows, and more than five (`too_many_gone`, as
for deleted people below). The next run tries again. Core’s [empty-leaf Group deletion](group-deletion.md) also
leaves preference cleanup to this job; the tree stops offering a deleted Group
within its existing one-minute cache lifetime. With Integration events on
(`EVENTS_ENABLED=true`), Keycloak's admin `GROUP DELETE` on `core.keycloak`
wakes this part of the job at once
([integration-events.md](integration-events.md#corekeycloak-keycloaks-events)):
it reads the whole Group list as the daily run does, with the same checks,
so a deleted Group's sub-Groups, which get no event of their own, go too.
The first event runs it at once; events that come before the next run make
one run, and two runs are at least 30 seconds apart. The
daily run stays.

**Deleted people.** In the same daily run, core asks Keycloak for
every person who has rows, here or in App preferences
([app-preferences.md](app-preferences.md)), and deletes the rows of those
Keycloak answers "not found", in both tables: an account deleted straight
from the Keycloak console, outside the erasure saga, keeps no preference. Any other Keycloak error stops the
run with nothing deleted, and so does a run that finds more than a quarter
of the people (and more than five) gone, which a deletion outside the saga
does not explain (Keycloak answering for another realm, say). It is one
Keycloak read per person with rows, once a day. With Integration events on,
Keycloak's admin `USER DELETE` and account-console `DELETE_ACCOUNT` remove a
person's rows within seconds instead: when core has no erasure request for
the person (that is the saga's, which deletes them in its own step) and
Keycloak answers "not found" for them, the rows (choices, a waiting tracking
withdrawal, the tracking audit trail, App preferences) go in the event's transaction, with the
warning `keycloak_user_deleted_outside_erasure`. The daily run stays.

## API

All bodies are JSON. Errors are `application/problem+json` with a `code`:
`communication_preference_invalid` (400),
`communication_preference_team_unknown` (400),
`communication_preference_person_only` (403),
`communication_preference_subject_inactive` (403),
`communication_preference_follow_members_only` (403),
`communication_preferences_unavailable` (503,
no link key set),
`communication_preference_teams_unavailable` (503 with `Retry-After`,
Keycloak did not answer the tree).

### A signed-in person

No sudo mode. A service account's token is refused (`403`).

- `GET /v1/users/me/communication-preferences` → the Account center's screen
  (`Cache-Control: no-store`):

  ```json
  {
    "channels": ["email"],
    "master": {"email": Cell, "push": Cell},
    "events": {"updates": {"push": Cell}, "reminders": {"push": Cell}, "messages": {"email": Cell, "push": Cell}},
    "club": {"duyuru": {"email": Cell}, "haber": {"email": Cell}},
    "teams": [TeamRow],
    "following": [TeamRow],
    "followable": [{"groupId", "code", "displayName", "path"}]
  }
  ```

  - Every News switch is an object with one `Cell` per channel of `channels`,
    so the screen can show categories times channels; today only `email`.
    `channels` is News' list: `master.push` and the keys of each `events` switch
    are there whatever it says ([Event notifications](#event-notifications)). A
    client passes over a channel or a key it does not know.
  - `Cell` is `{"explicit": true|false|null, "enabled", "origin", "from"?, "effective"}`:
    `explicit` the person's own choice on this switch (null: none),
    `enabled` the switch's value without the channel's master switch (what
    the screen shows, greyed while the master switch is off), `origin` one
    of `explicit`, `inherited` (an explicit choice on the team `from`),
    `default` (with `from` when the default comes from the team above the
    person is in: "üst ekipten"), and `effective` whether the message goes.
    A News switch whose mail [a closed address](#a-closed-address) keeps back
    has `enabled` and `effective` `false`, whatever `explicit` and `origin` say.
  - `TeamRow` is `{"groupId", "code", "displayName", "path", "member", "kinds": {"duyuru": {"email": Cell}, "haber": {"email": Cell}}, "children": [TeamRow]}`.
    On the top teams the person is in, `kinds` also has
    `"calisma": {"email": Cell}` ([Team work](#team-work)), which the master
    switch does not turn off; it is absent everywhere else.
  - Where [phone notifications](#phone-notifications) are on, the answer also has
    `"account": {"membership": {"push": Cell}, "security": {"push": Cell}}` and
    `calisma` a `push` beside its `email`; elsewhere neither key is there.
  - `teams` are the trees of the top teams the person is in, with every
    sub-team they may see: a hidden sub-team they are not in is left out.
  - `following` are the trees of the other teams the person made a choice
    on (on any channel), from the topmost one, hidden sub-teams left out.
    A hidden team the person is not in but has a choice on (left by an old
    link or a former membership) is shown **masked**:
    `{"groupId", "hidden": true, "displayName": "Gizli ekip", "code": "", "path": ""}`,
    its switches off and no children, so the choice can be forgotten
    (`enabled: null`) and the screen names nothing.
  - `followable` are the publicly listed teams (`public_listing=true`) in
    neither list; `[]` for someone who is no Member (only a Member
    follows, below).
- `PUT /v1/users/me/communication-preferences`
  `{"items": [{"category": "team:<groupId>:duyuru", "channel": "email", "enabled": true|false|null}], "tracking": {"enabled": true|false}}`
  (0 to 200 items, each category and channel once, with `tracking` on top
  of the 200; `items`, `tracking` or both) → `200` and the new screen. `tracking` is the open and click
  tracking switch ([Tracking](#tracking)): only `true` or `false`, no
  `null`; `"tracking"` is no category of `items`. An Event notification's
  item has the same form:
  `{"category": "event:messages", "channel": "push", "enabled": false}`, and so
  has a Team's work: `{"category": "team:<groupId>:calisma", "channel": "email", "enabled": false}`.
  `null` forgets the choice (back to what it inherits or its
  default; "unfollow", "reset"). `channel` and `enabled` must be present; a
  channel core does not keep yet is `400`. Turning a team on **or off**
  needs the person to see it: they are in it, or it is listed. A
  hidden team they are not in, a Privileged Group, an area and an id
  that does not exist all answer the same `400
  communication_preference_team_unknown`, so the answer tells nothing of a
  hidden team. **Only a Member follows**: someone in no
  `/UYELER` Group (a guest, a Place user, a former Member) who turns a
  team **on** gets `403 communication_preference_follow_members_only`
  (after the unknown-team check, so it tells nothing of a hidden team); a
  non-Member subscriber is for a later phase, on a Contact consent.
  Turning off and forgetting stay allowed. Rows written before this rule,
  and a former Member's, stay; the News audience leaves every follower who
  is no Member out ([news-audience.md](news-audience.md#candidates)).
  Forgetting is always allowed (a hidden or deleted team's row). All items
  are written in one transaction or none.

### A closed address

Someone without an account gets News too (the year's members), and closes
their address from the mail's link: that record is SkyNotify's, by address, and
it still holds after they open an account with that address. So the screen asks
SkyNotify (`POST /v1/news_sends/address-closure`, core's service account) when
the caller's own addresses were last closed, and shows every News switch that
would send nothing as off. The rule is the News send's own:

- a News category (`duyuru`, `haber`; club-wide or a team's) is off when the
  address was closed after the person last turned **that category** on
  themselves in the Account Center (`turnedOnAt`, [news-audience.md](news-audience.md#answer)),
  or they never did. Turning the switch on ends it for that category: the
  answer to the `PUT` shows it on, and the next News goes. Closed again from a
  mail, it is off again.
- The master switch, the Event notifications and Team work are not the
  record's and stay as they are.
- Only the caller's own addresses are asked about, read from Keycloak for the
  request: the Primary e-mail and their other proven ones. Without a proven
  Primary e-mail nothing is asked; no News goes to them.
- A bounced address is no choice of the person, so it does not turn a switch
  off, and turning a switch on does not lift it. The Account center warns of it
  on its own.
- Nothing is copied: core keeps no closure. It is asked beside the screen's
  other reads; if it is not known within a second (SkyNotify or Keycloak does not
  answer, or SkyNotify is older than the route), the screen is the person's
  choices alone and core logs one `news_address_closure_unknown` line, which
  names nobody.

### The unsubscribe link

`GET|POST /v1/communication-preferences/unsubscribe?t=…`. No sign-in, no cookie, no
redirect: the token is the permission. `internal/commpref`
(`Service.UnsubscribeURL`) makes it for a person, the channel (`email`) and
the categories a mail was sent on, and every POST writes on that channel
only; the audience route gives every recipient their own, and
the recipient question (`POST /v1/audiences/recipients/resolve`,
[ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md), [news-audience.md](news-audience.md#recipients)) every allowed
person theirs for the one category asked, so SkyNotify never holds the key.

- `GET` shows a page naming the categories ("AIRLAB · Duyurular") and
  changes nothing, so a mail scanner that opens the link turns nothing off.
  Its three buttons `POST` the token with `kapsam`: `categories` (only
  these), `sources` (both kinds of every source the link names: "bu
  kaynaktan her şeyi kapat"), `all` (the channel's master switch: "tümünden çık").
  It links to the Account center (`COMMUNICATION_PREFERENCE_ACCOUNT_CENTER_URL`)
  with the link's first category and channel,
  `?kanal=email&kategori=team%3A<groupId>%3Aduyuru`, so the screen can show
  that row first; the token never goes there, the person signs
  in. The confirmation page links the same way.
  When Keycloak does not answer, or a team is gone, the page names it
  "Bir ekip"; the link works the same.
- **One-click (RFC 8058).** Every News mail carries

  ```
  List-Unsubscribe: <https://api.yildizskylab.com/v1/communication-preferences/unsubscribe?t=…>
  List-Unsubscribe-Post: List-Unsubscribe=One-Click
  ```

  The mail client `POST`s `List-Unsubscribe=One-Click` (form-encoded or
  multipart) to that address; core turns off exactly the link's categories
  (writes `enabled=false`, source `unsubscribe_link`) and answers `200 ok`,
  `no-store`. Both headers must be covered by the mail's DKIM signature.
- Repeating a POST answers as the first and leaves the same rows. A person
  being erased or erased writes nothing and is answered as done.
- A token that does not read (changed, cut, another key, a key version not
  in the ring) is `400` (page: "Bağlantı geçersiz"; one-click:
  `invalid link`). No key set is `503`.
- The pages answer with `Cache-Control: no-store`,
  `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY` and a CSP without
  scripts, as the consent pages do. Each client address may open the page
  120 times a minute and POST 600 times a minute (one-click POSTs of a mail
  provider share a few addresses).

**The token.** Unpadded base64url of: the format and, from format 2, the
key version (below), kind (`u`), the channel (a tag; `email` is 1, a tag is
never reused), the person's id (16 bytes), the number of categories (1 to
32) and each category (a tag; a team's Group id with its length), then the
first 16 bytes of an HMAC-SHA256 over all of it under a key derived, for
this purpose only, from the key version that signed it. It carries no
address and does not expire (a mail may be opened years later). Core never
logs it: the error handler logs the path without the query, and these
routes answer pages, not problem documents (which echo the query). The
edge proxy's access log must not keep query strings of this path either.

**The key ring** ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md); the
same rules as SkyNotify's unsubscribe key ring). A link names the key version
that signed it, so a new key does not break the links already mailed:

| Format | Starts with | Signed by |
|---|---|---|
| 1 | `1` | version 1, `COMMUNICATION_PREFERENCE_KEY`. Every link mailed before the ring is one |
| 2 | `2`, then the version (2–255) | `COMMUNICATION_PREFERENCE_KEY_V<n>` |

- New links are signed with `COMMUNICATION_PREFERENCE_KEY_CURRENT`. Unset
  or `1`, core signs format 1, as before the ring: an image from before the
  ring (which reads only format 1) can be rolled back without breaking a
  link. Format 2 appears only after the first new version.
- Every version set reads its own links; the ring is exactly the versions
  set. Format 2 never names version 1.
- **Planned change:** a new `V<n>` is added and `CURRENT` moves to it. The
  old version stays in the ring **for good**: its links keep working (RFC
  8058; CAN-SPAM's at least 30 days).
- **Leak:** the leaked version's variable is removed **at once**, a new
  version becomes `CURRENT`, and core is deployed. Links of that version no
  longer read (`400`); the person turns the category off on the Account
  center instead. Whoever holds a leaked key could otherwise sign a link
  that turns off someone else's categories. Version 1 leaked is
  `COMMUNICATION_PREFERENCE_KEY` removed.
- A version number is never given to another key, and two versions never
  hold the same key.
- The nightly secret rotator never turns these keys: a new version is
  written only by an operator script, the old ones kept.

## Tracking

SkyNotify can record whether a person opened a mail and which link they
clicked (open and click tracking, [ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md); skynotify-backend README "Açılma
ve tıklama takibi"). SkyNotify's
flags decide which mail is tracked (`SKYNOTIFY_TRACKING`,
`SKYNOTIFY_TRACKING_OPERATOR`, `SKYNOTIFY_TRACKING_SYSTEM`).

**Every mail is tracked ([ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)).** A person's
objection, not being a Member and having no account no longer stop
tracking. Core says no only for an inactive account, and for everyone while
the operator's brake is on. The Account center has no tracking switch any
more.

**The mode.** `COMMUNICATION_TRACKING_MODE` is the operator's switch, not a
personal preference:

| Mode | Core lets SkyNotify track |
|---|---|
| `opt_out` (default, unset) | every active account |
| `opt_in` | no one (the brake; reason `tracking_off`) |

Any other value stops core at startup; the names are the ones from before
every mail was tracked (2026-11-24), kept so a deployment's value still reads. Startup logs the mode, with a
`WARNING` while the brake is on.

**The screen (one release of compatibility).** `GET` and `PUT
/v1/users/me/communication-preferences` still answer `"tracking":
{"enabled", "effective", "mode"}` so an older Account center keeps working.
`enabled` and `effective` are both the mode's (`true` under `opt_out`,
`false` under `opt_in`), whatever the person's old row says, Member or not:
the signed-in person is active, so this is the truth about them. A `PUT`
still takes `"tracking": {"enabled": true|false}` (anything else `400`, as
before) and ignores it: no row, no audit row, no withdrawal. A `PUT` that
carries only `tracking` reads the screen as `GET` does; while Keycloak does
not answer it is `200` with `"partial": true` and no team or News switch. A
`PUT` with `items` writes them as before. The field and the `PUT` key go in
a later release.

**Whom SkyNotify may track.** SkyNotify asks before it queues a tracked send:

```
POST /v1/communication-preferences/tracking/resolve
Authorization: Bearer <SkyNotify's service account token>

{"subs": ["7d3c1f6e-0b9a-4c55-9a51-3f4d2b8e6a10", …]}
```

→ `200 {"results": [{"sub", "allowed": true|false, "reason": "inactive"|"tracking_off"|null}]}`,
every `sub` asked exactly once, in the order asked (`Cache-Control:
no-store`). At most 1000 subs, each a lower-case hyphenated UUID, once;
`{"subs": []}` answers `[]`. The first rule that fails is the reason:

1. `tracking_off`: the brake (`opt_in`), for everyone. It reads neither
   Keycloak nor the accounts, so it holds while Keycloak does not answer;
2. `inactive`: the erased subject, an account core holds as being erased or
   erased, or a club member Keycloak has disabled (the snapshot holds the
   club's members only, so a disabled non-Member is not seen and is
   allowed; known case, kept on purpose).

Before 2026-11-24 core also said `preference_off` and `not_member`; it no longer
does. It reads the News audience's snapshot of the `/UYELER` tree (30 s)
and needs no `COMMUNICATION_PREFERENCE_KEY`. Only a service account with
core's client role `communication-preferences:read` (SkyNotify's,
`skynotify-backend`) may call it, an application permission as Microsoft
Graph's: a person's token is `403
tracking_resolve_service_only` whatever it carries, a service account
without the role `403 tracking_resolve_role_missing`. A body core cannot
read is `400 tracking_resolve_invalid`; Keycloak not answering the tree is
`503 tracking_resolve_directory_unavailable` with `Retry-After`; past 600
requests a minute per service client (`azp`) in each core process `429
tracking_resolve_rate_limited` with `Retry-After`. The log
line `tracking_resolve` carries counts (`inactive`, `tracking_off`), never a
sub.

**Service routes.** The routes another service calls (this one, the
recipient question, a person's Teams, the club members') are public `/v1`
routes guarded by an application permission ([ADR 0101](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0101-service-to-service-endpoints-are-public-v1-routes-guarded-by-application-permissions.md)): a service account's
token with one of core's client roles, a person's token refused whatever it
carries. The callers still reach core over the Docker network ([ADR 0016](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0016-ingress-vs-internal-dns.md));
through the public edge a request without a token is `401`. Core has no
`/internal` route any more.

**What was kept from before 2026-11-24.** Nothing is deleted by this change:

- the old rows (`communication_preferences`, `scope = 'tracking'`) stay and
  are read by nothing;
- the audit trail `communication_tracking_changes(user_id, enabled,
  previous, source, changed_at)` gets no new row; its rows are still
  deleted 3 years after their change by the retention sweep's
  `tracking_changes_age` ([retention-sweep.md](retention-sweep.md));
- the outbox `communication_tracking_withdrawals` gets no new row, and the
  worker that sent its rows to SkyNotify (`PUT
  /v1/tracking-withdrawals/{sub}`, `/internal/v1/…` before [ADR 0101](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0101-service-to-service-endpoints-are-public-v1-routes-guarded-by-application-permissions.md)) is no
  longer started:
  `COMMUNICATION_TRACKING_WITHDRAWAL_URL` is not read and the
  `skylab_tracking_withdrawal_*` metrics are gone. A row still waiting
  there stays. SkyNotify's route answers success for one release and deletes
  nothing.

**Erasure.** The step `erase_communication_preferences` still deletes the
person's old row, their waiting withdrawal and their audit trail; SkyNotify
deletes its tracking data in its own erasure step
([account-erasure-command.md](account-erasure-command.md)).

## Settings

| Variable | |
|---|---|
| `COMMUNICATION_PREFERENCE_KEY` | key version 1: 32 random bytes, unpadded base64url (OpenBao reference, set by a wizard). Its own key, not `CONTACT_CONSENT_KEY` (which stays unset in production until the retention sweep runs). Never changed in place: a new key is a new version ([the key ring](#the-unsubscribe-link)) |
| `COMMUNICATION_PREFERENCE_KEY_V<n>` | key version `n` (2–255), the same form, each its own OpenBao reference. `COMMUNICATION_PREFERENCE_KEY_V1` is not read: version 1 is the variable above. No version set at all: off, every route above `503` |
| `COMMUNICATION_PREFERENCE_KEY_CURRENT` | the version new links are signed with, 1–255; unset: 1. It must name a version that is set |
| `PUBLIC_API_ORIGIN` | required with the key: where the links point |
| `COMMUNICATION_PREFERENCE_ACCOUNT_CENTER_URL` | the Account center page the unsubscribe page links to; unset: `https://my.yildizskylab.com` |
| `COMMUNICATION_TRACKING_MODE` | `opt_out` (unset: every active account is tracked) or `opt_in` (the brake: no one is) ([Tracking](#tracking)); anything else stops core |
| `COMMUNICATION_TRACKING_WITHDRAWAL_URL` | Not read since 2026-11-24 (the withdrawal worker is not started, [Tracking](#tracking)); a value left set does nothing |

A current version that is not set, a newer version without `CURRENT`, a key
that is not 32 bytes, `_V1`, or two versions holding the same key stop core
at startup (all of core, not only the preferences: a configuration error,
fail fast); the error names the variable, never a value. Core never falls
back to another version.

Startup logs `communication preferences: on|off` with the key versions and
the current one (never a key), and `communication tracking: mode …`
(a `WARNING` while the brake is on).
