package ticketnotify_test

import (
	"context"
	"io"
	"log"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketnotify"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// queueEnv is the queue, the Tickets and the worker on the database, with
// both mails on: what a request writes is what the worker's pass sends.
type queueEnv struct {
	pool  *pgxpool.Pool
	store *ticket.PostgresStore
	mail  *statusMail
	event uuid.UUID
	pass  func() ticketnotify.Report
}

func newQueueEnv(t *testing.T) *queueEnv {
	t.Helper()
	pool := migrated(t)
	ctx := context.Background()
	start := time.Now().UTC().Add(72 * time.Hour)
	end := start.Add(3 * time.Hour)
	events := event.NewPostgresStore(pool)
	ev, err := events.Create(ctx, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB",
		Status: event.StatusPublished, StartDate: &start, EndDate: &end})
	if err != nil {
		t.Fatal(err)
	}
	e := &queueEnv{pool: pool, store: ticket.NewPostgresStore(pool), mail: &statusMail{}, event: ev.ID}
	e.store.NotifyCreated(true)
	e.store.NotifyStatus(true)
	worker, err := ticketnotify.NewService(ticketnotify.Config{
		Queue: ticketnotify.NewPostgresQueue(pool), Tickets: e.store, Events: events,
		Users: user.NewPostgresStore(pool), Mail: e.mail,
		Page:   ticket.PageConfig{URL: "https://yildizskylab.com/bilet/" + ticket.KeyPlaceholder},
		Now:    func() time.Time { return time.Now().UTC().Add(time.Second) },
		Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.pass = func() ticketnotify.Report {
		t.Helper()
		report, err := worker.Pass(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	return e
}

// told is a guest's Ticket whose first mail went already.
func (e *queueEnv) told(t *testing.T) uuid.UUID {
	t.Helper()
	tk, err := e.store.Create(context.Background(), ticket.Ticket{EventID: e.event, TicketType: ticket.Guest,
		GuestFirstName: "Can", GuestLastName: "Er", GuestEmail: "can@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if r := e.pass(); r.Sent != 1 || len(e.mail.calls) != 1 {
		t.Fatalf("first mail: report %+v, created %d", r, len(e.mail.calls))
	}
	e.mail.calls = nil
	return tk.ID
}

func (e *queueEnv) cancel(t *testing.T, id uuid.UUID) {
	t.Helper()
	if _, changed, err := e.store.CancelTelling(context.Background(), id, ticket.CancelledByOperator, "", true); err != nil || !changed {
		t.Fatalf("cancel: %v, %v", changed, err)
	}
}

// onlyReady is the one mail that went: "Biletin hazır" as the Ticket's n-th
// resend, and no word of a cancellation.
func (e *queueEnv) onlyReady(t *testing.T, id uuid.UUID, n int) {
	t.Helper()
	if len(e.mail.status) != 0 {
		t.Fatalf("status mails %+v, want none", e.mail.status)
	}
	want := "core:event.ticket-created:" + id.String() + ":r" + strconv.Itoa(n)
	if len(e.mail.calls) != 1 || e.mail.calls[0].key != want {
		t.Fatalf("ready mails %+v, want one under %s", e.mail.calls, want)
	}
	if got := queued(t, e.pool); len(got) != 0 {
		t.Fatalf("queued %v after the pass", got)
	}
}

// A Ticket cancelled with a mail and taken back before the worker's pass:
// the waiting "Biletin iptal edildi" row becomes "Biletin hazır". The
// holder's old link and QR are over, so this mail is how they learn the new
// ones; the cancellation, which no longer stands, is not told.
func TestReopenedBeforeTheCancellationWentGetsItsTicket(t *testing.T) {
	for name, reopen := range map[string]func(*queueEnv, uuid.UUID) (ticket.Ticket, bool, error){
		"restored by an operator": func(e *queueEnv, id uuid.UUID) (ticket.Ticket, bool, error) {
			return e.store.Reopen(context.Background(), id)
		},
		"registered again": func(e *queueEnv, id uuid.UUID) (ticket.Ticket, bool, error) {
			return e.store.ReopenAdmitted(context.Background(), id, ticket.Admission{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t)
			id := e.told(t)
			e.cancel(t, id)
			if _, changed, err := reopen(e, id); err != nil || !changed {
				t.Fatalf("reopen: %v, %v", changed, err)
			}
			if r := e.pass(); r.Sent != 1 || r.Dropped != 0 {
				t.Fatalf("report %+v, want one sent", r)
			}
			e.onlyReady(t, id, 1)
		})
	}
}

// Taken back and cancelled again, all before the pass: the last word is the
// cancellation's, and it goes once.
func TestCancelledAgainBeforeThePassTellsTheCancellationOnce(t *testing.T) {
	e := newQueueEnv(t)
	id := e.told(t)
	e.cancel(t, id)
	if _, _, err := e.store.Reopen(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	e.cancel(t, id)
	if r := e.pass(); r.Sent != 1 {
		t.Fatalf("report %+v, want one sent", r)
	}
	if len(e.mail.calls) != 0 || len(e.mail.status) != 1 || e.mail.status[0].typ != mail.TicketCancelledType {
		t.Fatalf("ready %+v, status %+v; want one cancellation", e.mail.calls, e.mail.status)
	}
}

// A Ticket promoted from the waiting list and sent again from the panel
// before its "Yer açıldı" went: the resend is "Biletin hazır" under the
// resend's own key.
func TestResendTakesOverThePromotionsMail(t *testing.T) {
	e := newQueueEnv(t)
	id := e.told(t)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE tickets SET status = 'waitlisted', waitlisted_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := e.store.Promote(ctx, id); err != nil || !changed {
		t.Fatalf("promote: %v, %v", changed, err)
	}
	if _, err := e.store.QueueResend(ctx, id, "", ticket.DefaultResendLimits); err != nil {
		t.Fatal(err)
	}
	if r := e.pass(); r.Sent != 1 {
		t.Fatalf("report %+v, want one sent", r)
	}
	e.onlyReady(t, id, 1)
}
