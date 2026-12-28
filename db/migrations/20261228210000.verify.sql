-- The answer keys and the predictions with their unique files, and their Media
-- roles.
SELECT CASE WHEN to_regclass('public.competition_metric_keys') IS NOT NULL
    AND to_regclass('public.competition_predictions') IS NOT NULL
    AND to_regclass('public.competition_predictions_queue_idx') IS NOT NULL
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_index
        WHERE indexrelid = to_regclass('public.competition_predictions_media_key') AND indisunique AND indisvalid)
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_proc
        WHERE proname = 'media_role_purposes' AND prosrc LIKE '%''competition_answer_key''%''competition_prediction''%')
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_proc
        WHERE proname = 'media_roles_without_legacy' AND prosrc LIKE '%''competition_answer_key''%''competition_prediction''%')
THEN 1 ELSE 0 END;
