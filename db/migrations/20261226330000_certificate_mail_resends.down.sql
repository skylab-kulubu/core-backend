-- Rolling back forgets the resends of the last day: the limits start over, and
-- a request repeated across the rollback may send its mail again. The mails
-- themselves are in certificate_mails, untouched.
SET LOCAL lock_timeout = '5s';

DROP TABLE IF EXISTS certificate_mail_resends;
