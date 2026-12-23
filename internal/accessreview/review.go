// Package accessreview runs the access reviews (docs/access-reviews.md):
// once a season, before it ends, whoever may change a Team's membership says
// of each of its members whether the membership stays. The members of the
// permission packages, the app roles given to one person and ADMIN are
// reviewed with them.
//
// A review's items are what Keycloak held when it opened, written only when
// all of it could be read. An answer is keep or remove, the last one counts,
// and an item without one changes nothing. The remove answers are carried out
// when the review closes, one by one, in the name and with the rights of
// whoever gave them (apply.go); the reviewers are told by mail when answers
// are due (notice.go).
package accessreview

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	_ "time/tzdata" // A review closes at the end of an Istanbul day whatever the image carries.

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// Mode is ACCESS_REVIEWS_MODE.
type Mode string

const (
	// ModeOff (or unset, the default): no review opens, nothing is read or
	// written, and the routes are not served.
	ModeOff Mode = "off"
	// ModeDryRun: reviews open and take answers; nobody is taken out and no
	// mail goes, whatever mode the review was started in.
	ModeDryRun Mode = "dry-run"
	// ModeApply: a review started in this mode mails its reviewers and has
	// its remove answers carried out.
	ModeApply Mode = "apply"
)

// ModeEnv names the mode.
const ModeEnv = "ACCESS_REVIEWS_MODE"

// ModeFromEnv reads ModeEnv; any other value is an error that names the
// variable.
func ModeFromEnv(getenv func(string) string) (Mode, error) {
	switch raw := strings.TrimSpace(getenv(ModeEnv)); raw {
	case "", string(ModeOff):
		return ModeOff, nil
	case string(ModeDryRun), string(ModeApply):
		return Mode(raw), nil
	default:
		return "", fmt.Errorf("%s must be off, dry-run or apply, not %q", ModeEnv, raw)
	}
}

const (
	// YearlyDays is how many days before the season's last day its review
	// opens, at the start of that Istanbul day.
	YearlyDays = 30
	// MinDays and MaxDays bound a review, its first and last day counted.
	// A yearly one is not opened with fewer than MinDays left.
	MinDays = 3
	MaxDays = 60
	// MaxAhead is how many days from today a manual one may begin at the
	// latest: until it closes no other starts.
	MaxAhead = 30
	// MaxDecisions is how many answers one request may carry.
	MaxDecisions = 200
	// DefaultPage and MaxPage are how many items a page has.
	DefaultPage = 100
	MaxPage     = 200
)

// Kind is who started a review.
type Kind string

const (
	// KindYearly: core, before the active season's end.
	KindYearly Kind = "yearly"
	// KindManual: a person.
	KindManual Kind = "manual"
)

// Status is a review's state.
type Status string

const (
	// StatusOpening: its first day has not come, or Keycloak could not be
	// read whole yet. It has no items.
	StatusOpening Status = "opening"
	StatusOpen    Status = "open"
	// StatusClosing: it takes no more answers; the ones given are carried
	// out.
	StatusClosing Status = "closing"
	StatusClosed  Status = "closed"
)

// Scope is what kind of access an item is.
type Scope string

const (
	// ScopeTeamMember: directly in a Team or Sub-team, not in its Leader
	// group.
	ScopeTeamMember Scope = "team_member"
	// ScopeRoleGroup: directly in a permission package (/ROLLER/…).
	ScopeRoleGroup Scope = "role_group"
	// ScopeAppAssignment: an app role given to the person themselves.
	ScopeAppAssignment Scope = "app_assignment"
	// ScopeAdmin: in ADMIN.
	ScopeAdmin Scope = "admin"
)

// Scopes are every scope, in the order items are listed: a yearly review's.
func Scopes() []Scope {
	return []Scope{ScopeTeamMember, ScopeRoleGroup, ScopeAppAssignment, ScopeAdmin}
}

// Valid reports whether s is one of Scopes.
func (s Scope) Valid() bool {
	switch s {
	case ScopeTeamMember, ScopeRoleGroup, ScopeAppAssignment, ScopeAdmin:
		return true
	}
	return false
}

// Decision is a reviewer's answer.
type Decision string

const (
	Keep   Decision = "keep"
	Remove Decision = "remove"
)

// Outcome is what became of a remove answer when it was carried out.
type Outcome string

const (
	OutcomeRemoved Outcome = "removed"
	// OutcomeGone: the membership or the assignment had ended already.
	OutcomeGone Outcome = "gone"
	// OutcomeLostRight: whoever gave the answer may not give it now, or has
	// no active account.
	OutcomeLostRight Outcome = "skipped_reviewer_lost_right"
	// OutcomeNowManagement: since the review opened the person was given a
	// management membership.
	OutcomeNowManagement Outcome = "skipped_now_management"
	// OutcomeAddedAgain: someone added the person again after the answer.
	OutcomeAddedAgain Outcome = "skipped_added_again"
	// OutcomeLastAdmin: ADMIN would have nobody left.
	OutcomeLastAdmin Outcome = "skipped_last_admin"
	// OutcomeFailed: Keycloak failed, or refused. Tried once more a day
	// later. It is written before each try, so one that core did not see
	// the end of is a failed one.
	OutcomeFailed Outcome = "failed"
)

// Outcomes are every outcome.
var Outcomes = []Outcome{OutcomeRemoved, OutcomeGone, OutcomeLostRight, OutcomeNowManagement, OutcomeAddedAgain, OutcomeLastAdmin, OutcomeFailed}

// State is an item as a list filters it.
type State string

const (
	// StateUndecided: still there, no answer.
	StateUndecided State = "undecided"
	// StateDecided: still there, answered.
	StateDecided State = "decided"
	// StateGone: the membership or the assignment ended meanwhile.
	StateGone State = "gone"
)

// Valid reports whether s is a filter's state.
func (s State) Valid() bool { return s == StateUndecided || s == StateDecided || s == StateGone }

// The refusals' problem codes (docs/problem-codes.md, "Access reviews").
const (
	CodeSelfReview = "self_review"
	CodeForbidden  = "forbidden"
	CodeClosed     = "review_closed"
	CodeNotOpen    = "review_not_open"
	CodeRunning    = "review_running"
	CodePeriod     = "review_period"
	CodeTrial      = "review_trial"
	CodeBusy       = "review_busy"
)

var (
	// ErrNotFound: no such review.
	ErrNotFound = errors.New("accessreview: not found")
	// ErrInvalid: a request core cannot read as one.
	ErrInvalid = errors.New("accessreview: invalid")
	// ErrDirectory: Keycloak could not be read; nothing was written.
	ErrDirectory = errors.New("accessreview: the directory could not be read")
)

// RefusedItem is an item a caller may not answer, and why.
type RefusedItem struct {
	ItemID uuid.UUID `json:"itemId"`
	Code   string    `json:"code"`
} //	@name	AccessReviewRefusedItem

// RefusalError is a refused request: the answer's status and code. Items are
// the ones a refused decision request may not answer.
type RefusalError struct {
	Status int
	Code   string
	Items  []RefusedItem
}

func (e *RefusalError) Error() string { return "accessreview: " + e.Code }

var (
	errClosed  = &RefusalError{Status: http.StatusConflict, Code: CodeClosed}
	errNotOpen = &RefusalError{Status: http.StatusConflict, Code: CodeNotOpen}
	errRunning = &RefusalError{Status: http.StatusConflict, Code: CodeRunning}
	errPeriod  = &RefusalError{Status: http.StatusBadRequest, Code: CodePeriod}
	errTrial   = &RefusalError{Status: http.StatusConflict, Code: CodeTrial}
	errBusy    = &RefusalError{Status: http.StatusConflict, Code: CodeBusy}
)

// Review is one row of access_reviews.
type Review struct {
	ID       uuid.UUID
	Kind     Kind
	SeasonID *uuid.UUID
	Scopes   []Scope
	// DryRun is fixed when the review is started: its answers take nobody
	// out, whatever the mode is when it closes.
	DryRun bool
	// OpensAt is when the items may be written; ClosesAt the last moment an
	// answer is taken.
	OpensAt   time.Time
	ClosesAt  time.Time
	Status    Status
	CreatedBy *uuid.UUID
	CreatedAt time.Time
	// OpenedAt is when the items were written; nil on a closed review that
	// never opened.
	OpenedAt *time.Time
	// MissingApps are the clients of the catalogue's apps Keycloak had none
	// of when the review opened, or has no more.
	MissingApps []string
	// CheckedAt is when the items were last compared with Keycloak.
	CheckedAt *time.Time
	ClosedAt  *time.Time
	Summary   *Summary
	// LastNotice is the mail its reviewers were told by last; empty while
	// they were not.
	LastNotice Notice
}

// StatusAt is the review's state at now: one past its last moment takes no
// answer, whether or not the job has written it yet.
func (r Review) StatusAt(now time.Time) Status {
	if r.Status == StatusOpen && now.After(r.ClosesAt) {
		return StatusClosing
	}
	return r.Status
}

// takesAnswers is nil while the review takes answers at now.
func (r Review) takesAnswers(now time.Time) error {
	switch r.StatusAt(now) {
	case StatusOpen:
		return nil
	case StatusOpening:
		return errNotOpen
	}
	return errClosed
}

// Target is what a set of items is about: a Group, or an app's roles given
// to people themselves.
type Target struct {
	Scope     Scope      `json:"scope"`
	GroupID   *uuid.UUID `json:"groupId,omitempty" format:"uuid"`
	GroupPath string     `json:"groupPath,omitempty"`
	ClientID  string     `json:"clientId,omitempty"`
} //	@name	AccessReviewTarget

// Counts are how a set of items stands; each item is in exactly one of them.
type Counts struct {
	Keep int `json:"keep"`
	// Remove are the remove answers not carried out: not yet, or never in a
	// trial.
	Remove    int `json:"remove"`
	Undecided int `json:"undecided"`
	// Gone are the memberships and assignments that ended by themselves,
	// Removed those the review ended.
	Gone    int `json:"gone"`
	Removed int `json:"removed"`
	// Skipped are the remove answers core did not carry out on purpose,
	// Failed those Keycloak failed or refused.
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
} //	@name	AccessReviewCounts

func (c *Counts) add(o Counts) {
	c.Keep += o.Keep
	c.Remove += o.Remove
	c.Undecided += o.Undecided
	c.Gone += o.Gone
	c.Removed += o.Removed
	c.Skipped += o.Skipped
	c.Failed += o.Failed
}

// notApplied is how many remove answers a closed review leaves undone.
func (c Counts) notApplied() int { return c.Remove + c.Skipped + c.Failed }

// TargetCounts are a target's counts.
type TargetCounts struct {
	Target
	Counts
} //	@name	AccessReviewTargetCounts

// SummaryTarget is a target in a closed review's summary.
type SummaryTarget struct {
	TargetCounts
	// UndecidedTwice: it had unanswered items in the review before too.
	UndecidedTwice bool `json:"undecidedTwice"`
} //	@name	AccessReviewSummaryTarget

// Summary is what stays of a review once its items are deleted: counts,
// nobody named.
type Summary struct {
	Targets []SummaryTarget `json:"targets"`
} //	@name	AccessReviewSummary

// Item is one row of access_review_items.
type Item struct {
	ID uuid.UUID
	Target
	// Role is an app assignment's role.
	Role      string
	UserID    uuid.UUID
	Decision  Decision
	DecidedBy *uuid.UUID
	DecidedAt *time.Time
	GoneAt    *time.Time
	// Outcome is empty while the answer was not carried out; Attempts
	// counts the job's tries, AppliedAt is the last one, an early apply's
	// included.
	Outcome   Outcome
	Attempts  int
	AppliedAt *time.Time
}

// Rules say which Groups' members are reviewed.
type Rules struct {
	// PrivilegedRoots are AUTHZ_PRIVILEGED_ROOTS.
	PrivilegedRoots []string
	// LeaderSubgroups are the Leader groups' names.
	LeaderSubgroups []string
}

// ScopeOf is the scope of a direct member of the Group at path. The
// management memberships (YK, DK and the Groups under them, a Team's Leader
// groups) have none: they end with the season and are handed over on their
// own page. Nor have the club root, an area and anything outside.
func (r Rules) ScopeOf(path string) (Scope, bool) {
	if root := authz.PrivilegedRoot(r.PrivilegedRoots, path); root != "" {
		return ScopeAdmin, authz.RootLabel(root) == adminLabel
	}
	if strings.HasPrefix(path, authz.RolesRoot+"/") {
		return ScopeRoleGroup, true
	}
	_, role, ok := authz.TeamOf(path, r.PrivilegedRoots, r.LeaderSubgroups)
	return ScopeTeamMember, ok && role == ""
}

const adminLabel = "ADMIN"

// boardLabel is YK's: whoever reviews what no Leader does.
const boardLabel = "YK"

// management reports whether the Group at path makes its members managers:
// YK, DK or a Group under them, or a Team's Leader group.
func (r Rules) management(path string) bool {
	if root := authz.PrivilegedRoot(r.PrivilegedRoots, path); root != "" {
		return authz.RootLabel(root) != adminLabel
	}
	_, role, ok := authz.TeamOf(path, r.PrivilegedRoots, r.LeaderSubgroups)
	return ok && role != ""
}

// teamsAbove are the Team at path and the Teams above it, nearest first.
func (r Rules) teamsAbove(path string) []string {
	var out []string
	for {
		if _, role, ok := authz.TeamOf(path, r.PrivilegedRoots, r.LeaderSubgroups); !ok || role != "" {
			return out
		}
		out = append(out, path)
		path = path[:strings.LastIndex(path, "/")]
	}
}

// roots are the Privileged roots named label.
func (r Rules) roots(label string) []string {
	var out []string
	for _, root := range r.PrivilegedRoots {
		if authz.RootLabel(root) == label {
			out = append(out, root)
		}
	}
	return out
}

// admin reports whether p is in ADMIN, as their token says.
func (r Rules) admin(p authz.Principal) bool {
	for _, group := range p.Groups {
		if root := authz.PrivilegedRoot(r.PrivilegedRoots, group); root != "" && authz.RootLabel(root) == adminLabel {
			return true
		}
	}
	return false
}

var istanbul = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		return time.FixedZone("Europe/Istanbul", 3*60*60)
	}
	return loc
}()

// startOfDay and endOfDay are the first moment and the last second of the
// Istanbul day at falls on.
func startOfDay(at time.Time) time.Time {
	y, m, d := at.In(istanbul).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, istanbul).UTC()
}

func endOfDay(at time.Time) time.Time {
	y, m, d := at.In(istanbul).Date()
	return time.Date(y, m, d, 23, 59, 59, 0, istanbul).UTC()
}

// days is how many Istanbul days from's to to's are, both counted; 0 or
// less when to is the earlier day.
func days(from, to time.Time) int {
	date := func(at time.Time) time.Time {
		y, m, d := at.In(istanbul).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	return int(date(to).Sub(date(from))/(24*time.Hour)) + 1
}

// ParseDay reads a day, "2027-05-31", as its first moment in Istanbul.
func ParseDay(raw string) (time.Time, error) {
	day, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(raw), istanbul)
	if err != nil {
		return time.Time{}, ErrInvalid
	}
	return day.UTC(), nil
}

// yearlyWindow is when the review that closes with a season ending on end
// opens and closes: 31 May to 30 June for a season that ends on 30 June.
func yearlyWindow(end time.Time) (opens, closes time.Time) {
	closes = endOfDay(end)
	return startOfDay(closes.In(istanbul).AddDate(0, 0, -YearlyDays)), closes
}
