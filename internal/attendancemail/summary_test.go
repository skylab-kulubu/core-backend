package attendancemail_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/attendancemail"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// summaryVariables are the variables skynotify-frontend's
// emails/event-attendance-day-summary.tsx declares, and no other: SkyNotify
// renders with missingkey=error.
var summaryVariables = []string{
	"Attended", "CertificateNote", "CountedTotal", "DayAttended", "DayLabel", "DaySessions", "DayTotal", "Eligible",
	"EventId", "EventName", "FirstName", "HasRule", "IsLastDay", "MinRequired", "MissedRequired", "MissingRequired",
	"OwnerTeam", "Remaining",
}

func (q *fakeQueue) SummaryOn(context.Context, time.Time) error { return nil }
func (q *fakeQueue) SummaryOff(context.Context) error           { return nil }
func (q *fakeQueue) PlanSummaries(context.Context, time.Time, time.Duration) (attendancemail.Plan, error) {
	return attendancemail.Plan{On: true}, nil
}

func (q *fakeQueue) SummaryState(_ context.Context, claimed attendancemail.Mail) (bool, bool, error) {
	for _, r := range q.rows {
		if r.m.ID != claimed.ID && r.m.Kind == attendancemail.KindSummary && *r.m.LeadTicketID == *claimed.LeadTicketID &&
			*r.m.EventDayID == *claimed.EventDayID && r.done == attendancemail.Sent {
			return true, q.closed, nil
		}
	}
	return false, q.closed, nil
}

func (q *fakeQueue) SummaryRows(_ context.Context, claimed attendancemail.Mail, _ time.Time) ([]attendancemail.Mail, error) {
	tickets := map[uuid.UUID]bool{claimed.TicketID: true}
	var out []attendancemail.Mail
	for _, r := range q.rows {
		if r.done == "" && !r.held && r.m.Kind == attendancemail.KindSummary && *r.m.LeadTicketID == *claimed.LeadTicketID {
			tickets[r.m.TicketID] = true
			out = append(out, r.m)
		}
	}
	for _, r := range q.rows {
		if r.done == "" && !r.held && r.m.Kind == attendancemail.KindRecorded && tickets[r.m.TicketID] {
			out = append(out, r.m)
		}
	}
	return out, nil
}

func (q *fakeQueue) Release(_ context.Context, claimed attendancemail.Mail, _ time.Time) error {
	r := q.find(claimed.ID)
	r.held, r.released = false, true
	return nil
}

func (e *env) summary(tk ticket.Ticket, dayID uuid.UUID, lead ticket.Ticket) attendancemail.Mail {
	return e.q.add(attendancemail.Mail{TicketID: tk.ID, EventID: e.ev.ID, Kind: attendancemail.KindSummary, EntryDate: day,
		EventDayID: &dayID, LeadTicketID: &lead.ID, CreatedAt: e.now, NextAttemptAt: e.now})
}

// twoDays is a programme of two days of four counted Sessions each, the last
// one required; the clock stands 40 minutes after the first day.
func (e *env) twoDays(attended ...int) (days [2]uuid.UUID, ids []uuid.UUID) {
	p := attendancemail.Progress{Attended: map[uuid.UUID]bool{}, Titles: map[uuid.UUID]string{}}
	for d := range 2 {
		days[d] = uuid.New()
		start := time.Date(2031, 3, 14+d, 7, 0, 0, 0, time.UTC)
		p.Days = append(p.Days, attendancemail.Day{ID: days[d], Start: &start})
		for i := range 4 {
			id := uuid.New()
			s, f := start.Add(time.Duration(i)*time.Hour), start.Add(time.Duration(i)*time.Hour+45*time.Minute)
			n := d*4 + i
			p.Sessions = append(p.Sessions, attendancemail.Session{ID: id, Title: "Oturum " + string(rune('A'+n)), DayID: days[d], Start: &s, End: &f, Ends: &f, Counted: true, Required: n == 7})
			p.Attended[id] = slices.Contains(attended, n)
			ids = append(ids, id)
		}
	}
	e.q.progress = p
	e.now = time.Date(2031, 3, 14, 11, 25, 0, 0, time.UTC)
	return days, ids
}

func (e *env) sendOne(t *testing.T) sent {
	t.Helper()
	report, err := e.svc.Pass(context.Background())
	if err != nil || report.Sent != 1 || len(e.mail.sent) == 0 {
		t.Fatalf("%v %+v, %d mails", err, report, len(e.mail.sent))
	}
	return e.mail.sent[len(e.mail.sent)-1]
}

// The summary carries exactly the template's variables: the day's Sessions
// with the attended ones marked, the counts, and what is left.
func TestSummaryCarriesTheTemplatesVariables(t *testing.T) {
	e := newEnv(t, event.RuleCount)
	days, _ := e.twoDays(0, 2)
	e.summary(e.member, days[0], e.member)
	got := e.sendOne(t)
	if got.expires != nil {
		t.Fatalf("the inbox item expires at %v, after the Event it is about", got.expires)
	}
	if got.typ != mail.AttendanceSummaryType || got.holder.Sub != *e.member.OwnerID || !strings.HasPrefix(got.key, "core:attendance-mail:summary:") {
		t.Fatalf("mail %+v", got)
	}
	if names := slices.Sorted(maps.Keys(got.vars)); !slices.Equal(names, summaryVariables) {
		t.Fatalf("variables %v, want %v", names, summaryVariables)
	}
	want := map[string]string{
		"FirstName": `"Elif"`, "EventName": `"GECEKODU"`, "EventId": `"` + e.ev.ID.String() + `"`, "OwnerTeam": `"WEBLAB"`,
		"DayLabel": `"1. gün · 14 Mart Cuma"`,
		"DaySessions": `[{"Time":"10:00–10:45","Title":"Oturum A","Attended":true},{"Time":"11:00–11:45","Title":"Oturum B","Attended":false},` +
			`{"Time":"12:00–12:45","Title":"Oturum C","Attended":true},{"Time":"13:00–13:45","Title":"Oturum D","Attended":false}]`,
		"DayAttended": "2", "DayTotal": "4", "HasRule": "true", "Attended": "2", "CountedTotal": "8", "MinRequired": "6", "Remaining": "4",
		"MissingRequired": `[{"Title":"Oturum H"}]`, "MissedRequired": "[]", "Eligible": "false", "IsLastDay": "false",
		"CertificateNote": `"Sertifika için 4 oturum daha gerekiyor."`,
	}
	for name, value := range want {
		if got := asJSON(t, got.vars[name]); got != value {
			t.Errorf("%s %s, want %s", name, got, value)
		}
	}
}

// The certificate's line, day by day.
func TestSummaryCertificateNote(t *testing.T) {
	min3 := 3
	for name, tc := range map[string]struct {
		rule     string
		attended []int
		last     bool
		auto     bool
		closed   bool
		required int // the Session that is required; -1 none
		want     string
	}{
		"no rule":                       {rule: event.RuleNone, attended: []int{0}, required: -1},
		"to come":                       {rule: event.RuleCount, attended: []int{0}, required: -1, want: "Sertifika için 2 oturum daha gerekiyor."},
		"met before the last day":       {rule: event.RuleCount, attended: []int{0, 1, 2}, required: -1, want: "Sertifika koşulunu sağladın."},
		"enough, a required to come":    {rule: event.RuleCount, attended: []int{0, 1, 2}, required: 7, want: "Sertifika için zorunlu oturumlara katılman gerekiyor."},
		"a required missed":             {rule: event.RuleCount, attended: []int{0, 1}, required: 3, want: "Bu etkinlikte sertifika koşulu sağlanmadı."},
		"last, met, closes by itself":   {rule: event.RuleCount, attended: []int{0, 4, 5}, last: true, auto: true, required: -1, want: "Sertifikan katılım kapanınca gelecek."},
		"last, met, closed by hand":     {rule: event.RuleCount, attended: []int{0, 4, 5}, last: true, required: -1, want: "Sertifikan, düzenleyen katılımı kapatınca gelecek."},
		"last, met, closed meanwhile":   {rule: event.RuleCount, attended: []int{0, 4, 5}, last: true, auto: true, closed: true, required: -1, want: "Sertifika koşulunu sağladın."},
		"last, not met":                 {rule: event.RuleCount, attended: []int{4}, last: true, auto: true, required: -1, want: "Bu etkinlikte sertifika koşulu sağlanmadı."},
		"last, enough, required missed": {rule: event.RuleCount, attended: []int{4, 5, 6}, last: true, auto: true, required: 7, want: "Bu etkinlikte sertifika koşulu sağlanmadı."},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, tc.rule)
			e.ev.AttendanceMinCount, e.ev.AttendanceAutoFinalize = &min3, tc.auto
			if _, err := e.events.Update(context.Background(), e.ev); err != nil {
				t.Fatal(err)
			}
			days, _ := e.twoDays(tc.attended...)
			for i := range e.q.progress.Sessions {
				e.q.progress.Sessions[i].Required = i == tc.required
			}
			e.q.closed = tc.closed
			on := days[0]
			if tc.last {
				on, e.now = days[1], e.now.Add(24*time.Hour)
			}
			e.summary(e.guest, on, e.guest)
			got := e.sendOne(t)
			if got.vars["CertificateNote"] != tc.want || got.vars["IsLastDay"] != tc.last {
				t.Fatalf("note %q (last %v), want %q", got.vars["CertificateNote"], got.vars["IsLastDay"], tc.want)
			}
		})
	}
	// Fewer Sessions are left than the threshold takes.
	e := newEnv(t, event.RuleCount)
	days, _ := e.twoDays(0)
	e.summary(e.member, days[0], e.member)
	if got := e.sendOne(t); got.vars["CertificateNote"] != "Bu etkinlikte sertifika koşulu sağlanmadı." || got.vars["Remaining"] != 5 {
		t.Fatalf("out of reach: %s", asJSON(t, got.vars))
	}
}

// What the mail says is read when it goes: whoever has nothing to hear any
// more is dropped.
func TestSummaryIsDroppedWhenItIsNoNews(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(t *testing.T, e *env){
		"every check-in undone": func(_ *testing.T, e *env) { clear(e.q.progress.Attended) },
		"checked in another day only": func(_ *testing.T, e *env) {
			clear(e.q.progress.Attended)
			e.q.progress.Attended[e.q.progress.Sessions[5].ID] = true
		},
		"ticket cancelled": func(t *testing.T, e *env) {
			if _, _, err := e.tickets.Cancel(ctx, e.member.ID, ticket.CancelledByOperator, ""); err != nil {
				t.Fatal(err)
			}
		},
		"event cancelled": func(t *testing.T, e *env) {
			if _, err := e.events.Cancel(ctx, e.ev.ID, nil, "", false); err != nil {
				t.Fatal(err)
			}
		},
		"put off": func(_ *testing.T, e *env) {
			later := e.now.Add(72 * time.Hour)
			for i := range 4 {
				e.q.progress.Sessions[i].Ends = &later
			}
		},
		"day archived": func(_ *testing.T, e *env) { e.q.progress.Days = e.q.progress.Days[1:] },
		"switch off": func(t *testing.T, e *env) {
			off := false
			e.ev.AttendanceSummaryMail = &off
			if _, err := e.events.Update(ctx, e.ev); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, event.RuleCount)
			days, ids := e.twoDays(0, 1)
			m := e.summary(e.member, days[0], e.member)
			receipt := e.recorded(e.member, ids[0], e.now.Add(time.Hour))
			change(t, e)
			report, err := e.svc.Pass(ctx)
			if err != nil || report.Dropped != 1 || len(e.mail.sent) != 0 || e.q.find(m.ID).done != attendancemail.Dropped {
				t.Fatalf("%v %+v, %d mails", err, report, len(e.mail.sent))
			}
			if r := e.q.find(receipt.ID); r.held || r.done != "" {
				t.Fatalf("the receipt went with a dropped summary: %+v", r)
			}
		})
	}
}

// The summary takes the day's waiting receipts along (due or not, tried or
// not); an undone one is dropped so that a new scan queues it again.
func TestSummaryTakesTheReceiptsAlong(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, event.RuleCount)
	days, ids := e.twoDays(0, 1)
	e.summary(e.member, days[0], e.member)
	waiting := e.recorded(e.member, ids[0], e.now.Add(time.Minute))
	tried := e.recorded(e.member, ids[1], e.now.Add(10*time.Minute))
	e.q.find(tried.ID).m.MailKey = "core:attendance-mail:recorded:x:v1"
	undone := e.recorded(e.member, ids[2], e.now.Add(time.Minute))
	e.q.present[undone.ID] = false
	report, err := e.svc.Pass(ctx)
	if err != nil || report.Sent != 1 || report.Merged != 2 || report.Dropped != 1 || len(e.mail.sent) != 1 {
		t.Fatalf("%v %+v", err, report)
	}
	for id, want := range map[uuid.UUID]attendancemail.Outcome{waiting.ID: attendancemail.Merged, tried.ID: attendancemail.Merged, undone.ID: attendancemail.Dropped} {
		if got := e.q.find(id).done; got != want {
			t.Errorf("receipt %q, want %q", got, want)
		}
	}
}

// A summary that did not go leaves the receipts as they were: SkyNotify away
// (tried again under the same key) or refusing it (given up).
func TestSummaryThatDidNotGoReleasesTheReceipts(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		err     error
		done    attendancemail.Outcome
		retried bool
	}{
		"away":    {&mail.SendError{Status: http.StatusServiceUnavailable}, "", true},
		"refused": {&mail.SendError{Status: http.StatusBadRequest}, attendancemail.Rejected, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, event.RuleCount)
			days, ids := e.twoDays(0, 1)
			m := e.summary(e.member, days[0], e.member)
			receipt := e.recorded(e.member, ids[0], e.now.Add(time.Minute))
			e.mail.err = tc.err
			if _, err := e.svc.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			if r := e.q.find(m.ID); r.done != tc.done || r.retried != tc.retried {
				t.Fatalf("summary %+v", r)
			}
			if r := e.q.find(receipt.ID); r.done != "" || r.held || !r.released {
				t.Fatalf("receipt %+v", r)
			}
			if !tc.retried {
				return
			}
			e.mail.err = &mail.SendError{Status: http.StatusUnprocessableEntity, Code: "notification.idempotency_key_reused"}
			e.q.find(m.ID).retried = false
			// The first try went after all: nothing is sent twice.
			if report, err := e.svc.Pass(ctx); err != nil || report.Sent != 1 || e.mail.sent[0].key != e.mail.sent[1].key {
				t.Fatalf("%v %+v", err, report)
			}
		})
	}
}

// Two Tickets of one address are one mail, to the member's subject; the
// second never goes on its own, whenever it is claimed.
func TestSummaryIsOneMailAnAddress(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, event.RuleCount)
	days, _ := e.twoDays(0, 1)
	first := e.summary(e.guest, days[0], e.guest)
	second := e.summary(e.member, days[0], e.guest)
	got := e.sendOne(t)
	if got.holder.Sub != *e.member.OwnerID || got.vars["FirstName"] != "Elif" {
		t.Fatalf("mail to %+v", got.holder)
	}
	if e.q.find(first.ID).done != attendancemail.Sent || e.q.find(second.ID).done != attendancemail.Merged {
		t.Fatalf("rows %q %q", e.q.find(first.ID).done, e.q.find(second.ID).done)
	}
	late := e.summary(e.member, days[0], e.guest)
	if report, err := e.svc.Pass(ctx); err != nil || report.Sent != 0 || e.q.find(late.ID).done != attendancemail.Merged {
		t.Fatalf("%v %+v", err, report)
	}

	// The first Ticket cancelled: the address's other one still hears.
	e = newEnv(t, event.RuleCount)
	days, _ = e.twoDays(0, 1)
	e.summary(e.guest, days[0], e.guest)
	e.summary(e.member, days[0], e.guest)
	if _, _, err := e.tickets.Cancel(ctx, e.guest.ID, ticket.CancelledByOperator, ""); err != nil {
		t.Fatal(err)
	}
	if got := e.sendOne(t); got.holder.Sub != *e.member.OwnerID {
		t.Fatalf("mail to %+v", got.holder)
	}
}
