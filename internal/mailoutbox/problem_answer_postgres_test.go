package mailoutbox_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

func TestProblemAnswerNoticeLifecycle(t *testing.T) {
	ctx := t.Context()
	pool := migrated(t)
	reporter, report := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES($1,'person@example.test','Ada','A')`, reporter); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO problem_reports(id,reporter_id,team_group_id,app,kind,description,answer)
        VALUES($1,$2,gen_random_uuid(),'skyapp','bug','An example report','current reply')`, report, reporter); err != nil {
		t.Fatal(err)
	}
	const kind = mailoutbox.KindProblemAnswered
	makeNotice := func(n int) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO problem_report_answer_notices(id,report_id,revision_at,answer)
            VALUES($1,$2,$3,'private')`, id, report, time.Unix(int64(n), 0)); err != nil {
			t.Fatal(err)
		}
		if ok, err := mailoutbox.Enqueue(ctx, pool, kind, id); err != nil || !ok {
			t.Fatalf("enqueue: %v", err)
		}
		return id
	}
	copies := func(want int) {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM problem_report_answer_notices`).Scan(&n); err != nil || n != want {
			t.Fatalf("copies %d, expected %d: %v", n, want, err)
		}
	}
	store := mailoutbox.NewPostgresStore(pool)
	claim := func(want uuid.UUID) mailoutbox.Row {
		t.Helper()
		// A fresh store represents another replica or a restart.
		rows, err := mailoutbox.NewPostgresStore(pool).Claim(ctx, []mailoutbox.Kind{kind}, 10, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if want == uuid.Nil && len(rows) == 0 {
			return mailoutbox.Row{}
		}
		if len(rows) != 1 || rows[0].Ref != want {
			t.Fatalf("wrong revision or count %d", len(rows))
		}
		return rows[0]
	}
	first, second := makeNotice(1), makeNotice(2)
	abandoned := claim(first)
	claim(uuid.Nil)
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET claimed_until=now()-interval '1 second' WHERE id=$1`, abandoned.ID); err != nil {
		t.Fatal(err)
	}
	// The old token still matches. An expired lease cannot erase the
	// answer before a second worker gets around to claiming it.
	if err := store.Finish(ctx, abandoned.ID, abandoned.ClaimToken, mailoutbox.Expired, "expired", 0); !errors.Is(err, mailoutbox.ErrLeaseLost) {
		t.Fatal("expired lease settled a live answer")
	}
	copies(2)
	claimed := claim(first)
	if claimed.ID != abandoned.ID || claimed.ClaimToken == abandoned.ClaimToken || claimed.Attempts != 2 {
		t.Fatal("expired lease was not reclaimed under the same key")
	}
	claim(uuid.Nil)
	if err := store.Finish(ctx, claimed.ID, claimed.ClaimToken, "", "retry", time.Hour); err != nil {
		t.Fatal(err)
	}
	copies(2)
	claim(uuid.Nil)
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET next_attempt_at=now() WHERE id=$1`, claimed.ID); err != nil {
		t.Fatal(err)
	}
	retry := claim(first)
	if retry.ID != claimed.ID || retry.ClaimToken == claimed.ClaimToken || retry.Attempts != 3 {
		t.Fatal("changed delivery identity or stale lease")
	}
	if err := store.Finish(ctx, retry.ID, claimed.ClaimToken, mailoutbox.Sent, "", 0); !errors.Is(err, mailoutbox.ErrLeaseLost) {
		t.Fatal("stale settlement")
	}
	copies(2)
	if err := store.Finish(ctx, retry.ID, retry.ClaimToken, mailoutbox.Sent, "", 0); err != nil {
		t.Fatal(err)
	}
	copies(1)
	if ok, err := mailoutbox.Enqueue(ctx, pool, kind, first); err != nil || ok {
		t.Fatal("requeued a settled revision")
	}
	next := claim(second)
	if err := store.Finish(ctx, next.ID, next.ClaimToken, mailoutbox.Refused, "refused", 0); err != nil {
		t.Fatal(err)
	}
	copies(0)

	// Stale copies left by a broken trigger and a revision one minute past
	// expiry must not stall a correction with just four minutes left.
	orphan, settled := makeNotice(3), makeNotice(4)
	old, fresh, last := makeNotice(5), makeNotice(6), makeNotice(7)
	if _, err := pool.Exec(ctx, `ALTER TABLE mail_outbox DISABLE TRIGGER mail_outbox_clear_problem_answer`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM mail_outbox WHERE ref_id=$1`, orphan); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET done_at=now(),outcome='sent' WHERE ref_id=$1`, settled); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE mail_outbox ENABLE TRIGGER mail_outbox_clear_problem_answer`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET created_at=now()-interval '48 hours 1 minute' WHERE ref_id=$1`, old); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET created_at=now()-interval '47 hours 56 minutes' WHERE ref_id=$1`, fresh); err != nil {
		t.Fatal(err)
	}
	copies(5)
	d := &fakeDeliverer{}
	w := mailoutbox.NewWorker(store, map[mailoutbox.Kind]mailoutbox.Deliverer{kind: d}, t.Logf)
	if n, err := w.Pass(ctx, mailoutbox.Batch); err != nil || n != 1 || len(d.refs) != 1 || d.refs[0] != fresh {
		t.Fatalf("correction missed before purge: %d %v", n, err)
	}
	copies(4)
	claim(last)
	claim(uuid.Nil)
	// Even with no deliverer, the first purge after a restart removes
	// obsolete copies and preserves the live lease.
	for range 2 {
		if _, err := mailoutbox.NewPostgresStore(pool).Purge(ctx, mailoutbox.Retention); err != nil {
			t.Fatal(err)
		}
		copies(1)
	}
	if count(t, pool, `ref_id=$1 AND attempts=0 AND outcome='expired'`, old) != 1 {
		t.Fatal("unclaimed expiry")
	}
	var kept string
	if err := pool.QueryRow(ctx, `SELECT answer FROM problem_reports WHERE id=$1`, report).Scan(&kept); err != nil || kept != "current reply" {
		t.Fatal("purge changed the report")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM problem_reports WHERE id=$1`, report); err != nil {
		t.Fatal(err)
	}
	copies(0)
	if _, err := store.Purge(ctx, mailoutbox.Retention); err != nil {
		t.Fatal(err)
	}
	if count(t, pool, `ref_id=$1 AND outcome='skipped' AND claim_token IS NULL`, last) != 1 {
		t.Fatal("erased report still pending")
	}
}
