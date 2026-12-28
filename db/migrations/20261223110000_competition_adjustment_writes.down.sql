-- Rolling back drops the columns. It refuses while an adjustment exists: a
-- tiebreak would no longer say whom it decided between, and the release
-- before would rank without the penalties and bonuses.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_adjustments') IS NOT NULL THEN
        LOCK TABLE competition_adjustments IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM competition_adjustments) THEN
            RAISE EXCEPTION 'competition adjustments exist; rolling back 20261223110000 would drop what they rest on';
        END IF;
        ALTER TABLE competition_adjustments
            DROP CONSTRAINT IF EXISTS competition_adjustments_revoked_basis_revoked,
            DROP COLUMN IF EXISTS ahead_of,
            DROP COLUMN IF EXISTS revoked_basis,
            DROP COLUMN IF EXISTS actor_basis;
    END IF;
END
$$;
