package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

func TestProblemReportsAge(t *testing.T) {
	ctx := context.Background()
	pool := migrated(t)
	person := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES ($1,'report@example.test','A','B')`, person); err != nil {
		t.Fatal(err)
	}
	now := testNow
	edge := now.Add(-365 * day)
	create := func(status string, at time.Time) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO problem_reports
   (id,reporter_id,app,team_group_id,kind,description,status,created_at,updated_at)
   VALUES ($1,$2,'skyapp',gen_random_uuid(),'bug','An example report',$3,$4,$5)`, id, person, status, at, now); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO problem_report_answer_notices(id,report_id,revision_at,answer)
   VALUES (gen_random_uuid(),$1,$2,'A pending answer')`, id, now); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := create("open", edge.Add(-day))
	closed := create("closed", edge.Add(-time.Second))
	boundary := create("open", edge)
	recent := create("closed", now)
	s := sweeper(pool, dryRunConfig(), &now, nil)
	run := func(mode retention.Mode) retention.RuleResult {
		t.Helper()
		report, err := s.Run(ctx, retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: "problem_reports_age"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("run: %s %v", report.Status, err)
		}
		return results(report)["problem_reports_age"]
	}
	if r := run(retention.ModeDryRun); r.Matched != 2 || r.Changed != 0 || scalar[int](t, pool, `SELECT count(*) FROM problem_reports`) != 4 {
		t.Fatal("dry run")
	}
	if r := run(retention.ModeApply); r.Matched != 2 || r.Changed != 2 {
		t.Fatal("apply")
	}
	for id, kept := range map[uuid.UUID]bool{old: false, closed: false, boundary: true, recent: true} {
		if scalar[bool](t, pool, `SELECT EXISTS(SELECT 1 FROM problem_reports WHERE id=$1)`, id) != kept {
			t.Error("wrong report kept")
		}
		if scalar[bool](t, pool, `SELECT EXISTS(SELECT 1 FROM problem_report_answer_notices WHERE report_id=$1)`, id) != kept {
			t.Error("pending copy outlived its report or was removed early")
		}
	}
	if r := run(retention.ModeApply); r.Matched != 0 || r.Changed != 0 {
		t.Fatal("second apply")
	}
}
