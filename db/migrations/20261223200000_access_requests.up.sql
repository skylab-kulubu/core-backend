-- Access requests (docs/access-requests.md): a person asks to join a Team;
-- someone who may change its membership approves or denies.
--
-- Expand only: the release before this one neither reads nor writes this
-- table.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS access_requests (
    id UUID PRIMARY KEY,
    requester_id UUID NOT NULL,
    group_id UUID NOT NULL,
    group_path TEXT NOT NULL CHECK (group_path LIKE '/%'),
    -- Free text, only while the request waits: every ending empties it in
    -- the same write.
    justification TEXT CHECK (char_length(justification) BETWEEN 1 AND 500),
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'approved', 'denied', 'expired', 'cancelled', 'void')),
    created_at TIMESTAMPTZ NOT NULL,
    -- The end of its last day in Istanbul.
    expires_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ,
    -- Who approved or denied it, until their account is erased.
    decided_by UUID,
    CONSTRAINT access_requests_justification_check CHECK (status = 'pending' OR justification IS NULL),
    CONSTRAINT access_requests_finished_check CHECK ((status = 'pending') = (finished_at IS NULL)),
    CONSTRAINT access_requests_decided_check CHECK (decided_by IS NULL OR status IN ('approved', 'denied'))
);
CREATE UNIQUE INDEX IF NOT EXISTS access_requests_open_idx ON access_requests (requester_id, group_id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS access_requests_requester_idx ON access_requests (requester_id, created_at DESC);
CREATE INDEX IF NOT EXISTS access_requests_expiry_idx ON access_requests (expires_at) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS access_requests_finished_idx ON access_requests (finished_at) WHERE finished_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS access_requests_decided_idx ON access_requests (decided_by) WHERE decided_by IS NOT NULL;

-- Separate guards: a decision, or forgetting who made it, must work while
-- the other's account is being erased.
DROP TRIGGER IF EXISTS access_requests_requester ON access_requests;
CREATE TRIGGER access_requests_requester
    BEFORE INSERT OR UPDATE OF requester_id ON access_requests
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('requester_id');
DROP TRIGGER IF EXISTS access_requests_decided ON access_requests;
CREATE TRIGGER access_requests_decided
    BEFORE INSERT OR UPDATE OF decided_by ON access_requests
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('decided_by');
