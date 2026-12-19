package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const eventNotificationPreferencesVersion = "20261219120000"

// The rows written before the migration stay as they are, the fingerprint
// records it without running it again, and the down migration refuses while
// a person has an Event choice, then puts the earlier checks back.
func TestEventNotificationPreferencesMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	down := readDown(t, eventNotificationPreferencesVersion+"_event_notification_preferences.down.sql")
	forget := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+eventNotificationPreferencesVersion); err != nil {
			t.Fatal(err)
		}
	}
	applied := func() bool {
		t.Helper()
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return len(report.Applied) == 1
	}
	insert := func(person uuid.UUID, channel, scope string, kind any) error {
		_, err := pool.Exec(ctx, `INSERT INTO communication_preferences (user_id, channel, scope, news_kind, enabled, source)
			VALUES ($1, $2, $3, $4, false, 'account_center')`, person, channel, scope, kind)
		return err
	}

	// The schema of the release before, with its rows.
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	forget()
	person := uuid.New()
	for _, row := range []struct {
		scope string
		kind  any
	}{{"all", nil}, {"club", "duyuru"}, {"tracking", nil}} {
		if err := insert(person, "email", row.scope, row.kind); err != nil {
			t.Fatal(err)
		}
	}
	if err := insert(person, "push", "event", "updates"); err == nil {
		t.Fatal("the earlier checks take an Event choice")
	}
	if !applied() {
		t.Fatal("the migration did not run")
	}
	if err := insert(person, "push", "event", "updates"); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM communication_preferences WHERE user_id = $1`, person).Scan(&rows); err != nil || rows != 4 {
		t.Fatalf("rows %d %v", rows, err)
	}
	forget()
	if applied() {
		t.Fatal("the fingerprint did not know the migration")
	}

	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "refusing to drop the Event notification choices") {
		t.Fatalf("down with a choice: %v", err)
	}
	if err := insert(uuid.New(), "push", "all", nil); err != nil {
		t.Fatalf("a refused down changed the checks: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM communication_preferences WHERE channel = 'push' OR scope = 'event'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	if err := insert(uuid.New(), "push", "all", nil); err == nil {
		t.Fatal("down left the push channel")
	}
}
