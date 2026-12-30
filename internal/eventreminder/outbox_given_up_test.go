package eventreminder_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// A refusal and a reminder that missed the Event's day are given up on the
// shared outbox counter (docs/outbox-metrics.md); an unanswered guest mail
// is tried again. Not parallel: the counter is the process's.
func TestGiveUpsAreCountedOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.EventReminderMails, outbox.Expired)
	refused := outbox.GivenUp(outbox.EventReminderMails, outbox.Refused)

	f := newFixture()
	r := f.member("refused@example.com")
	u := f.guest("unanswered@example.com", "Can")
	f.queue1(r)
	f.queue1(u)
	f.mail.fail = map[string]error{
		r.OwnerID.String():       &mail.SendError{Status: http.StatusUnprocessableEntity, Code: "validation_error"},
		"unanswered@example.com": &mail.SendError{},
	}
	if report, err := f.service(t, mail.EventReminderType).Pass(context.Background()); err != nil || report.Rejected != 1 || report.Retried != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	late := newFixture()
	late.queue1(late.member("ayse@example.com"))
	late.clock = time.Date(2026, 11, 25, 0, 0, 0, 0, istanbul)
	if report, err := late.service(t, mail.EventReminderType).Pass(context.Background()); err != nil || report.Expired != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	if got := outbox.GivenUp(outbox.EventReminderMails, outbox.Expired) - expired; got != 1 {
		t.Fatalf("expired %d", got)
	}
	if got := outbox.GivenUp(outbox.EventReminderMails, outbox.Refused) - refused; got != 1 {
		t.Fatalf("refused %d", got)
	}
}
