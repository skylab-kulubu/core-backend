package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// A resource's file goes a year after its Season ended (without a Season, a
// year after it was added; a Season with no end keeps it while it runs, and
// ends once archived), the resource and every link and note staying; a
// completed module loses the person once two Seasons that began after it
// have ended, the row staying as a count.
func TestTeamLearningRules(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	day := 24 * time.Hour
	at := func(days int) time.Time { return testNow.Add(-time.Duration(days) * day) }
	season := func(start time.Time, end any) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(t, pool, `INSERT INTO seasons (id, name, start_date, end_date) VALUES ($1, $2, $3, $4)`, id, id.String(), start, end)
		return id
	}
	old := season(at(1000), at(700))
	season(at(690), at(400))
	season(at(20), nil)
	last := season(at(390), at(30))
	running, shelved := season(at(1200), nil), season(at(1200), nil)
	exec(t, pool, `UPDATE seasons SET archived_at = $2 WHERE id = $1`, shelved, at(380))

	resource := func(season any, added time.Time, kind string) (uuid.UUID, uuid.UUID) {
		t.Helper()
		id, file := uuid.New(), uuid.New()
		var link any
		url := ""
		if kind == "file" {
			link = file
			exec(t, pool, `INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
				VALUES ($1, 'ders.pdf', 'application/pdf', $2, 8, 'FILE', 'team_resource', 'pending')`, file, "files/"+file.String())
		} else {
			url = "https://x.test"
		}
		exec(t, pool, `INSERT INTO team_resources (id, team_group_id, season_id, kind, title, url, media_id, created_at) VALUES ($1, $2, $3, $4, 'x', $5, $6, $7)`,
			id, uuid.New(), season, kind, url, link, added)
		return id, file
	}
	oldFile, oldMedia := resource(old, at(800), "file")
	loose, looseMedia := resource(nil, at(366), "file")
	lastFile, lastMedia := resource(last, at(389), "file")
	runningFile, runningMedia := resource(running, at(1100), "file")
	shelvedFile, shelvedMedia := resource(shelved, at(1100), "file")
	resource(old, at(800), "link")
	resource(nil, at(364), "file")

	course, module := uuid.New(), uuid.New()
	exec(t, pool, `INSERT INTO team_courses (id, team_group_id, title) VALUES ($1, $2, 'x')`, course, uuid.New())
	exec(t, pool, `INSERT INTO team_course_modules (id, course_id, position, title) VALUES ($1, $2, 1, 'x')`, module, course)
	done := func(when time.Time) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(t, pool, `INSERT INTO team_module_progress (id, module_id, user_id, completed_at, source) VALUES ($1, $2, $3, $4, 'manual')`, id, module, uuid.New(), when)
		return id
	}
	doneOld, doneNext, doneNow := done(at(800)), done(at(500)), done(at(5))

	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	for _, c := range []struct {
		rule string
		n    int64
	}{{"team_resource_files", 3}, {"team_module_progress_people", 1}} {
		for i, want := range []struct {
			mode             retention.Mode
			matched, changed int64
		}{{retention.ModeDryRun, c.n, 0}, {retention.ModeApply, c.n, c.n}, {retention.ModeApply, 0, 0}} {
			report, err := s.Run(ctx, retention.RunOptions{Mode: want.mode, Trigger: retention.TriggerCLI, Rule: c.rule})
			if err != nil || report.Status != retention.RunOK {
				t.Fatalf("%s run %d: %v %+v", c.rule, i, err, report)
			}
			if r := results(report)[c.rule]; r.Matched != want.matched || r.Changed != want.changed {
				t.Fatalf("%s run %d: %+v", c.rule, i, r)
			}
		}
	}
	for id, want := range map[uuid.UUID]bool{oldFile: true, loose: true, lastFile: false, runningFile: false, shelvedFile: true} {
		if got := scalar[bool](t, pool, `SELECT media_id IS NULL AND file_removed_at IS NOT NULL FROM team_resources WHERE id = $1`, id); got != want {
			t.Errorf("resource %s: file removed %v, want %v", id, got, want)
		}
	}
	for id, want := range map[uuid.UUID]string{oldMedia: "detached", looseMedia: "detached", lastMedia: "attached", runningMedia: "attached", shelvedMedia: "detached"} {
		if got := scalar[string](t, pool, `SELECT status FROM media WHERE id = $1`, id); got != want {
			t.Errorf("media %s: %s, want %s", id, got, want)
		}
	}
	for id, want := range map[uuid.UUID]bool{doneOld: false, doneNext: true, doneNow: true} {
		if got := scalar[bool](t, pool, `SELECT user_id IS NOT NULL FROM team_module_progress WHERE id = $1`, id); got != want {
			t.Errorf("progress %s names the person %v, want %v", id, got, want)
		}
	}
	if got := scalar[int](t, pool, `SELECT count(*) FROM team_resources`); got != 7 {
		t.Errorf("%d resources, want 7", got)
	}
}
