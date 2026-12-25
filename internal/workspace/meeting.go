package workspace

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// Errors the routes answer (docs/team-workspace.md "Errors").
var (
	// ErrNotFound: no such record, or one the caller may not read; a Team
	// whose workspace is not open (TEAM_WORKSPACE).
	ErrNotFound = errors.New("workspace: not found")
	// ErrForbidden: the caller reads the record but may not do this.
	ErrForbidden = errors.New("workspace: forbidden")
	// ErrInvalid: the request breaks a field's rule.
	ErrInvalid = errors.New("workspace: invalid")
	// ErrUnavailable: Keycloak could not be read; nothing was decided.
	ErrUnavailable = errors.New("workspace: directory unavailable")
)

// ProblemError is a refusal with a problem code (RFC 9457 code member).
type ProblemError struct {
	Status int
	Code   string
	Detail string
	// Fields are extension members that say what to fix (field, max).
	Fields map[string]any
}

func (e *ProblemError) Error() string { return "workspace: " + e.Code }

// InvalidError is an ErrInvalid that names the field whose rule the request
// breaks, "" when it changes nothing.
type InvalidError struct{ Field string }

func (e *InvalidError) Error() string { return "workspace: invalid: " + e.Field }
func (e *InvalidError) Unwrap() error { return ErrInvalid }

func invalid(field string) error { return &InvalidError{Field: field} }

func problem(status int, code, detail string) error {
	return &ProblemError{Status: status, Code: code, Detail: detail}
}

// The codes of a body's field that breaks its rule; field names it.
const (
	CodeFieldRequired = "field_required"
	CodeFieldInvalid  = "field_invalid"
	CodeFieldTooLong  = "field_too_long"
)

func fieldRequired(field string) error {
	return &ProblemError{Status: http.StatusBadRequest, Code: CodeFieldRequired, Detail: field + " is required", Fields: map[string]any{"field": field}}
}

func fieldInvalid(field, detail string) error {
	return &ProblemError{Status: http.StatusBadRequest, Code: CodeFieldInvalid, Detail: detail, Fields: map[string]any{"field": field}}
}

// fieldTooLong: more than max characters.
func fieldTooLong(field string, max int) error {
	return &ProblemError{Status: http.StatusBadRequest, Code: CodeFieldTooLong, Detail: field + " is too long",
		Fields: map[string]any{"field": field, "max": max}}
}

// The problem codes of a meeting's state.
const (
	CodeMeetingNotScheduled = "meeting_not_scheduled"
	CodeMeetingNotCancelled = "meeting_not_cancelled"
	CodeMeetingNotEditable  = "meeting_not_editable"
	CodeScopeInvalid        = "scope_invalid"
	// CodeAttendanceNotYet: the attendance opens 15 minutes before the
	// start at the earliest.
	CodeAttendanceNotYet = "attendance_not_yet"
	// CodeMeetingNotOpen: the attendance is not open (to close it, or to
	// read its code).
	CodeMeetingNotOpen = "meeting_not_open"
	// CodeAttendanceNotRecorded: a manager marks someone neither in the
	// scope (while open) nor recorded (once closed); or a mark or a
	// check-in for a person whose account is being erased or is erased.
	CodeAttendanceNotRecorded = "not_expected"
	// The check-in's refusals (POST /v1/workspaces/check-in).
	CodeCodeInvalid   = "code_invalid"
	CodeCodeExpired   = "code_expired"
	CodeMeetingClosed = "meeting_closed"
	CodeNotInScope    = "not_in_scope"
	CodeAmbiguous     = "ambiguous"
	CodeRateLimited   = "rate_limited"
)

// Status is a meeting's state.
type Status string

const (
	StatusScheduled Status = "scheduled"
	StatusOpen      Status = "open"
	StatusClosed    Status = "closed"
	StatusCancelled Status = "cancelled"
)

// Istanbul is where a series' day and time are read (ADR 0096).
var Istanbul = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		// Turkey has kept UTC+3 all year since 2016.
		return time.FixedZone("Europe/Istanbul", 3*60*60)
	}
	return loc
}()

// Limits of the fields.
const (
	MaxTitle         = 120
	MaxLocation      = 200
	MaxOnlineURL     = 500
	MaxAgenda        = 10000
	MinDuration      = 5
	MaxDuration      = 720
	MaxScopeGroups   = 20
	DefaultLateAfter = identity.DefaultMeetingLateMinutes
	MaxLateAfter     = identity.MaxMeetingLateMinutes
	// MaxSeriesDays bounds a series' end from its start.
	MaxSeriesDays = 400
	// Horizon is how far ahead a series' meetings are made (spec "Seri":
	// eight weeks).
	Horizon = 8 * 7 * 24 * time.Hour
)

// Series is a Team's weekly meeting series.
type Series struct {
	ID              uuid.UUID  `json:"id"`
	TeamGroupID     uuid.UUID  `json:"teamId"`
	Title           string     `json:"title"`
	Weekday         int        `json:"weekday"`
	StartTime       string     `json:"startTime"`
	DurationMinutes int        `json:"durationMinutes"`
	Location        string     `json:"location"`
	OnlineURL       string     `json:"onlineUrl"`
	StartsOn        string     `json:"startsOn"`
	EndsOn          *string    `json:"endsOn"`
	LeadersIncluded bool       `json:"leadersIncluded"`
	Scope           []string   `json:"scope"`
	CreatedBy       *uuid.UUID `json:"createdBy"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	ArchivedAt      *time.Time `json:"archivedAt,omitempty"`
}

// Meeting is a Team's meeting: one of a series or on its own.
type Meeting struct {
	ID               uuid.UUID  `json:"id"`
	TeamGroupID      uuid.UUID  `json:"teamId"`
	SeriesID         *uuid.UUID `json:"seriesId"`
	OccurrenceDate   *string    `json:"occurrenceDate,omitempty"`
	SeasonID         *uuid.UUID `json:"seasonId"`
	Title            string     `json:"title"`
	StartsAt         time.Time  `json:"startsAt"`
	EndsAt           time.Time  `json:"endsAt"`
	Location         string     `json:"location"`
	OnlineURL        string     `json:"onlineUrl"`
	Agenda           string     `json:"agenda"`
	Status           Status     `json:"status"`
	LateAfterMinutes int        `json:"lateAfterMinutes"`
	LeadersIncluded  bool       `json:"leadersIncluded"`
	Detached         bool       `json:"detached"`
	Scope            []string   `json:"scope"`
	CreatedBy        *uuid.UUID `json:"createdBy"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
	CancelledAt      *time.Time `json:"cancelledAt,omitempty"`
	ArchivedAt       *time.Time `json:"archivedAt,omitempty"`
	// OpenedAt and ClosedAt are when the attendance opened and closed.
	OpenedAt *time.Time `json:"openedAt,omitempty"`
	ClosedAt *time.Time `json:"closedAt,omitempty"`
	// MinutesPublishedAt is when the minutes were published to the scope;
	// absent while there are none, or only its managers' draft.
	MinutesPublishedAt *time.Time `json:"minutesPublishedAt,omitempty"`
	// codeSecret derives the attendance code (code.go); never answered.
	codeSecret []byte
}

// DurationMinutes is how long the meeting is.
func (m Meeting) DurationMinutes() int { return int(m.EndsAt.Sub(m.StartsAt) / time.Minute) }

// cleanText trims s and drops control characters. multiline keeps line
// breaks and tabs (carriage returns go); a single line turns them into
// spaces.
func cleanText(s string, multiline bool) string {
	s = strings.TrimSpace(s)
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			if multiline {
				return r
			}
			return ' '
		case unicode.IsControl(r) || r == utf8.RuneError:
			return -1
		}
		return r
	}, s)
}

func validTitle(s string) bool {
	n := utf8.RuneCountInString(s)
	return n >= 1 && n <= MaxTitle
}

// validOnlineURL: empty, or an http(s) address with a host.
func validOnlineURL(s string) bool {
	if s == "" {
		return true
	}
	if utf8.RuneCountInString(s) > MaxOnlineURL {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil
}

// parseDay reads a "2006-01-02" day.
func parseDay(s string) (time.Time, bool) {
	d, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(s), Istanbul)
	return d, err == nil
}

// parseClock reads "18:00" as minutes after midnight.
func parseClock(s string) (int, bool) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// occurrence is one day of a series.
type occurrence struct {
	Day      string
	StartsAt time.Time
	EndsAt   time.Time
}

// occurrences are the days of s from from up to and including to (both
// read in Istanbul), on its weekday, inside its start and end, whose end is
// after now: a meeting already over is not made.
func occurrences(s Series, from, to, now time.Time) []occurrence {
	start, ok := parseDay(s.StartsOn)
	if !ok {
		return nil
	}
	clock, ok := parseClock(s.StartTime)
	if !ok {
		return nil
	}
	from = dayOf(from)
	if from.Before(start) {
		from = start
	}
	to = dayOf(to)
	if s.EndsOn != nil {
		if end, ok := parseDay(*s.EndsOn); ok && end.Before(to) {
			to = end
		}
	}
	var out []occurrence
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		if isoWeekday(d) != s.Weekday {
			continue
		}
		startsAt := time.Date(d.Year(), d.Month(), d.Day(), clock/60, clock%60, 0, 0, Istanbul).UTC()
		endsAt := startsAt.Add(time.Duration(s.DurationMinutes) * time.Minute)
		if !endsAt.After(now) {
			continue
		}
		out = append(out, occurrence{Day: d.Format(time.DateOnly), StartsAt: startsAt, EndsAt: endsAt})
	}
	return out
}

// dayOf is t's day in Istanbul, at its midnight.
func dayOf(t time.Time) time.Time {
	t = t.In(Istanbul)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, Istanbul)
}

// isoWeekday is Monday 1 … Sunday 7.
func isoWeekday(t time.Time) int {
	if w := int(t.Weekday()); w != 0 {
		return w
	}
	return 7
}
