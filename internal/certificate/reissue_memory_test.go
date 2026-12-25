package certificate_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
)

// The in-memory store holds a reissue to the same conditions as Postgres.
func TestMemoryReissueUnlessReplaced(t *testing.T) {
	ctx := context.Background()
	f := newFenceFixture(t)
	svc := f.replica(&recRender{}, &recMail{}, nil)
	work := func(want int) {
		t.Helper()
		if n, err := svc.ProcessNext(ctx, 10); err != nil || n != want {
			t.Fatalf("processed %d %v, want %d", n, err, want)
		}
	}
	if _, err := svc.Finalize(ctx, f.leader, f.ev.ID); err != nil {
		t.Fatal(err)
	}
	work(1)
	listed, err := svc.ListByEvent(ctx, f.leader, f.ev.ID)
	if err != nil || len(listed) != 1 {
		t.Fatalf("issued %+v %v", listed, err)
	}
	serial := listed[0].Serial
	if _, err := svc.Reissue(ctx, f.leader, serial, once); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reissue(ctx, f.leader, serial, once); !errors.Is(err, certificate.ErrConflict) || conflictWith(err, certificate.CodeReplaced) {
		t.Fatalf("while it waits: %v", err)
	}
	work(1)
	if _, err := svc.Reissue(ctx, f.leader, serial, once); !conflictWith(err, certificate.CodeReplaced) {
		t.Fatalf("once issued: %v", err)
	}
	active, err := f.store.GetActive(ctx, f.ev.ID, listed[0].TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reissue(ctx, f.leader, active.Serial, once); err != nil {
		t.Fatal(err)
	}
	if err := svc.Revoke(ctx, f.leader, active.Serial); err != nil {
		t.Fatal(err)
	}
	work(0)
	if _, standing := f.certificates(t, svc); standing != 0 {
		t.Fatalf("%d certificates after the revocation", standing)
	}
}

// renewedThen runs then once, right after a lease was renewed.
type renewedThen struct {
	*certificate.MemoryStore
	then func()
}

func (r *renewedThen) RenewJobLease(ctx context.Context, jobID, leaseToken uuid.UUID, lease time.Duration) error {
	err := r.MemoryStore.RenewJobLease(ctx, jobID, leaseToken, lease)
	if then := r.then; then != nil {
		r.then = nil
		then()
	}
	return err
}

// A certificate revoked just after the worker took its reissue up, before it
// read the certificate, stays revoked and mails nothing.
func TestRevocationAsTheReissueStarts(t *testing.T) {
	ctx := context.Background()
	f := newFenceFixture(t)
	sent := &recMail{}
	jobs := &renewedThen{MemoryStore: f.store}
	svc := f.replica(&recRender{}, sent, jobs)
	if _, err := svc.Finalize(ctx, f.leader, f.ev.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.ProcessNext(ctx, 10); err != nil || n != 1 {
		t.Fatalf("first issuance: %d %v", n, err)
	}
	listed, err := svc.ListByEvent(ctx, f.leader, f.ev.ID)
	if err != nil || len(listed) != 1 {
		t.Fatalf("issued %+v %v", listed, err)
	}
	if _, err := svc.Reissue(ctx, f.leader, listed[0].Serial, certificate.ReissueInput{}); err != nil {
		t.Fatal(err)
	}
	sent.n = 0
	jobs.then = func() {
		if err := svc.Revoke(ctx, f.leader, listed[0].Serial); err != nil {
			t.Error(err)
		}
	}
	if _, err := svc.ProcessNext(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if all, active := f.certificates(t, svc); all != 1 || active != 0 || sent.n != 0 {
		t.Fatalf("%d certificates, %d active, %d mails; want the revoked one alone", all, active, sent.n)
	}
	// Asked for after the revocation, it is issued.
	if _, err := svc.Reissue(ctx, f.leader, listed[0].Serial, once); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ProcessNext(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, active := f.certificates(t, svc); active != 1 {
		t.Fatalf("%d active after the reissue", active)
	}
}
