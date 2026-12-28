SET LOCAL lock_timeout = '5s';

-- Refuses while a prediction was sent: dropping the table would lose it. A
-- Stage's key alone goes. The release before neither reads nor writes them, so
-- a code rollback needs no down; run this only to remove an unused feature. The
-- role tables lose this migration's rows only, written again from their
-- current rows.
DO $$
BEGIN
    IF to_regclass('public.competition_predictions') IS NOT NULL THEN
        LOCK TABLE competition_predictions IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM competition_predictions) THEN
            RAISE EXCEPTION 'refusing to drop the competition predictions while they exist';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS competition_predictions;
DROP TABLE IF EXISTS competition_metric_keys;

DELETE FROM media_attachments
WHERE owner_service = 'core' AND owner_type IN ('competition_answer_key', 'competition_prediction');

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
        VALUES ('core', 'competition_answer_key', 'competition_answer_key'), ('core', 'competition_prediction', 'competition_prediction')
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
        VALUES ('core', 'competition_answer_key'), ('core', 'competition_prediction')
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
