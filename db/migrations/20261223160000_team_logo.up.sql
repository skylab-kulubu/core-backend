-- A Team's logo (docs/team-delegation.md, "Team profile"). The Team's
-- Keycloak Group names the logo in its attribute logo_media_id; the Media
-- attachment core writes beside it (owner core/group/<Group id>, role
-- team_logo) keeps the Media. No table of core's holds the link, so there is
-- none to make here and no trigger to write.
--
-- The role tables (rolePurposes, rolesWithoutLegacy in
-- internal/media/attachment.go) with the new role: it takes a team_logo
-- Media, and no legacy one (it was made after Media purpose). Each function
-- is written again from its own rows plus the new one, so the rows another
-- migration of the same days added stay. A test keeps them equal to the Go
-- tables.
--
-- The release before this one keeps working: it writes no such attachment.
SET LOCAL lock_timeout = '5s';

DO $migration$
DECLARE
    purpose_rows TEXT;
    strict_rows TEXT;
BEGIN
    SELECT string_agg(format('(%L, %L, %L)', r.owner_service, r.role, r.purpose), E',\n        ' ORDER BY r.n)
    INTO purpose_rows
    FROM (
        SELECT p.owner_service, p.role, p.purpose, p.n
        FROM media_role_purposes() WITH ORDINALITY AS p (owner_service, role, purpose, n)
        WHERE p.role <> 'team_logo'
        UNION ALL
        SELECT 'core', 'team_logo', 'team_logo', 1000001
    ) r;
    EXECUTE format($f$
CREATE OR REPLACE FUNCTION media_role_purposes()
RETURNS TABLE (owner_service TEXT, role TEXT, purpose TEXT)
LANGUAGE sql
IMMUTABLE
AS $body$
    VALUES
        %s
$body$$f$, purpose_rows);

    SELECT string_agg(format('(%L, %L)', r.owner_service, r.role), E',\n        ' ORDER BY r.n)
    INTO strict_rows
    FROM (
        SELECT s.owner_service, s.role, s.n
        FROM media_roles_without_legacy() WITH ORDINALITY AS s (owner_service, role, n)
        WHERE s.role <> 'team_logo'
        UNION ALL
        SELECT 'core', 'team_logo', 1000001
    ) r;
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
