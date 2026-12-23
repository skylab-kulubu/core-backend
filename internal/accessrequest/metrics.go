package accessrequest

import (
	"fmt"
	"strings"
	"sync"
)

// The results of skylab_access_requests_total: what became of requests, then
// why one was refused. The log line has a refusal's code.
const (
	resultCreated   = "created"
	resultApproved  = "approved"
	resultDenied    = "denied"
	resultExpired   = "expired"
	resultCancelled = "cancelled"
	resultVoid      = "void"

	resultTarget    = "target_refused"
	resultOpen      = "already_open"
	resultCooldown  = "cooldown"
	resultRate      = "rate_limited"
	resultForbidden = "forbidden"
)

var results = []string{resultCreated, resultApproved, resultDenied, resultExpired, resultCancelled, resultVoid,
	resultTarget, resultOpen, resultCooldown, resultRate, resultForbidden}

// refusalResults is how a refusal counts; a code that is not here is only
// logged.
var refusalResults = map[string]string{
	CodeTarget: resultTarget, CodeOpen: resultOpen, CodeCooldown: resultCooldown,
	CodeLimit: resultRate, CodeRate: resultRate, CodeOwn: resultForbidden,
}

// counts are this process's counters.
type counts struct {
	mu       *sync.Mutex
	requests map[string]int
}

func newCounts() counts { return counts{mu: &sync.Mutex{}, requests: map[string]int{}} }

func (c counts) add(result string, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests[result] += n
}

// Prometheus is /v1/metrics' part of the requests: counts by result, no
// person or Group.
func (s *Service) Prometheus() string {
	if !s.Enabled() {
		return ""
	}
	s.counts.mu.Lock()
	defer s.counts.mu.Unlock()
	var out strings.Builder
	out.WriteString("# TYPE skylab_access_requests_total counter\n")
	for _, r := range results {
		fmt.Fprintf(&out, "skylab_access_requests_total{result=%q} %d\n", r, s.counts.requests[r])
	}
	return out.String()
}
