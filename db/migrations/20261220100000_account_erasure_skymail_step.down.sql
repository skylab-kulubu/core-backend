SET LOCAL lock_timeout = '5s';

-- Forward-only once the step has run: its checkpoint is completion proof that
-- must be kept for at least three years. Ship a forward repair instead.
LOCK TABLE account_deletion_steps IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM account_deletion_steps WHERE step = 'erase_skymail') THEN
        RAISE EXCEPTION 'erase_skymail checkpoints are completion proof; ship a forward repair instead';
    END IF;
END
$$;

ALTER TABLE account_deletion_steps
    DROP CONSTRAINT IF EXISTS account_deletion_steps_step_check,
    ADD CONSTRAINT account_deletion_steps_step_check
        CHECK (step IN (
            'disable_identity', 'logout_sessions',
            'erase_skynotify', 'erase_cms', 'erase_forms',
            'erase_contact_consents', 'erase_skypass_wallet', 'erase_communication_preferences',
            'erase_app_preferences',
            'anonymize_core', 'erase_profile_media', 'erase_staged_uploads', 'delete_identity'
        ));
