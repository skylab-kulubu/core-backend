package feedbackmail_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/feedback"
)

// sessionless makes the Event one whose Sessions were never added, and
// takes its check-ins away: the door writes Venue entries alone.
func (f *fixture) sessionless(t *testing.T) {
	t.Helper()
	f.exec(t, `DELETE FROM ticket_checkins`)
	f.exec(t, `DELETE FROM sessions`)
}

func (f *fixture) enter(t *testing.T, tickets ...uuid.UUID) {
	t.Helper()
	for _, id := range tickets {
		f.exec(t, `INSERT INTO venue_entries (id, ticket_id, event_id, entry_date, source) VALUES ($1, $2, $3, '2026-11-07', 'scan')`, uuid.New(), id, f.event)
	}
}

func (f *fixture) targets(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM feedback_mail_targets`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An Event with no Session: its form goes to whom entered the venue, as the
// certificate rule counts; not to a cancelled Ticket, nor to who never came.
func TestSessionlessEventMailsWhoEntered(t *testing.T) {
	f := newFixture(t)
	f.sessionless(t)
	gone, absent := uuid.New(), uuid.New()
	for id, email := range map[uuid.UUID]string{gone: "gone@example.test", absent: "absent@example.test"} {
		f.exec(t, `INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email) VALUES ($1, $2, 'GUEST', 'A', 'B', $3)`, id, f.event, email)
	}
	f.enter(t, f.adaTicket, f.graceTicket, gone)
	f.exec(t, `UPDATE tickets SET status = 'cancelled', cancelled_at = now(), cancelled_by = 'operator' WHERE id = $1`, gone)

	if r := f.pass(t, at(17, 1)); r.Planned != 1 {
		t.Fatalf("planned %+v", r)
	}
	if r := f.pass(t, at(17, 6)); r.Sent != 2 {
		t.Fatalf("sent %+v", r)
	}
	to := map[string]bool{}
	for _, m := range f.mail.take() {
		to[m.to] = true
	}
	if len(to) != 2 || !to["ada@example.test"] || !to["grace@example.test"] {
		t.Fatalf("to %v", to)
	}
	if r := f.pass(t, at(18, 0)); r.Planned != 0 || r.Sent != 0 {
		t.Fatalf("again %+v", r)
	}
}

// With a live Session a Venue entry alone brings no form, as before: Grace
// checked in to a Session, Ada only entered.
func TestVenueEntryBringsNoFormWithALiveSession(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `DELETE FROM ticket_checkins WHERE ticket_id = $1`, f.adaTicket)
	f.enter(t, f.adaTicket, f.graceTicket)
	sent, n, err := f.store.SendNow(context.Background(), feedback.Target{EventID: f.event}, at(15, 0))
	if err != nil || !sent || n != 1 {
		t.Fatalf("%v %d %v, want Grace alone", sent, n, err)
	}
}

// Nobody attended: nothing is recorded as sent, by the schedule or by hand,
// and the form still goes once somebody has.
func TestNobodyCameIsNotSent(t *testing.T) {
	f := newFixture(t)
	f.sessionless(t)
	ctx := context.Background()
	if r := f.pass(t, at(17, 1)); r.Planned != 0 {
		t.Fatalf("planned %+v", r)
	}
	if sent, n, err := f.store.SendNow(ctx, feedback.Target{EventID: f.event}, at(17, 2)); !errors.Is(err, feedback.ErrNobodyCame) || sent || n != 0 {
		t.Fatalf("by hand: %v %d %v", sent, n, err)
	}
	if n := f.targets(t); n != 0 {
		t.Fatalf("%d targets recorded", n)
	}
	f.enter(t, f.graceTicket)
	if sent, n, err := f.store.SendNow(ctx, feedback.Target{EventID: f.event}, at(17, 3)); err != nil || !sent || n != 1 {
		t.Fatalf("after an entry: %v %d %v", sent, n, err)
	}
	if sent, _, err := f.store.SendNow(ctx, feedback.Target{EventID: f.event}, at(17, 4)); err != nil || sent {
		t.Fatalf("twice: %v %v", sent, err)
	}
}

// A target recorded as sent to nobody, as before this rule: by hand it goes
// to whom entered, once even when two editors press together. The schedule
// leaves it. One whose mails and invites are gone with age, but which was
// sent (the counts stay), never goes again.
func TestTargetSentToNobodyMayBeSentByHand(t *testing.T) {
	f := newFixture(t)
	f.sessionless(t)
	ctx := context.Background()
	f.exec(t, `INSERT INTO feedback_mail_targets (event_id, form_id, trigger) VALUES ($1, $2, 'auto')`, f.event, f.formEvent)
	f.enter(t, f.adaTicket, f.graceTicket)
	if r := f.pass(t, at(17, 1)); r.Planned != 0 {
		t.Fatalf("the schedule took it %+v", r)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	sentTimes, recipients := 0, 0
	for range 4 {
		wg.Go(func() {
			sent, n, err := f.store.SendNow(ctx, feedback.Target{EventID: f.event}, at(17, 2))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			if sent {
				sentTimes++
				recipients += n
			}
		})
	}
	wg.Wait()
	if sentTimes != 1 || recipients != 2 {
		t.Fatalf("sent %d times to %d, want once to 2", sentTimes, recipients)
	}
	if r := f.pass(t, at(17, 3)); r.Sent != 2 {
		t.Fatalf("mails %+v", r)
	}
	f.exec(t, `DELETE FROM feedback_mails`)
	f.exec(t, `DELETE FROM feedback_invites`)
	if sent, _, err := f.store.SendNow(ctx, feedback.Target{EventID: f.event}, at(18, 0)); err != nil || sent {
		t.Fatalf("an old one went again: %v %v", sent, err)
	}
}
