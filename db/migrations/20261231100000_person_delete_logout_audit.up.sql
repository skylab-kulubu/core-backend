SET LOCAL lock_timeout = '5s';

-- The Team audit record takes user.delete (a person's erasure asked for by
-- someone else) and user.logout (every session of theirs ended):
-- docs/user-accounts.md. The Group and target checks take any user.* action.
-- The check only widens and is NOT VALID (no scan under the ALTER's lock);
-- 20261231100100 validates it.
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
    'club_membership.year', 'club_membership.renewal_mail',
    'user.enable', 'user.disable', 'user.password.set', 'user.password.mail',
    'user.email.change', 'user.email.verify', 'user.email.mail', 'user.email.primary',
    'user.required_actions', 'user.credential.remove', 'user.idp.unlink',
    'user.lockout.clear', 'user.profile', 'user.roles', 'user.delete', 'user.logout',
    'keycloak.client', 'keycloak.role')) NOT VALID;
