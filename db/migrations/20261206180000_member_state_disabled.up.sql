-- core.account.disabled and core.account.enabled (ADR-0071's 2026-12-04
-- addendum, docs/core-events.md): core records whether the account of a
-- person it records (a Member, YK or a person being erased) is turned off in
-- Keycloak, and publishes when that changes. A boolean, no personal data.
--
-- Expand only. Rows recorded before this release read as on; the hourly pass
-- compares the trees' flag with the record and marks whoever differs, so an
-- account already off is recorded (and published once) after the release.
SET LOCAL lock_timeout = '5s';

ALTER TABLE member_states ADD COLUMN IF NOT EXISTS disabled BOOLEAN NOT NULL DEFAULT false;
