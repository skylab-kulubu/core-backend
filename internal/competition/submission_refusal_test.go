package competition

import (
	"testing"
	"time"
)

// The window takes the moment it opens and not the one it closes: a
// submission at the close itself is after it.
func TestSubmissionWindowEdges(t *testing.T) {
	t.Parallel()
	opens := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	closes := opens.Add(time.Hour)
	settings := &SubmissionSettings{OpensAt: &opens, ClosesAt: closes}
	for name, tc := range map[string]struct {
		at   time.Time
		want SubmitRefusal
	}{
		"just before it opens":  {opens.Add(-time.Microsecond), RefusedNotOpen},
		"as it opens":           {opens, ""},
		"just before it closes": {closes.Add(-time.Microsecond), ""},
		"as it closes":          {closes, RefusedClosed},
	} {
		if got := settings.refusal(SubmittedByEntrant, StatusRunning, nil, tc.at); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
