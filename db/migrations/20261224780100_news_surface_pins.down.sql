SET LOCAL lock_timeout = '5s';

-- Loses the pins, which end within 30 days by themselves; the audit rows
-- stay. The release before neither reads nor writes the table, so a code
-- rollback needs no down.
DROP TABLE IF EXISTS news_surface_pins;
