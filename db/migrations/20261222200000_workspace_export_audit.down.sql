SET LOCAL lock_timeout = '5s';

-- The preceding release runs on the wider check, and a narrower one would
-- refuse the workspace.export rows already written: it stays.
SELECT 1;
