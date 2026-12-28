-- Team invitations (docs/team-invitations.md): an e-mail address invited to
-- a Team. No account is opened; the row waits until the person joins,
-- declines, or its last day passes.
--
-- Expand only: the release before this one neither reads nor writes these
-- tables.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS team_invitations (
    id UUID PRIMARY KEY,
    group_id UUID NOT NULL,
    group_path TEXT NOT NULL CHECK (group_path LIKE '/%'),
    -- Normalised (trimmed, lower case) by core, and only while the invitation
    -- waits: every ending empties it in the same write.
    email TEXT CHECK (char_length(email) BETWEEN 3 AND 254),
    -- NULL once the inviter's account is erased.
    inviter_id UUID,
    -- The SHA-256 of each mail's decline key, one a send, written just
    -- before the mail goes. The keys themselves are never stored.
    decline_digests BYTEA[] NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'accepted', 'declined', 'expired', 'revoked', 'void')),
    created_at TIMESTAMPTZ NOT NULL,
    -- The end of its last day in Istanbul.
    expires_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ,
    accepted_user_id UUID,
    resend_count SMALLINT NOT NULL DEFAULT 0 CHECK (resend_count >= 0),
    resent_at TIMESTAMPTZ,
    -- When SkyNotify last took its mail.
    last_sent_at TIMESTAMPTZ,
    -- The mail's place in the queue: queued since mail_queued_at, tried
    -- again at mail_next_attempt_at. Both NULL: no mail waits.
    mail_queued_at TIMESTAMPTZ,
    mail_next_attempt_at TIMESTAMPTZ,
    mail_claimed_at TIMESTAMPTZ,
    mail_attempts INTEGER NOT NULL DEFAULT 0,
    -- Since when Keycloak has said the Group is not there.
    group_missing_at TIMESTAMPTZ,
    CONSTRAINT team_invitations_address_check CHECK ((status = 'pending') = (email IS NOT NULL)),
    CONSTRAINT team_invitations_open_check CHECK (status = 'pending'
        OR (decline_digests = '{}' AND mail_queued_at IS NULL)),
    CONSTRAINT team_invitations_finished_check CHECK ((status = 'pending') = (finished_at IS NULL)),
    CONSTRAINT team_invitations_inviter_check CHECK (status <> 'pending' OR inviter_id IS NOT NULL),
    CONSTRAINT team_invitations_queue_check CHECK ((mail_queued_at IS NULL) = (mail_next_attempt_at IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS team_invitations_open_idx ON team_invitations (group_id, email) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS team_invitations_email_idx ON team_invitations (email) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS team_invitations_group_idx ON team_invitations (group_id, created_at DESC);
CREATE INDEX IF NOT EXISTS team_invitations_inviter_idx ON team_invitations (inviter_id, created_at);
CREATE INDEX IF NOT EXISTS team_invitations_accepted_idx ON team_invitations (accepted_user_id) WHERE accepted_user_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS team_invitations_expiry_idx ON team_invitations (expires_at) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS team_invitations_finished_idx ON team_invitations (finished_at) WHERE finished_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS team_invitations_decline_idx ON team_invitations USING GIN (decline_digests) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS team_invitations_mail_idx ON team_invitations (mail_next_attempt_at) WHERE mail_queued_at IS NOT NULL;

-- Separate guards: ending an invitation, or forgetting one of the two,
-- must work while the other's account is being erased.
DROP TRIGGER IF EXISTS team_invitations_inviter ON team_invitations;
CREATE TRIGGER team_invitations_inviter
    BEFORE INSERT OR UPDATE OF inviter_id ON team_invitations
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('inviter_id');
DROP TRIGGER IF EXISTS team_invitations_accepted ON team_invitations;
CREATE TRIGGER team_invitations_accepted
    BEFORE INSERT OR UPDATE OF accepted_user_id ON team_invitations
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('accepted_user_id');

-- How many invitations an address got on an Istanbul day, club-wide: only
-- the SHA-256 of the address without its "+tag", for 30 days.
CREATE TABLE IF NOT EXISTS team_invitation_address_counts (
    email_sha256 BYTEA NOT NULL CHECK (octet_length(email_sha256) = 32),
    day DATE NOT NULL,
    n SMALLINT NOT NULL CHECK (n > 0),
    PRIMARY KEY (email_sha256, day)
);
CREATE INDEX IF NOT EXISTS team_invitation_address_counts_day_idx ON team_invitation_address_counts (day);
