package retention_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// access_review_items_age deletes a review's items 30 days after it closed,
// or after its last moment while it waits in closing, and keeps the review.
func TestAccessReviewItemsAge(t *testing.T) {
	pool := migrated(t)
	now := testNow
	review := func(status string, closesAt time.Time, closedAt *time.Time) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(t, pool, `INSERT INTO access_reviews (id, kind, scopes, dry_run, opens_at, closes_at, status, created_at, opened_at, closed_at, summary)
			VALUES ($1, 'manual', '{team_member}', true, $2, $3, $4, $2, $2, $5, '{"targets": []}')`,
			id, closesAt.Add(-90*day), closesAt, status, closedAt)
		exec(t, pool, `INSERT INTO access_review_items (id, review_id, scope, group_id, group_path, user_id)
			VALUES (gen_random_uuid(), $1, 'team_member', gen_random_uuid(), '/UYELER/ARGE/WEBLAB', gen_random_uuid())`, id)
		return id
	}
	at := func(ago time.Duration) *time.Time { t := now.Add(-ago); return &t }
	old := review("closed", now.Add(-31*day), at(31*day))
	// Its last moment passed 31 days ago, and it closed long after.
	late := review("closed", now.Add(-31*day), at(2*day))
	recent := review("closed", now.Add(-29*day), at(29*day))
	waiting := review("closing", now.Add(-31*day), nil)
	sweep := sweeper(pool, dryRunConfig(), &now, nil)
	run := func(mode retention.Mode, matched, changed int64) {
		t.Helper()
		report, err := sweep.Run(t.Context(), retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: "access_review_items_age"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("%s: %v", mode, err)
		}
		if r := results(report)["access_review_items_age"]; r.Matched != matched || r.Changed != changed {
			t.Fatalf("%s: %+v", mode, r)
		}
	}
	run(retention.ModeDryRun, 3, 0)
	run(retention.ModeApply, 3, 3)
	run(retention.ModeApply, 0, 0)
	if left := scalar[uuid.UUID](t, pool, `SELECT review_id FROM access_review_items`); left != recent {
		t.Fatalf("the items of %s stayed; old %s late %s waiting %s", left, old, late, waiting)
	}
	if n := scalar[int](t, pool, `SELECT count(*) FROM access_reviews WHERE summary IS NOT NULL`); n != 4 {
		t.Fatalf("%d reviews", n)
	}

	// An open review's items are never due.
	exec(t, pool, `DELETE FROM access_reviews WHERE id = $1`, waiting)
	review("open", now.Add(day), nil)
	run(retention.ModeApply, 0, 0)
}
