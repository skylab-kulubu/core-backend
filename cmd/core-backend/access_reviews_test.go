package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Unset is off: the job ends at once and never touches the database. A
// value that is no mode stops core.
func TestAccessReviewsAreOffByDefault(t *testing.T) {
	t.Parallel()
	deps := accessReviewsDeps{dir: identity.NewMemory(), seasons: season.NewMemoryStore(), users: user.NewMemoryStore(),
		az: authz.NewAuthorizer(authz.DefaultPolicy())}
	var logged strings.Builder
	logf := func(format string, args ...any) { fmt.Fprintf(&logged, format+"\n", args...) }
	worker := func(name string, stopped <-chan struct{}) {
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Errorf("%s runs while off", name)
		}
	}
	reviews, err := startAccessReviews(t.Context(), func(string) string { return "" }, deps, worker, logf)
	if err != nil || reviews.On() || !strings.Contains(logged.String(), "access reviews: off") {
		t.Fatalf("%v, on %v: %s", err, reviews.On(), logged.String())
	}
	for _, value := range []string{"on", "apply"} {
		if _, err := startAccessReviews(t.Context(), func(string) string { return value }, deps, worker, logf); err == nil || !strings.Contains(err.Error(), accessreview.ModeEnv) {
			t.Fatalf("%s: %v", value, err)
		}
	}
}
