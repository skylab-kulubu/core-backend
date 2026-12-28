SET LOCAL lock_timeout = '5s';

-- Refuses while a flag, a hint or an attempt exists: dropping the tables would
-- lose it. The release before neither reads nor writes them, so a code rollback
-- needs no down; run this only to remove an unused feature. The solves and what
-- the hints cost are the ledger's and stay.
DO $$
BEGIN
    IF to_regclass('public.competition_item_secrets') IS NOT NULL THEN
        LOCK TABLE competition_item_secrets, competition_item_hints, competition_flag_attempts, competition_flag_counts IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM competition_item_secrets) OR EXISTS (SELECT 1 FROM competition_item_hints)
            OR EXISTS (SELECT 1 FROM competition_flag_attempts) OR EXISTS (SELECT 1 FROM competition_flag_counts) THEN
            RAISE EXCEPTION 'refusing to drop the competition flags while they exist';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS competition_flag_counts;
DROP TABLE IF EXISTS competition_flag_attempts;
DROP TABLE IF EXISTS competition_hint_openings;
DROP TABLE IF EXISTS competition_item_hints;
DROP TABLE IF EXISTS competition_item_secrets;
