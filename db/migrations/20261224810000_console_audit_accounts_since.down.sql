SET LOCAL lock_timeout = '5s';

-- Its constraint goes with it. Applied again, it starts from that moment.
ALTER TABLE console_audit_cursor DROP COLUMN IF EXISTS accounts_since;
