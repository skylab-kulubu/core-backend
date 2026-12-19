package eventmessage

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

func validDraft() Draft {
	return Draft{Title: "Salon değişti", Body: "<b>Yeni salon</b>\n\nÜst kat", Audience: []Group{Active, Waitlisted}, AboutThisEvent: true}
}

func TestDraft(t *testing.T) {
	d := validDraft()
	d.Title = strings.Repeat("İ", 80)
	d.Body = strings.Repeat("🎉", 1000)
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		field  string
		change func(*Draft)
	}{
		{"title", func(d *Draft) { d.Title = " \t " }},
		{"title", func(d *Draft) { d.Title += "!" }},
		{"title", func(d *Draft) { d.Title = "konu\r\nBcc: test" }},
		{"title", func(d *Draft) { d.Title = "\xff" }},
		{"body", func(d *Draft) { d.Body = "\n " }},
		{"body", func(d *Draft) { d.Body += "ö" }},
		{"body", func(d *Draft) { d.Body = "\x00metin" }},
		{"body", func(d *Draft) { d.Body = "\xff" }},
		{"audience", func(d *Draft) { d.Audience = nil }},
		{"audience", func(d *Draft) { d.Audience = []Group{Active, Active} }},
		{"audience", func(d *Draft) { d.Audience = []Group{"cancelled"} }},
	} {
		bad := d
		tc.change(&bad)
		var invalid *InvalidError
		if err := bad.Validate(); !errors.As(err, &invalid) || !reflect.DeepEqual(invalid.Fields, []string{tc.field}) || err.Error() != "event_message_invalid" {
			t.Errorf("invalid %s: %v", tc.field, err)
		}
	}
	d.AboutThisEvent = false
	if !errors.Is(d.Validate(), ErrStatementRequired) {
		t.Fatal("missing statement")
	}
}

func TestTemplate(t *testing.T) {
	d := validDraft()
	d.Body = strings.ReplaceAll(d.Body, "\n", "\r\n")
	d.Title = strings.Repeat("ğ", 80)
	info := TemplateData{EventID: uuid.New(), EventName: strings.Repeat("📣", 201), OrganizerName: "Ekip", TicketURL: "ticket", PreferencesURL: "preferences"}
	// Reuse the input in both directions: no guest link in a member's
	// variables, no member preference link in a guest's.
	for _, guest := range []bool{true, false, true} {
		vars, err := d.Variables(info, guest)
		if err != nil {
			t.Fatal(err)
		}
		ticket, prefs := "", "preferences"
		if guest {
			ticket, prefs = "ticket", ""
		}
		expected := map[string]any{
			"EventId": info.EventID.String(), "EventName": info.EventName,
			"Title": d.Title, "Message": d.Body,
			"Paragraphs":    []string{"<b>Yeni salon</b>", "", "Üst kat"},
			"OrganizerName": "Ekip", "TicketUrl": ticket, "PreferencesUrl": prefs,
		}
		if !reflect.DeepEqual(vars, expected) {
			t.Fatal("unexpected template variables")
		}
		// The inbox template owns the shortened name, the email uses the full name.
		title := fmt.Sprintf("%.118s: %s", vars["EventName"], vars["Title"])
		if utf8.RuneCountInString(title) != 200 || title != strings.Repeat("📣", 118)+": "+d.Title {
			t.Fatal("inbox title")
		}
	}
}

func TestTemplateRefusals(t *testing.T) {
	d := validDraft()
	info := TemplateData{EventID: uuid.New(), EventName: "Etkinlik", TicketURL: "ticket"}
	if data, err := d.Variables(info, false); data != nil || !errors.Is(err, ErrTemplateData) {
		t.Fatal("member without preferences")
	}
	info.PreferencesURL = "preferences"
	info.TicketURL = ""
	if data, err := d.Variables(info, true); data != nil || !errors.Is(err, ErrTemplateData) {
		t.Fatal("guest without a ticket link")
	}
	info.TicketURL = "ticket"
	for _, name := range []string{"", "  ", "\u200b", "\xff", "Etkinlik\nBaşka", "Etkinlik\rBaşka", "Etkinlik\u2028Başka"} {
		info.EventName = name
		if data, err := d.Variables(info, true); data != nil || !errors.Is(err, ErrTemplateData) {
			t.Fatal("invalid email subject")
		}
	}
	info.EventName = "Etkinlik"
	d.Title = ""
	if data, err := d.Variables(info, true); data != nil || err == nil {
		t.Fatal("invalid draft")
	}
}

type viewer struct{ edit, readOnly bool }

func (v viewer) CanEditEvent() bool { return v.edit }
func (v viewer) ReadOnly() bool     { return v.readOnly }

func TestVisibility(t *testing.T) {
	for _, tc := range []struct {
		viewer         Viewer
		write, readAll bool
	}{
		{nil, false, false},
		{viewer{}, false, false},
		{viewer{edit: true}, true, true},
		{viewer{readOnly: true}, false, true},
		{viewer{edit: true, readOnly: true}, false, true},
	} {
		if CanSend(tc.viewer) != tc.write || CanReadAll(tc.viewer) != tc.readAll {
			t.Fatal("unexpected editor or reader access")
		}
	}
	d := validDraft()
	for _, status := range []Status{Queued, Sending, Sent, Cancelled, Failed} {
		for _, ticket := range []Group{Active, Waitlisted, "cancelled", ""} {
			want := status == Sent && (ticket == Active || ticket == Waitlisted)
			if d.VisibleToHolder(status, ticket) != want {
				t.Errorf("visibility %s %s", status, ticket)
			}
		}
	}
	d.Audience = []Group{Waitlisted}
	if d.VisibleToHolder(Sent, Active) || !d.VisibleToHolder(Sent, Waitlisted) {
		t.Fatal("waiting list only")
	}
}

func TestDeliveryKey(t *testing.T) {
	message, subject, ticket := uuid.New(), uuid.New(), uuid.New()
	member := DeliveryKey(message, subject, ticket)
	if member != "core:event.message:"+message.String()+":"+subject.String()+":v1" || member != DeliveryKey(message, subject, uuid.New()) {
		t.Fatal("member retry")
	}
	if DeliveryKey(message, uuid.Nil, ticket) != "core:event.message:"+message.String()+":"+ticket.String()+":v1" {
		t.Fatal("guest")
	}
	if DeliveryKey(uuid.Nil, subject, ticket) != "" || DeliveryKey(message, uuid.Nil, uuid.Nil) != "" {
		t.Fatal("empty identity")
	}
}

func TestSchedule(t *testing.T) {
	start := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	due := start.Add(time.Minute)
	ev := Event{Published: true}
	for _, tc := range []struct {
		now           time.Time
		cancel, claim bool
	}{
		{start.Add(-1), false, false}, {start, true, false}, {due.Add(-1), true, false}, {due, false, true}, {due.Add(1), false, true},
	} {
		s := Schedule{CreatedAt: start, Status: Queued}
		if s.DueAt() != due || (s.Cancel(tc.now) == nil) != tc.cancel {
			t.Fatal("undo window")
		}
		if tc.cancel && (s.Status != Cancelled || s.Claim(due, ev) == nil) {
			t.Fatal("claimed cancelled row")
		}
		s = Schedule{CreatedAt: start, Status: Queued}
		if (s.Claim(tc.now, ev) == nil) != tc.claim {
			t.Fatal("claim window")
		}
		if tc.claim && (s.Status != Sending || s.Cancel(due) == nil || s.Claim(due, ev) == nil) {
			t.Fatal("claim raced")
		}
	}
	for _, result := range []Status{Sent, Failed} {
		s := Schedule{CreatedAt: start, Status: Sending}
		if s.Finish(Queued) == nil || s.Finish(result) != nil || s.Status != result || s.Finish(result) == nil || s.Claim(due, ev) == nil || s.Cancel(start) == nil {
			t.Fatal("terminal state")
		}
	}
}

func TestEvent(t *testing.T) {
	end := time.Now()
	cutoff := end.Add(7 * 24 * time.Hour)
	ev := Event{Published: true, EndsAt: &end}
	if ev.Check(cutoff.Add(-1)) != nil || !errors.Is(ev.Check(cutoff), ErrEnded) {
		t.Fatal("seven days")
	}
	for _, tc := range []struct {
		ev  Event
		err error
	}{
		{Event{}, ErrNotPublished}, {Event{Cancelled: true}, ErrCancelled}, {Event{Archived: true, Published: true}, ErrNotFound}, {ev, ErrEnded},
	} {
		s := Schedule{CreatedAt: cutoff.Add(-time.Minute), Status: Queued}
		if !errors.Is(s.Claim(cutoff, tc.ev), tc.err) || s.Status != Failed {
			t.Errorf("event changed: %v", tc.err)
		}
	}
}

func TestLimit(t *testing.T) {
	now := time.Now()
	rows := []Schedule{
		{now.Add(-24 * time.Hour), Sent}, {now, Cancelled}, {now, Queued},
		{now.Add(-time.Hour), Sent}, {now.Add(-5 * time.Hour), Sending}, {now.Add(-3 * time.Hour), Failed},
	}
	if RetryAfter(now, rows) != 0 {
		t.Fatal("cancelled and expired rows count")
	}
	rows = append(rows, Schedule{now.Add(-24*time.Hour + time.Second), Sent})
	if RetryAfter(now, rows) != time.Second || RetryAfter(now.Add(time.Second), rows) != 0 {
		t.Fatal("sliding window")
	}
}

func TestExpiry(t *testing.T) {
	start := time.Now()
	ev := Event{Published: true}
	for _, status := range []Status{Queued, Sending} {
		s := Schedule{CreatedAt: start, Status: status}
		if s.CheckDelivery(start.Add(2*time.Hour-1), ev) != nil {
			t.Fatal("expired too soon")
		}
		if !errors.Is(s.CheckDelivery(start.Add(2*time.Hour), ev), ErrExpired) || s.Status != Failed {
			t.Fatal("stale delivery")
		}
	}
	s := Schedule{CreatedAt: start, Status: Sending}
	if !errors.Is(s.CheckDelivery(start.Add(5*time.Minute), Event{Cancelled: true}), ErrCancelled) || s.Status != Failed {
		t.Fatal("event cancelled between retries")
	}
}
