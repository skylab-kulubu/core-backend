package attendancemail_test

import (
	"context"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// A refusal and a row a day old are given up on the shared outbox counter
// (docs/outbox-metrics.md); an unanswered guest mail is not. Not parallel:
// the counter is the process's.
func TestGiveUpsAreCountedOnTheOutboxCounter(t *testing.T) {
	ctx := context.Background()
	expired := outbox.GivenUp(outbox.AttendanceMails, outbox.Expired)
	refused := outbox.GivenUp(outbox.AttendanceMails, outbox.Refused)

	e := newEnv(t, event.RuleCount)
	e.program(1)
	e.mail.err = &mail.SendError{Status: 422}
	e.welcome(e.guest)
	if report, err := e.svc.Pass(ctx); err != nil || report.Rejected != 1 {
		t.Fatalf("%v %+v", err, report)
	}
	e.mail.err = mail.ErrMaybeDelivered
	e.welcome(e.member)
	if report, err := e.svc.Pass(ctx); err != nil || report.Uncertain != 1 {
		t.Fatalf("%v %+v", err, report)
	}
	late := newEnv(t, event.RuleCount)
	late.program(1)
	m := late.welcome(late.member)
	late.q.find(m.ID).m.CreatedAt = late.now.Add(-25 * time.Hour)
	if report, err := late.svc.Pass(ctx); err != nil || report.Expired != 1 {
		t.Fatalf("%v %+v", err, report)
	}
	if got := outbox.GivenUp(outbox.AttendanceMails, outbox.Expired) - expired; got != 1 {
		t.Fatalf("expired %d", got)
	}
	if got := outbox.GivenUp(outbox.AttendanceMails, outbox.Refused) - refused; got != 1 {
		t.Fatalf("refused %d", got)
	}
}
