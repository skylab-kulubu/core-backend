-- SkyPass in Apple Wallet (docs/skypass-apple-wallet.md): one row per person
-- whose pass opens the door. pass_id is the pass's serial number and the
-- subject of the signed code its barcode shows; the door reads it back here.
--
-- No name, skyNumber or secret is kept. A pass that ended (its person ended
-- it, or account erasure did, step erase_skypass_wallet) has no row, and a
-- code that names no row opens nothing. The release before reads and writes
-- none of it.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS skypass_apple_wallet_passes (
    pass_id TEXT PRIMARY KEY
        CONSTRAINT skypass_apple_wallet_passes_pass_id_check
        CHECK (pass_id ~ '^[A-Z2-7]{26}$'),
    user_id UUID NOT NULL
        CONSTRAINT skypass_apple_wallet_passes_user_key UNIQUE
        REFERENCES users (id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

COMMENT ON TABLE skypass_apple_wallet_passes IS
    'SkyPass Apple Wallet passes that open the door (docs/skypass-apple-wallet.md). No name, no secret; ending a pass deletes its row.';

-- user_id is a current-identity link like any other (account-lifecycle.md):
-- only an active subject with no deletion marker may be named.
DROP TRIGGER IF EXISTS skypass_apple_wallet_passes_require_active_subject ON skypass_apple_wallet_passes;
CREATE TRIGGER skypass_apple_wallet_passes_require_active_subject
    BEFORE INSERT OR UPDATE OF user_id ON skypass_apple_wallet_passes
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('user_id');
