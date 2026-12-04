ALTER TABLE users
    DROP COLUMN IF EXISTS welcome_try_id,
    DROP COLUMN IF EXISTS welcome_tried_at;
