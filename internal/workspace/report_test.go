package workspace

import (
	"fmt"
	"testing"
	"time"
)

// A week is Istanbul's, Monday to Sunday: a meeting on Sunday at 23:30 is
// the ending week's, one an hour later the next one's.
func TestWeekOfAtMidnight(t *testing.T) {
	t.Parallel()
	var weeks []ReportWeek
	for _, at := range []string{"2026-11-15T23:30:00+03:00", "2026-11-16T00:30:00+03:00"} {
		starts, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		weekOf(&weeks, starts.UTC()).Meetings++
	}
	var got []string
	for _, w := range weeks {
		got = append(got, fmt.Sprintf("%s %d", w.Week, w.Meetings))
	}
	if want := []string{"2026-11-09 1", "2026-11-16 1"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%v, want %v", got, want)
	}
}
