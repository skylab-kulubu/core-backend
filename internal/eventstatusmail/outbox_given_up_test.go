package eventstatusmail_test

import (
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/eventstatusmail"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// An address SkyNotify refuses and a mail past GiveUpAfter are given up on
// the shared outbox counter (docs/outbox-metrics.md); an undone
// cancellation's mail is not. Not parallel: the counter is the process's.
func TestGiveUpsAreCountedOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.EventStatusMails, outbox.Expired)
	refused := outbox.GivenUp(outbox.EventStatusMails, outbox.Refused)
	grew := func() (int64, int64) {
		return outbox.GivenUp(outbox.EventStatusMails, outbox.Expired) - expired, outbox.GivenUp(outbox.EventStatusMails, outbox.Refused) - refused
	}

	e := newEnv(t)
	e.member(t, "ada@example.com", "Ada")
	e.guest(t, "bad@example.com", "Bad")
	e.mail.fail["bad@example.com"] = &mail.SendError{Status: 422}
	if _, err := e.svc.Cancel(t.Context(), e.leader, e.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	if report := e.pass(t); report.Mails != 1 || report.Rejected != 1 {
		t.Fatalf("report %+v", report)
	}
	if e, r := grew(); e != 0 || r != 1 {
		t.Fatalf("expired %d refused %d", e, r)
	}

	late := newEnv(t)
	late.member(t, "ada@example.com", "Ada")
	late.mail.fail["ada@example.com"] = &mail.SendError{Status: 503}
	if _, err := late.svc.Cancel(t.Context(), late.leader, late.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	if report := late.pass(t); report.Retried != 1 {
		t.Fatalf("report %+v", report)
	}
	late.shift += eventstatusmail.GiveUpAfter + time.Hour
	if report := late.pass(t); report.Expired != 1 {
		t.Fatalf("report %+v", report)
	}
	if e, r := grew(); e != 1 || r != 1 {
		t.Fatalf("expired %d refused %d", e, r)
	}

	undone := newEnv(t)
	undone.member(t, "ada@example.com", "Ada")
	if _, err := undone.svc.Cancel(t.Context(), undone.leader, undone.ev.ID, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := undone.svc.Uncancel(t.Context(), undone.leader, undone.ev.ID, false); err != nil {
		t.Fatal(err)
	}
	if report := undone.pass(t); report.Dropped != 1 {
		t.Fatalf("report %+v", report)
	}
	if e, r := grew(); e != 1 || r != 1 {
		t.Fatalf("expired %d refused %d", e, r)
	}
}
