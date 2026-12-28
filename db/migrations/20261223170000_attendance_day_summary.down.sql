-- Rolling back drops the day's summary: its waiting rows are not sent, the
-- days planned and the Event's switch are forgotten. The release before
-- cannot send the kind, so its rows go before the check is restored.
SET LOCAL lock_timeout = '5s';

DELETE FROM attendance_mails WHERE kind = 'summary';
ALTER TABLE attendance_mails DROP CONSTRAINT IF EXISTS attendance_mails_kind_check;
ALTER TABLE attendance_mails DROP CONSTRAINT IF EXISTS attendance_mails_event_day_fkey;
-- Drops the summary's index with it.
ALTER TABLE attendance_mails DROP COLUMN IF EXISTS event_day_id;
ALTER TABLE attendance_mails DROP COLUMN IF EXISTS lead_ticket_id;
ALTER TABLE attendance_mails ADD CONSTRAINT attendance_mails_kind_check CHECK (
    (kind = 'welcome' AND session_id IS NULL) OR (kind = 'recorded' AND session_id IS NOT NULL));
DROP TABLE IF EXISTS attendance_summary_since;
DROP TABLE IF EXISTS attendance_summary_days;
ALTER TABLE events DROP COLUMN IF EXISTS attendance_summary_mail;
