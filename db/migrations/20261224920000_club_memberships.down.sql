-- Rolling back drops the memberships and the years' settings. It refuses
-- while a payment is recorded; the settings alone are typed in again.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.club_memberships') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE seasons, club_memberships IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM club_memberships) THEN
        RAISE EXCEPTION 'club memberships exist; rolling back 20261224920000 would lose them';
    END IF;
END
$$;

DROP TABLE IF EXISTS club_memberships;
DROP FUNCTION IF EXISTS public.club_memberships_append_only();
DROP TRIGGER IF EXISTS seasons_require_active_membership_updater ON seasons;
ALTER TABLE seasons
    DROP CONSTRAINT IF EXISTS seasons_membership_year_excl,
    DROP CONSTRAINT IF EXISTS seasons_membership_check,
    DROP COLUMN IF EXISTS membership_starts_on,
    DROP COLUMN IF EXISTS membership_ends_on,
    DROP COLUMN IF EXISTS membership_fee_kurus,
    DROP COLUMN IF EXISTS membership_payment_note,
    DROP COLUMN IF EXISTS membership_updated_by,
    DROP COLUMN IF EXISTS membership_updated_at;
