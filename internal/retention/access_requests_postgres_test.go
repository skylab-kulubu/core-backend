package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// A finished access request goes a year after its ending, a waiting one
// never here.
func TestAccessRequestsAge(t *testing.T) {
	ctx := context.Background()
	pool := migrated(t)
	person := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES ($1,'person@example.test','A','B')`, person); err != nil {
		t.Fatal(err)
	}
	now := testNow
	edge := now.Add(-365 * day)
	before := edge.Add(-time.Second)
	kept := map[uuid.UUID]bool{}
	for _, r := range []struct {
		finished *time.Time
		kept     bool
	}{{&before, false}, {&edge, true}, {nil, true}} {
		id := uuid.New()
		kept[id] = r.kept
		if _, err := pool.Exec(ctx, `INSERT INTO access_requests (id, requester_id, group_id, group_path, status, created_at, expires_at, finished_at)
			VALUES ($1, $2, gen_random_uuid(), '/UYELER/ARGE/WEBLAB', CASE WHEN $3::timestamptz IS NULL THEN 'pending' ELSE 'denied' END, $4, $4, $3)`,
			id, person, r.finished, edge.Add(-100*day)); err != nil {
			t.Fatal(err)
		}
	}
	s := sweeper(pool, dryRunConfig(), &now, nil)
	for _, mode := range []retention.Mode{retention.ModeDryRun, retention.ModeApply} {
		report, err := s.Run(ctx, retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: "access_requests_age"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("run: %s %v", report.Status, err)
		}
		if r := results(report)["access_requests_age"]; r.Matched != 1 || (r.Changed == 1) != (mode == retention.ModeApply) {
			t.Fatalf("%s: %+v", mode, r)
		}
	}
	for id, want := range kept {
		if scalar[bool](t, pool, `SELECT EXISTS(SELECT 1 FROM access_requests WHERE id=$1)`, id) != want {
			t.Errorf("kept wrongly: want %t", want)
		}
	}
}
