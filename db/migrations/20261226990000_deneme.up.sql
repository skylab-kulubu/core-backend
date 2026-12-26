SET lock_timeout = '5s';
ALTER TABLE events ADD COLUMN deneme_sutunu text;
RESET lock_timeout;
