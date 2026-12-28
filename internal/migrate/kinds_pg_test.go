package migrate_test

import (
	"context"
	"os"
	"regexp"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

// Several migrations widen the same list of kinds, each with its whole list,
// so the last one decides: after all of them every kind the code writes is
// accepted, and any other is not.
func TestKindsAfterAllMigrations(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	r := seedCompetition(t, ctx, pool)
	for _, tt := range []struct {
		name, source, insert string
		// some are kinds of the migrations that widened the list.
		some []string
	}{
		{"lifecycle record", "../competition/audit/audit.go",
			`INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), '` + r.competition.String() + `', $1, '{}')`,
			[]string{"name_shown", "award_given", "member_joined", "staff_granted", "copied_from", "series_attached", "results_imported", "emails_exported"}},
		{"mail outbox", "../mailoutbox/mailoutbox.go",
			`INSERT INTO mail_outbox (id, kind, ref_id) VALUES (gen_random_uuid(), $1, gen_random_uuid())`,
			[]string{"team_meeting_changed", "team_meeting_reminder", "competition_entry_added", "problem_answered", "club_membership_recorded"}},
	} {
		source, err := os.ReadFile(tt.source)
		if err != nil {
			t.Fatal(err)
		}
		kinds := map[string]bool{}
		for _, m := range regexp.MustCompile(`Kind\s+= "([a-z_]+)"`).FindAllStringSubmatch(string(source), -1) {
			kinds[m[1]] = true
		}
		for _, kind := range tt.some {
			if !kinds[kind] {
				t.Errorf("%s: %s is not among the code's kinds %v", tt.name, kind, kinds)
			}
		}
		for kind := range kinds {
			if _, err := pool.Exec(ctx, tt.insert, kind); err != nil {
				t.Errorf("%s: %s: %v", tt.name, kind, err)
			}
		}
		if _, err := pool.Exec(ctx, tt.insert, "unknown"); err == nil {
			t.Errorf("%s: an unknown kind is accepted", tt.name)
		}
	}
}
