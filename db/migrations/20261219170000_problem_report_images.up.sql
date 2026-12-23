SET LOCAL lock_timeout = '5s';

-- A position belongs to one report. A screenshot belongs to one position
-- across all reports. Removing a report releases its files, never the reverse.
CREATE TABLE IF NOT EXISTS problem_report_images (
    report_id UUID NOT NULL REFERENCES problem_reports (id) ON DELETE CASCADE,
    media_id UUID NOT NULL UNIQUE REFERENCES media (id),
    position INTEGER NOT NULL CHECK (position BETWEEN 0 AND 2),
    PRIMARY KEY (report_id, position)
);

-- Check the uploader while they still own the file. Account erasure later
-- clears uploaded_by before it deletes the report, so it cannot be an FK.
CREATE OR REPLACE FUNCTION require_problem_report_image()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.media_id = OLD.media_id AND NEW.report_id = OLD.report_id THEN
        RETURN NEW;
    END IF;

    PERFORM 1 FROM media m JOIN problem_reports r ON r.id = NEW.report_id
    WHERE m.id = NEW.media_id AND m.uploaded_by = r.reporter_id
      AND m.purpose = 'problem_report_image' AND m.visibility = 'private'
      AND m.kind = 'IMAGE' AND m.file_type IN ('image/jpeg', 'image/png')
      AND m.status = 'pending' AND m.scan_result = 'clean'
      AND m.expires_at > clock_timestamp()
      AND m.deleted_at IS NULL AND m.blob_purge_started_at IS NULL AND m.blob_purged_at IS NULL
    FOR UPDATE OF m;
    IF NOT FOUND OR EXISTS (SELECT 1 FROM media_attachments WHERE media_id = NEW.media_id) THEN
        RAISE EXCEPTION 'invalid report image'
            USING ERRCODE = '23514', CONSTRAINT = 'problem_report_image_invalid';
    END IF;
    RETURN NEW;
END
$$;

CREATE OR REPLACE TRIGGER problem_report_images_require_current
    BEFORE INSERT OR UPDATE ON problem_report_images
    FOR EACH ROW EXECUTE FUNCTION require_problem_report_image();

CREATE OR REPLACE TRIGGER problem_report_images_attachments_insert
    AFTER INSERT ON problem_report_images REFERENCING NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('problem_report', 'problem_report_image', 'report_id', 'media_id');
CREATE OR REPLACE TRIGGER problem_report_images_attachments_update
    AFTER UPDATE ON problem_report_images REFERENCING OLD TABLE AS old_owners NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('problem_report', 'problem_report_image', 'report_id', 'media_id');
CREATE OR REPLACE TRIGGER problem_report_images_attachments_delete
    AFTER DELETE ON problem_report_images REFERENCING OLD TABLE AS old_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('problem_report', 'problem_report_image', 'report_id', 'media_id');

-- PostgreSQL runs these after the attachments_* triggers in name order.
-- The last attachment has now gone and the regular expiry worker can
-- remove the private object without the usual 30-day grace period.
CREATE OR REPLACE FUNCTION expire_problem_report_images()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    UPDATE media m SET expires_at = statement_timestamp(), updated_at = statement_timestamp()
    FROM old_owners o
    WHERE o.media_id = m.id AND m.purpose = 'problem_report_image' AND m.status = 'detached'
      AND NOT EXISTS (SELECT 1 FROM media_attachments a WHERE a.media_id = m.id)
      AND NOT EXISTS (SELECT 1 FROM problem_report_images i WHERE i.media_id = m.id);
    RETURN NULL;
END
$$;

CREATE OR REPLACE TRIGGER problem_report_images_expire_update
    AFTER UPDATE ON problem_report_images REFERENCING OLD TABLE AS old_owners
    FOR EACH STATEMENT EXECUTE FUNCTION expire_problem_report_images();
CREATE OR REPLACE TRIGGER problem_report_images_expire_delete
    AFTER DELETE ON problem_report_images REFERENCING OLD TABLE AS old_owners
    FOR EACH STATEMENT EXECUTE FUNCTION expire_problem_report_images();

-- Keep every existing purpose and reject legacy uploads for this new role.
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
        VALUES ('core', 'problem_report_image', 'problem_report_image')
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
        VALUES ('core', 'problem_report_image')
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
