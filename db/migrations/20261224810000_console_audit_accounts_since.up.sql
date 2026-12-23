-- Since when a person is told that their password was reset or a credential
-- of theirs removed in Keycloak's console (docs/console-audit.md), in epoch
-- milliseconds as event_time is; NULL while nobody is told. What happened
-- before it is never told.
--
-- Expand only: the release before this one leaves the column as it is.
SET LOCAL lock_timeout = '5s';

ALTER TABLE console_audit_cursor ADD COLUMN IF NOT EXISTS accounts_since BIGINT
    CONSTRAINT console_audit_cursor_accounts_since_check CHECK (accounts_since > 0);
