SET LOCAL lock_timeout = '5s';

-- Roll back only while no review runs: its items hold answers people gave.
-- A closed one keeps only counts.
DO $$
BEGIN
    IF to_regclass('public.access_reviews') IS NOT NULL THEN
        LOCK TABLE access_reviews IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM access_reviews WHERE status <> 'closed') THEN
            RAISE EXCEPTION 'refusing to drop access_reviews while a review runs';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS access_review_items;
DROP TABLE IF EXISTS access_reviews;
