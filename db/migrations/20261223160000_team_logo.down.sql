-- Rolls back the Team logo's role. Its Media attachments go first: the logos
-- become detached and expire. The Groups' logo_media_id attributes stay in
-- Keycloak and name nothing core shows. The role tables lose the role and
-- keep every other row.
SET LOCAL lock_timeout = '5s';

DELETE FROM media_attachments WHERE owner_service = 'core' AND owner_type = 'group' AND role = 'team_logo';

DO $migration$
DECLARE
    purpose_rows TEXT;
    strict_rows TEXT;
BEGIN
    SELECT string_agg(format('(%L, %L, %L)', p.owner_service, p.role, p.purpose), E',\n        ' ORDER BY p.n)
    INTO purpose_rows
    FROM media_role_purposes() WITH ORDINALITY AS p (owner_service, role, purpose, n)
    WHERE p.role <> 'team_logo';
    EXECUTE format($f$
CREATE OR REPLACE FUNCTION media_role_purposes()
RETURNS TABLE (owner_service TEXT, role TEXT, purpose TEXT)
LANGUAGE sql
IMMUTABLE
AS $body$
    VALUES
        %s
$body$$f$, purpose_rows);

    SELECT string_agg(format('(%L, %L)', s.owner_service, s.role), E',\n        ' ORDER BY s.n)
    INTO strict_rows
    FROM media_roles_without_legacy() WITH ORDINALITY AS s (owner_service, role, n)
    WHERE s.role <> 'team_logo';
    EXECUTE format($f$
CREATE OR REPLACE FUNCTION media_roles_without_legacy()
RETURNS TABLE (owner_service TEXT, role TEXT)
LANGUAGE sql
IMMUTABLE
AS $body$
    VALUES
        %s
$body$$f$, strict_rows);
END
$migration$;
