SET LOCAL lock_timeout = '5s';

-- A News version's Media (docs/news-workflow.md "Media", ADR 0099, ticket
-- 11): its cover, gallery photos, body images and share image are Media of
-- the purpose news_image, its attachments of news_file
-- (config/media-purposes.json).
--
-- The database writes the links from the version itself: whenever a
-- version is written with its Media fields (cover, gallery, attachments,
-- seo, body_images), news_version_media is made to hold exactly the Media
-- they name, and each row's Media attachment (owner type news_version, the
-- role news_<role>) is written in the same statement. Whoever writes a
-- version (the draft routes, the workflow, a restore) links its Media
-- without a step of its own, and a version cannot name a Media it does not
-- link. A version that goes (the retention sweep, the trash's purge)
-- takes its rows with it, and a Media no version links any more is
-- detached: a News Media is purged 7 days after it was detached (ADR-0062's
-- 2026-12-02 addendum: "kaldırılan görsel 7 gün içinde silinir"), every
-- other purpose's after 30 days as before.
--
-- The release before neither reads nor writes body_images or the new
-- rows: no row is written by this migration (no version names a Media yet:
-- core refused every Media id until now).

-- The images a version's body shows (spec §4.4): their Media ids, beside
-- the body that names their addresses.
ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS body_images UUID[] NOT NULL DEFAULT '{}';
ALTER TABLE news_versions DROP CONSTRAINT IF EXISTS news_versions_body_images_check;
ALTER TABLE news_versions ADD CONSTRAINT news_versions_body_images_check CHECK (cardinality(body_images) <= 40);

-- A row names a Media that exists (a Media row is never deleted, only
-- archived and purged).
ALTER TABLE news_version_media DROP CONSTRAINT IF EXISTS news_version_media_media_fk;
ALTER TABLE news_version_media ADD CONSTRAINT news_version_media_media_fk FOREIGN KEY (media_id) REFERENCES media (id);

-- The Media a version's fields name, by role, each Media once per role at
-- its first place: the cover, the gallery's photos and the attachments in
-- their order, the body's images, the share image. A value that is not a
-- Media id is left out (core writes ids; the foreign key and the Media
-- attachment guards check what is left).
CREATE OR REPLACE FUNCTION news_version_media_of(cover JSONB, gallery JSONB, attachments JSONB, seo JSONB, body_images UUID[])
RETURNS TABLE (media_id UUID, role TEXT, "position" INTEGER)
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT DISTINCT ON (linked.role, linked.id) linked.id, linked.role, linked.place
    FROM (
        SELECT CASE WHEN named.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN named.id::UUID END AS id,
               named.role, named.place
        FROM (
            SELECT cover->>'mediaId' AS id, 'cover' AS role, 0 AS place
            WHERE jsonb_typeof(cover) = 'object'
            UNION ALL
            SELECT item.value->>'mediaId', 'gallery', (item.ordinality - 1)::INTEGER
            FROM jsonb_array_elements(CASE WHEN jsonb_typeof(gallery) = 'array' THEN gallery ELSE '[]'::JSONB END) WITH ORDINALITY item
            UNION ALL
            SELECT item.value->>'mediaId', 'attachment', (item.ordinality - 1)::INTEGER
            FROM jsonb_array_elements(CASE WHEN jsonb_typeof(attachments) = 'array' THEN attachments ELSE '[]'::JSONB END) WITH ORDINALITY item
            UNION ALL
            SELECT image.id::TEXT, 'body', (image.ordinality - 1)::INTEGER
            FROM unnest(COALESCE(body_images, ARRAY[]::UUID[])) WITH ORDINALITY image (id, ordinality)
            UNION ALL
            SELECT seo->>'ogImageMediaId', 'og', 0
            WHERE jsonb_typeof(seo) = 'object'
        ) named
    ) linked
    WHERE linked.id IS NOT NULL
    ORDER BY linked.role, linked.id, linked.place
$$;

-- Makes a version's news_version_media hold exactly what its fields name:
-- rows it no longer names go, new ones come, a moved one takes its place.
CREATE OR REPLACE FUNCTION sync_news_version_media()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    DELETE FROM news_version_media held
    WHERE held.version_id = NEW.id
      AND NOT EXISTS (
        SELECT 1 FROM news_version_media_of(NEW.cover, NEW.gallery, NEW.attachments, NEW.seo, NEW.body_images) named
        WHERE named.media_id = held.media_id AND named.role = held.role
      );
    INSERT INTO news_version_media (version_id, media_id, role, position)
    SELECT NEW.id, named.media_id, named.role, named.position
    FROM news_version_media_of(NEW.cover, NEW.gallery, NEW.attachments, NEW.seo, NEW.body_images) named
    ON CONFLICT (version_id, media_id, role) DO UPDATE SET position = EXCLUDED.position
    WHERE news_version_media.position IS DISTINCT FROM EXCLUDED.position;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS news_versions_media_insert ON news_versions;
CREATE TRIGGER news_versions_media_insert
    AFTER INSERT ON news_versions
    FOR EACH ROW EXECUTE FUNCTION sync_news_version_media();
DROP TRIGGER IF EXISTS news_versions_media_update ON news_versions;
CREATE TRIGGER news_versions_media_update
    AFTER UPDATE OF cover, gallery, attachments, seo, body_images ON news_versions
    FOR EACH ROW EXECUTE FUNCTION sync_news_version_media();

-- The Media attachments of news_version_media: one per row (owner type
-- news_version, the version's id, the role news_<role>), written in the
-- statement that writes the row. Only a row that is new is offered, so the
-- Media attachment guards (a current Media, a purpose that fits the role)
-- check each new link; a row whose place alone moved is left alone.
CREATE OR REPLACE FUNCTION sync_news_media_attachments()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP IN ('UPDATE', 'DELETE') THEN
        DELETE FROM media_attachments a
        USING (
            SELECT gone.version_id, gone.media_id, gone.role FROM old_owners gone
            EXCEPT
            SELECT held.version_id, held.media_id, held.role FROM news_version_media held
        ) gone
        WHERE a.owner_service = 'core' AND a.owner_type = 'news_version' AND a.owner_id = gone.version_id::TEXT
          AND a.media_id = gone.media_id AND a.role = 'news_' || gone.role;
    END IF;
    IF TG_OP = 'INSERT' THEN
        INSERT INTO media_attachments (media_id, owner_service, owner_type, owner_id, role)
        SELECT added.media_id, 'core', 'news_version', added.version_id::TEXT, 'news_' || added.role
        FROM new_owners added
        ON CONFLICT ON CONSTRAINT media_attachments_link_key DO NOTHING;
    ELSIF TG_OP = 'UPDATE' THEN
        INSERT INTO media_attachments (media_id, owner_service, owner_type, owner_id, role)
        SELECT added.media_id, 'core', 'news_version', added.version_id::TEXT, 'news_' || added.role
        FROM (
            SELECT n.version_id, n.media_id, n.role FROM new_owners n
            EXCEPT
            SELECT o.version_id, o.media_id, o.role FROM old_owners o
        ) added
        ON CONFLICT ON CONSTRAINT media_attachments_link_key DO NOTHING;
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS news_version_media_attachments_insert ON news_version_media;
CREATE TRIGGER news_version_media_attachments_insert
    AFTER INSERT ON news_version_media REFERENCING NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_news_media_attachments();
DROP TRIGGER IF EXISTS news_version_media_attachments_update ON news_version_media;
CREATE TRIGGER news_version_media_attachments_update
    AFTER UPDATE ON news_version_media REFERENCING OLD TABLE AS old_owners NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_news_media_attachments();
DROP TRIGGER IF EXISTS news_version_media_attachments_delete ON news_version_media;
CREATE TRIGGER news_version_media_attachments_delete
    AFTER DELETE ON news_version_media REFERENCING OLD TABLE AS old_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_news_media_attachments();

-- 20260928140000's status function, with a News Media's shorter window: a
-- news_image or news_file Media no version links any more is purged 7
-- days after (ADR-0062's 2026-12-02 addendum), every other one after 30.
CREATE OR REPLACE FUNCTION media_attachment_status()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    touched UUID[];
BEGIN
    IF TG_OP = 'INSERT' THEN
        SELECT array_agg(DISTINCT media_id) INTO touched FROM new_attachments;
    ELSIF TG_OP = 'DELETE' THEN
        SELECT array_agg(DISTINCT media_id) INTO touched FROM old_attachments;
    ELSE
        SELECT array_agg(DISTINCT media_id) INTO touched
        FROM (SELECT media_id FROM old_attachments UNION SELECT media_id FROM new_attachments) moved;
    END IF;

    PERFORM 1 FROM media WHERE id = ANY (touched) ORDER BY id FOR NO KEY UPDATE;
    UPDATE media
    SET status = CASE WHEN status IN ('scanning', 'rejected') THEN status ELSE 'attached' END,
        expires_at = NULL,
        updated_at = now()
    WHERE id = ANY (touched)
      AND (status NOT IN ('attached', 'scanning', 'rejected') OR expires_at IS NOT NULL)
      AND EXISTS (SELECT 1 FROM media_attachments a WHERE a.media_id = media.id);
    UPDATE media
    SET status = CASE WHEN status = 'scanning' THEN 'scanning' ELSE 'detached' END,
        expires_at = CASE
            WHEN purpose = 'legacy' OR detach_expiry_held THEN NULL
            WHEN purpose IN ('news_image', 'news_file') THEN now() + interval '7 days'
            ELSE now() + interval '30 days'
        END,
        updated_at = now()
    WHERE id = ANY (touched)
      AND (status = 'attached' OR (status = 'scanning' AND expires_at IS NULL))
      AND NOT EXISTS (SELECT 1 FROM media_attachments a WHERE a.media_id = media.id);
    RETURN NULL;
END;
$$;

-- The role tables (rolePurposes, rolesWithoutLegacy in
-- internal/media/attachment.go) with the News roles: a cover, gallery
-- photo, body image and share image link a news_image, an attachment a
-- news_file, and none a legacy Media. Each function is written again from
-- its current rows with these added, never from a list of its own:
-- another migration's role stays. A test keeps them equal to the Go
-- tables.
DO $roles$
DECLARE
    pairs TEXT;
    strict_roles TEXT;
BEGIN
    SELECT string_agg(format('(%L, %L, %L)', t.owner_service, t.role, t.purpose), E',\n        '
               ORDER BY t.owner_service, t.role, t.purpose)
    INTO pairs
    FROM (
        SELECT f.owner_service, f.role, f.purpose FROM media_role_purposes() f
        UNION
        VALUES ('core', 'news_cover', 'news_image'), ('core', 'news_gallery', 'news_image'),
               ('core', 'news_body', 'news_image'), ('core', 'news_og', 'news_image'),
               ('core', 'news_attachment', 'news_file')
    ) t (owner_service, role, purpose);
    EXECUTE format($f$CREATE OR REPLACE FUNCTION media_role_purposes()
RETURNS TABLE (owner_service TEXT, role TEXT, purpose TEXT)
LANGUAGE sql
IMMUTABLE
AS $body$
    VALUES
        %s
$body$$f$, pairs);

    SELECT string_agg(format('(%L, %L)', t.owner_service, t.role), E',\n        ' ORDER BY t.owner_service, t.role)
    INTO strict_roles
    FROM (
        SELECT f.owner_service, f.role FROM media_roles_without_legacy() f
        UNION
        VALUES ('core', 'news_cover'), ('core', 'news_gallery'), ('core', 'news_body'), ('core', 'news_og'),
               ('core', 'news_attachment')
    ) t (owner_service, role);
    EXECUTE format($f$CREATE OR REPLACE FUNCTION media_roles_without_legacy()
RETURNS TABLE (owner_service TEXT, role TEXT)
LANGUAGE sql
IMMUTABLE
AS $body$
    VALUES
        %s
$body$$f$, strict_roles);
END
$roles$;
