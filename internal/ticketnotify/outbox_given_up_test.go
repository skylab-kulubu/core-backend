package ticketnotify_test

import (
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/ticketnotify"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// A refusal and a day-old row are given up on the shared outbox counter
// (docs/outbox-metrics.md); an unanswered mail (tried again) and nobody to
// tell are not. Not parallel: the counter is the process's.
func TestGiveUpsAreCountedOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.TicketNotifications, outbox.Expired)
	refused := outbox.GivenUp(outbox.TicketNotifications, outbox.Refused)
	grew := func() (int64, int64) {
		return outbox.GivenUp(outbox.TicketNotifications, outbox.Expired) - expired,
			outbox.GivenUp(outbox.TicketNotifications, outbox.Refused) - refused
	}

	e := newEnv(t)
	e.member(user.AccountActive)
	e.mail.err = &mail.SendError{Status: 422}
	if r := e.pass(t); r.Rejected != 1 {
		t.Fatalf("report %+v", r)
	}
	e = newEnv(t)
	e.member(user.AccountActive)
	e.now = e.now.Add(ticketnotify.GiveUpAfter + time.Minute)
	if r := e.pass(t); r.Expired != 1 {
		t.Fatalf("report %+v", r)
	}
	e = newEnv(t)
	e.guest("can@example.com")
	e.mail.err = &mail.SendError{}
	e.member(user.AccountDeletionPending)
	if r := e.pass(t); r.Retried != 1 || r.Dropped != 1 {
		t.Fatalf("report %+v", r)
	}
	if exp, ref := grew(); exp != 1 || ref != 1 {
		t.Fatalf("expired %d refused %d", exp, ref)
	}
}
