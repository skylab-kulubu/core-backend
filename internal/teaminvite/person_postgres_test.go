package teaminvite_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
)

// Can (stranger) is the invited in these: no one else's Leader.
const invitedAddress = "can@club.test"

func (f *fixture) accept(id uuid.UUID) error {
	_, err := f.svc.Accept(context.Background(), as(f.stranger), id)
	return err
}

func (f *fixture) in(group string) bool {
	f.t.Helper()
	groups, err := f.dir.GroupsForUser(f.t.Context(), f.stranger)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, g := range groups {
		if g.ID == group {
			return true
		}
	}
	return false
}

// Two joins at once write one membership, and taking the invitation back in
// the middle waits for the join and finds it finished.
func TestAcceptOnceWhateverComesMeanwhile(t *testing.T) {
	f := newFixture(t)
	sent := f.mustInvite(f.inviter, f.web, invitedAddress)
	started, revoked := make(chan struct{}), make(chan error, 1)
	f.gate.adding = func() {
		close(started)
		time.Sleep(100 * time.Millisecond)
	}
	go func() {
		<-started
		revoked <- f.svc.Revoke(context.Background(), as(f.inviter), sent.ID)
	}()
	answers := make(chan error, 3)
	for range 3 {
		go func() { answers <- f.accept(sent.ID) }()
	}
	for range 3 {
		if err := <-answers; err != nil {
			t.Errorf("join: %v", err)
		}
	}
	f.refused("taking back a joined one", <-revoked, 409, teaminvite.CodeClosed)
	if n := f.gate.adds.Load(); n != 1 || !f.in(f.web) {
		t.Fatalf("%d writes, member %t", n, f.in(f.web))
	}
	f.wantRow("joined", sent.ID, "accepted address=false key=false queued=false")
	if !strings.Contains(f.svc.Prometheus(), `skylab_invitation_decisions_total{result="accepted"} 1`+"\n") {
		t.Errorf("metrics\n%s", f.svc.Prometheus())
	}
}

// What may pass leaves the invitation waiting; a lost right ends it.
func TestAcceptRefusals(t *testing.T) {
	f := newFixture(t)
	const waits = "pending address=true key=false queued=true"
	sent := f.mustInvite(f.inviter, f.web, invitedAddress)

	f.gate.principal = identity.ErrPrincipalUnavailable
	if err := f.accept(sent.ID); !errors.Is(err, teaminvite.ErrUnavailable) {
		t.Fatalf("the inviter cannot be read: %v", err)
	}
	f.gate.principal = nil
	full := &identity.DelegationError{Status: 409, Code: identity.CodeGroupLimit}
	f.gate.add = full
	if err := f.accept(sent.ID); !errors.Is(err, full) {
		t.Fatalf("a conflict: %v", err)
	}
	f.wantRow("after what may pass", sent.ID, waits)

	gone := uuid.NewString()
	f.dir.PutGroup(identity.Group{ID: gone, Name: "GONE", Path: "/UYELER/ARGE/GONE"})
	lost := f.mustInvite(f.inviter, gone, invitedAddress)
	if err := f.dir.DeleteGroup(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	f.refused("a Team not there", f.accept(lost.ID), 410, teaminvite.CodeVoid)
	f.wantRow("one 404 ends nothing", lost.ID, waits)
	if mine, err := f.svc.Mine(t.Context(), as(f.stranger)); err != nil || len(mine) != 1 || mine[0].ID != sent.ID {
		t.Fatalf("my invitations %+v %v", mine, err)
	}

	f.gate.add = &identity.DelegationError{Status: 403, Code: "protected_group"}
	f.refused("a Team protected since", f.accept(sent.ID), 410, teaminvite.CodeVoid)
	f.wantRow("a lost right", sent.ID, "void address=false key=false queued=false")

	next := f.mustInvite(f.inviter, f.mob, invitedAddress)
	f.gate.add, f.gate.principal = nil, identity.ErrForbidden
	f.refused("an inviter without an account", f.accept(next.ID), 410, teaminvite.CodeVoid)
	f.wantRow("an inviter without an account", next.ID, "void address=false key=false queued=false")
	if f.in(f.web) || f.in(f.mob) {
		t.Fatal("joined")
	}

	service := as(f.stranger)
	service.ServiceAccount = true
	if _, err := f.svc.Mine(t.Context(), service); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a service account: %v", err)
	}
	if _, err := f.svc.Mine(t.Context(), as(uuid.New())); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a person without an account: %v", err)
	}
	f.noPrivateLogs("club.test")
}

// Every mail's link declines while the invitation waits; none after its
// last day.
func TestDeclineByKey(t *testing.T) {
	f := newFixture(t)
	key := func(i int) string {
		_, k, _ := strings.Cut(f.box.sent[i].in.DeclineURL, "#t=")
		return k
	}
	decline := func(k string) {
		t.Helper()
		if err := f.svc.DeclineByKey(t.Context(), k); err != nil {
			t.Fatal(err)
		}
	}
	sent := f.mustInvite(f.inviter, f.web, "someone@example.test")
	other := f.mustInvite(f.inviter, f.mob, "someone@example.test")
	f.pass()
	f.now = f.now.Add(24 * time.Hour)
	if _, err := f.svc.Resend(t.Context(), as(f.inviter), sent.ID); err != nil {
		t.Fatal(err)
	}
	f.pass()
	first := 0
	if !strings.Contains(f.box.sent[0].key, sent.ID.String()) {
		first = 1
	}
	decline(key(first))
	f.wantRow("the first mail's key after a resend", sent.ID, "declined address=false key=false queued=false")
	f.wantRow("another invitation", other.ID, "pending address=true key=true queued=false")

	f.now = other.ExpiresAt.Add(time.Second)
	decline(key(1 - first))
	f.wantRow("after the last day", other.ID, "pending address=true key=true queued=false")
	metrics := f.svc.Prometheus()
	for _, line := range []string{`{result="declined"} 1`, `{result="not_found"} 1`} {
		if !strings.Contains(metrics, "skylab_invitation_decisions_total"+line+"\n") {
			t.Errorf("no %s in\n%s", line, metrics)
		}
	}
	f.noPrivateLogs(key(0), key(1))
}
