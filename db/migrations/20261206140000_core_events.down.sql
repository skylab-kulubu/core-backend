DROP TRIGGER IF EXISTS member_state_mark_erasure ON account_deletion_requests;
DROP FUNCTION IF EXISTS member_state_mark_erasure();
DROP TABLE IF EXISTS member_state_runs;
DROP TABLE IF EXISTS member_state_checks;
DROP TABLE IF EXISTS member_states;
DROP SEQUENCE IF EXISTS member_state_version;
DROP TABLE IF EXISTS core_event_outbox;
