package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	phonePreferencesVersion         = "20261229100000"
	phonePreferencesValidateVersion = "20261229100100"
)

// The rows of the release before stay as they are, both fingerprints record
// their migration without running it again, and the down migration refuses
// while a person has a choice of the phone's, then puts the earlier check
// back.
func TestPhoneNotificationPreferencesMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	down := readDown(t, phonePreferencesVersion+"_phone_notification_preferences.down.sql")
	downValidate := readDown(t, phonePreferencesValidateVersion+"_phone_notification_preferences_validate.down.sql")
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(want int) {
		t.Helper()
		exec(`DELETE FROM schema_migrations WHERE version IN (` + phonePreferencesVersion + `, ` + phonePreferencesValidateVersion + `)`)
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(report.Applied) != want {
			t.Fatalf("applied %v, want %d: %v", report.Applied, want, err)
		}
	}
	insert := func(person uuid.UUID, channel, scope string, group, kind any) error {
		_, err := pool.Exec(ctx, `INSERT INTO communication_preferences (user_id, channel, scope, group_id, news_kind, enabled, source)
			VALUES ($1, $2, $3, $4, $5, false, 'account_center')`, person, channel, scope, group, kind)
		return err
	}
	type row struct {
		channel, scope string
		group, kind    any
	}
	earlier := []row{
		{"email", "all", nil, nil}, {"push", "all", nil, nil}, {"email", "club", nil, "duyuru"}, {"email", "team", "g", "haber"},
		{"email", "team", "g", "calisma"}, {"push", "event", nil, "updates"}, {"email", "event", nil, "messages"}, {"email", "tracking", nil, nil},
	}
	phone := []row{{"push", "account", nil, "membership"}, {"push", "account", nil, "security"}, {"push", "team", "g", "calisma"}}

	validated := func(want bool) {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `SELECT convalidated FROM pg_constraint WHERE conrelid = 'communication_preferences'::regclass
			AND conname = 'communication_preferences_category_check'`).Scan(&got); err != nil || got != want {
			t.Fatalf("the check is validated %v, want %v: %v", got, want, err)
		}
	}
	definition := func() string {
		t.Helper()
		var def string
		if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid = 'communication_preferences'::regclass
			AND conname = 'communication_preferences_category_check'`).Scan(&def); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(def, " NOT VALID")
	}

	// Taken back one by one, newest first: the second leaves the wider check
	// as the first added it, and only it runs again.
	wide := definition()
	validated(true)
	exec(downValidate)
	validated(false)
	if got := definition(); got != wide {
		t.Fatalf("the validating migration's down has another check:\n%s\n%s", got, wide)
	}
	apply(1)
	validated(true)
	exec(downValidate)
	exec(down)
	person := uuid.New()
	for _, r := range earlier {
		if err := insert(person, r.channel, r.scope, r.group, r.kind); err != nil {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	for _, r := range phone {
		if err := insert(person, r.channel, r.scope, r.group, r.kind); err == nil {
			t.Fatalf("the earlier check takes %+v", r)
		}
	}
	apply(2)
	validated(true)
	for _, r := range phone {
		if err := insert(person, r.channel, r.scope, r.group, r.kind); err != nil {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	for _, r := range []row{
		{"email", "account", nil, "membership"}, {"push", "account", nil, "updates"}, {"push", "account", nil, nil}, {"push", "account", "g", "security"},
		{"push", "team", "g", "haber"}, {"push", "team", nil, "calisma"}, {"push", "club", nil, "duyuru"}, {"push", "event", nil, "membership"},
	} {
		if err := insert(uuid.New(), r.channel, r.scope, r.group, r.kind); err == nil || !strings.Contains(err.Error(), "communication_preferences_category_check") {
			t.Errorf("%+v: %v", r, err)
		}
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM communication_preferences WHERE user_id = $1`, person).Scan(&rows); err != nil || rows != len(earlier)+len(phone) {
		t.Fatalf("rows %d %v", rows, err)
	}
	apply(0)

	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "refusing to drop the phone notification choices") {
		t.Fatalf("down with a choice: %v", err)
	}
	exec(`DELETE FROM communication_preferences WHERE scope = 'account' OR (scope = 'team' AND channel = 'push')`)
	exec(down)
	if err := insert(uuid.New(), "push", "account", nil, "security"); err == nil {
		t.Fatal("down left the wider check")
	}
}
