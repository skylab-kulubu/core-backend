-- Whether anybody but the version's maker (created_by) wrote its text
-- (docs/news-workflow.md "Retention and erasure"): account erasure deletes a
-- draft only where this is false. NULL is not known: a version made before
-- this column, or by the release before, is kept.
--
-- core says it when it makes a version; the trigger, whichever release
-- writes: another's save makes it true, and true stays.
SET LOCAL lock_timeout = '5s';

ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS others_wrote BOOLEAN;

CREATE OR REPLACE FUNCTION news_versions_note_other_writer() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.others_wrote OR NEW.updated_by IS DISTINCT FROM NEW.created_by THEN
        NEW.others_wrote := true;
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS news_versions_note_other_writer ON news_versions;
CREATE TRIGGER news_versions_note_other_writer
    BEFORE UPDATE OF updated_by, others_wrote ON news_versions
    FOR EACH ROW EXECUTE FUNCTION news_versions_note_other_writer();
