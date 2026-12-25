SET LOCAL lock_timeout = '5s';

-- The mail that asks last year's members to renew
-- (docs/club-membership.md "The renewal mail").

-- Whose mail for a year went: membership_id is the person's record of the
-- year before, season_id the year to renew for. mail_outbox forgets its
-- settled rows; a person is mailed once for a year all the same.
CREATE TABLE IF NOT EXISTS club_membership_renewal_mails (
    membership_id UUID NOT NULL REFERENCES club_memberships (id) ON DELETE RESTRICT,
    season_id UUID NOT NULL REFERENCES seasons (id) ON DELETE RESTRICT,
    sent_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (season_id, membership_id)
);

-- When it was last sent and to how many, and the digest of that request's
-- Idempotency-Key.
ALTER TABLE seasons
    ADD COLUMN IF NOT EXISTS membership_renewal_sent_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS membership_renewal_sent_count INTEGER,
    ADD COLUMN IF NOT EXISTS membership_renewal_request_hash TEXT;

-- club_membership_renewal, ref: the club_memberships row of the year before.
-- The checks are NOT VALID (no scan under the ALTER's lock); 20261226100100
-- validates them.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice', 'guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed',
        'team_meeting_reminder', 'team_meeting_changed', 'team_minutes_published', 'team_task_due_soon',
        'team_task_changed', 'team_poll_opened', 'team_poll_closing', 'team_notice_posted', 'team_weekly_digest',
        'team_status_reminder', 'competition_result_published',
        'club_membership_recorded', 'club_membership_cancelled', 'club_membership_renewal')) NOT VALID;

-- The Team audit record takes club_membership.renewal_mail: who sent it. Its
-- target is neither a Group nor a person, as club_membership.year's.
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
    OR action IN ('event.message.send', 'event.message.cancel', 'club_membership.year', 'club_membership.renewal_mail')) NOT VALID;

-- squawk-ignore ban-drop-constraint -- the wider group_path check replaces it in the same transaction; every row there is holds it
ALTER TABLE team_audit_records DROP CONSTRAINT IF EXISTS team_audit_records_group_path_check;
ALTER TABLE team_audit_records ADD CONSTRAINT team_audit_records_group_path_check CHECK (
    (action NOT LIKE 'user.%' AND action NOT LIKE 'keycloak.%'
        AND action NOT IN ('club_membership.year', 'club_membership.renewal_mail')
        AND group_path LIKE '/%' AND char_length(group_path) <= 1024
        AND ((action NOT LIKE 'co_organizer.%' AND action NOT IN ('event.message.send', 'event.message.cancel'))
            OR group_id IS NOT NULL))
    OR (action IN ('app.assign', 'app.unassign') AND group_path = '' AND group_id IS NULL)
    OR ((action LIKE 'user.%' OR action LIKE 'keycloak.%' OR action IN ('club_membership.year', 'club_membership.renewal_mail'))
        AND group_path = '' AND group_id IS NULL)
    OR ((action LIKE 'co_organizer.%' OR action IN ('event.message.send', 'event.message.cancel'))
        AND group_path = '' AND group_id IS NULL)) NOT VALID;
