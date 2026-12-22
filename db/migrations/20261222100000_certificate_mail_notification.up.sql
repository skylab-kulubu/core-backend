-- How a queued certificate mail goes (docs/certificate-mail.md, "To the
-- inbox"): false, the template by address; true, a Notification of its
-- type, which lands in the inbox too. The claim of its first try decides it
-- and every later try goes the same way: SkyNotify keeps the two endpoints'
-- keys apart, so a try on the other one could mail twice. A sent row with it
-- also says that the certificate is in the person's inbox already. A
-- boolean, no personal data.
--
-- Expand only. Rows there are went, or were tried, by address: false. The
-- release before this one leaves it alone.
SET LOCAL lock_timeout = '5s';

ALTER TABLE certificate_mails ADD COLUMN IF NOT EXISTS via_notification BOOLEAN NOT NULL DEFAULT false;
