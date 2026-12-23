package migrate_test

import (
	"context"
	"os"
	"regexp"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// Several migrations widen the lifecycle record's kinds, each with its whole
// list, so the last one decides: after all of them every kind the code writes
// is accepted, and any other is not.
func TestCompetitionAuditKindsAfterAllMigrations(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	r := seedCompetition(t, ctx, pool)
	source, err := os.ReadFile("../competition/audit/audit.go")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, m := range regexp.MustCompile(`Kind\s+= "([a-z_]+)"`).FindAllStringSubmatch(string(source), -1) {
		kinds[m[1]] = true
	}
	for _, kind := range []string{"name_shown", "award_given", "member_joined", "staff_granted", "copied_from", "series_attached"} {
		if !kinds[kind] {
			t.Errorf("%s is not among the code's kinds %v", kind, kinds)
		}
	}
	const insert = `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, $2, '{}')`
	for kind := range kinds {
		if _, err := pool.Exec(ctx, insert, r.competition, kind); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if _, err := pool.Exec(ctx, insert, r.competition, "unknown"); err == nil {
		t.Error("an unknown kind is accepted")
	}
}
