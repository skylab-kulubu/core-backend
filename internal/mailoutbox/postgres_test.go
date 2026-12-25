package mailoutbox_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

func migrated(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func count(t *testing.T, pool *pgxpool.Pool, where string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM mail_outbox WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A row exists if and only if the transaction that wrote it commits; one
// row of a kind and ref waits at a time, and a finalization's mail is
// written once ever.
func TestEnqueueIsPartOfTheTransaction(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	consentID, batchID := uuid.New(), uuid.New()

	rolledBack := errors.New("rolled back")
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := mailoutbox.Enqueue(ctx, tx, mailoutbox.KindConsentConfirmation, consentID); err != nil {
			return err
		}
		return rolledBack
	})
	if !errors.Is(err, rolledBack) || count(t, pool, `true`) != 0 {
		t.Fatalf("a rolled back row stayed: %v", err)
	}

	for i, want := range []bool{true, false} {
		written, err := mailoutbox.Enqueue(ctx, pool, mailoutbox.KindConsentConfirmation, consentID)
		if err != nil || written != want {
			t.Fatalf("consent enqueue %d: %v %v, want %v", i, written, err, want)
		}
	}
	// Settled, the consent may be mailed again (a resend a day later).
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET done_at = now(), outcome = 'sent'`); err != nil {
		t.Fatal(err)
	}
	if written, err := mailoutbox.Enqueue(ctx, pool, mailoutbox.KindConsentConfirmation, consentID); err != nil || !written {
		t.Fatalf("resend after the first went: %v %v", written, err)
	}

	if written, err := mailoutbox.Enqueue(ctx, pool, mailoutbox.KindCertificateAutoFinalized, batchID); err != nil || !written {
		t.Fatalf("finalization mail: %v %v", written, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET done_at = now(), outcome = 'sent' WHERE kind = 'certificate_auto_finalized'`); err != nil {
		t.Fatal(err)
	}
	if written, err := mailoutbox.Enqueue(ctx, pool, mailoutbox.KindCertificateAutoFinalized, batchID); err != nil || written {
		t.Fatalf("a finalization mailed twice: %v %v", written, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mail_outbox (id, kind, ref_id) VALUES ($1, 'welcome', $2)`, uuid.New(), uuid.New()); err == nil {
		t.Fatal("an unknown kind was taken")
	}
}

// Claim takes due rows of its kinds under a lease another claim skips;
// Finish settles or puts a row off and refuses a lost lease; Purge deletes
// the settled rows past retention.
func TestPostgresStoreClaimFinishPurge(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	store := mailoutbox.NewPostgresStore(pool)
	consentID, batchID := uuid.New(), uuid.New()
	for _, w := range []struct {
		kind mailoutbox.Kind
		ref  uuid.UUID
	}{{mailoutbox.KindConsentConfirmation, consentID}, {mailoutbox.KindCertificateAutoFinalized, batchID}} {
		if _, err := mailoutbox.Enqueue(ctx, pool, w.kind, w.ref); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := store.Claim(ctx, []mailoutbox.Kind{mailoutbox.KindConsentConfirmation}, 10, time.Minute)
	if err != nil || len(rows) != 1 || rows[0].Ref != consentID || rows[0].Attempts != 1 || rows[0].FirstTriedAt.IsZero() {
		t.Fatalf("claim %+v %v", rows, err)
	}
	if again, err := store.Claim(ctx, []mailoutbox.Kind{mailoutbox.KindConsentConfirmation}, 10, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("a leased row was claimed again: %+v %v", again, err)
	}
	if err := store.Finish(ctx, rows[0].ID, uuid.New(), mailoutbox.Sent, "", 0); !errors.Is(err, mailoutbox.ErrLeaseLost) {
		t.Fatalf("finish under another token: %v", err)
	}
	// Put off an hour: not due, not claimed.
	if err := store.Finish(ctx, rows[0].ID, rows[0].ClaimToken, "", "skynotify_503", time.Hour); err != nil {
		t.Fatal(err)
	}
	if again, err := store.Claim(ctx, []mailoutbox.Kind{mailoutbox.KindConsentConfirmation}, 10, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("a row put off was claimed: %+v %v", again, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET next_attempt_at = now() WHERE ref_id = $1`, consentID); err != nil {
		t.Fatal(err)
	}
	second, err := store.Claim(ctx, []mailoutbox.Kind{mailoutbox.KindConsentConfirmation}, 10, time.Minute)
	if err != nil || len(second) != 1 || second[0].Attempts != 2 || !second[0].FirstTriedAt.Equal(rows[0].FirstTriedAt) {
		t.Fatalf("second claim %+v %v", second, err)
	}
	if err := store.Finish(ctx, second[0].ID, second[0].ClaimToken, mailoutbox.Sent, "", 0); err != nil {
		t.Fatal(err)
	}
	if count(t, pool, `ref_id = $1 AND outcome = 'sent' AND done_at IS NOT NULL AND claim_token IS NULL AND error_code IS NULL`, consentID) != 1 {
		t.Fatal("the row is not settled as sent")
	}
	if err := store.Finish(ctx, second[0].ID, second[0].ClaimToken, mailoutbox.Sent, "", 0); !errors.Is(err, mailoutbox.ErrLeaseLost) {
		t.Fatalf("a settled row settled twice: %v", err)
	}
	// The finalization row waited for a worker that sends its kind.
	if count(t, pool, `ref_id = $1 AND attempts = 0 AND done_at IS NULL`, batchID) != 1 {
		t.Fatal("a row of another kind was touched")
	}

	if expired, n, err := store.Purge(ctx, time.Hour); err != nil || n != 0 || expired != 0 {
		t.Fatalf("purged a fresh row: %d %v", n, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mail_outbox SET done_at = now() - interval '2 hours' WHERE done_at IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if expired, n, err := store.Purge(ctx, time.Hour); err != nil || n != 1 || expired != 0 || count(t, pool, `true`) != 1 {
		t.Fatalf("purge %d %v", n, err)
	}
}

// fakeDeliverer takes every mail and records its refs and keys.
type fakeDeliverer struct {
	refs []uuid.UUID
	keys []string
}

func (d *fakeDeliverer) DeliverMail(_ context.Context, ref uuid.UUID, key string) error {
	d.refs, d.keys = append(d.refs, ref), append(d.keys, key)
	return nil
}

// A worker sends what was committed, each row once, under its key.
func TestWorkerSendsWhatWasCommitted(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	ref := uuid.New()
	if _, err := mailoutbox.Enqueue(ctx, pool, mailoutbox.KindCertificateAutoFinalized, ref); err != nil {
		t.Fatal(err)
	}
	d := &fakeDeliverer{}
	w := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(pool), map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindCertificateAutoFinalized: d}, t.Logf)
	for range 2 {
		if _, err := w.Pass(ctx, mailoutbox.Batch); err != nil {
			t.Fatal(err)
		}
	}
	var id uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM mail_outbox WHERE ref_id = $1 AND outcome = 'sent'`, ref).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if len(d.refs) != 1 || d.refs[0] != ref || d.keys[0] != mailoutbox.IdempotencyKey(mailoutbox.KindCertificateAutoFinalized, id) {
		t.Fatalf("sent %v %v", d.refs, d.keys)
	}
}

// A row whose lease ran out (a worker stopped mid-send) is claimed again
// under a new token; the old claim can no longer settle it.
func TestPostgresStoreReclaimsAnExpiredLease(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	store := mailoutbox.NewPostgresStore(pool)
	if _, err := mailoutbox.Enqueue(ctx, pool, mailoutbox.KindConsentConfirmation, uuid.New()); err != nil {
		t.Fatal(err)
	}
	kinds := []mailoutbox.Kind{mailoutbox.KindConsentConfirmation}
	first, err := store.Claim(ctx, kinds, 1, time.Millisecond)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim %+v %v", first, err)
	}
	time.Sleep(20 * time.Millisecond)
	second, err := store.Claim(ctx, kinds, 1, time.Minute)
	if err != nil || len(second) != 1 || second[0].ID != first[0].ID || second[0].Attempts != 2 || second[0].ClaimToken == first[0].ClaimToken {
		t.Fatalf("second claim %+v %v", second, err)
	}
	if err := store.Finish(ctx, first[0].ID, first[0].ClaimToken, mailoutbox.Sent, "", 0); !errors.Is(err, mailoutbox.ErrLeaseLost) {
		t.Fatalf("the expired claim settled the row: %v", err)
	}
	if err := store.Finish(ctx, second[0].ID, second[0].ClaimToken, mailoutbox.Sent, "", 0); err != nil {
		t.Fatal(err)
	}
}

// Every kind of a Team's work is sent, each row at its own due: one still to
// come waits.
func TestWorkerSendsTheTeamWorkKinds(t *testing.T) {
	pool := migrated(t)
	ctx := t.Context()
	d := &fakeDeliverer{}
	deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{}
	for _, kind := range mailoutbox.TeamWorkKinds {
		deliverers[kind] = d
		refs, dues := []uuid.UUID{uuid.New(), uuid.New()}, []time.Time{time.Now().Add(-time.Hour), time.Now().Add(24 * time.Hour)}
		if n, err := mailoutbox.EnqueueEach(ctx, pool, kind, refs, dues); err != nil || n != 2 {
			t.Fatalf("%s: %d written, %v", kind, n, err)
		}
	}
	if _, err := mailoutbox.EnqueueEach(ctx, pool, mailoutbox.KindTeamPollClosing, []uuid.UUID{uuid.New()}, nil); err == nil {
		t.Fatal("a ref without a due")
	}
	w := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(pool), deliverers, t.Logf)
	if _, err := w.Pass(ctx, 50); err != nil {
		t.Fatal(err)
	}
	if len(d.refs) != len(mailoutbox.TeamWorkKinds) || count(t, pool, `done_at IS NULL`) != len(mailoutbox.TeamWorkKinds) {
		t.Fatalf("%d sent, %d wait", len(d.refs), count(t, pool, `done_at IS NULL`))
	}
}
