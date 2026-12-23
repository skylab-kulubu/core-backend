-- A Competition's public address (docs/public-competitions.md): its name in
-- plain letters and six random characters, "agc-hafta-3-1f9c2e". The
-- database makes it for every new row, so a copied Competition and one the
-- release before writes have theirs too; existing rows get one here. Core
-- lets an organizer change it until the first publication.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competitions
    ADD COLUMN IF NOT EXISTS slug TEXT
        CONSTRAINT competitions_slug_check
        CHECK (char_length(slug) <= 100 AND slug COLLATE "C" ~ '^[a-z0-9]+(-[a-z0-9]+)*$');

-- squawk-ignore require-concurrent-index-creation -- the table holds the few competitions opened by hand, and the ALTER above already locks it in this transaction
CREATE UNIQUE INDEX IF NOT EXISTS competitions_slug_key ON competitions (slug);

CREATE OR REPLACE FUNCTION public.competition_new_slug(title TEXT)
RETURNS TEXT
LANGUAGE plpgsql
VOLATILE
AS $$
DECLARE
    base TEXT;
    made TEXT;
BEGIN
    base := lower(translate(title, 'çÇğĞıIİöÖşŞüÜâÂîÎûÛ', 'ccggiiioossuuaaiiuu') COLLATE "C");
    base := trim(BOTH '-' FROM regexp_replace(base, '[^a-z0-9]+', '-', 'g'));
    base := trim(BOTH '-' FROM left(base, 48));
    IF base = '' THEN
        base := 'yarisma';
    END IF;
    LOOP
        made := base || '-' || left(md5(gen_random_uuid()::text), 6);
        EXIT WHEN NOT EXISTS (SELECT 1 FROM public.competitions WHERE slug = made);
    END LOOP;
    RETURN made;
END
$$;

CREATE OR REPLACE FUNCTION public.competitions_set_slug()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.slug IS NULL THEN
        NEW.slug := public.competition_new_slug(NEW.name);
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS competitions_set_slug ON competitions;
CREATE TRIGGER competitions_set_slug
    BEFORE INSERT ON competitions
    FOR EACH ROW EXECUTE FUNCTION public.competitions_set_slug();

DO $$
DECLARE
    nameless RECORD;
BEGIN
    FOR nameless IN SELECT id, name FROM competitions WHERE slug IS NULL LOOP
        UPDATE competitions SET slug = public.competition_new_slug(nameless.name) WHERE id = nameless.id;
    END LOOP;
END
$$;

-- squawk-ignore adding-not-nullable-field -- the scan reads the few competitions opened by hand, and the ALTER above already locks the table in this transaction
ALTER TABLE competitions ALTER COLUMN slug SET NOT NULL;
