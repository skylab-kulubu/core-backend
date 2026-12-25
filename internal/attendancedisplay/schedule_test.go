package attendancedisplay

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// What a screen shows through a day with a gap and an overlap, and what a
// link pinned to a Session shows instead.
func TestScheduleState(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	at := func(hour, minute int) *time.Time {
		v := day.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
		return &v
	}
	sess := func(title string, start, end *time.Time) event.Session {
		return event.Session{ID: uuid.New(), Title: title, StartTime: start, EndTime: end}
	}
	first, second := sess("Açılış", at(10, 0), at(11, 0)), sess("Panel", at(12, 0), at(13, 0))
	hallA, hallB := sess("Salon A", at(14, 0), at(15, 0)), sess("Salon B", at(14, 30), at(15, 30))
	open := sess("Saatsiz", nil, nil)
	ev := event.Event{ID: uuid.New(), Status: event.StatusPublished, StartDate: at(10, 0), EndDate: at(16, 0)}
	window := func(start, end *time.Time) (from, until *time.Time) {
		if start != nil {
			v := start.Add(-time.Hour)
			from = &v
		}
		if end != nil {
			v := end.Add(time.Hour)
			until = &v
		}
		return from, until
	}
	full := schedule{ev: ev, sessions: []event.Session{open, second, first, hallA, hallB}, window: window}
	with := func(change func(*event.Event)) schedule {
		s := full
		change(&s.ev)
		return s
	}
	pinned := func(sess event.Session) Display { return Display{SessionID: &sess.ID} }
	revokedAt := *at(9, 0)
	for name, tc := range map[string]struct {
		s     schedule
		d     Display
		now   time.Time
		state State
		title string
	}{
		"before the first":        {full, Display{}, *at(9, 0), StateNotStarted, "Açılış"},
		"at the start":            {full, Display{}, *at(10, 0), StateActive, "Açılış"},
		"the gap":                 {full, Display{}, *at(11, 0), StateBetween, "Panel"},
		"the second":              {full, Display{}, *at(12, 59), StateActive, "Panel"},
		"one of the halls":        {full, Display{}, *at(14, 15), StateActive, "Salon A"},
		"both halls":              {full, Display{}, *at(14, 45), StateOverlap, ""},
		"the other hall":          {full, Display{}, *at(15, 0), StateActive, "Salon B"},
		"after the last":          {full, Display{}, *at(15, 30), StateEnded, ""},
		"no session":              {schedule{ev: ev, window: window}, Display{}, *at(12, 0), StateNotStarted, ""},
		"only one without times":  {schedule{ev: ev, window: window, sessions: []event.Session{open}}, Display{}, *at(12, 0), StateNotStarted, ""},
		"pinned, before":          {full, pinned(hallB), *at(13, 29), StateNotStarted, "Salon B"},
		"pinned, set up ahead":    {full, pinned(hallB), *at(13, 30), StateActive, "Salon B"},
		"pinned, while both":      {full, pinned(hallB), *at(14, 45), StateActive, "Salon B"},
		"pinned, running late":    {full, pinned(hallB), *at(16, 30), StateActive, "Salon B"},
		"pinned, over":            {full, pinned(hallB), *at(16, 31), StateEnded, ""},
		"pinned, no times":        {full, pinned(open), *at(3, 0), StateActive, "Saatsiz"},
		"pinned, cancelled since": {full, pinned(sess("İptal", at(10, 0), at(11, 0))), *at(10, 0), StateEnded, ""},
		"revoked":                 {full, Display{RevokedAt: &revokedAt}, *at(10, 0), StateRevoked, ""},
		"cancelled event":         {with(func(e *event.Event) { e.Status = event.StatusCancelled }), Display{}, *at(10, 0), StateEnded, ""},
		"archived event":          {with(func(e *event.Event) { e.ArchivedAt = at(9, 0) }), Display{}, *at(10, 0), StateEnded, ""},
		"back to a draft":         {with(func(e *event.Event) { e.Status = event.StatusDraft }), Display{}, *at(10, 0), StateNotStarted, ""},
		"dates taken off":         {with(func(e *event.Event) { e.StartDate, e.EndDate = nil, nil }), Display{}, *at(10, 0), StateEnded, ""},
		"pinned, event long over": {with(func(e *event.Event) { e.EndDate = at(2, 30) }), pinned(hallB), *at(14, 30), StateEnded, ""},
		"pinned, event just over": {with(func(e *event.Event) { e.EndDate = at(2, 31) }), pinned(hallB), *at(14, 30), StateActive, "Salon B"},
	} {
		state, sess := tc.s.state(tc.d, tc.now)
		title := ""
		if sess != nil {
			title = sess.Title
		}
		if state != tc.state || title != tc.title {
			t.Errorf("%s: %s %q, want %s %q", name, state, title, tc.state, tc.title)
		}
	}
}

func TestURLFromEnv(t *testing.T) {
	t.Parallel()
	for raw, ok := range map[string]bool{
		"": true, "https://yildizskylab.com/ekran/{key}": true,
		"http://yildizskylab.com/ekran/{key}": false, "https://yildizskylab.com/ekran": false,
		"https://yildizskylab.com/{key}/{key}": false, "https://yildizskylab.com/ekran?k={key}": false, "{key}": false,
	} {
		got, err := URLFromEnv(func(string) string { return raw })
		if (err == nil) != ok || (ok && got != raw) {
			t.Errorf("%q: %q %v", raw, got, err)
		}
	}
}
