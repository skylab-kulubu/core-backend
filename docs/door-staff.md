# An Event's door staff

`doorStaffIds` on the Event names the people who work its door
([venue-entry.md](venue-entry.md)): who may assign them
(`viewer.can["event.assignDoorStaff"]`: the Owner team's Leaders, ADMIN,
YK) reads and writes the list (`PATCH /v1/events/{id}`, the whole list), and
nobody else sees it. A person added is told
([door-staff-mail.md](door-staff-mail.md)); a person to add is found with
`GET /v1/events/{eventId}/assignable-users?q=`.

## Adding a person who never signed in

`assignable-users` also finds people of the club directory (Keycloak) core
has no account row for: they never signed in here. Creating the Event, or
adding them with `PATCH`, opens their row from the directory first, as
adding a participant does (`POST /v1/events/{eventId}/applications/users/{userId}`),
and only for a caller who may assign the door staff. An update opens it
before it reads the Event it writes, so a slow directory never undoes what
someone else saved meanwhile.

A new person with no active account (none in the directory either, being
erased, or erased) refuses the whole write: `400 door_staff_invalid` with
`userId` (whom to take off the list) and `reason: "inactive_person"`. A
person already on the list stays whatever their account became, and never
refuses the Event's other changes. A directory that cannot be read is `503
directory_unavailable`.

## Their names

`GET /v1/events/{eventId}/door-staff`: the same people, in the order of
`doorStaffIds` (by id, not by when they were assigned: a screen sorts them
by name itself), with what a door staff screen shows of them and nothing
more.

```json
{
  "items": [
    {"id": "…", "name": "Elif Kaya", "email": "elif@example.com", "status": "active", "profilePictureUrl": "https://…"},
    {"id": "…", "name": "Silinmiş kullanıcı", "status": "deletion_pending"},
    {"id": "…", "name": ""}
  ]
}
```

- `name` is the account's first and last name, never an e-mail.
- `email` is an active account's e-mail: it tells two people of one name
  apart. Only this list carries it, so only who may change the list reads
  it; the door staff's own reads ([door-staff-stats.md](door-staff-stats.md))
  never do.
- An account being erased or erased: "Silinmiş kullanıcı", its `status`
  (`deletion_pending`, `deleted`), no e-mail and no picture. An id core has
  no account row of: `name` empty, no `status`, no e-mail.
- `profilePictureUrl` is the profile picture's address under the configured
  Media base, left out without one.
- The same readers as `doorStaffIds`: `403` to anyone else (DK and the
  door staff themselves included), `404` for an Event that does not exist
  or a draft the caller may not see. `Cache-Control: no-store`.

The panel read each id with `GET /v1/users/{id}` before; that route needs
`users:read` or more, which leading a Team does not give.
