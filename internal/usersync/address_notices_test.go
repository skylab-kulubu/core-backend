package usersync

import (
	"context"
	"errors"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/identity"
)

type countingNotices struct{ passes int }

func (n *countingNotices) TellAddressChanges(context.Context) { n.passes++ }

// The comparison of the e-mail addresses (docs/account-security-notices.md)
// is a step of every pass that read Keycloak, under the pass's lock.
func TestPassComparesTheAddresses(t *testing.T) {
	t.Parallel()
	rows := newFakeRows()
	dir := &fakeDir{people: []identity.Person{person(nil)}}
	notices := &countingNotices{}
	w := worker(dir, rows, nil)
	w.SetAddressNotices(notices)
	if _, err := w.Pass(context.Background()); err != nil || notices.passes != 1 {
		t.Fatalf("pass: %v, compared %d times", err, notices.passes)
	}
	rows.locked = true
	if report, err := w.Pass(context.Background()); err != nil || !report.Locked || notices.passes != 1 {
		t.Fatalf("locked pass: %+v %v, compared %d times", report, err, notices.passes)
	}
	rows.locked = false
	dir.err = errors.New("keycloak 503")
	if _, err := w.Pass(context.Background()); err == nil || notices.passes != 1 {
		t.Fatalf("failed pass: %v, compared %d times", err, notices.passes)
	}
}
