SET LOCAL lock_timeout = '5s';

-- SkyMail, the club's shared mailbox (ADR-0100, skymail-backend), gets
-- core's Erasure command in a service step of its own, erase_skymail
-- (ADR-0051; its registry entry in internal/erasure/config.go). The order
-- of the list below is not the saga's order.
--
-- The name was the notification service's step until it became SkyNotify
-- (ADR 0091): 20261125210000 renamed those rows to erase_skynotify, so no
-- row under this name is SkyNotify's. That rename's rollback file
-- (db/tasima/skynotify-geri.sql) does not apply after this version.
ALTER TABLE account_deletion_steps
    DROP CONSTRAINT IF EXISTS account_deletion_steps_step_check,
    ADD CONSTRAINT account_deletion_steps_step_check
        CHECK (step IN (
            'disable_identity', 'logout_sessions',
            'erase_skynotify', 'erase_cms', 'erase_forms', 'erase_skymail',
            'erase_contact_consents', 'erase_skypass_wallet', 'erase_communication_preferences',
            'erase_app_preferences',
            'anonymize_core', 'erase_profile_media', 'erase_staged_uploads', 'delete_identity'
        ));
