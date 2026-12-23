package mailoutbox_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

func TestProblemAnswerNoticeLifecycle(t *testing.T) {
	ctx := t.Context()
	pool := migrated(t)
	reporter := uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,email,first_name,last_name) VALUES($1,'person@example.test','Ada','A')`, reporter)
	answered := func() uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(`INSERT INTO problem_reports(id,reporter_id,team_group_id,app,kind,description,answer)
            VALUES($1,$2,gen_random_uuid(),'skyapp','bug','An example report','current reply')`, id, reporter)
		return id
	}
	const kind = mailoutbox.KindProblemAnswered
	replace := func(report uuid.UUID) {
		t.Helper()
		if err := mailoutbox.Replace(ctx, pool, kind, report); err != nil {
			t.Fatal(err)
		}
	}
	store := mailoutbox.NewPostgresStore(pool)
	claim := func(want ...uuid.UUID) []mailoutbox.Row {
		t.Helper()
		// A fresh store represents another replica or a restart.
		rows, err := mailoutbox.NewPostgresStore(pool).Claim(ctx, []mailoutbox.Kind{kind}, 10, time.Minute)
		if err != nil || len(rows) != len(want) {
			t.Fatalf("claimed %d rows, want %d: %v", len(rows), len(want), err)
		}
		for i, row := range rows {
			if row.Ref != want[i] {
				t.Fatal("claimed another report")
			}
		}
		return rows
	}
	state := func(id uuid.UUID, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT concat_ws(' ', COALESCE(outcome,'waiting'), error_code, CASE WHEN claim_token IS NOT NULL THEN 'claimed' END)
            FROM mail_outbox WHERE id=$1`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("row is %q, want %q: %v", got, want, err)
		}
	}
	finish := func(row mailoutbox.Row, outcome mailoutbox.Outcome, code string, want error) {
		t.Helper()
		if err := store.Finish(ctx, row.ID, row.ClaimToken, outcome, code, time.Hour); !errors.Is(err, want) {
			t.Fatalf("finish %s: %v, want %v", outcome, err, want)
		}
	}

	// A lapsed lease is claimed again as the same row; the late worker can
	// no longer settle it.
	report := answered()
	replace(report)
	late := claim(report)[0]
	claim()
	exec(`UPDATE mail_outbox SET claimed_until=now()-interval '1 second' WHERE id=$1`, late.ID)
	finish(late, mailoutbox.Expired, "expired", mailoutbox.ErrLeaseLost)
	first := claim(report)[0]
	if first.ID != late.ID || first.ClaimToken == late.ClaimToken || first.Attempts != 2 {
		t.Fatal("lapsed lease was not claimed again under the same key")
	}
	finish(first, "", "skynotify_503", nil)
	state(first.ID, "waiting skynotify_503")
	claim()

	// A row put off is replaced by one that is due at once.
	replace(report)
	state(first.ID, "skipped superseded")
	second := claim(report)[0]
	if second.ID == first.ID || second.Attempts != 1 {
		t.Fatal("a new answer reused the old row")
	}

	// Replaced during its send, the claimed row holds the new one back
	// until that send ends, however it ends.
	for _, end := range []struct {
		outcome    mailoutbox.Outcome
		code, want string
	}{
		{mailoutbox.Sent, "", "sent"},
		{mailoutbox.Skipped, "", "skipped superseded"},
		{"", "skynotify_503", "skipped superseded"},
		{mailoutbox.Refused, "skynotify_422", "skipped superseded"},
	} {
		replace(report)
		state(second.ID, "skipped superseded claimed")
		claim()
		other := second
		other.ClaimToken = uuid.New()
		finish(other, mailoutbox.Sent, "", mailoutbox.ErrLeaseLost)
		claim()
		finish(second, end.outcome, end.code, mailoutbox.ErrSuperseded)
		state(second.ID, end.want)
		finish(second, mailoutbox.Sent, "", mailoutbox.ErrLeaseLost)
		next := claim(report)[0]
		if next.ID == second.ID || next.Attempts != 1 {
			t.Fatal("a new answer reused the old row")
		}
		second = next
	}

	// Without an answer SkyNotify may still be working on the old text. The
	// row itself is tried again after its backoff, not after its lease; one
	// that replaces it waits for the lease, whether it was written during the
	// send or after it.
	const unanswered = "skynotify_unreachable"
	due := func(id uuid.UUID) {
		t.Helper()
		exec(`UPDATE mail_outbox SET next_attempt_at=now() WHERE id=$1`, id)
	}
	lapse := func(id uuid.UUID) {
		t.Helper()
		exec(`UPDATE mail_outbox SET claimed_until=now()-interval '1 second' WHERE id=$1`, id)
	}
	finish(second, "", unanswered, nil)
	state(second.ID, "waiting "+unanswered)
	claim()
	due(second.ID)
	if again := claim(report)[0]; again.ID != second.ID || again.Attempts != 2 {
		t.Fatal("an unanswered try did not go again as the same row")
	} else {
		second = again
	}
	replace(report)
	finish(second, "", unanswered, mailoutbox.ErrSuperseded)
	state(second.ID, "skipped superseded")
	claim()
	lapse(second.ID)
	second = claim(report)[0]
	finish(second, "", unanswered, nil)
	replace(report)
	claim()
	lapse(second.ID)
	second = claim(report)[0]

	// A worker that died holds it back no longer than its lease. Another
	// report's row never waits for this one.
	replace(report)
	elsewhere := answered()
	replace(elsewhere)
	finish(claim(elsewhere)[0], mailoutbox.Sent, "", nil)
	lapse(second.ID)
	finish(second, mailoutbox.Sent, "", mailoutbox.ErrLeaseLost)
	last := claim(report)[0]
	finish(last, mailoutbox.Sent, "", nil)
	claim()

	// Replace and what it belongs to commit together or not at all.
	replace(report)
	rolledBack := errors.New("rolled back")
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := mailoutbox.Replace(ctx, tx, kind, report); err != nil {
			return err
		}
		return rolledBack
	}); !errors.Is(err, rolledBack) {
		t.Fatal(err)
	}
	if count(t, pool, `ref_id=$1 AND done_at IS NULL`, report) != 1 {
		t.Fatal("rolled back replacement")
	}

	// The purge runs without a deliverer: it settles what waited 48 hours
	// and what has no answer left to send, and nothing else.
	expired, cleared, deleted, deletedLate, minutes := answered(), answered(), answered(), answered(), answered()
	for _, id := range []uuid.UUID{expired, cleared, deleted, deletedLate, minutes} {
		replace(id)
	}
	exec(`UPDATE mail_outbox SET created_at=now()-interval '48 hours 1 minute' WHERE ref_id IN ($1,$2)`, expired, deletedLate)
	exec(`UPDATE mail_outbox SET created_at=now()-interval '47 hours 56 minutes' WHERE ref_id=$1`, minutes)
	exec(`UPDATE problem_reports SET answer=NULL WHERE id=$1`, cleared)
	exec(`DELETE FROM problem_reports WHERE id IN ($1,$2)`, deleted, deletedLate)
	// Only an answer the reporter should have had counts as expired, once.
	for _, want := range []int64{1, 0} {
		if n, gone, err := mailoutbox.NewPostgresStore(pool).Purge(ctx, mailoutbox.Retention); err != nil || n != want || gone != 0 {
			t.Fatalf("purge expired %d and deleted %d, want %d and 0: %v", n, gone, want, err)
		}
	}
	for id, want := range map[uuid.UUID]string{
		expired: `outcome='expired' AND attempts=0`, cleared: `outcome='skipped'`, deleted: `outcome='skipped'`, deletedLate: `outcome='skipped'`,
		minutes: `done_at IS NULL`, report: `done_at IS NULL`,
	} {
		if count(t, pool, `ref_id=$1 AND `+want+` AND claim_token IS NULL AND created_at=(SELECT max(created_at) FROM mail_outbox WHERE ref_id=$1)`, id) != 1 {
			t.Errorf("after the purge a row is not %s", want)
		}
	}
	d := &fakeDeliverer{}
	w := mailoutbox.NewWorker(store, map[mailoutbox.Kind]mailoutbox.Deliverer{kind: d}, t.Logf)
	if n, err := w.Pass(ctx, mailoutbox.Batch); err != nil || n != 2 || len(d.refs) != 2 {
		t.Fatalf("live answers after the purge: %d %v", n, err)
	}
}
