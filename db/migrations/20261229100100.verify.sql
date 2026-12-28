-- The communication preferences' wider category check is valid.
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM pg_catalog.pg_constraint
    WHERE conrelid = to_regclass('public.communication_preferences')
      AND conname = 'communication_preferences_category_check'
      AND convalidated
      AND pg_get_constraintdef(oid) LIKE '%''account''%')
THEN 1 ELSE 0 END;
