package certificate_test

import (
	"context"
	"errors"
	"testing"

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
