SET LOCAL lock_timeout = '5s';

-- 20261224610000 widened this check NOT VALID. Validating it here, after it has
-- committed, scans the notices while they are still read and written.
ALTER TABLE news_notices VALIDATE CONSTRAINT news_notices_kind_check;
