SET LOCAL lock_timeout = '5s';

-- The Team audit record takes workspace.export: a Team's attendance matrix
-- or task table downloaded (docs/team-workspace.md "Report"). Every row
-- there is holds the wider check: it is NOT VALID (no scan under the
-- ALTER's lock), new and changed rows are checked. 20261222201000 validates
-- it in a transaction of its own.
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
    'user.enable', 'user.disable', 'user.password.set', 'user.password.mail',
    'user.email.change', 'user.email.verify', 'user.email.mail', 'user.email.primary',
    'user.required_actions', 'user.credential.remove', 'user.idp.unlink',
    'user.lockout.clear', 'user.profile', 'user.roles',
    'keycloak.client', 'keycloak.role')) NOT VALID;
