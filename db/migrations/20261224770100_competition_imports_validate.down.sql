SET LOCAL lock_timeout = '5s';

-- Nothing to roll back: validating a constraint changes neither it nor a row.
SELECT 1;
