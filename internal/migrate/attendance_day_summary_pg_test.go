package migrate_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// The day's summary: an Event the release before wrote has the switch on;
// the kind check takes a summary with its day and first Ticket alone, one a
// Ticket a day; down with summaries waiting drops them and keeps the other
// mails, up again works, and the fingerprints know the schema.
func TestAttendanceDaySummaryMigrations(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	eventID, ticketID, dayID, sessionID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const (
		forget  = `DELETE FROM schema_migrations WHERE version IN (20261223170000, 20261223171000, 20261223172000)`
		insert  = `INSERT INTO attendance_mails (id, kind, ticket_id, event_id, entry_date, session_id, next_attempt_at) VALUES (gen_random_uuid(), $1, $2, $3, '2031-03-14', $4, now())`
		summary = `INSERT INTO attendance_mails (id, kind, ticket_id, event_id, entry_date, session_id, event_day_id, lead_ticket_id, next_attempt_at)
			VALUES (gen_random_uuid(), 'summary', $1, $2, '2031-03-14', $3, $4, $5, now())`
	)
	down := func() {
		t.Helper()
		for _, name := range []string{
			"20261223172000_attendance_mails_summary_key.down.sql",
			"20261223171000_attendance_day_summary_validate.down.sql",
			"20261223170000_attendance_day_summary.down.sql",
		} {
			exec(readDown(t, name))
		}
		exec(forget)
	}
	down()
	exec(`INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'Hack', 'YTÜ', 'WEBLAB')`, eventID)
	exec(`INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email, guest_phone_number)
		VALUES ($1, $2, 'GUEST', 'Ada', 'Lovelace', 'ada@example.com', '')`, ticketID, eventID)
	exec(`INSERT INTO event_days (id, event_id, name) VALUES ($1, $2, '1. gün')`, dayID, eventID)
	exec(`INSERT INTO sessions (id, event_day_id, title, speaker_name, session_type) VALUES ($1, $2, 'Açılış', '', 'talk')`, sessionID, dayID)
	exec(insert, "welcome", ticketID, eventID, nil)
	exec(insert, "recorded", ticketID, eventID, sessionID)

	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var on bool
	if err := pool.QueryRow(ctx, `SELECT attendance_summary_mail FROM events WHERE id = $1`, eventID).Scan(&on); err != nil || !on {
		t.Fatalf("the release before's Event: %v %v", on, err)
	}
	for name, args := range map[string][]any{
		"with a Session":       {ticketID, eventID, sessionID, dayID, ticketID},
		"with no day":          {ticketID, eventID, nil, nil, ticketID},
		"with no first Ticket": {ticketID, eventID, nil, dayID, nil},
		"of an unknown day":    {ticketID, eventID, nil, uuid.New(), ticketID},
	} {
		if _, err := pool.Exec(ctx, summary, args...); err == nil {
			t.Errorf("a summary %s was taken", name)
		}
	}
	exec(summary, ticketID, eventID, nil, dayID, ticketID)
	if _, err := pool.Exec(ctx, summary, ticketID, eventID, nil, dayID, ticketID); err == nil {
		t.Error("a second summary of the day was taken")
	}
	exec(`INSERT INTO attendance_summary_since (since) VALUES (now())`)
	if _, err := pool.Exec(ctx, `INSERT INTO attendance_summary_since (only_row, since) VALUES (false, now())`); err == nil {
		t.Error("a second row of since was taken")
	}
	exec(`INSERT INTO attendance_summary_days (event_day_id, planned_at) VALUES ($1, now())`, dayID)

	// The fingerprints know the schema: with the versions unrecorded, Apply
	// records them as they are.
	exec(forget)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("recorded again: %v", err)
	}

	down()
	var mails int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM attendance_mails`).Scan(&mails); err != nil || mails != 2 {
		t.Fatalf("%d mails after down, %v", mails, err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
