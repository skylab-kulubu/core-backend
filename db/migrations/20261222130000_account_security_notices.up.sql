-- Account security notices (docs/account-security-notices.md): a person is
-- told when their password, passkey, authenticator app or e-mail address
-- changes, whoever changed it.
--
-- Expand only: the release before this one neither reads nor writes these
-- tables.
SET LOCAL lock_timeout = '5s';

-- One row per mail_outbox row of kind security_notice. It says what changed
-- by a code; the texts are core's. The mail_outbox clean-up deletes it once
-- that row settled.
CREATE TABLE IF NOT EXISTS account_security_notices (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL,
    change TEXT NOT NULL CHECK (change ~ '^[a-z][a-z_]{0,63}$'),
    -- The address the Primary e-mail was. Only the notice that goes to that
    -- address holds it.
    previous_email TEXT CHECK (previous_email <> ''),
    occurred_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS account_security_notices_user_idx ON account_security_notices (user_id);

-- The addresses a person's account had when core last looked: Keycloak's
-- events do not say what an address was, and users.email follows the
-- person's tokens. The Personal e-mail is only compared, so only a digest of
-- it is kept ('' without one).
CREATE TABLE IF NOT EXISTS account_security_addresses (
    user_id UUID PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    primary_email TEXT NOT NULL,
    personal_email_digest TEXT NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- An administrator's change through core is being written: the
    -- comparison leaves the person alone until then.
    held_until TIMESTAMPTZ
);

-- When the last whole comparison ended. A difference found after a longer
-- break is recorded and not told.
CREATE TABLE IF NOT EXISTS account_security_comparison (
    only_row BOOLEAN PRIMARY KEY DEFAULT true CHECK (only_row),
    finished_at TIMESTAMPTZ NOT NULL
);

-- Every row there is holds the wider check: it is NOT VALID (no scan under
-- the ALTER's lock) and 20261222131000 validates it.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice')) NOT VALID;
