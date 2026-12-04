package doorstaffmail_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/doorstaffmail"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// A refusal and a row past GiveUpAfter are given up on the shared outbox
// counter (docs/outbox-metrics.md); a draft's wait is not. Not parallel:
// the counter is the process's.
func TestGiveUpsAreCountedOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.DoorStaffNotifications, outbox.Expired)
	refused := outbox.GivenUp(outbox.DoorStaffNotifications, outbox.Refused)

	f := setup()
	f.mail.err = &mail.SendError{Status: http.StatusBadRequest}
	f.add(now)
	if report := f.pass(t, ""); report.Rejected != 1 {
		t.Fatalf("report %+v", report)
	}
	g := setup()
	g.add(now.Add(-doorstaffmail.GiveUpAfter - time.Minute))
	if report := g.pass(t, ""); report.Expired != 1 {
		t.Fatalf("report %+v", report)
	}
	h := setup()
	ev := h.ev
	ev.Status = event.StatusDraft
	h.events[ev.ID] = ev
	h.add(now)
	if report := h.pass(t, ""); report.Waiting != 1 {
		t.Fatalf("report %+v", report)
	}
	if got := outbox.GivenUp(outbox.DoorStaffNotifications, outbox.Expired) - expired; got != 1 {
		t.Fatalf("expired %d", got)
	}
	if got := outbox.GivenUp(outbox.DoorStaffNotifications, outbox.Refused) - refused; got != 1 {
		t.Fatalf("refused %d", got)
	}
}
