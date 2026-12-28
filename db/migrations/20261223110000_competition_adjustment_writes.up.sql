-- What competition_adjustments lacks for its routes (docs/competitions.md
-- "Penalties, bonuses and ties"): what the writer and the revoker wrote on,
-- as competition_submissions keeps it, and whom a tiebreak puts its Entrant
-- ahead of. An Entrant is never deleted, so ahead_of needs no foreign key.
--
-- Nothing wrote the table before: no row changes, and the release before
-- runs on the new schema. The append-only rule already lets revoked_basis be
-- written with the revocation, once, and nothing else new.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competition_adjustments
    ADD COLUMN IF NOT EXISTS actor_basis TEXT
        CONSTRAINT competition_adjustments_actor_basis_check
        CHECK (actor_basis IN ('privileged', 'leader', 'member_setting', 'staff')),
    ADD COLUMN IF NOT EXISTS revoked_basis TEXT
        CONSTRAINT competition_adjustments_revoked_basis_check
        CHECK (revoked_basis IN ('privileged', 'leader', 'member_setting', 'staff')),
    ADD COLUMN IF NOT EXISTS ahead_of UUID[]
        CONSTRAINT competition_adjustments_ahead_of_check
        CHECK (ahead_of IS NULL OR (kind = 'tiebreak' AND cardinality(ahead_of) > 0));

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_adjustments'::regclass
          AND conname = 'competition_adjustments_revoked_basis_revoked'
    ) THEN
        ALTER TABLE competition_adjustments
            ADD CONSTRAINT competition_adjustments_revoked_basis_revoked
            CHECK (revoked_at IS NOT NULL OR revoked_basis IS NULL);
    END IF;
END
$$;
