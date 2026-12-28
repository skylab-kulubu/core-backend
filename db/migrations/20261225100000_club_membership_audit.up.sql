SET LOCAL lock_timeout = '5s';

-- The Team audit record takes club_membership.year: a year's club membership
-- settings changed (docs/club-membership.md). Its target is neither a Group
-- nor a person. Every row there is holds the wider checks: they are NOT VALID
-- (no scan under the ALTER's lock), new and changed rows are checked.
-- 20261225100100 validates them in a transaction of its own.
-- squawk-ignore ban-drop-constraint -- the wider action check replaces it in the same transaction; every row there is holds it
ALTER TABLE team_audit_records DROP CONSTRAINT IF EXISTS team_audit_records_action_check;
ALTER TABLE team_audit_records ADD CONSTRAINT team_audit_records_action_check CHECK (action IN (
    'member.add', 'member.remove', 'leader.add', 'leader.remove',
    'team.create', 'team.code', 'team.profile', 'team.move', 'team.delete',
    'group.roles', 'group.attributes', 'app.assign', 'app.unassign',
    'membership.term.extend', 'membership.term.handover', 'membership.term.expired',
    'ticket.resend', 'ticket.link.renew', 'ticket.cancel', 'ticket.restore', 'ticket.promote',
    'ticket.import', 'ticket.import.preview', 'ticket.walk_in', 'ticket.export', 'workspace.export',
    'raffle.draw', 'raffle.forfeit', 'event.message.send', 'event.message.cancel',
    'co_organizer.add', 'co_organizer.remove', 'co_organizer.change',
    'club_membership.year',
    'user.enable', 'user.disable', 'user.password.set', 'user.password.mail',
    'user.email.change', 'user.email.verify', 'user.email.mail', 'user.email.primary',
    'user.required_actions', 'user.credential.remove', 'user.idp.unlink',
    'user.lockout.clear', 'user.profile', 'user.roles',
    'keycloak.client', 'keycloak.role')) NOT VALID;

-- squawk-ignore ban-drop-constraint -- the wider group_id check replaces it in the same transaction; every row there is holds it
ALTER TABLE team_audit_records DROP CONSTRAINT IF EXISTS team_audit_records_group_id_check;
ALTER TABLE team_audit_records ADD CONSTRAINT team_audit_records_group_id_check CHECK (
    group_id IS NOT NULL
    OR (action = 'team.create' AND outcome <> 'ok')
    OR (action IN ('app.assign', 'app.unassign') AND target_user_id IS NOT NULL)
    OR (action LIKE 'user.%' AND target_user_id IS NOT NULL)
    OR action LIKE 'keycloak.%'
    OR action LIKE 'co_organizer.%'
    OR action IN ('event.message.send', 'event.message.cancel', 'club_membership.year')) NOT VALID;

-- squawk-ignore ban-drop-constraint -- the wider group_path check replaces it in the same transaction; every row there is holds it
ALTER TABLE team_audit_records DROP CONSTRAINT IF EXISTS team_audit_records_group_path_check;
ALTER TABLE team_audit_records ADD CONSTRAINT team_audit_records_group_path_check CHECK (
    (action NOT LIKE 'user.%' AND action NOT LIKE 'keycloak.%' AND action <> 'club_membership.year'
        AND group_path LIKE '/%' AND char_length(group_path) <= 1024
        AND ((action NOT LIKE 'co_organizer.%' AND action NOT IN ('event.message.send', 'event.message.cancel'))
            OR group_id IS NOT NULL))
    OR (action IN ('app.assign', 'app.unassign') AND group_path = '' AND group_id IS NULL)
    OR ((action LIKE 'user.%' OR action LIKE 'keycloak.%' OR action = 'club_membership.year')
        AND group_path = '' AND group_id IS NULL)
    OR ((action LIKE 'co_organizer.%' OR action IN ('event.message.send', 'event.message.cancel'))
        AND group_path = '' AND group_id IS NULL)) NOT VALID;
