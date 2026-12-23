-- The batch a News notice was told in (docs/news-workflow.md "Notices"): the
-- batch's first row. Set when a core takes the notices; every later try takes
-- the same rows, so its Idempotency-Key stands for the same text and a notice
-- written meanwhile goes in a batch of its own.
--
-- The release before neither reads nor writes it.
SET LOCAL lock_timeout = '5s';

ALTER TABLE news_notices ADD COLUMN IF NOT EXISTS batch_id UUID;
COMMENT ON COLUMN news_notices.batch_id IS
    'The first notice of the batch this one was taken with; the same on every try. NULL: not taken yet.';
