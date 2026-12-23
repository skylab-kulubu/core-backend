SET LOCAL lock_timeout = '5s';

ALTER TABLE news_notices DROP COLUMN IF EXISTS batch_id;
