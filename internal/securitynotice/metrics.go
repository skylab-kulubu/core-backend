package securitynotice

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// result is what became of a notice.
type result string

const (
	queued  result = "queued"
	sent    result = "sent"
	skipped result = "skipped"
	// failed is one try SkyNotify did not take, or that could not be made.
	failed result = "failed"
)

// reason is why a change was not told.
type reason string

const (
	// otherCredential: a credential there is no text for (recovery codes).
	otherCredential reason = "other_credential"
	// tooOld: older than maxAge, or found after a break that long.
	tooOld reason = "too_old"
	// signUp: within signUpWindow of the account's opening.
	signUp reason = "sign_up"
	// disabled: the Primary e-mail of a disabled account, not changed
	// through core. The address it was is told all the same.
	disabled reason = "disabled"
	// noAccount: Keycloak has no such person, a service account, or an
	// account being erased.
	noAccount reason = "no_account"
	// massChange: more than maxTold people at once. Their old addresses are
	// told, up to maxOldTold.
	massChange reason = "mass_change"
	// previousUnknown and previousShared: the person is told, the address
	// their Primary e-mail was is not.
	previousUnknown reason = "previous_address_unknown"
	previousShared  reason = "previous_address_shared"
	// notQueued: an administrator's change the database did not take the
	// notice of. The change stays.
	notQueued reason = "not_queued"
)

var (
	mailTypes = []string{mail.SecurityAlertType, mail.PrimaryEmailChangedType}
	results   = []result{queued, sent, skipped, failed}
	reasons   = []reason{otherCredential, tooOld, signUp, disabled, noAccount, massChange, previousUnknown, previousShared, notQueued}
)

type counters struct {
	mu      sync.Mutex
	notices map[string]map[result]int64
	untold  map[reason]int64
	// lastComparison is when the last whole comparison of the addresses
	// ended, by the database's clock; zero until this process has asked.
	lastComparison     time.Time
	comparisonFailures int64
}

func (c *counters) count(mailType string, r result) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.notices == nil {
		c.notices = map[string]map[result]int64{}
	}
	if c.notices[mailType] == nil {
		c.notices[mailType] = map[result]int64{}
	}
	c.notices[mailType][r]++
}

func (c *counters) notTold(r reason) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.untold == nil {
		c.untold = map[reason]int64{}
	}
	c.untold[r]++
}

func (c *counters) comparisonEnded(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastComparison = at
}

func (c *counters) comparisonFailed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.comparisonFailures++
}

// Prometheus is the counters in Prometheus' text format, every series from
// the start. No label names a person or an address. Empty for a nil Notices.
func (n *Notices) Prometheus() string {
	if n == nil {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var out strings.Builder
	enabled := 0
	if n.on {
		enabled = 1
	}
	fmt.Fprintf(&out, "# TYPE skylab_security_notices_enabled gauge\nskylab_security_notices_enabled %d\n", enabled)
	out.WriteString("# TYPE skylab_security_notices_total counter\n")
	for _, t := range mailTypes {
		for _, r := range results {
			fmt.Fprintf(&out, "skylab_security_notices_total{type=%q,result=%q} %d\n", t, r, n.notices[t][r])
		}
	}
	out.WriteString("# TYPE skylab_security_notices_not_told_total counter\n")
	for _, r := range reasons {
		fmt.Fprintf(&out, "skylab_security_notices_not_told_total{reason=%q} %d\n", r, n.untold[r])
	}
	last := int64(0)
	if !n.lastComparison.IsZero() {
		last = n.lastComparison.Unix()
	}
	fmt.Fprintf(&out, "# TYPE skylab_security_notices_last_comparison_timestamp_seconds gauge\nskylab_security_notices_last_comparison_timestamp_seconds %d\n", last)
	fmt.Fprintf(&out, "# TYPE skylab_security_notices_comparison_failures_total counter\nskylab_security_notices_comparison_failures_total %d\n", n.comparisonFailures)
	return out.String()
}
