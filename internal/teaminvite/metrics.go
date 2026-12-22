package teaminvite

import (
	"fmt"
	"strings"
	"sync"
)

// The results of skylab_invitations_total. A full Team counts as
// rate_limited; the log line has its code.
const (
	resultCreated   = "created"
	resultDuplicate = "duplicate"
	resultRate      = "rate_limited"
	resultTarget    = "target_refused"
	resultDenied    = "denied"
)

// The results of skylab_invitation_mails_total.
const (
	mailSent            = "sent"
	mailFailed          = "failed"
	mailRejected        = "rejected"
	mailExpired         = "expired"
	mailSkippedClosed   = "skipped_closed"
	mailSkippedTeamGone = "skipped_team_gone"
)

// The results of skylab_invitation_decisions_total: how the answers of the
// invited came out. A link's key core does not know counts as not_found.
const (
	decisionAccepted = "accepted"
	decisionDeclined = "declined"
	decisionVoid     = "void"
	decisionExpired  = "expired"
	decisionNotFound = "not_found"
)

var (
	invitationResults = []string{resultCreated, resultDuplicate, resultRate, resultTarget, resultDenied}
	mailResults       = []string{mailSent, mailFailed, mailRejected, mailExpired, mailSkippedClosed, mailSkippedTeamGone}
	decisionResults   = []string{decisionAccepted, decisionDeclined, decisionVoid, decisionExpired, decisionNotFound}
)

// counts are this process's counters.
type counts struct {
	mu          *sync.Mutex
	invitations map[string]int64
	mails       map[string]int64
	decisions   map[string]int64
}

func newCounts() counts {
	return counts{mu: &sync.Mutex{}, invitations: map[string]int64{}, mails: map[string]int64{}, decisions: map[string]int64{}}
}

func (c counts) invitation(result string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invitations[result]++
}

func (c counts) decision(result string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.decisions[result]++
}

func (c counts) mail(result string, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mails[result] += int64(n)
}

// Prometheus is /v1/metrics' part of the invitations: counts by result, no
// person, address or Group.
func (s *Service) Prometheus() string {
	if !s.Enabled() {
		return ""
	}
	s.counts.mu.Lock()
	defer s.counts.mu.Unlock()
	var out strings.Builder
	out.WriteString("# TYPE skylab_invitations_total counter\n")
	for _, r := range invitationResults {
		fmt.Fprintf(&out, "skylab_invitations_total{result=%q} %d\n", r, s.counts.invitations[r])
	}
	out.WriteString("# TYPE skylab_invitation_mails_total counter\n")
	for _, r := range mailResults {
		fmt.Fprintf(&out, "skylab_invitation_mails_total{result=%q} %d\n", r, s.counts.mails[r])
	}
	out.WriteString("# TYPE skylab_invitation_decisions_total counter\n")
	for _, r := range decisionResults {
		fmt.Fprintf(&out, "skylab_invitation_decisions_total{result=%q} %d\n", r, s.counts.decisions[r])
	}
	return out.String()
}
