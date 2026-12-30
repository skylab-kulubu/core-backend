package certificate

import (
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/event"
)

func istanbulTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value+":00+03:00")
	if err != nil {
		t.Fatal(err)
	}
	// As the process reads it from Postgres, in its own zone (UTC in the image).
	return at.UTC()
}

func TestEventDatesPrintIstanbulDays(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, start, end, want string }{
		{"one evening", "2026-05-15T18:00", "2026-05-15T20:00", "15.05.2026"},
		{"past midnight", "2026-05-15T20:00", "2026-05-16T01:00", "15.05.2026 – 16.05.2026"},
		{"starts just after midnight", "2026-05-15T00:30", "2026-05-15T20:00", "15.05.2026"},
		{"two days", "2026-05-15T10:00", "2026-05-16T17:00", "15.05.2026 – 16.05.2026"},
		{"the same instant", "2026-05-15T18:00", "2026-05-15T18:00", "15.05.2026"},
		{"only a start", "2026-05-15T01:00", "", "15.05.2026"},
		{"only an end", "", "2026-05-15T01:00", "15.05.2026"},
		{"no date", "", "", ""},
	} {
		var ev event.Event
		if tc.start != "" {
			at := istanbulTime(t, tc.start)
			ev.StartDate = &at
		}
		if tc.end != "" {
			at := istanbulTime(t, tc.end)
			ev.EndDate = &at
		}
		if got := eventDates(ev); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A certificate issued at 00:30 has that day, not the day before (UTC's).
func TestPrintedDateIsTheIstanbulDay(t *testing.T) {
	t.Parallel()
	if got := printedDate(istanbulTime(t, "2026-05-16T00:30")); got != "16.05.2026" {
		t.Fatalf("issue date %q, want 16.05.2026", got)
	}
}
