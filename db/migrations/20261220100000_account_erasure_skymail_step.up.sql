SET LOCAL lock_timeout = '5s';

-- SkyMail, the club's shared mailbox, gets a step of its own. The service
-- registry in internal/erasure/config.go determines the execution order.
--
-- The name was the notification service's step until it became SkyNotify
-- when 20261125210000 renamed those rows to erase_skynotify, so no
-- row under this name is SkyNotify's. That rename's rollback file
-- (db/tasima/skynotify-geri.sql) does not apply after this version.
ALTER TABLE account_deletion_steps
    -- squawk-ignore ban-drop-constraint -- The same statement restores all prior steps and adds erase_skymail.
    DROP CONSTRAINT IF EXISTS account_deletion_steps_step_check,
    ADD CONSTRAINT account_deletion_steps_step_check
        CHECK (step IN (
            'disable_identity', 'logout_sessions',
            'erase_skynotify', 'erase_cms', 'erase_forms', 'erase_skymail',
            'erase_contact_consents', 'erase_skypass_wallet', 'erase_communication_preferences',
            'erase_app_preferences',
            'anonymize_core', 'erase_profile_media', 'erase_staged_uploads', 'delete_identity'
        )) NOT VALID;
