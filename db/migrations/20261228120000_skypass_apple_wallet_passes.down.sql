-- Ends every Apple Wallet pass: the release before reads no Apple Wallet code,
-- and no copy is kept elsewhere to withdraw. Applied again, people add their
-- pass anew.
SET LOCAL lock_timeout = '5s';

DROP TABLE IF EXISTS skypass_apple_wallet_passes;
