# Deleting an empty Group

The management panel previously created Groups but offered no delete action,
and core had no Group DELETE route. `DELETE /v1/groups/{groupId}` now removes
an **empty leaf**, identified by its exact Keycloak id. A successful request is
204; another request for that id is 404, as for an unknown Group. It never
removes members, descendants, roles or domain records to make a deletion pass.

## Who and what

Core's existing `TypeGroup` / `Delete` authorization decides first, before a
directory read. This is the same Privileged `groups:manage` / `group.write`
route family as creating and editing a Group; a reader-only DK cannot delete
here, and a Leader only a Sub-team, as below.

A custom Group such as `/TANISMAYEMEGIGRUBU`, or an empty Team leaf, may be
deleted only after these fresh checks pass:

- No member and no subgroup. Remove or move them explicitly first.
- No live core Owner team reference: Events, certificates, certificate templates
  or Owner team template bindings, including archived/deleted records.
- No role mapped to the target, including app roles. No protected realm/admin/
  unclassified role on the target or any ancestor. The same GroupProtection
  classifier is used without its cache. A fresh role-visibility canary also
  requires a visible known admin client-role mapping on an existing Privileged
  root; a root’s realm role alone cannot prove client mappings are readable.
- The parent-id chain agrees with the paths, with no slash in a name or cycle.
- It is not a reserved/Leader Group, below a system/Leader container, a Privileged root, an ancestor or descendant
  of a Privileged root, an Area, or any Group in the `/ROLLER` tree.

**A Team** ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md); only while `TEAM_DELEGATION` is on, off a
Team is an empty leaf like any Group and `409 not_empty` stands): the same
route deletes a Team with every Group under it when all of them are Sub-teams or Leader groups (a Leader
group with a Group under it, or any other Group, refuses), nobody is in any
of them (Leader groups included; `not_empty` counts the members and the
Groups under it), none maps a role or is protected, and core's records name
none of their codes, the problem report app register included
(`code_in_use` with `records`, the kinds). Codes are
compared and retired blanks aside (a name from before the Team code rule
may carry them). Every code given up is retired in the first turn, Leader
groups' aside; the second
turn refuses (`group_tree_mismatch`) when the set of codes changed in
between. Privileged deletes any Team so, top Teams included; a Leader (team
delegation on) only a Sub-team they manage strictly, decided again inside
each turn ([team-delegation.md](team-delegation.md#team-structure)).

The target's name alone never grants permission or makes it safe to delete.
The frontend uses core's `group.write`, asks for confirmation and displays core's
refusal inside that dialog. It neither retries automatically nor cascades.

## Audit, retirement and races

The existing AuditedDirectory opens **one pending `team.delete` record before
any retirement**. It records the id, path and code before deletion. No audit
row means no retirement and no Keycloak DELETE.

The existing `core.group_names` transaction advisory lock is taken twice:

1. Re-read the exact id, name, path, parent chain, protection, members, children
   and live references; retire the code with reason `deleted` and commit.
2. Re-read all checks again for that same id/name/path, then issue Keycloak's
   DELETE while holding the lock. A changed Group is refused; reload it first.

The first commit keeps the code unavailable even if Keycloak's result is lost
or the process stops. A retired code is deliberately distinct from a **live
reference**: retirement does not prevent retrying deletion of the same Group.
An unsuccessful deletion can therefore leave a live Group with a permanently
reserved code. Its existing members and access do not change. The record is
finished as `ok`/`failed`, or left `pending` when the outcome is uncertain, as
for other audited directory writes. No new state machine is introduced.

| Failure point | Group | Code | Audit / retry |
|---|---|---|---|
| Authorization or first guard | remains | no new retirement | refusal; fix the stated condition |
| Audit Begin | remains | no new retirement | 503; no directory mutation |
| First retirement commit fails | remains | possibly committed; never issue DELETE | error; inspect/retry |
| Between turns: member/child/role/ref/name/path changes | remains | retired | refusal; reload/fix condition, retry |
| Keycloak refuses DELETE | remains | retired | failed; same id may retry |
| Timeout, controlled abort or response loss | may be gone | retired | pending; read by id before retry |
| DELETE succeeds, second commit or audit Finish fails | gone | retired | pending/error; a new DELETE sees 404 |
| Success | gone | retired | ok; code cannot be reused |

Core creates/renames, delegated membership writes, and now Privileged member
adds and role mapping changes use this same lock. A create-child/member-add/
role-write cannot enter between the final check and DELETE; when deletion wins,
the waiting write sees the missing Group. No lock is nested. The in-process
queue and bounded PostgreSQL lock wait remain those of the existing ledger.
Overage and delegation caches are invalidated even for an uncertain DELETE.

Keycloak console/import operations do not take this core lock. Neither do other
domain writers that create Owner team records. Reference checks are fresh, but
are not a global transaction across those systems. The durable retired code
prevents a later Group from claiming that code even if such a reference races.

## Preferences and notices

Communication preferences use the Group id. The existing tree cache reflects
its removal within one minute; the startup/daily cleanup removes orphan rows
([communication-preferences.md](communication-preferences.md)). No preferences
are transferred to another Group and no account is erased. Since deletion
requires no members and changes no role mappings, it sends no membership or
privilege-change mail. Existing queued notices retain their existing contract.

## What a deletion leaves in core

A Group deleted in Keycloak, by core or from the Keycloak console, leaves
these behind (Keycloak's admin `GROUP DELETE` event, when Integration events
are on, is heard only by the preference cleanup):

| Data | Keyed by | When the Group is gone | On the event |
|---|---|---|---|
| `communication_preferences` (team scope) | `group_id` | orphan rows; the daily cleanup deletes them | the cleanup's deleted teams part runs at once |
| `events`, `certificates`, `certificate_templates` `owner_team`; template bindings | team code | business records, kept; core refuses its own deletion while they refer to it; a console deletion leaves them without owner, the code kept by [team-codes.md](team-codes.md) rule 3 | untouched |
| `retired_team_codes` | code, `group_id` | retired (`deleted`) by core's deletion; not by a console deletion (the event carries no name) | untouched |
| `team_audit_records` | `group_id`, `group_path` | audit trail | untouched |
| `team_membership_mails`, `privilege_notice_mails` | `group_path` | pending notices (at most 72 hours), their contract above | untouched |
| `access_review_items` | `group_id`, `group_path` | an open review's items are marked `gone` by the daily comparison ([access-reviews.md](access-reviews.md#items)); all are deleted 30 days after the review closed | untouched |
| `management_membership_terms`, `management_term_mails` | `group_id`, `group_path` | open terms are ended by the next daily run ([management-membership-terms.md](management-membership-terms.md)); pending term mails (at most 72 hours) name the Group by its path | untouched |
| `team_invitations` | `group_id`, `group_path` | a mail still queued ends its invitation as `void` after an hour; the others wait until their last day and can be revoked by their inviter ([team-invitations.md](team-invitations.md)) | untouched |
| `access_requests` | `group_id`, `group_path` | a waiting one ends as `void` when it is next read, else on its last day ([access-requests.md](access-requests.md)) | untouched |
| `TeamTree`, `OverageGroups`, `TeamDelegation` caches | in process | refreshed within a minute | not emptied: competing consumers give the event to one replica only |
| Delegation ([ADR 0065](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0065-team-leaders-manage-their-subtree-through-core.md)): Leader sub-Groups, app role mappings, team profile attributes | Keycloak | gone with the Group | nothing in core |

## Validation and local operation

The tests cover authorization, structural and role protections, member/child/
reference refusals, malformed trees, audit unavailability, between-turn changes,
retry, code reuse and serialization of child/member/role writes. The Keycloak
adapter test checks the exact Admin REST DELETE endpoint with a local HTTP
fixture. PostgreSQL tests use the real ledger and audit tables, including
retirement surviving a timeout, refusal, controlled abort, second commit
cancellation and audit Finish failure. This is no claim of an actual OS crash
or a live Keycloak integration test.

CI uses the existing disposable PostgreSQL fixture. For a **fresh disposable
native database only**, `CORE_GROUP_DELETE_TEST_POSTGRES_URL` can replace that
fixture for `TestGroupDeletePostgresDurableRetirement`; migrations are applied.
Do not point it at an existing/shared database.

For the user's `TANISMAYEMEGIGRUBU`, deletion is a separate operational step:
verify its exact id/path, direct members, descendants, mapped/inherited roles
and Owner team references through authorized read-only access first. After the
backend and frontend changes are reviewed and released, use its Group card's
**Grubu sil**, confirm that same target, then verify the id returns 404 and its
`team.delete` audit outcome. A matching name alone is insufficient. No real
Group was read or deleted by the development tests, and no release is included
in these changes.
