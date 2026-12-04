package feedbackmail_test

import (
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/feedbackmail"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// A mail SkyNotify refuses and one tried past GiveUpAfter are given up on
// the shared outbox counter (docs/outbox-metrics.md). Not parallel: the
// counter is the process's.
func TestGiveUpsAreCountedOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.FeedbackMails, outbox.Expired)
	refused := outbox.GivenUp(outbox.FeedbackMails, outbox.Refused)

	f := newFixture(t)
	f.mail.fail = []error{&mail.SendError{Status: 422}}
	f.pass(t, at(13, 1))
	if r := f.pass(t, at(13, 6)); r.Rejected != 1 {
		t.Fatalf("refused %+v", r)
	}
	f = newFixture(t)
	f.mail.fail = []error{&mail.SendError{Status: 503}}
	f.pass(t, at(13, 1))
	if r := f.pass(t, at(13, 6)); r.Retried != 1 {
		t.Fatalf("first try %+v", r)
	}
	// The failed mail, and the day's other one still waiting for its
	// person's day: both past GiveUpAfter.
	r := f.pass(t, at(13, 6).Add(feedbackmail.GiveUpAfter+time.Hour))
	if r.Expired != 2 {
		t.Fatalf("late %+v", r)
	}
	if got := outbox.GivenUp(outbox.FeedbackMails, outbox.Expired) - expired; got != 2 {
		t.Fatalf("expired %d", got)
	}
	if got := outbox.GivenUp(outbox.FeedbackMails, outbox.Refused) - refused; got != 1 {
		t.Fatalf("refused %d", got)
	}
}
