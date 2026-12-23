package retention_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// newsFixture writes News through the states the workflow moves them.
type newsFixture struct {
	t    *testing.T
	pool *pgxpool.Pool
}

func (f newsFixture) news(at time.Time) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	exec(f.t, f.pool, `INSERT INTO news (id, kind, source, created_at, updated_at) VALUES ($1, 'haber', 'panel', $2, $2)`, id, at)
	return id
}

// version is version number of newsID, last changed at, showing cover.
func (f newsFixture) version(newsID uuid.UUID, number int, state string, at time.Time, cover *uuid.UUID) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	exec(f.t, f.pool, `INSERT INTO news_versions (id, news_id, number, state, title, cover, created_at, updated_at)
		VALUES ($1, $2, $3, 'draft', 'Bir', CASE WHEN $4::text IS NULL THEN NULL ELSE jsonb_build_object('mediaId', $4::text, 'alt', 'Kapak') END, $5, $5)`,
		id, newsID, number, cover, at)
	step := func(sql string) { exec(f.t, f.pool, sql, id, at) }
	if state == "draft" {
		exec(f.t, f.pool, `UPDATE news SET draft_version_id = $1 WHERE id = $2`, id, newsID)
		return id
	}
	step(`UPDATE news_versions SET state = 'in_review', submitted_at = $2 WHERE id = $1`)
	switch state {
	case "in_review":
		exec(f.t, f.pool, `UPDATE news SET pending_version_id = $1 WHERE id = $2`, id, newsID)
	case "live", "withdrawn after approval":
		step(`UPDATE news_versions SET state = 'approved', approval = 'approved', decided_at = $2 WHERE id = $1`)
		if state != "live" {
			step(`UPDATE news_versions SET state = 'withdrawn', updated_at = $2 WHERE id = $1`)
			break
		}
		exec(f.t, f.pool, `WITH old AS (UPDATE news_versions SET state = 'superseded' WHERE news_id = $1 AND state = 'live')
			UPDATE news SET live_version_id = NULL WHERE id = $1`, newsID)
		exec(f.t, f.pool, `WITH live AS (UPDATE news_versions SET state = 'live', published_at = $3 WHERE id = $1)
			UPDATE news SET live_version_id = $1, published_slug = 'haber-' || $2::uuid::text, inscribed_state = 'live' WHERE id = $2`, id, newsID, at)
	default:
		exec(f.t, f.pool, `UPDATE news_versions SET state = $2, decided_at = $3 WHERE id = $1`, id, state, at)
	}
	return id
}

func (f newsFixture) trashed(at time.Time) uuid.UUID {
	f.t.Helper()
	id := f.news(at)
	f.version(id, 1, "draft", at, nil)
	exec(f.t, f.pool, `UPDATE news SET trashed_at = $2, updated_at = $2 WHERE id = $1`, id, at)
	return id
}

func (f newsFixture) media() uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	exec(f.t, f.pool, `INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
		VALUES ($1, 'a.jpg', 'image/jpeg', $2, 8, 'IMAGE', 'news_image', 'pending')`, id, "images/"+id.String()+".jpg")
	return id
}

func (f newsFixture) has(table string, id uuid.UUID) bool {
	f.t.Helper()
	return scalar[bool](f.t, f.pool, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE id = $1)`, id)
}

func (f newsFixture) kept(table string, want map[uuid.UUID]string) {
	f.t.Helper()
	for id, name := range want {
		if !f.has(table, id) {
			f.t.Errorf("%s: deleted", name)
		}
	}
}

func (f newsFixture) gone(table string, want map[uuid.UUID]string) {
	f.t.Helper()
	for id, name := range want {
		if f.has(table, id) {
			f.t.Errorf("%s: kept", name)
		}
	}
}

func newsApplyConfig() retention.Config {
	return retention.Config{Mode: retention.ModeApply, Period: 90 * day, MediaRecoveryWindow: 30 * day, NewsApply: true}
}

// sweepNews runs one News rule at testNow: a dry run, an apply that changes
// what it counted and one that finds nothing.
func sweepNews(t *testing.T, pool *pgxpool.Pool, rule string, matched, overdue int64) {
	t.Helper()
	now := testNow
	s := sweeper(pool, newsApplyConfig(), &now, nil)
	for i, want := range []counts{
		{matched, 0, 0, overdue, 0, retention.RuleDryRun},
		{matched, matched, 0, 0, 0, retention.RuleOK},
		{0, 0, 0, 0, 0, retention.RuleOK},
	} {
		mode := retention.ModeApply
		if i == 0 {
			mode = retention.ModeDryRun
		}
		report, err := s.Run(context.Background(), retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: rule})
		if err != nil {
			t.Fatal(err)
		}
		check(t, fmt.Sprintf("%s run %d", rule, i+1), report, map[string]counts{rule: want})
	}
}

// A News in the trash goes 30 days after it was put there, with its versions;
// its audit events stay.
func TestNewsTrashGoesAfterThirtyDays(t *testing.T) {
	pool := migrated(t)
	f := newsFixture{t, pool}
	old, edge, young := f.trashed(testNow.Add(-32*day)), f.trashed(testNow.Add(-30*day-time.Hour)), f.trashed(testNow.Add(-29*day))
	decided := f.news(testNow.Add(-40 * day))
	f.version(decided, 1, "returned", testNow.Add(-35*day), nil)
	exec(t, pool, `UPDATE news SET trashed_at = $2 WHERE id = $1`, decided, testNow.Add(-32*day))
	open := f.news(testNow.Add(-400 * day))
	f.version(open, 1, "draft", testNow.Add(-400*day), nil)
	exec(t, pool, `INSERT INTO news_events (id, news_id, kind, occurred_at) VALUES (gen_random_uuid(), $1, 'trashed', $2)`, old, testNow.Add(-32*day))

	sweepNews(t, pool, "news_trash", 3, 2)
	f.gone("news", map[uuid.UUID]string{old: "old", edge: "just due", decided: "returned, then trashed"})
	f.kept("news", map[uuid.UUID]string{young: "young", open: "a draft nobody trashed"})
	if n := scalar[int](t, pool, `SELECT count(*) FROM news_versions`); n != 2 {
		t.Fatalf("%d versions, want the kept News's two", n)
	}
	if n := scalar[int](t, pool, `SELECT count(*) FROM news_events`); n != 1 {
		t.Fatalf("%d audit events", n)
	}
}

// A version that came back goes a year after its last change. One that was
// published, or still waits, or is a draft never does.
func TestNewsUnpublishedVersionsGoAfterAYear(t *testing.T) {
	pool := migrated(t)
	f := newsFixture{t, pool}
	old, edge, young := testNow.Add(-367*day), testNow.Add(-365*day-time.Hour), testNow.Add(-364*day)
	gone, kept := map[uuid.UUID]string{}, map[uuid.UUID]string{}

	published := f.news(old)
	kept[f.version(published, 1, "live", old, nil)] = "superseded"
	kept[f.version(published, 2, "live", old, nil)] = "live"
	number := 2
	for _, state := range []string{"returned", "rejected", "withdrawn", "dropped", "withdrawn after approval"} {
		gone[f.version(published, number+1, state, old, nil)] = state
		gone[f.version(published, number+2, state, edge, nil)] = state + " just due"
		kept[f.version(published, number+3, state, young, nil)] = state + " young"
		number += 3
	}
	kept[f.version(published, number+1, "draft", old, nil)] = "draft"
	waiting := f.news(old)
	kept[f.version(waiting, 1, "in_review", old, nil)] = "waiting"

	sweepNews(t, pool, "news_unpublished_versions", 10, 5)
	f.gone("news_versions", gone)
	f.kept("news_versions", kept)
	f.kept("news", map[uuid.UUID]string{published: "published", waiting: "waiting"})
}

// A deleted version lets its Media go, to be purged seven days later, but
// not one another version still shows, of the same News or another.
func TestNewsSweepKeepsMediaAnotherVersionLinks(t *testing.T) {
	pool := migrated(t)
	f := newsFixture{t, pool}
	old := testNow.Add(-400 * day)
	alone, live, elsewhere, thrown := f.media(), f.media(), f.media(), f.media()
	published := f.news(old)
	f.version(published, 1, "live", old, &live)
	f.version(published, 2, "returned", old, &live)
	f.version(published, 3, "returned", old, &alone)
	f.version(published, 4, "rejected", old, &elsewhere)
	other := f.news(old)
	f.version(other, 1, "draft", old, &elsewhere)
	trashed := f.news(old)
	f.version(trashed, 1, "draft", old, &thrown)
	exec(t, pool, `UPDATE news SET trashed_at = $2 WHERE id = $1`, trashed, old)

	sweepNews(t, pool, "news_unpublished_versions", 3, 3)
	sweepNews(t, pool, "news_trash", 1, 1)
	for id, want := range map[uuid.UUID]string{alone: "detached 7", live: "attached", elsewhere: "attached", thrown: "detached 7"} {
		if got := scalar[string](t, pool, `SELECT status || COALESCE(' ' || round(extract(epoch FROM expires_at - now()) / 86400)::text, '')
			FROM media WHERE id = $1`, id); got != want {
			t.Errorf("Media %s, want %s", got, want)
		}
	}
}

// The News whose last version the sweep deleted goes in the same run; one
// that reached inscribed stays even without a version.
func TestNewsWithoutVersionsGoes(t *testing.T) {
	pool := migrated(t)
	f := newsFixture{t, pool}
	old := testNow.Add(-400 * day)
	emptied := f.news(old)
	f.version(emptied, 1, "returned", old, nil)
	young := f.news(testNow.Add(-29 * day))
	synced := f.news(old)
	exec(t, pool, `UPDATE news SET published_slug = 'bir', inscribed_state = 'archived' WHERE id = $1`, synced)

	now := testNow
	report, err := sweeper(pool, newsApplyConfig(), &now, nil).Run(context.Background(),
		retention.RunOptions{Mode: retention.ModeApply, Trigger: retention.TriggerSchedule})
	if err != nil || report.Status != retention.RunOK {
		t.Fatalf("%v %+v", err, report)
	}
	f.gone("news", map[uuid.UUID]string{emptied: "emptied"})
	f.kept("news", map[uuid.UUID]string{young: "young", synced: "in inscribed"})
}

func TestNewsAuditAndPinsGoAfterTheirPeriods(t *testing.T) {
	pool := migrated(t)
	f := newsFixture{t, pool}
	id := f.news(testNow.Add(-4 * 365 * day))
	for _, age := range []time.Duration{3*365*day + 2*day, 3*365*day + time.Hour, 3*365*day - time.Hour, day} {
		exec(t, pool, `INSERT INTO news_events (id, news_id, kind, occurred_at) VALUES (gen_random_uuid(), $1, 'synced', $2)`, id, testNow.Add(-age))
	}
	sweepNews(t, pool, "news_events_age", 2, 1)

	for surface, ended := range map[string]time.Duration{"old": 32 * day, "edge": 30*day + time.Hour, "young": 29 * day, "pinned": -day} {
		exec(t, pool, `INSERT INTO news_surface_pins (surface, news_id, pinned_until, pinned_at) VALUES ($1, $2, $3, $3::timestamptz - interval '5 days')`,
			surface, id, testNow.Add(-ended))
	}
	sweepNews(t, pool, "news_surface_pins_ended", 2, 1)
	if got := scalar[string](t, pool, `SELECT string_agg(surface, ',' ORDER BY surface) FROM news_surface_pins`); got != "pinned,young" {
		t.Fatalf("pins left: %s", got)
	}
}

// Until NEWS_RETENTION=apply the News rules only count, in the schedule's
// apply run and in the command's past the brake, and their rows alarm nobody.
// The other rules apply as before.
func TestNewsRulesOnlyCountWithoutTheirSwitch(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	f := newsFixture{t, pool}
	old := testNow.Add(-4 * 365 * day)
	f.trashed(old)
	id := f.news(old)
	f.version(id, 1, "returned", old, nil)
	f.news(old)
	exec(t, pool, `INSERT INTO news_events (id, news_id, kind, occurred_at) VALUES (gen_random_uuid(), $1, 'created', $2)`, id, old)
	exec(t, pool, `INSERT INTO news_surface_pins (surface, news_id, pinned_until, pinned_at) VALUES ('artlab', $1, $2, $2::timestamptz - interval '1 day')`, id, old)
	exec(t, pool, `INSERT INTO news_mail_outbox (id, news_id, version_id, version_number, audience_key, idempotency_key, audience, format, slug,
		inscribed_version, state, created_at, next_attempt_at, done_at) VALUES (gen_random_uuid(), $1, $1, 1, 'members', 'a', '{}', 'full', 'bir', 1,
		'failed', $2, $2, $2)`, id, old)

	config := newsApplyConfig()
	config.NewsApply = false
	now := testNow
	log := &lines{}
	s := sweeper(pool, config, &now, log)
	report, err := s.Run(ctx, retention.RunOptions{Mode: retention.ModeApply, Trigger: retention.TriggerSchedule})
	if err != nil || report.Status != retention.RunOK {
		t.Fatalf("%v %+v", err, report)
	}
	rules := []string{"news_trash", "news_unpublished_versions", "news_without_versions", "news_events_age", "news_surface_pins_ended"}
	for _, name := range rules {
		if r := results(report)[name]; r.Status != retention.RuleDryRun || r.Matched != 1 || r.Changed != 0 || r.Overdue != 1 {
			t.Errorf("%s: %s, matched %d, changed %d, overdue %d", name, r.Status, r.Matched, r.Changed, r.Overdue)
		}
		if !strings.Contains(log.text(), "rule="+name+" version=1 mode=dry-run") {
			t.Errorf("%s is not logged as a dry run", name)
		}
		one, err := s.Run(ctx, retention.RunOptions{Mode: retention.ModeApply, Trigger: retention.TriggerCLI, Rule: name, AllowLarge: true})
		if err != nil || results(one)[name].Status != retention.RuleDryRun {
			t.Errorf("%s by hand: %v %+v", name, err, one)
		}
	}
	if got := scalar[string](t, pool, `SELECT concat_ws(' ', (SELECT count(*) FROM news), (SELECT count(*) FROM news_versions),
		(SELECT count(*) FROM news_events), (SELECT count(*) FROM news_surface_pins), (SELECT count(*) FROM news_mail_outbox))`); got != "3 2 1 1 0" {
		t.Fatalf("News, versions, events, pins, mails left: %s", got)
	}
	metrics := retention.NewMetrics(pool, config, func(retention.Attention) {})
	metrics.SetClock(func() time.Time { return now })
	if err := metrics.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if a := metrics.Attention(); len(a) != 0 {
		t.Fatalf("attention %+v", a)
	}
}

// What a transition changes while a sweep runs stays: the sweep passes over
// the rows it holds, and finds nothing once it committed.
func TestNewsSweepLeavesWhatATransitionChanges(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	f := newsFixture{t, pool}
	old := testNow.Add(-400 * day)
	trashed, empty, waiting := f.trashed(old), f.news(old), f.news(old)
	version, draft := f.version(waiting, 1, "in_review", old, nil), uuid.New()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE news SET trashed_at = NULL, updated_at = $2 WHERE id = $1`, []any{trashed, testNow}},
		{`INSERT INTO news_versions (id, news_id, number, state, title, created_at, updated_at) VALUES ($1, $2, 1, 'draft', 'Yeniden', $3, $3)`,
			[]any{draft, empty, testNow}},
		{`UPDATE news SET draft_version_id = $2, updated_at = $3 WHERE id = $1`, []any{empty, draft, testNow}},
		{`UPDATE news_versions SET state = 'dropped', updated_at = $2 WHERE id = $1`, []any{version, testNow}},
		{`UPDATE news SET pending_version_id = NULL, updated_at = $2 WHERE id = $1`, []any{waiting, testNow}},
	} {
		if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("%v\n%s", err, step.sql)
		}
	}
	now := testNow
	s := sweeper(pool, newsApplyConfig(), &now, nil)
	sweep := func(when string) {
		t.Helper()
		for _, rule := range []string{"news_trash", "news_unpublished_versions", "news_without_versions"} {
			report, err := s.Run(ctx, retention.RunOptions{Mode: retention.ModeApply, Trigger: retention.TriggerCLI, Rule: rule})
			if err != nil || results(report)[rule].Changed != 0 {
				t.Errorf("%s, %s: %v %+v", rule, when, err, report)
			}
		}
	}
	sweep("while it is under way")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	sweep("after it")
	f.kept("news", map[uuid.UUID]string{trashed: "out of the trash", empty: "a draft again", waiting: "dropped"})
	f.kept("news_versions", map[uuid.UUID]string{version: "just dropped", draft: "a new draft"})
}
