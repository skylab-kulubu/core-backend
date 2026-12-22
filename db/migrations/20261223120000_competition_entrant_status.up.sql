-- An Entrant's withdrawal, disqualification and reinstatement
-- (docs/competitions.md "Entrants"): who changed the status, when and on
-- what right, beside the status and its reason the table has. And a score
-- brought back after its revocation: the revoked row it repeats, and why.
--
-- Every new column is NULL on the rows there are, and the release before
-- writes none of them. The ledger's append-only rule covers restores_id and
-- restore_reason as it is: neither changes after the row is written.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competition_entrants
    ADD COLUMN IF NOT EXISTS status_changed_by UUID REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS status_changed_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS status_basis TEXT
        CONSTRAINT competition_entrants_status_basis_check
        CHECK (status_basis IN ('privileged', 'leader', 'member_setting', 'staff'));

DROP TRIGGER IF EXISTS competition_entrants_require_active_status_changer ON competition_entrants;
CREATE TRIGGER competition_entrants_require_active_status_changer
    BEFORE INSERT OR UPDATE OF status_changed_by ON competition_entrants
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('status_changed_by');

ALTER TABLE competition_submissions
    ADD COLUMN IF NOT EXISTS restores_id UUID REFERENCES competition_submissions (id),
    ADD COLUMN IF NOT EXISTS restore_reason TEXT
        CONSTRAINT competition_submissions_restore_reason_check
        CHECK (btrim(restore_reason) <> '' AND char_length(restore_reason) <= 1000);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_submissions'::regclass
          AND conname = 'competition_submissions_restore_has_reason'
    ) THEN
        ALTER TABLE competition_submissions
            ADD CONSTRAINT competition_submissions_restore_has_reason
            CHECK ((restores_id IS NULL) = (restore_reason IS NULL));
    END IF;
END
$$;
