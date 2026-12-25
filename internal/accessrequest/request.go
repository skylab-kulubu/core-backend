// Package accessrequest keeps the access requests (docs/access-requests.md):
// a signed-in person asks to join a Team, and someone who may change that
// Team's membership approves or denies it. An approval adds the person as
// that someone would, through the same audited write.
//
// The justification is free text: only those who can decide read it, it is
// kept only while the request waits, and it is never logged.
package accessrequest

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	_ "time/tzdata" // A request ends at the end of an Istanbul day whatever the image carries.
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ModeEnv switches the requests: off (or unset, the default) or on. Off, the
// routes answer 404; waiting requests still end on their day.
const ModeEnv = "ACCESS_REQUESTS"

// The limits (docs/access-requests.md, "Limits").
const (
	// WaitDays is how long a request waits; it ends with the Istanbul day
	// that falls on.
	WaitDays = 14
	// OpenPerPerson is how many of a person's requests may wait at once.
	OpenPerPerson = 3
	// PerDay is how many a person may make in 24 hours.
	PerDay = 5
	// DeniedCooldown is how long a denied Team takes no new request of the
	// same person.
	DeniedCooldown = 30 * 24 * time.Hour
	// MaxJustification is in characters.
	MaxJustification = 500
	// RecentPeriod is how long a person's own list shows a finished request.
	RecentPeriod = 90 * 24 * time.Hour
)

// Status is a request's state.
type Status string

const (
	StatusPending   Status = "pending"
	StatusApproved  Status = "approved"
	StatusDenied    Status = "denied"
	StatusExpired   Status = "expired"
	StatusCancelled Status = "cancelled"
	// StatusVoid: the Team is gone or protected now.
	StatusVoid Status = "void"
)

// The refusals' problem codes (docs/problem-codes.md, "Access requests").
const (
	CodeTarget        = "access_request_target"
	CodeJustification = "access_request_justification"
	CodeMember        = "access_request_member"
	CodeOpen          = "access_request_open"
	CodeLimit         = "access_request_limit"
	CodeCooldown      = "access_request_cooldown"
	CodeRate          = "access_request_rate"
	CodeOwn           = "access_request_own"
	CodeClosed        = "access_request_closed"
	CodeVoid          = "access_request_void"
)

var (
	// ErrNotFound: no request of that id that the caller may know of.
	ErrNotFound = errors.New("accessrequest: not found")
	// ErrUnavailable: something the answer rests on could not be read or
	// locked now.
	ErrUnavailable = errors.New("accessrequest: unavailable")
)

// RefusalError is a refused request: the answer's status and code.
type RefusalError struct {
	Status int
	Code   string
}

func (e *RefusalError) Error() string { return "accessrequest: " + e.Code }

func refusal(status int, code string) *RefusalError { return &RefusalError{Status: status, Code: code} }

var (
	errTarget        = refusal(http.StatusBadRequest, CodeTarget)
	errJustification = refusal(http.StatusBadRequest, CodeJustification)
	errMember        = refusal(http.StatusConflict, CodeMember)
	errOpen          = refusal(http.StatusConflict, CodeOpen)
	errLimit         = refusal(http.StatusTooManyRequests, CodeLimit)
	errCooldown      = refusal(http.StatusTooManyRequests, CodeCooldown)
	errRate          = refusal(http.StatusTooManyRequests, CodeRate)
	errOwn           = refusal(http.StatusForbidden, CodeOwn)
	errClosed        = refusal(http.StatusConflict, CodeClosed)
	errVoid          = refusal(http.StatusGone, CodeVoid)
)

// Request is one row.
type Request struct {
	ID          uuid.UUID
	RequesterID uuid.UUID
	GroupID     uuid.UUID
	GroupPath   string
	// Justification is empty once the request is finished.
	Justification string
	Status        Status
	CreatedAt     time.Time
	ExpiresAt     time.Time
	FinishedAt    *time.Time
}

// StatusAt is the request's state at now: one past its last day is expired,
// whether or not the job has written it yet.
func (r Request) StatusAt(now time.Time) Status {
	if r.Status == StatusPending && now.After(r.ExpiresAt) {
		return StatusExpired
	}
	return r.Status
}

// EnabledFromEnv reads ACCESS_REQUESTS.
func EnabledFromEnv(getenv func(string) string) (bool, error) {
	switch strings.TrimSpace(getenv(ModeEnv)) {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	}
	return false, fmt.Errorf("%s must be on or off", ModeEnv)
}

// justification is text trimmed, or errJustification when it is too long or
// no plain text.
func justification(text string) (string, error) {
	text = strings.TrimSpace(text)
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > MaxJustification ||
		strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }) {
		return "", errJustification
	}
	return text, nil
}

var istanbul = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		return time.FixedZone("Europe/Istanbul", 3*60*60)
	}
	return loc
}()

// lastMoment is the end, 23:59:59 in Istanbul, of the last day of a request
// made at.
func lastMoment(at time.Time) time.Time {
	y, m, d := at.In(istanbul).Date()
	return time.Date(y, m, d+WaitDays, 23, 59, 59, 0, istanbul)
}
