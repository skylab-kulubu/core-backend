SET LOCAL lock_timeout = '5s';

-- club_membership_recorded and club_membership_cancelled tell a person of
-- their yearly club membership (docs/club-membership.md "Mails"); ref: the
-- club_memberships row.
--
-- competition_result_published is another change's kind (20261224910000). It
-- is listed so that neither check drops the other's, whichever comes first.
--
-- NOT VALID (no scan under the ALTER's lock); 20261225110100 validates it.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice', 'guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed',
        'team_meeting_reminder', 'team_meeting_changed', 'team_minutes_published', 'team_task_due_soon',
        'team_task_changed', 'team_poll_opened', 'team_poll_closing', 'team_notice_posted', 'team_weekly_digest',
        'team_status_reminder', 'competition_result_published',
        'club_membership_recorded', 'club_membership_cancelled')) NOT VALID;
