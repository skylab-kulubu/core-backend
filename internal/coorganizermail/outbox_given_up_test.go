package coorganizermail_test

import (
	"context"
	"io"
	"log"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/coorganizermail"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// A refusal and a row past GiveUpAfter are given up on the shared outbox
// counter (docs/outbox-metrics.md); a row no longer news is not. Not
// parallel: the counter is the process's.
func TestGiveUpsAreCountedOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.CoOrganizerNotifications, outbox.Expired)
	refused := outbox.GivenUp(outbox.CoOrganizerNotifications, outbox.Refused)

	person := uuid.New()
	archivedAt := now
	archived := event.Event{ID: uuid.New(), Name: "Gone", ArchivedAt: &archivedAt, CoOrganizerIDs: []uuid.UUID{person}}
	current := event.Event{ID: uuid.New(), Name: "Now", CoOrganizerIDs: []uuid.UUID{person}}
	row := func(ev event.Event, age time.Duration) coorganizermail.Queued {
		return coorganizermail.Queued{ID: uuid.New(), EventID: ev.ID, Kind: event.CoOrganizerMailAdded, UserID: person, CreatedAt: now.Add(-age)}
	}
	q := &queue{rows: []coorganizermail.Queued{row(archived, time.Hour), row(current, coorganizermail.GiveUpAfter+time.Hour)}}
	m := &mailer{}
	svc, err := coorganizermail.NewService(coorganizermail.Config{
		Queue: q, Events: events{archived.ID: archived, current.ID: current}, Mail: m,
		Users: users{person: {AccountState: user.AccountActive}}, Leaders: leaders{},
		Now: func() time.Time { return now }, Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if report, err := svc.Pass(context.Background()); err != nil || report.Dropped != 1 || report.Expired != 1 {
		t.Fatalf("report %+v %v", report, err)
	}
	q.rows = []coorganizermail.Queued{row(current, time.Hour)}
	m.err = &mail.SendError{Status: 422}
	if report, err := svc.Pass(context.Background()); err != nil || report.Rejected != 1 {
		t.Fatalf("report %+v %v", report, err)
	}
	if got := outbox.GivenUp(outbox.CoOrganizerNotifications, outbox.Expired) - expired; got != 1 {
		t.Fatalf("expired %d", got)
	}
	if got := outbox.GivenUp(outbox.CoOrganizerNotifications, outbox.Refused) - refused; got != 1 {
		t.Fatalf("refused %d", got)
	}
}
