SET LOCAL lock_timeout = '5s';

-- 20261224700000 added these NOT VALID. Validating them here, after it has
-- committed, scans the three tables while they are still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE certificates VALIDATE CONSTRAINT certificates_award_check;
ALTER TABLE certificates VALIDATE CONSTRAINT certificates_competition_award_fkey;
ALTER TABLE certificates VALIDATE CONSTRAINT certificates_competition_result_fkey;
ALTER TABLE certificate_batches VALIDATE CONSTRAINT certificate_batches_award_check;
ALTER TABLE certificate_batches VALIDATE CONSTRAINT certificate_batches_competition_award_fkey;
ALTER TABLE certificate_batches VALIDATE CONSTRAINT certificate_batches_competition_result_fkey;
ALTER TABLE certificate_batches VALIDATE CONSTRAINT certificate_batches_reason_check;
ALTER TABLE certificate_batches VALIDATE CONSTRAINT certificate_batches_template_source_check;
ALTER TABLE certificate_template_bindings VALIDATE CONSTRAINT certificate_template_bindings_scope_check;
