-- Rolling back drops the table. It refuses while a link is there: a screen
-- would go dark, and a link made again would not be the one it shows.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.attendance_displays') IS NOT NULL THEN
        LOCK TABLE attendance_displays IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM attendance_displays) THEN
            RAISE EXCEPTION 'attendance display links exist; rolling back 20261223141000 would drop them';
        END IF;
        DROP TABLE attendance_displays;
    END IF;
END
$$;
