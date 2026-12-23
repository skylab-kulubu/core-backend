package certificate_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
)

var once = certificate.ReissueInput{UnlessReplaced: true}

// twice asks two core copies for the same reissue at once: one queues it, the
// other is told it waits.
func (f *awardFixture) twice(t *testing.T, serial string) {
	t.Helper()
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, svc := range []certificate.Service{f.svc, f.core(false)} {
		wg.Go(func() { _, errs[i] = svc.Reissue(context.Background(), f.leader, serial, once) })
	}
	wg.Wait()
	refused := errs[0]
	if refused == nil {
		refused = errs[1]
	}
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(refused, certificate.ErrConflict) || conflictWith(refused, certificate.CodeReplaced) {
		t.Fatalf("two at once: %v, %v", errs[0], errs[1])
	}
}

// participation issues Ada's participation certificate and is its serial.
func (f *awardFixture) participation(t *testing.T) string {
	t.Helper()
	if _, err := f.svc.QueueManual(context.Background(), f.leader, f.eventID, f.adaTicket, "Katıldı"); err != nil {
		t.Fatal(err)
	}
	f.work(t)
	return f.standing(t)[0]
}

// standing is the Event's active participation certificates' serials.
func (f *awardFixture) standing(t *testing.T) []string {
	t.Helper()
	list, err := f.svc.ListByEvent(context.Background(), f.leader, f.eventID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range list {
		if c.RevokedAt == nil {
			out = append(out, c.Serial)
		}
	}
	return out
}

func TestReissueUnlessReplacedIssuesOnce(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.issue(t)
	f.work(t)
	participation := f.participation(t)
	for name, c := range map[string]struct {
		serial string
		kind   string
	}{
		"award":         {f.active(t, f.adaTicket)[0], certificate.KindAward},
		"participation": {participation, certificate.KindParticipation},
	} {
		issued := func() int {
			return f.count(t, `SELECT count(*) FROM certificates WHERE ticket_id = $1 AND kind = $2`, f.adaTicket, c.kind)
		}
		f.twice(t, c.serial)
		f.work(t)
		if n := issued(); n != 2 {
			t.Fatalf("%s: %d certificates after two requests, want the first and one more", name, n)
		}
		// The answer was lost and the request is made again.
		if _, err := f.svc.Reissue(ctx, f.leader, c.serial, once); !conflictWith(err, certificate.CodeReplaced) {
			t.Fatalf("%s, again: %v", name, err)
		}
		f.work(t)
		if n := issued(); n != 2 {
			t.Fatalf("%s: %d certificates after the repeat", name, n)
		}
		// Without the condition it is a new request, as before.
		if _, err := f.svc.Reissue(ctx, f.leader, c.serial, certificate.ReissueInput{}); err != nil {
			t.Fatalf("%s, without the condition: %v", name, err)
		}
		f.work(t)
		if n := issued(); n != 3 {
			t.Fatalf("%s: %d certificates, want 3", name, n)
		}
	}
	// Somebody else's is not held up, and a revoked one that is still the
	// last comes back.
	can := f.active(t, f.canTicket)[0]
	if err := f.svc.Revoke(ctx, f.leader, can); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Reissue(ctx, f.leader, can, once); err != nil {
		t.Fatal(err)
	}
	f.work(t)
	if got := f.active(t, f.canTicket); len(got) != 1 || got[0] == can {
		t.Fatalf("the team member's: %v", got)
	}
}

// A certificate revoked while its reissue waits stays revoked until a reissue
// asked for after it.
func TestRevocationCancelsTheWaitingReissue(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	f.publish(t, f.adaFirst(), f.teamSecond())
	f.issue(t)
	f.work(t)
	participation := f.participation(t)
	award := f.active(t, f.adaTicket)[0]
	for _, serial := range []string{award, participation} {
		batch, err := f.svc.Reissue(ctx, f.leader, serial, certificate.ReissueInput{})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.svc.Revoke(ctx, f.leader, serial); err != nil {
			t.Fatal(err)
		}
		if got, err := f.svc.GetBatch(ctx, f.leader, batch.ID); err != nil || got.Status != "cancelled" || got.QueuedCount != 0 || got.Jobs[0].Status != "cancelled" {
			t.Fatalf("the reissue's batch: %+v %v", got, err)
		}
	}
	f.work(t)
	if got := append(f.active(t, f.adaTicket), f.standing(t)...); len(got) != 0 {
		t.Fatalf("back after the revocation: %v", got)
	}
	if len(f.active(t, f.canTicket)) != 1 {
		t.Fatal("the team member's certificate went too")
	}
	for _, serial := range []string{award, participation} {
		if _, err := f.svc.Reissue(ctx, f.leader, serial, once); err != nil {
			t.Fatal(err)
		}
	}
	f.work(t)
	if len(f.active(t, f.adaTicket)) != 1 || len(f.standing(t)) != 1 {
		t.Fatal("a reissue asked for after the revocation issued nothing")
	}
}

// A failed reissue tried again after another one issued the certificate, while
// one waits, or after a revocation issues nothing.
func TestRetryOfAReissueOvertaken(t *testing.T) {
	ctx := context.Background()
	f := newAwardFixture(t)
	f.publish(t, f.adaFirst())
	f.issue(t)
	f.work(t)
	participation := f.participation(t)
	failed := func(serial string) uuid.UUID {
		t.Helper()
		batch, err := f.svc.Reissue(ctx, f.leader, serial, certificate.ReissueInput{})
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE certificate_jobs SET status = 'failed', completed_at = now() WHERE batch_id = $1`, batch.ID)
		f.exec(t, `UPDATE certificate_batches SET status = 'failed', queued_count = 0, failed_count = 1 WHERE id = $1`, batch.ID)
		return batch.ID
	}
	for name, c := range map[string]struct {
		serial string
		active func() []string
	}{
		"award":         {f.active(t, f.adaTicket)[0], func() []string { return f.active(t, f.adaTicket) }},
		"participation": {participation, func() []string { return f.standing(t) }},
	} {
		refused := func(batch uuid.UUID, when string) {
			t.Helper()
			if _, err := f.svc.RetryBatch(ctx, f.leader, batch); !errors.Is(err, certificate.ErrConflict) {
				t.Fatalf("%s, %s: %v", name, when, err)
			}
		}
		first := failed(c.serial)
		if _, err := f.svc.Reissue(ctx, f.leader, c.serial, once); err != nil {
			t.Fatal(err)
		}
		refused(first, "another one waits")
		f.work(t)
		refused(first, "another one issued it")

		last := c.active()[0]
		second := failed(last)
		if _, err := f.svc.RetryBatch(ctx, f.leader, second); err != nil {
			t.Fatalf("%s, nothing in between: %v", name, err)
		}
		f.work(t)
		if got := c.active(); len(got) != 1 || got[0] == last {
			t.Fatalf("%s: the retry issued nothing: %v", name, got)
		}

		last = c.active()[0]
		third := failed(last)
		if err := f.svc.Revoke(ctx, f.leader, last); err != nil {
			t.Fatal(err)
		}
		refused(third, "revoked since")
		f.work(t)
		if got := c.active(); len(got) != 0 {
			t.Fatalf("%s: back after the revocation: %v", name, got)
		}
	}
}
