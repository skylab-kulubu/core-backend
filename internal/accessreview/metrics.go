package accessreview

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// gauges are what the last look found.
type gauges struct {
	status    Status
	undecided int
	// missing are the clients of the apps left out of the review.
	missing []string
	// late is how long a review has been waiting to open past its first
	// moment, or to end past its last.
	late time.Duration
}

// Refresh reads the gauges from the store: every replica reports the same,
// and a restart loses nothing. A read that fails keeps the last ones.
func (s *Service) Refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var g gauges
	review, err := s.config.Store.Running(ctx)
	switch {
	case errors.Is(err, ErrNotFound):
		err = nil
	case err == nil:
		now := s.now()
		g.status, g.missing = review.StatusAt(now), review.MissingApps
		since := review.ClosesAt
		if g.status == StatusOpening {
			since = review.OpensAt
		}
		if g.status != StatusOpen {
			g.late = max(now.Sub(since), 0)
		}
		var counts []targetProgress
		counts, err = s.config.Store.Progress(ctx, review.ID, uuid.Nil, nil)
		for _, c := range counts {
			g.undecided += c.Undecided
		}
	}
	if err != nil {
		s.logf("access reviews: gauges: %s", errorCode(err))
		return
	}
	s.count(func() { s.gauges = g })
}

// Prometheus is /v1/metrics' part of the reviews: counts, and the apps left
// out by client id; no person and no Group.
func (s *Service) Prometheus() string {
	var out strings.Builder
	set := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	out.WriteString("# TYPE skylab_access_reviews_mode gauge\n")
	for _, m := range []Mode{ModeOff, ModeDryRun, ModeApply} {
		fmt.Fprintf(&out, "skylab_access_reviews_mode{mode=%q} %d\n", m, set(m == s.Mode()))
	}
	if !s.On() {
		return out.String()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out.WriteString("# TYPE skylab_access_review_status gauge\n")
	for _, status := range []Status{StatusOpening, StatusOpen, StatusClosing} {
		fmt.Fprintf(&out, "skylab_access_review_status{status=%q} %d\n", status, set(status == s.gauges.status))
	}
	fmt.Fprintf(&out, "# TYPE skylab_access_review_undecided_items gauge\nskylab_access_review_undecided_items %d\n", s.gauges.undecided)
	out.WriteString("# TYPE skylab_access_review_missing_app gauge\n")
	for _, app := range s.config.Apps {
		fmt.Fprintf(&out, "skylab_access_review_missing_app{app=%q} %d\n", app.Client, set(slices.Contains(s.gauges.missing, app.Client)))
	}
	fmt.Fprintf(&out, "# TYPE skylab_access_review_late_seconds gauge\nskylab_access_review_late_seconds %d\n", int64(s.gauges.late/time.Second))
	fmt.Fprintf(&out, "# TYPE skylab_access_review_run_failures_total counter\nskylab_access_review_run_failures_total %d\n", s.failures)
	out.WriteString("# TYPE skylab_access_review_apply_total counter\n")
	for _, outcome := range Outcomes {
		fmt.Fprintf(&out, "skylab_access_review_apply_total{outcome=%q} %d\n", outcome, s.outcomes[outcome])
	}
	out.WriteString("# TYPE skylab_access_review_mails_total counter\n")
	for _, notice := range Notices {
		for _, result := range mailResults {
			fmt.Fprintf(&out, "skylab_access_review_mails_total{notice=%q,result=%q} %d\n", notice, result, s.mails[mailResult{notice, result}])
		}
	}
	return out.String()
}
