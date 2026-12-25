SET LOCAL lock_timeout = '5s';

-- A Competition's staff (docs/competitions.md "Staff"): people an organizer
-- lets manage this one Competition, whatever teams they are in. A row is one
-- assignment. Taking it back fills revoked_at and revoked_by and keeps the
-- row; the same person assigned again gets a new one, so the rows say who
-- was staff and when.
--
-- granted_by and revoked_by are ids alone; the names are read when shown.
-- The release before reads nor writes the table.
CREATE TABLE IF NOT EXISTS competition_staff (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL REFERENCES competitions (id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    granted_by UUID REFERENCES users (id) ON DELETE SET NULL,
    granted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_by UUID REFERENCES users (id) ON DELETE SET NULL,
    revoked_at TIMESTAMPTZ,
    CONSTRAINT competition_staff_revoked_check CHECK (revoked_at IS NOT NULL OR revoked_by IS NULL)
);
COMMENT ON TABLE competition_staff IS
    'Competition staff (docs/competitions.md "Staff"): who may manage one Competition; a row taken back is kept.';

-- One live row per person and Competition: a second assignment is refused.
CREATE UNIQUE INDEX IF NOT EXISTS competition_staff_live_key
    ON competition_staff (competition_id, user_id) WHERE revoked_at IS NULL;
-- A person's rows: their own list, account erasure.
CREATE INDEX IF NOT EXISTS competition_staff_user_idx ON competition_staff (user_id);

-- The account links are current-identity links: only an active subject with
-- no deletion marker may be named. One guard per column, so clearing one on
-- an erasure does not check the others again.
DROP TRIGGER IF EXISTS competition_staff_require_active_subject ON competition_staff;
CREATE TRIGGER competition_staff_require_active_subject
    BEFORE INSERT OR UPDATE OF user_id ON competition_staff
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('user_id');
DROP TRIGGER IF EXISTS competition_staff_require_active_granter ON competition_staff;
CREATE TRIGGER competition_staff_require_active_granter
    BEFORE INSERT OR UPDATE OF granted_by ON competition_staff
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('granted_by');
DROP TRIGGER IF EXISTS competition_staff_require_active_revoker ON competition_staff;
CREATE TRIGGER competition_staff_require_active_revoker
    BEFORE INSERT OR UPDATE OF revoked_by ON competition_staff
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('revoked_by');
