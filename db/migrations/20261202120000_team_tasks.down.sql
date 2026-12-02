SET LOCAL lock_timeout = '5s';

-- Refuses while a task is kept: dropping the tables would lose the Teams'
-- tasks, their assignments and submissions. The release before neither
-- reads nor writes them, so a code rollback needs no down; run this only
-- to remove an unused feature. The role tables lose this migration's rows
-- only, written again from their current rows (another migration's role
-- stays).
LOCK TABLE team_tasks, team_task_assignments, team_task_submissions, team_task_submission_files, team_task_comments IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM team_tasks) THEN
        RAISE EXCEPTION 'refusing to drop the team workspace''s tasks while they hold rows';
    END IF;
END
$$;

DROP TRIGGER IF EXISTS team_task_submission_files_attachments_insert ON team_task_submission_files;
DROP TRIGGER IF EXISTS team_task_submission_files_attachments_update ON team_task_submission_files;
DROP TRIGGER IF EXISTS team_task_submission_files_attachments_delete ON team_task_submission_files;

DELETE FROM media_attachments
WHERE owner_service = 'core' AND owner_type = 'team_task_submission' AND role = 'team_submission';

DROP TABLE IF EXISTS team_task_comments;
DROP TABLE IF EXISTS team_task_submission_files;
DROP TABLE IF EXISTS team_task_submissions;
DROP TABLE IF EXISTS team_task_assignments;
DROP TABLE IF EXISTS team_task_people;
DROP TABLE IF EXISTS team_task_scope;
DROP TABLE IF EXISTS team_tasks;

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
        VALUES ('core', 'team_submission', 'team_submission')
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
        VALUES ('core', 'team_submission')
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
