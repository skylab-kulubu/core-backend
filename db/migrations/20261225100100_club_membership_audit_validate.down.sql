SET LOCAL lock_timeout = '5s';

-- Nothing to roll back: validating a check changes neither the check nor a row.
SELECT 1;
