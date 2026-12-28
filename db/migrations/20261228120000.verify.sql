-- The Apple Wallet passes: the table, one pass a person, and the account
-- reference guard.
SELECT CASE WHEN to_regclass('public.skypass_apple_wallet_passes') IS NOT NULL
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_index
        WHERE indexrelid = to_regclass('public.skypass_apple_wallet_passes_user_key') AND indisunique AND indisvalid)
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_trigger
        WHERE tgrelid = to_regclass('public.skypass_apple_wallet_passes')
          AND tgname = 'skypass_apple_wallet_passes_require_active_subject')
THEN 1 ELSE 0 END;
