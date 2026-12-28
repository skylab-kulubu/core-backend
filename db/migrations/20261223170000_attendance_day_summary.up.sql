-- The door's third mail (docs/attendance-mail.md, "The day's summary"): once
-- a day's last Session is over, whoever checked in that day hears which
-- Sessions they attended and what is left for the certificate.
--
--   * events.attendance_summary_mail: the organizer's switch, on by default,
--     as the other two.
--   * attendance_mails takes kind 'summary': one row a Ticket a day
--     (event_day_id). lead_ticket_id is the first Ticket of the Event under
--     the same address: the rows of one address share it and go as one mail.
--     Ids only, as the rest of the queue.
--   * attendance_summary_days: the days already planned, so that no day is
--     planned twice, whichever replica looks. No person.
--   * attendance_summary_since: when the summary was turned on. A day that
--     was due before it is never told: turning it on sends no old day.
--
-- Expand only: the release before writes no summary row and reads none of
-- these. The summary's index on the queue comes in 20261223172000.
SET LOCAL lock_timeout = '5s';

ALTER TABLE events ADD COLUMN IF NOT EXISTS attendance_summary_mail BOOLEAN NOT NULL DEFAULT true;
COMMENT ON COLUMN events.attendance_summary_mail IS 'Whether the day''s summary mail goes for the Event (docs/attendance-mail.md).';

CREATE TABLE IF NOT EXISTS attendance_summary_days (
    event_day_id UUID PRIMARY KEY REFERENCES event_days (id) ON DELETE CASCADE,
    planned_at TIMESTAMPTZ NOT NULL
);
COMMENT ON TABLE attendance_summary_days IS
    'The days whose summary was planned (docs/attendance-mail.md): one row a day, no person.';

CREATE TABLE IF NOT EXISTS attendance_summary_since (
    only_row BOOLEAN PRIMARY KEY DEFAULT true CHECK (only_row),
    since TIMESTAMPTZ NOT NULL
);
COMMENT ON TABLE attendance_summary_since IS
    'When the day''s summary was turned on; no row while it is off (docs/attendance-mail.md).';

ALTER TABLE attendance_mails ADD COLUMN IF NOT EXISTS event_day_id UUID;
ALTER TABLE attendance_mails ADD COLUMN IF NOT EXISTS lead_ticket_id UUID;
-- Every row there is holds the key and the wider check below (both columns
-- are new and empty): they are NOT VALID (no scan under the ALTER's lock)
-- and 20261223171000 validates them.
-- squawk-ignore ban-drop-constraint -- a stopped run's own key, added again below in the same transaction
ALTER TABLE attendance_mails DROP CONSTRAINT IF EXISTS attendance_mails_event_day_fkey;
ALTER TABLE attendance_mails ADD CONSTRAINT attendance_mails_event_day_fkey
    FOREIGN KEY (event_day_id) REFERENCES event_days (id) ON DELETE CASCADE NOT VALID;
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE attendance_mails DROP CONSTRAINT IF EXISTS attendance_mails_kind_check;
ALTER TABLE attendance_mails ADD CONSTRAINT attendance_mails_kind_check CHECK (
    (kind = 'welcome' AND session_id IS NULL)
    OR (kind = 'recorded' AND session_id IS NOT NULL)
    OR (kind = 'summary' AND session_id IS NULL AND event_day_id IS NOT NULL AND lead_ticket_id IS NOT NULL)) NOT VALID;
