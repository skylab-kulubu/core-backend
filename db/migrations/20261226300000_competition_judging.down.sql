SET LOCAL lock_timeout = '5s';

-- Refuses while somebody judges or did: dropping the tables would lose their
-- scores. The release before neither reads nor writes them, so a code
-- rollback needs no down; run this only to remove an unused feature.
DO $$
BEGIN
    IF to_regclass('public.competition_judges') IS NOT NULL THEN
        LOCK TABLE competition_judges, competition_judge_scores, competition_judge_recusals IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM competition_judges) THEN
            RAISE EXCEPTION 'refusing to drop the competition judging while it has judges';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS competition_judge_recusals;
DROP TABLE IF EXISTS competition_judge_scores;
DROP TABLE IF EXISTS competition_judges;
DROP FUNCTION IF EXISTS public.competition_judging_append_only();
