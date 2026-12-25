SET LOCAL lock_timeout = '5s';

-- Refuses while a course or a resource is kept: dropping the tables would
-- lose them, who completed what and the shared files. The release before
-- neither reads nor writes them, so a code rollback needs no down; run this
-- only to remove an unused feature. A task's module_id stays, unread. The
-- role tables lose this migration's rows only, written again from their
-- current rows.
LOCK TABLE team_courses, team_course_modules, team_module_progress, team_resources IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM team_courses) OR EXISTS (SELECT 1 FROM team_resources) THEN
        RAISE EXCEPTION 'refusing to drop the team workspace''s courses and resources while they hold rows';
    END IF;
END
$$;

DROP TRIGGER IF EXISTS team_resources_attachments_insert ON team_resources;
DROP TRIGGER IF EXISTS team_resources_attachments_update ON team_resources;
DROP TRIGGER IF EXISTS team_resources_attachments_delete ON team_resources;

DELETE FROM media_attachments
WHERE owner_service = 'core' AND owner_type = 'team_resource' AND role = 'team_resource';

DROP TABLE IF EXISTS team_resource_scope;
DROP TABLE IF EXISTS team_resources;
DROP TABLE IF EXISTS team_module_progress;
DROP TABLE IF EXISTS team_course_modules;
DROP TABLE IF EXISTS team_course_scope;
DROP TABLE IF EXISTS team_courses;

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
        VALUES ('core', 'team_resource', 'team_resource')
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
        VALUES ('core', 'team_resource')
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
