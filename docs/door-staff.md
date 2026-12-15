# An Event's door staff

`doorStaffIds` on the Event names the people who work its door
([venue-entry.md](venue-entry.md)): who may assign them
(`viewer.can["event.assignDoorStaff"]`: the Owner team's Leaders, ADMIN,
YK) reads and writes the list (`PATCH /v1/events/{id}`, the whole list), and
nobody else sees it. A person added is told
([door-staff-mail.md](door-staff-mail.md)); a person to add is found with
`GET /v1/events/{eventId}/assignable-users?q=`.

## Their names

`GET /v1/events/{eventId}/door-staff`: the same people, in the order of
`doorStaffIds` (by id, not by when they were assigned: a screen sorts them
by name itself), with what a door staff screen shows of them and nothing
more.

```json
{
  "items": [
    {"id": "…", "name": "Elif Kaya", "status": "active", "profilePictureUrl": "https://…"},
    {"id": "…", "name": "Silinmiş kullanıcı", "status": "deletion_pending"},
    {"id": "…", "name": ""}
  ]
}
```

- `name` is the account's first and last name, never an e-mail.
- An account being erased or erased: "Silinmiş kullanıcı", its `status`
  (`deletion_pending`, `deleted`), no picture. An id core has no account row of: `name` empty, no `status`.
- `profilePictureUrl` is the profile picture's address under the configured
  Media base, left out without one.
- The same readers as `doorStaffIds`: `403` to anyone else (DK and the
  door staff themselves included), `404` for an Event that does not exist
  or a draft the caller may not see. `Cache-Control: no-store`.

The panel read each id with `GET /v1/users/{id}` before; that route needs
`users:read` or more, which leading a Team does not give.
