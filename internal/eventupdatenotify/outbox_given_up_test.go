package eventupdatenotify_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/eventupdatenotify"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// A holder SkyNotify refuses and a change tried for a day are given up on
// the shared outbox counter (docs/outbox-metrics.md); an unanswered guest
// mail is tried again. Not parallel: the counter is the process's.
func TestGiveUpsAreCountedOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.EventUpdateNotifications, outbox.Expired)
	refused := outbox.GivenUp(outbox.EventUpdateNotifications, outbox.Refused)

	f := setup(t)
	f.queue1(nil)
	f.mail.fail = map[string]error{
		f.member.String(): &mail.SendError{Status: http.StatusUnprocessableEntity},
		"can@example.com": &mail.SendError{},
	}
	if report, err := f.svc.Pass(context.Background()); err != nil || report.Rejected != 1 || report.Retried != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	f = setup(t)
	f.queue1(func(r *eventupdatenotify.Queued) { r.CreatedAt = now.Add(-eventupdatenotify.GiveUpAfter - time.Second) })
	if report, err := f.svc.Pass(context.Background()); err != nil || report.Expired != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	if got := outbox.GivenUp(outbox.EventUpdateNotifications, outbox.Expired) - expired; got != 1 {
		t.Fatalf("expired %d", got)
	}
	if got := outbox.GivenUp(outbox.EventUpdateNotifications, outbox.Refused) - refused; got != 1 {
		t.Fatalf("refused %d", got)
	}
}
