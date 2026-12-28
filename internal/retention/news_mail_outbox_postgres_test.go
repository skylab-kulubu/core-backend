package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/retention"
)

// news_mail_outbox_age deletes the record of a News e-mail three years after
// it ended (done_at), however it ended, and keeps younger ones. One still
// waiting stays however old it is, tried or not, and so do the News and its
// version. The dry run counts what apply then deletes, and a second apply
// finds nothing.
func TestNewsMailOutboxAgeDeletesMailsEndedThreeYearsAgo(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	const period = 3 * 365 * day
	created := testNow.Add(-2 * period)
	newsID, versionID := uuid.New(), uuid.New()
	exec(t, pool, `INSERT INTO news (id, kind, source, created_at, updated_at) VALUES ($1, 'haber', 'panel', $2, $2)`, newsID, created)
	// Published as the workflow does it: a draft, submitted, approved, live.
	exec(t, pool, `INSERT INTO news_versions (id, news_id, number, state, title, created_at, updated_at) VALUES ($1, $2, 1, 'draft', 'Bir', $3, $3)`,
		versionID, newsID, created)
	exec(t, pool, `UPDATE news_versions SET state = 'in_review', submitted_at = $2 WHERE id = $1`, versionID, created)
	exec(t, pool, `UPDATE news_versions SET state = 'approved', approval = 'approved', decided_at = $2 WHERE id = $1`, versionID, created)
	// The record points at its live version by the commit.
	exec(t, pool, `WITH live AS (UPDATE news_versions SET state = 'live', published_at = $3 WHERE id = $1)
		UPDATE news SET live_version_id = $1 WHERE id = $2`, versionID, newsID, created)
	// Every row was written six years ago: only its end may count.
	mail := func(state string, ended *time.Time, attempts int, claimed *time.Time) uuid.UUID {
		t.Helper()
		id := uuid.New()
		var task *uuid.UUID
		if state == "sent" {
			task = &id
		}
		exec(t, pool, `INSERT INTO news_mail_outbox (id, news_id, version_id, version_number, audience_key, idempotency_key, audience,
				format, slug, inscribed_version, approved_by, requested_by, state, created_at, next_attempt_at, claimed_until, attempts, done_at, task_id)
			VALUES ($1, $2, $3, 1, 'teams:' || $1::uuid, 'key:' || $1::uuid, '{}', 'full', 'bir', 1, $4, $4, $5, $6, $6, $7, $8, $9, $10)`,
			id, newsID, versionID, uuid.New(), state, created, claimed, attempts, ended, task)
		return id
	}
	kept := map[uuid.UUID]string{}
	gone := map[uuid.UUID]string{}
	for _, state := range []string{"sent", "failed", "cancelled"} {
		// Ended just past three years: due, not yet overdue (a day's grace).
		old, edge := testNow.Add(-period-2*day), testNow.Add(-period-12*time.Hour)
		young, recent := testNow.Add(-period+day), testNow.Add(-day)
		gone[mail(state, &old, 1, nil)] = state + " old"
		gone[mail(state, &edge, 1, nil)] = state + " just due"
		kept[mail(state, &young, 1, nil)] = state + " young"
		kept[mail(state, &recent, 1, nil)] = state + " recent"
	}
	lease, lapsed := testNow.Add(time.Minute), created.Add(time.Minute)
	kept[mail("pending", nil, 0, nil)] = "waiting"
	kept[mail("pending", nil, 9, nil)] = "tried again later"
	kept[mail("pending", nil, 1, &lease)] = "being sent"
	kept[mail("pending", nil, 1, &lapsed)] = "sender gone"

	now := testNow
	s := sweeper(pool, dryRunConfig(), &now, nil)
	only := func(mode retention.Mode) retention.RuleResult {
		t.Helper()
		report, err := s.Run(ctx, retention.RunOptions{Mode: mode, Trigger: retention.TriggerCLI, Rule: "news_mail_outbox_age"})
		if err != nil || report.Status != retention.RunOK {
			t.Fatalf("%s: %v %+v", mode, err, report)
		}
		return results(report)["news_mail_outbox_age"]
	}
	stays := func(id uuid.UUID) bool {
		t.Helper()
		return scalar[bool](t, pool, `SELECT EXISTS (SELECT 1 FROM news_mail_outbox WHERE id = $1)`, id)
	}
	if r := only(retention.ModeDryRun); r.Matched != 6 || r.Changed != 0 || r.Overdue != 3 {
		t.Fatalf("dry run %+v", r)
	}
	if got := scalar[int](t, pool, `SELECT count(*) FROM news_mail_outbox`); got != len(gone)+len(kept) {
		t.Fatalf("the dry run left %d rows, want %d", got, len(gone)+len(kept))
	}
	if r := only(retention.ModeApply); r.Matched != 6 || r.Changed != 6 || r.Overdue != 0 {
		t.Fatalf("apply %+v", r)
	}
	for id, name := range gone {
		if stays(id) {
			t.Errorf("%s: kept", name)
		}
	}
	for id, name := range kept {
		if !stays(id) {
			t.Errorf("%s: deleted", name)
		}
	}
	if got := scalar[int](t, pool, `SELECT count(*) FROM news n JOIN news_versions v ON v.id = n.live_version_id WHERE n.id = $1 AND v.id = $2 AND v.state = 'live'`, newsID, versionID); got != 1 {
		t.Fatal("the News or its version was deleted")
	}
	if r := only(retention.ModeApply); r.Matched != 0 || r.Changed != 0 {
		t.Fatalf("second apply %+v", r)
	}
}
