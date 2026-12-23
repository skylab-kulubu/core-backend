SET LOCAL lock_timeout = '5s';

-- 20261224410000 added these NOT VALID. Validating them here, after it has
-- committed, scans the ledger while it is still read and written (SHARE
-- UPDATE EXCLUSIVE).
ALTER TABLE competition_submissions VALIDATE CONSTRAINT competition_submissions_import_id_fkey;
ALTER TABLE competition_submissions VALIDATE CONSTRAINT competition_submissions_import_check;
ALTER TABLE competition_submissions VALIDATE CONSTRAINT competition_submissions_external_rank_check;
