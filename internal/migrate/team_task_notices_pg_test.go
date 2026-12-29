package migrate_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// The two checks take the new values and keep the old ones, the fingerprints
// record the migrations without running them again, and the down refuses while
// a notice waits or a person has a choice.
func TestTeamTaskNoticesMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, validate = "20261222120000", "20261222121000"
	down := readDown(t, version+"_team_task_notices.down.sql")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	rerun := func(version string, want int) {
		t.Helper()
		exec(`DELETE FROM schema_migrations WHERE version = ` + version)
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(report.Applied) != want || !recorded(t, pool, version) {
			t.Fatalf("%s: %d applied, want %d: %v", version, len(report.Applied), want, err)
		}
	}
	validated := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE convalidated
			AND conname IN ('mail_outbox_kind_check', 'communication_preferences_category_check')`).Scan(&got); err != nil || got != want {
			t.Fatalf("%d checks validated, want %d: %v", got, want, err)
		}
	}
	queue := func(kind string) error {
		_, err := pool.Exec(ctx, `INSERT INTO mail_outbox (id, kind, ref_id) VALUES (gen_random_uuid(), $1, gen_random_uuid())`, kind)
		return err
	}
	choose := func(channel, kind string) error {
		_, err := pool.Exec(ctx, `INSERT INTO communication_preferences (user_id, channel, scope, group_id, news_kind, enabled, source)
			VALUES ($1, $2, 'team', 'g-1', $3, false, 'account_center')`, uuid.New(), channel, kind)
		return err
	}
	// As the newest schema has them.
	rerun(version, 0)
	rerun(validate, 0)
	// The schema these migrations left: a later one lets a Team's work on push.
	exec(readDown(t, phonePreferencesVersion+"_phone_notification_preferences.down.sql"))
	validated(2)
	rerun(version, 0)
	rerun(validate, 0)
	for _, kind := range []string{"consent_confirmation", "certificate_auto_finalized", "problem_answered", "problem_reported", "task_assigned", "task_reviewed"} {
		if err := queue(kind); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"duyuru", "haber"} {
		if err := choose("email", kind); err != nil {
			t.Fatal(err)
		}
	}
	if queue("task_deleted") == nil || choose("push", "calisma") == nil || choose("email", "baska") == nil {
		t.Fatal("the checks take anything")
	}

	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "pending team task notices") {
		t.Fatalf("down with a notice waiting: %v", err)
	}
	exec(`UPDATE mail_outbox SET done_at = now(), outcome = 'sent' WHERE kind LIKE 'task_%'`)
	if err := choose("email", "calisma"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "team work choices") {
		t.Fatalf("down with a choice: %v", err)
	}
	exec(`DELETE FROM communication_preferences WHERE news_kind = 'calisma'`)
	exec(down)
	if queue("task_assigned") == nil || choose("email", "calisma") == nil {
		t.Fatal("the checks before are not back")
	}
	if err := queue("problem_reported"); err != nil {
		t.Fatalf("down dropped an earlier kind: %v", err)
	}
	rerun(version, 1)
	validated(0)
	rerun(validate, 1)
	validated(2)
}
