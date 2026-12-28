SET LOCAL lock_timeout = '5s';

-- Refuses while a version says who wrote it: applied again, account erasure
-- would keep every draft made until then. The release before neither reads nor
-- writes the column, so a code rollback needs no down.
LOCK TABLE news_versions IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM news_versions WHERE others_wrote IS NOT NULL) THEN
        RAISE EXCEPTION 'refusing to forget who wrote the News versions while any says it';
    END IF;
END
$$;

DROP TRIGGER IF EXISTS news_versions_note_other_writer ON news_versions;
DROP FUNCTION IF EXISTS news_versions_note_other_writer();
ALTER TABLE news_versions DROP COLUMN IF EXISTS others_wrote;
