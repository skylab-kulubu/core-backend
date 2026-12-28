SET LOCAL lock_timeout = '5s';

-- 20261224400000 added these NOT VALID. Validating them here, after it has
-- committed, scans the ledger while it is still read and written (SHARE
-- UPDATE EXCLUSIVE).
ALTER TABLE competition_submissions VALIDATE CONSTRAINT competition_submissions_item_id_fkey;
ALTER TABLE competition_submissions VALIDATE CONSTRAINT competition_submissions_verdict_has_item;
ALTER TABLE competition_submissions VALIDATE CONSTRAINT competition_submissions_manual_says;
