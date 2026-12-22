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
		return id
	}
	old := create("open", edge.Add(-day))
	closed := create("closed", edge.Add(-time.Second))
	boundary := create("open", edge)
	recent := create("closed", now)
	screenshot := func(report uuid.UUID) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO media
   (id,uploaded_by,file_url,kind,file_type,purpose,visibility,encryption_algorithm,wrapped_data_key,key_version,status,scan_result,expires_at)
   VALUES ($1,$2,'private/test','IMAGE','image/png','problem_report_image','private','test','test',1,'pending','clean',now()+interval '24 hours')`, id, person); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO problem_report_images(report_id,media_id,position) VALUES ($1,$2,0)`, report, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	expiring, held := screenshot(old), screenshot(recent)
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
	}
	// The screenshot of a deleted report expires at once; the other stays.
	const state = `SELECT status || ':' || COALESCE(expires_at <= clock_timestamp(), false)::text FROM media WHERE id=$1`
	if a, b := scalar[string](t, pool, state, expiring), scalar[string](t, pool, state, held); a != "detached:true" || b != "attached:false" {
		t.Fatalf("screenshots: deleted report %s, kept report %s", a, b)
	}
	if r := run(retention.ModeApply); r.Matched != 0 || r.Changed != 0 {
		t.Fatal("second apply")
	}
}
