package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// The team tasks' rules (ADR 0096): a submission's files, links
// and text go a year after the task's Season ended (a task without a
// Season: a year after its due), the version staying; a person's
// assignment loses the person, and the conversation and the named people
// go, once two Seasons after the task's have ended. A file's link going
// detaches its Media. The dry run counts what apply then changes; a
// second apply finds nothing.
func TestTeamTaskRules(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	day := 24 * time.Hour
	at := func(ago time.Duration) time.Time { return testNow.Add(-ago) }
	old, next, after, current := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	season := func(id uuid.UUID, start time.Time, end *time.Time) {
		exec(t, pool, `INSERT INTO seasons (id, name, start_date, end_date) VALUES ($1, $2, $3, $4)`, id, id.String(), start, end)
	}
	end := func(ago time.Duration) *time.Time { e := at(ago); return &e }
	season(old, at(3*365*day), end(2*365*day))
	season(next, at(2*365*day-60*day), end(365*day))
	season(after, at(300*day), end(30*day))
	season(current, at(25*day), nil)
	team, person, leader := uuid.New(), uuid.New(), uuid.New()
	type made struct{ task, assignment, submission, media uuid.UUID }
	task := func(season *uuid.UUID, due time.Time) made {
		t.Helper()
		m := made{task: uuid.New(), assignment: uuid.New(), submission: uuid.New(), media: uuid.New()}
		exec(t, pool, `INSERT INTO team_tasks (id, team_group_id, season_id, title, due_at, submission_type, status, published_at, created_at, updated_at)
			VALUES ($1, $2, $3, 'Ödev', $4, 'file', 'published', $4, $4, $4)`, m.task, team, season, due)
		exec(t, pool, `INSERT INTO team_task_people (task_id, user_id) VALUES ($1, $2)`, m.task, person)
		exec(t, pool, `INSERT INTO team_task_assignments (id, task_id, user_id, status, submitted_at, reviewed_by, created_at, updated_at)
			VALUES ($1, $2, $3, 'accepted', $4, $5, $4, $4)`, m.assignment, m.task, person, due, leader)
		exec(t, pool, `INSERT INTO team_task_submissions (id, assignment_id, version, kind, links, body, late, submitted_at)
			VALUES ($1, $2, 1, 'file', '{https://github.com/x/y}', 'not', false, $3)`, m.submission, m.assignment, due)
		exec(t, pool, `INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
			VALUES ($1, 'odev.pdf', 'application/pdf', $2, 8, 'FILE', 'team_submission', 'pending')`, m.media, "files/"+m.media.String())
		exec(t, pool, `INSERT INTO team_task_submission_files (submission_id, media_id, position) VALUES ($1, $2, 0)`, m.submission, m.media)
		exec(t, pool, `INSERT INTO team_task_comments (id, assignment_id, author_id, body, created_at) VALUES ($1, $2, $3, 'eline sağlık', $4)`,
			uuid.New(), m.assignment, leader, due)
		return m
	}
	inOld := task(&old, at(2*365*day+30*day))
	// No Season: counted from its due; one Season began after it and
	// ended, the current one has not.
	noSeason := task(nil, at(500*day))
	recent := task(&current, at(10*day))
	// A Season with no end that still runs, however long: its content stays.
	running := uuid.New()
	season(running, at(3*365*day), nil)
	open := task(&running, at(500*day))
	// A Season with no end archived over a year ago: the content goes a year
	// after the later of its archiving and the task's due.
	shelved := uuid.New()
	season(shelved, at(3*365*day), nil)
	exec(t, pool, `UPDATE seasons SET archived_at = $2 WHERE id = $1`, shelved, at(380*day))
	shelvedOld, shelvedLate := task(&shelved, at(500*day)), task(&shelved, at(100*day))

	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	only := func(mode retention.Mode, rule string) retention.RuleResult {
		t.Helper()
		report, err := s.Run(ctx, retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: rule})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("%s %s: %v %+v", mode, rule, err, report)
		}
		return results(report)[rule]
	}
	for _, c := range []struct {
		rule string
		n    int64
	}{
		{"team_task_files", 3}, {"team_task_submission_content", 3},
		{"team_task_people", 1}, {"team_task_comments", 1}, {"team_task_named_people", 1},
	} {
		if r := only(retention.ModeDryRun, c.rule); r.Matched != c.n || r.Changed != 0 {
			t.Fatalf("%s dry run %+v", c.rule, r)
		}
		if r := only(retention.ModeApply, c.rule); r.Matched != c.n || r.Changed != c.n {
			t.Fatalf("%s apply %+v", c.rule, r)
		}
		if r := only(retention.ModeApply, c.rule); r.Matched != 0 {
			t.Fatalf("%s second apply %+v", c.rule, r)
		}
	}
	for _, c := range []struct {
		m                made
		files, removed   bool
		named, comment   bool
		status, attached string
	}{
		{inOld, false, true, false, false, "accepted", "detached"},
		{noSeason, false, true, true, true, "accepted", "detached"},
		{recent, true, false, true, true, "accepted", "attached"},
		{open, true, false, true, true, "accepted", "attached"},
		{shelvedOld, false, true, true, true, "accepted", "detached"},
		{shelvedLate, true, false, true, true, "accepted", "attached"},
	} {
		if got := scalar[int](t, pool, `SELECT count(*) FROM team_task_submission_files WHERE submission_id = $1`, c.m.submission) == 1; got != c.files {
			t.Errorf("task %s: file kept %v, want %v", c.m.task, got, c.files)
		}
		if got := scalar[bool](t, pool, `SELECT content_removed_at IS NOT NULL AND links = '{}' AND body = '' FROM team_task_submissions WHERE id = $1`, c.m.submission); got != c.removed {
			t.Errorf("task %s: content removed %v, want %v", c.m.task, got, c.removed)
		}
		if got := scalar[int](t, pool, `SELECT count(*) FROM team_task_submissions WHERE id = $1`, c.m.submission); got != 1 {
			t.Errorf("task %s: the version went", c.m.task)
		}
		if got := scalar[bool](t, pool, `SELECT user_id IS NOT NULL AND reviewed_by IS NOT NULL FROM team_task_assignments
			WHERE id = $1 AND (user_id IS NULL) = (person_removed_at IS NOT NULL)`, c.m.assignment); got != c.named {
			t.Errorf("task %s: assignment named %v, want %v", c.m.task, got, c.named)
		}
		if got := scalar[string](t, pool, `SELECT status FROM team_task_assignments WHERE id = $1`, c.m.assignment); got != c.status {
			t.Errorf("task %s: status %s", c.m.task, got)
		}
		if got := scalar[int](t, pool, `SELECT count(*) FROM team_task_comments WHERE assignment_id = $1`, c.m.assignment) == 1; got != c.comment {
			t.Errorf("task %s: comment kept %v, want %v", c.m.task, got, c.comment)
		}
		if got := scalar[int](t, pool, `SELECT count(*) FROM team_task_people WHERE task_id = $1`, c.m.task) == 1; got != c.named {
			t.Errorf("task %s: named person kept %v, want %v", c.m.task, got, c.named)
		}
		if got := scalar[string](t, pool, `SELECT status FROM media WHERE id = $1`, c.m.media); got != c.attached {
			t.Errorf("task %s: Media %s, want %s", c.m.task, got, c.attached)
		}
	}
}
