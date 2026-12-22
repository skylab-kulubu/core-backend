SET LOCAL lock_timeout = '5s';

-- Keep the check validated. The preceding migration restores the older
-- definition only if there is no SkyMail checkpoint.
SELECT 1;
