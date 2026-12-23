SET LOCAL lock_timeout = '5s';

-- A code rollback can keep the schema. Never remove a report's attachments.
DO $$
BEGIN
    IF to_regclass('public.problem_report_images') IS NOT NULL THEN
        LOCK TABLE problem_report_images IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM problem_report_images) THEN
            RAISE EXCEPTION 'refusing to drop problem_report_images while it holds images';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS problem_report_images;
DROP FUNCTION IF EXISTS expire_problem_report_images();
DROP FUNCTION IF EXISTS require_problem_report_image();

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
        EXCEPT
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
