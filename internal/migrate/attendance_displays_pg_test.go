package migrate_test

import (
	"context"
	"io/fs"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/db"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// The attendance display table holds a digest and never a key's text, goes
// with its Event and its Session, and is not rolled back over a link.
func TestAttendanceDisplaysMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	eventID, dayID, sessionID := uuid.New(), uuid.New(), uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'ARTLAB', 'YTÜ', 'YK')`, []any{eventID}},
		{`INSERT INTO event_days (id, event_id, name, start_date) VALUES ($1, $2, 'Gün', '2026-12-23 08:00+00')`, []any{dayID, eventID}},
		{`INSERT INTO sessions (id, event_day_id, title, session_type, order_index) VALUES ($1, $2, 'Açılış', 'TALK', 0)`, []any{sessionID, dayID}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	insert := func(session *uuid.UUID, label string, ttl int, digest string) error {
		_, err := pool.Exec(ctx, `INSERT INTO attendance_displays (id, event_id, session_id, label, ttl_seconds, key_hash)
			VALUES ($1, $2, $3, $4, $5, decode($6, 'escape'))`, uuid.New(), eventID, session, label, ttl, digest)
		return err
	}
	const digest = "0123456789abcdef0123456789abcdef"
	for constraint, err := range map[string]error{
		"attendance_displays_key_hash_check": insert(nil, "Perde", 60, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"),
		"attendance_displays_ttl_check":      insert(nil, "Perde", 181, digest),
		"attendance_displays_label_check":    insert(nil, "", 60, digest),
	} {
		if _, got := pgCode(err); got != constraint {
			t.Errorf("%v, want %s", err, constraint)
		}
	}
	if err := insert(&sessionID, "Perde", 60, digest); err != nil {
		t.Fatal(err)
	}
	down, err := fs.ReadFile(db.DownSQL, "migrations/20261223141000_attendance_displays.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(down)); err == nil {
		t.Fatal("rolled back over a link")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM attendance_displays`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d links left without their session: %v", left, err)
	}
	if _, err := pool.Exec(ctx, string(down)); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = 20261223141000`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("apply again: %v", err)
	}
}
