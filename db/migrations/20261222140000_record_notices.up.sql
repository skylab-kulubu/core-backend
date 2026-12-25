SET LOCAL lock_timeout = '5s';

-- A person is told what others did to their own records (docs/record-notices.md):
-- guest_items_linked, guest Tickets and certificates linked to their account
-- (ref: the account); app_role_changed, an app role given to them or taken
-- back (ref: the Team audit row); certificate_revoked (ref: the certificate);
-- competition_entry_added and competition_entry_removed (ref: the
-- competitor). The five kinds come at once so that this check is rewritten
-- once.
--
-- Every row there is holds the wider check: it is NOT VALID (no scan under
-- the ALTER's lock) and 20261222141000 validates it.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice', 'guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed')) NOT VALID;
