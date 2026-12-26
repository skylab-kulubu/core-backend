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
		if got := settings.refusal(SubmittedByOrganizer, StatusClosed, nil, tc.at); got != "" {
			t.Errorf("%s, an organizer: %q", name, got)
		}
	}
}

// The most versions there are is the Entrant's own people's limit: an
// organizer still sends one for them, but not after a disqualified one.
func TestSubmissionLimitIsTheEntrants(t *testing.T) {
	t.Parallel()
	now := time.Now()
	settings := &SubmissionSettings{ClosesAt: now.Add(time.Hour)}
	last := &StageSubmission{Version: MaxSubmissionVersions, Status: SubmissionPending}
	if got := settings.refusal(SubmittedByEntrant, StatusRunning, last, now); got != RefusedLimit {
		t.Errorf("an Entrant: %q", got)
	}
	if got := settings.refusal(SubmittedByOrganizer, StatusRunning, last, now); got != "" {
		t.Errorf("an organizer: %q", got)
	}
	last.Status = SubmissionDisqualified
	if got := settings.refusal(SubmittedByOrganizer, StatusRunning, last, now); got != RefusedDisqualified {
		t.Errorf("an organizer after a disqualified one: %q", got)
	}
}
