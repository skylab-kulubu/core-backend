SET LOCAL lock_timeout = '5s';

-- Scan existing rows after the previous transaction releases its exclusive lock.
ALTER TABLE account_deletion_steps
    VALIDATE CONSTRAINT account_deletion_steps_transport_check;
