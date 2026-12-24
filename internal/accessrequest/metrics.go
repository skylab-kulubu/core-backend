package accessrequest

import (
	"fmt"
	"strings"
	"sync"

	"github.com/skylab-kulubu/core-backend/internal/teammail"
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

// The results of skylab_access_request_mails_total.
const (
	mailSent            = "sent"
	mailFailed          = "failed"
	mailRejected        = "rejected"
	mailExpired         = "expired"
	mailSkippedClosed   = "skipped_closed"
	mailSkippedInactive = "skipped_" + string(teammail.SkipInactive)
	mailSkippedNoEmail  = "skipped_" + string(teammail.SkipNoEmail)
	// mailMoved: the recipient may not decide any more, and the approvers are
	// found again.
	mailMoved = "moved"
	// mailExpanded is no mail: the approvers were found, and a row for each
	// queued.
	mailExpanded = ""
)

var mailResults = []string{mailSent, mailFailed, mailRejected, mailExpired, mailSkippedClosed, mailSkippedInactive, mailSkippedNoEmail, mailMoved}

// The groups of skylab_access_request_approvers_total: whom a request's mail
// went to.
const (
	approversLeaders = "leaders"
	approversAbove   = "leaders_above"
	approversBoard   = "board"
	// approversUnread: the Leaders could not be read, so the board has it.
	approversUnread = "board_leaders_unread"
	approversNone   = "none"
)

var approverResults = []string{approversLeaders, approversAbove, approversBoard, approversUnread, approversNone}

// counts are this process's counters.
type counts struct {
	mu        *sync.Mutex
	requests  map[string]int
	mails     map[string]int
	approvers map[string]int
}

func newCounts() counts {
	return counts{mu: &sync.Mutex{}, requests: map[string]int{}, mails: map[string]int{}, approvers: map[string]int{}}
}

func (c counts) add(result string, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests[result] += n
}

func (c counts) mail(result string, n int) {
	if result == mailExpanded || n == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mails[result] += n
}

func (c counts) approver(result string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.approvers[result]++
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
	out.WriteString("# TYPE skylab_access_request_mails_total counter\n")
	for _, r := range mailResults {
		fmt.Fprintf(&out, "skylab_access_request_mails_total{result=%q} %d\n", r, s.counts.mails[r])
	}
	out.WriteString("# TYPE skylab_access_request_approvers_total counter\n")
	for _, r := range approverResults {
		fmt.Fprintf(&out, "skylab_access_request_approvers_total{to=%q} %d\n", r, s.counts.approvers[r])
	}
	return out.String()
}
