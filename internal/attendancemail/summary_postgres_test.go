package attendancemail_test

import (
	"context"
	"io"
	"log"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/attendancemail"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// summaryPG is a worker with the summary on over pgEnv, on a clock of its
// own. The day's last Session ends at 11:45 Istanbul, 08:45 UTC.
type summaryPG struct {
	pgEnv
	now  time.Time
	sink *fixedMail
	svc  *attendancemail.Service
}

func at(hour, minute int) time.Time { return time.Date(2031, 3, 14, hour, minute, 0, 0, time.UTC) }

func newSummaryPG(t *testing.T, now time.Time) *summaryPG {
	t.Helper()
	e := &summaryPG{pgEnv: newPGEnv(t), now: now, sink: &fixedMail{}}
	e.restart(t)
	return e
}

// restart is a worker anew, as a new release or replica starts it.
func (e *summaryPG) restart(t *testing.T) {
	t.Helper()
	svc, err := attendancemail.NewService(attendancemail.Config{
		Queue: e.queue, Tickets: e.tickets, Events: e.events, Users: e.users, Mail: e.sink,
		WelcomeType: mail.AttendanceWelcomeType, RecordedType: mail.AttendanceRecordedType,
		SummaryType: mail.AttendanceSummaryType, SummaryDelay: attendancemail.DefaultSummaryDelay,
		Now: func() time.Time { return e.now }, Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
}

func (e *summaryPG) pass(t *testing.T, now time.Time) attendancemail.Report {
	t.Helper()
	e.now = now
	report, err := e.svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// receipt queues tk's receipt of the talk as the store does, due at due.
func (e *summaryPG) receipt(t *testing.T, tk ticket.Ticket, due time.Time) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), `
		INSERT INTO attendance_mails (id, kind, ticket_id, event_id, entry_date, session_id, created_at, next_attempt_at)
		VALUES (gen_random_uuid(), 'recorded', $1, $2, $3::date, $4, $5, $5)`, tk.ID, e.ev.ID, pgDay, e.talk.ID, due); err != nil {
		t.Fatal(err)
	}
}

func (e *summaryPG) outcomes(t *testing.T, tk ticket.Ticket) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, r := range e.rows(t, tk) {
		out[r.kind] = "open"
		if r.outcome != nil {
			out[r.kind] = *r.outcome
		}
	}
	return out
}

// Half an hour after the day's last Session, once: whoever checked in that
// day hears, those with the Venue entry alone do not, one address is one
// mail, and a receipt still waiting goes with the summary. Put off after it
// was told, the day is told again to those who did not hear.
func TestDaysSummaryOnPostgres(t *testing.T) {
	ctx := context.Background()
	e := newSummaryPG(t, at(7, 0))
	ownerID := uuid.New()
	if _, _, err := e.users.Upsert(ctx, user.User{ID: ownerID, Email: "deniz@example.com", FirstName: "Deniz", LastName: "Ak"}); err != nil {
		t.Fatal(err)
	}
	twin, err := e.tickets.Create(ctx, ticket.Ticket{EventID: e.ev.ID, TicketType: ticket.Registered, OwnerID: &ownerID})
	if err != nil {
		t.Fatal(err)
	}
	e.pass(t, at(7, 0))
	e.checkIn(t, e.guest, e.open)
	e.checkIn(t, twin, e.talk)
	if _, err := e.tickets.AddVenueEntry(ctx, ticket.VenueEntry{TicketID: e.member.ID, EventID: e.ev.ID, EntryDate: pgDay, Source: ticket.EntryScan}); err != nil {
		t.Fatal(err)
	}
	if r := e.pass(t, at(9, 14)); r.Planned != 0 || r.Sent != 0 {
		t.Fatalf("before the delay %+v", r)
	}
	e.receipt(t, twin, at(9, 15).Add(30*time.Second))
	r := e.pass(t, at(9, 16))
	if r.Planned != 1 || r.Queued != 2 || r.Sent != 1 || r.Merged != 2 || len(e.sink.sent) != 1 {
		t.Fatalf("planned %+v, %d mails", r, len(e.sink.sent))
	}
	got := e.sink.sent[0]
	if got.typ != mail.AttendanceSummaryType || got.holder.Sub != ownerID || got.vars["DayAttended"] != 2 || got.vars["DayTotal"] != 2 ||
		got.vars["Attended"] != 1 || got.vars["IsLastDay"] != true || got.vars["DayLabel"] != "14 Mart Cuma" {
		t.Fatalf("mail %+v", got)
	}
	if rows := e.rows(t, e.member); len(rows) != 0 {
		t.Fatalf("the Venue entry alone queued %+v", rows)
	}
	if o := e.outcomes(t, twin); o["recorded"] != "merged" {
		t.Fatalf("receipt %v", o)
	}
	e.restart(t)
	if r := e.pass(t, at(9, 30)); r.Planned != 0 || r.Sent != 0 {
		t.Fatalf("planned twice %+v", r)
	}

	// The talk is put off to the afternoon: the day is planned again after
	// it, and tells only who did not hear.
	start, end := at(12, 0), at(13, 0)
	e.talk.StartTime, e.talk.EndTime = &start, &end
	if _, err := e.events.UpdateSession(ctx, e.talk); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tickets.AddCheckIn(ctx, ticket.CheckIn{TicketID: e.member.ID, EventDayID: e.day.ID, SessionID: e.talk.ID}); err != nil {
		t.Fatal(err)
	}
	if r := e.pass(t, at(9, 40)); r.Planned != 0 || r.Sent != 0 {
		t.Fatalf("put off %+v", r)
	}
	if r := e.pass(t, at(13, 31)); r.Planned != 1 || r.Queued != 1 || r.Sent != 1 || e.sink.sent[1].holder.Sub != *e.member.OwnerID {
		t.Fatalf("after the new end %+v", r)
	}
}

// An Event of two days: a summary each day, each after its own last Session,
// the second one the last.
func TestDaysSummaryEachDay(t *testing.T) {
	ctx := context.Background()
	e := newSummaryPG(t, at(7, 0))
	next := at(7, 0).AddDate(0, 0, 1)
	end := next.Add(time.Hour)
	second, err := e.events.CreateDay(ctx, event.Day{EventID: e.ev.ID, Name: "2. gün", StartDate: &next})
	if err != nil {
		t.Fatal(err)
	}
	final, err := e.events.CreateSession(ctx, event.Session{EventDayID: second.ID, Title: "Final", SpeakerName: "Ada", SessionType: "TALK", StartTime: &next, EndTime: &end, CertificateCounted: true})
	if err != nil {
		t.Fatal(err)
	}
	e.pass(t, at(7, 0))
	e.checkIn(t, e.guest, e.talk)
	if _, err := e.tickets.AddCheckIn(ctx, ticket.CheckIn{TicketID: e.guest.ID, EventDayID: second.ID, SessionID: final.ID}); err != nil {
		t.Fatal(err)
	}
	if r := e.pass(t, at(9, 16)); r.Planned != 1 || r.Sent != 1 {
		t.Fatalf("first day %+v", r)
	}
	if r := e.pass(t, end.Add(31*time.Minute)); r.Planned != 1 || r.Sent != 1 || len(e.sink.sent) != 2 {
		t.Fatalf("second day %+v", r)
	}
	first, last := e.sink.sent[0], e.sink.sent[1]
	if first.key == last.key || first.vars["DayLabel"] != "1. gün · 14 Mart Cuma" || first.vars["IsLastDay"] != false ||
		last.vars["DayLabel"] != "2. gün · 15 Mart Cumartesi" || last.vars["IsLastDay"] != true || last.vars["DayTotal"] != 1 {
		t.Fatalf("mails %+v\n%+v", first, last)
	}
}

// A day that cannot be planned stops neither the other days nor the mails; it
// is counted and planned by a later pass.
func TestDaysSummaryPlansTheOtherDays(t *testing.T) {
	ctx := context.Background()
	e := newSummaryPG(t, at(7, 0))
	start, end := at(7, 0), at(8, 45)
	second, err := e.events.CreateDay(ctx, event.Day{EventID: e.ev.ID, Name: "2. salon", StartDate: &start})
	if err != nil {
		t.Fatal(err)
	}
	side, err := e.events.CreateSession(ctx, event.Session{EventDayID: second.ID, Title: "Atölye", SpeakerName: "Ada", SessionType: "TALK", StartTime: &start, EndTime: &end})
	if err != nil {
		t.Fatal(err)
	}
	e.pass(t, at(7, 0))
	e.checkIn(t, e.guest, e.talk)
	if _, err := e.tickets.AddCheckIn(ctx, ticket.CheckIn{TicketID: e.member.ID, EventDayID: second.ID, SessionID: side.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `ALTER TABLE attendance_summary_days ADD CONSTRAINT day_refused CHECK (event_day_id <> '`+e.day.ID.String()+`')`); err != nil {
		t.Fatal(err)
	}
	before := attendancemail.Metrics{}.Prometheus()
	if r := e.pass(t, at(9, 16)); r.Planned != 1 || r.Queued != 1 || r.Sent != 1 || e.sink.sent[0].holder.Sub != *e.member.OwnerID {
		t.Fatalf("beside the failed day %+v", r)
	}
	if after := (attendancemail.Metrics{}).Prometheus(); after == before {
		t.Fatal("the failed day was not counted")
	}
	if _, err := e.pool.Exec(ctx, `ALTER TABLE attendance_summary_days DROP CONSTRAINT day_refused`); err != nil {
		t.Fatal(err)
	}
	if r := e.pass(t, at(9, 18)); r.Planned != 1 || r.Sent != 1 || e.sink.sent[1].holder.Email != "deniz@example.com" {
		t.Fatalf("tried again %+v", r)
	}
}

// The queue is read again when it goes: undone Check-ins drop the summary
// planned, and so does the day put off before it went; that one goes after
// the new end.
func TestDaysSummaryPutOffBeforeItWent(t *testing.T) {
	ctx := context.Background()
	e := newSummaryPG(t, at(7, 0))
	e.pass(t, at(7, 0))
	e.checkIn(t, e.guest, e.talk)
	undone := e.checkIn(t, e.member, e.talk)
	if plan, err := e.queue.PlanSummaries(ctx, at(9, 16), attendancemail.DefaultSummaryDelay); err != nil || !plan.On || plan.Rows != 2 {
		t.Fatalf("plan %+v %v", plan, err)
	}
	if ok, err := e.tickets.RemoveCheckInByID(ctx, undone.ID, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	start, end := at(12, 0), at(13, 0)
	e.talk.StartTime, e.talk.EndTime = &start, &end
	if _, err := e.events.UpdateSession(ctx, e.talk); err != nil {
		t.Fatal(err)
	}
	if r := e.pass(t, at(9, 17)); r.Dropped != 2 || r.Sent != 0 {
		t.Fatalf("put off %+v", r)
	}
	if r := e.pass(t, at(13, 31)); r.Queued != 1 || r.Sent != 1 || e.sink.sent[0].holder.Email != "deniz@example.com" {
		t.Fatalf("after the new end %+v", r)
	}
}

// Turning it on sends no old day: a day due before is never told, not even
// after a restart. The Event's switch turned on later tells the days of the
// last seven days.
func TestDaysSummaryTellsNoOldDay(t *testing.T) {
	ctx := context.Background()
	e := newSummaryPG(t, at(10, 0))
	e.checkIn(t, e.guest, e.talk)
	for _, now := range []time.Time{at(10, 0), at(10, 2), at(20, 0)} {
		if r := e.pass(t, now); r.Planned != 0 || r.Sent != 0 {
			t.Fatalf("an old day was told %+v", r)
		}
	}

	for name, tc := range map[string]struct {
		on   time.Time
		want int
	}{
		"within the window": {at(8, 0).AddDate(0, 0, 6), 1},
		"after it":          {at(9, 0).AddDate(0, 0, 7), 0},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSummaryPG(t, at(7, 0))
			off, on := false, true
			e.ev.AttendanceSummaryMail = &off
			if _, err := e.events.Update(ctx, e.ev); err != nil {
				t.Fatal(err)
			}
			e.pass(t, at(7, 0))
			e.checkIn(t, e.guest, e.talk)
			if r := e.pass(t, at(10, 0)); r.Planned != 0 {
				t.Fatalf("switched off %+v", r)
			}
			e.ev.AttendanceSummaryMail = &on
			if _, err := e.events.Update(ctx, e.ev); err != nil {
				t.Fatal(err)
			}
			if r := e.pass(t, tc.on); r.Planned != tc.want || r.Sent != tc.want {
				t.Fatalf("switched on %+v, want %d", r, tc.want)
			}
		})
	}

	// Off and on again: from the second time on.
	if err := e.queue.SummaryOff(ctx); err != nil {
		t.Fatal(err)
	}
	if plan, err := e.queue.PlanSummaries(ctx, at(20, 0), 0); err != nil || plan.On {
		t.Fatalf("off: %+v %v", plan, err)
	}
}

// However many replicas plan at once, the day is planned once.
func TestDaysSummaryIsPlannedOnce(t *testing.T) {
	ctx := context.Background()
	e := newSummaryPG(t, at(7, 0))
	e.checkIn(t, e.guest, e.talk)
	e.checkIn(t, e.member, e.open)
	if err := e.queue.SummaryOn(ctx, at(7, 0)); err != nil {
		t.Fatal(err)
	}
	var (
		wg         sync.WaitGroup
		mu         sync.Mutex
		days, rows int
	)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			plan, err := e.queue.PlanSummaries(ctx, at(9, 16), attendancemail.DefaultSummaryDelay)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			days, rows = days+plan.Days, rows+plan.Rows
		}()
	}
	wg.Wait()
	if days != 1 || rows != 2 {
		t.Fatalf("%d days, %d rows", days, rows)
	}
}

// A receipt is not claimed while its Ticket's summary is open, and of one
// address's summaries only one is held at a time.
func TestClaimWaitsForTheSummary(t *testing.T) {
	ctx := context.Background()
	e := newSummaryPG(t, at(7, 0))
	due := at(9, 0)
	e.receipt(t, e.guest, due)
	for _, tk := range []ticket.Ticket{e.guest, e.member} {
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO attendance_mails (id, kind, ticket_id, event_id, entry_date, event_day_id, lead_ticket_id, created_at, next_attempt_at)
			VALUES (gen_random_uuid(), 'summary', $1, $2, $3::date, $4, $5, $6, $6)`, tk.ID, e.ev.ID, pgDay, e.day.ID, e.guest.ID, due); err != nil {
			t.Fatal(err)
		}
	}
	first, ok, _, err := e.queue.Claim(ctx, due, time.Minute, 0)
	if err != nil || !ok || first.Kind != attendancemail.KindSummary || first.EventDayID == nil || *first.EventDayID != e.day.ID {
		t.Fatalf("%+v %v %v", first, ok, err)
	}
	if other, ok, _, err := e.queue.Claim(ctx, due, time.Minute, 0); err != nil || ok {
		t.Fatalf("claimed beside it: %+v %v", other, err)
	}
	along, err := e.queue.SummaryRows(ctx, first, due)
	if err != nil || len(along) != 2 || along[0].Kind != attendancemail.KindSummary || along[1].Kind != attendancemail.KindRecorded {
		t.Fatalf("along %+v %v", along, err)
	}
	// SkyNotify refuses the summary again and again: the receipt goes alone.
	if _, err := e.pool.Exec(ctx, `UPDATE attendance_mails SET attempts = 6, next_attempt_at = $1 WHERE kind = 'summary'`, due.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, ok, _, err := e.queue.Claim(ctx, due, time.Minute, 0); err != nil || !ok || got.Kind != attendancemail.KindRecorded {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
}
