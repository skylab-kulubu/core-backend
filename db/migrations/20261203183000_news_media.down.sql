SET LOCAL lock_timeout = '5s';

-- Refuses while a version links a Media or names a body image: dropping the
-- links would detach Media a News still shows. The release before neither
-- reads nor writes them, so a code rollback needs no down; run this only to
-- remove an unused feature. The role tables lose this migration's rows only,
-- written again from their current rows (another migration's role stays);
-- the status function is 20260928140000's again.
LOCK TABLE news_versions, news_version_media IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM news_version_media) OR EXISTS (SELECT 1 FROM news_versions WHERE cardinality(body_images) > 0) THEN
        RAISE EXCEPTION 'refusing to drop the News versions'' Media links while they hold rows';
    END IF;
END
$$;

DROP TRIGGER IF EXISTS news_versions_media_insert ON news_versions;
DROP TRIGGER IF EXISTS news_versions_media_update ON news_versions;
DROP TRIGGER IF EXISTS news_version_media_attachments_insert ON news_version_media;
DROP TRIGGER IF EXISTS news_version_media_attachments_update ON news_version_media;
DROP TRIGGER IF EXISTS news_version_media_attachments_delete ON news_version_media;
DROP FUNCTION IF EXISTS sync_news_version_media();
DROP FUNCTION IF EXISTS sync_news_media_attachments();
DROP FUNCTION IF EXISTS news_version_media_of(JSONB, JSONB, JSONB, JSONB, UUID[]);

DELETE FROM media_attachments WHERE owner_service = 'core' AND owner_type = 'news_version';

ALTER TABLE news_version_media DROP CONSTRAINT IF EXISTS news_version_media_media_fk;
ALTER TABLE news_versions DROP CONSTRAINT IF EXISTS news_versions_body_images_check;
ALTER TABLE news_versions DROP COLUMN IF EXISTS body_images;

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
        expires_at = CASE WHEN purpose = 'legacy' OR detach_expiry_held THEN NULL ELSE now() + interval '30 days' END,
        updated_at = now()
    WHERE id = ANY (touched)
      AND (status = 'attached' OR (status = 'scanning' AND expires_at IS NULL))
      AND NOT EXISTS (SELECT 1 FROM media_attachments a WHERE a.media_id = media.id);
    RETURN NULL;
END;
$$;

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
        EXCEPT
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
        EXCEPT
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
