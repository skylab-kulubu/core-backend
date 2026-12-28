// Package attendancedisplay is the attendance display link: an address that
// shows an Event's rotating attendance QR on a projector or in OBS, where
// nobody can sign in (docs/attendance-display.md).
package attendancedisplay

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/doorqr"
)

const (
	// URLEnv is the display page's address, with KeyPlaceholder where the
	// link's key goes (https://yildizskylab.com/ekran/{key}). Unset, the
	// default: core serves no display routes.
	URLEnv = "ATTENDANCE_DISPLAY_URL"
	// KeyPlaceholder is replaced by the key in URLEnv.
	KeyPlaceholder = "{key}"

	// Grace is how long after its Event ends a link lives: the widest
	// Session window.
	Grace = doorqr.MaxSessionGrace
	// MaxLabelRunes bounds a link's label.
	MaxLabelRunes = 80
)

var (
	// ErrNotFound is a link that does not exist, or not on this Event.
	ErrNotFound = errors.New("attendancedisplay: not found")
	// ErrNoEventDates refuses a link on an Event without a date: it would
	// never die.
	ErrNoEventDates = errors.New("attendancedisplay: the event has no dates")
)

// InvalidError names the fields to correct.
type InvalidError struct{ Fields []string }

func (e *InvalidError) Error() string {
	return "attendancedisplay: invalid: " + strings.Join(e.Fields, ", ")
}

// URLFromEnv reads URLEnv; "" when it is unset. A value that does not parse
// stops core: a typo must not hand out links nobody can open.
func URLFromEnv(getenv func(string) string) (string, error) {
	raw := strings.TrimSpace(getenv(URLEnv))
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(strings.ReplaceAll(raw, KeyPlaceholder, "KEY"))
	if err != nil || u.Scheme != "https" || u.Host == "" || strings.Count(raw, KeyPlaceholder) != 1 || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%s: want an https URL with %s once and no query", URLEnv, KeyPlaceholder)
	}
	return raw, nil
}

// Display is a link as it is kept. Its key is not: only the key's digest is
// in the database.
type Display struct {
	ID      uuid.UUID
	EventID uuid.UUID
	// SessionID pins the link to a Session; nil follows the clock.
	SessionID *uuid.UUID
	Label     string
	TTL       time.Duration
	// CreatedBy is nil once their account is erased.
	CreatedBy *uuid.UUID
	CreatedAt time.Time
	// LastSeenAt is when its screen last asked, to the minute.
	LastSeenAt *time.Time
	RevokedAt  *time.Time
}

// State is what a link's screen shows.
type State string

const (
	// StateActive shows a QR.
	StateActive State = "active"
	// StateBetween is a gap in the schedule: the next Session is named.
	StateBetween State = "between_sessions"
	// StateOverlap is several Sessions at once: the link cannot tell which
	// hall it is in, a link pinned to a Session can.
	StateOverlap State = "overlap_pick_needed"
	// StateNotStarted is before the (first) Session.
	StateNotStarted State = "not_started"
	// StateEnded is after the last Session, or a link whose Event is over,
	// cancelled or archived.
	StateEnded State = "ended"
	// StateRevoked is a link taken back.
	StateRevoked State = "revoked"
)

// Current is GET /v1/attendance-displays/{displayKey}/current's answer: what
// the screen shows now. The QR is there only while active.
type Current struct {
	State State `json:"state" enums:"active,between_sessions,overlap_pick_needed,not_started,ended,revoked" example:"active"`
	// SessionID, SessionTitle and StartsAt are the Session the QR is for,
	// or the next one while there is none.
	SessionID    *uuid.UUID `json:"sessionId,omitempty"`
	SessionTitle string     `json:"sessionTitle,omitempty" example:"Açılış"`
	StartsAt     *time.Time `json:"startsAt,omitempty"`
	// URL is what the QR says, SVG the QR drawn: black on white, with the
	// four-module margin.
	URL string `json:"url,omitempty" example:"https://yildizskylab.com/kapi/3f1c2b6e-1111-4a2b-8c3d-000000000001?dq=v1.t3kq8g.AbCdEfGh.a.0123456789abcdef"`
	SVG string `json:"svg,omitempty"`
	// ExpiresAt is the QR's.
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// RefreshAfterSeconds is when to ask again, in every state.
	RefreshAfterSeconds int `json:"refreshAfterSeconds" example:"15"`
} //	@name	AttendanceDisplayCurrent

// View is a link in the panel's list. Its address is not in it: that was
// shown once, when the link was made.
type View struct {
	ID    uuid.UUID `json:"id"`
	Label string    `json:"label" example:"Oditoryum perdesi"`
	// SessionID is the Session it is pinned to; absent when it follows the
	// clock.
	SessionID    *uuid.UUID `json:"sessionId,omitempty"`
	SessionTitle string     `json:"sessionTitle,omitempty" example:"Açılış"`
	TTLSeconds   int        `json:"ttlSeconds" example:"60"`
	State        State      `json:"state" enums:"active,between_sessions,overlap_pick_needed,not_started,ended,revoked" example:"active"`
	CreatedBy    *uuid.UUID `json:"createdBy,omitempty"`
	// CreatedByName is who made it, "Silinmiş kullanıcı" without an account.
	CreatedByName string    `json:"createdByName" example:"Ayşe Işık"`
	CreatedAt     time.Time `json:"createdAt"`
	// LastSeenAt is when a screen last asked for it, to the minute; absent
	// when none has.
	LastSeenAt *time.Time `json:"lastSeenAt,omitempty"`
	// ExpiresAt is when it dies; it moves with the Event's end.
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
} //	@name	AttendanceDisplay

// Created is a new link with its address, shown this once.
type Created struct {
	View
	URL string `json:"url" example:"https://yildizskylab.com/ekran/ABCDEFGHIJKLMNOPQRSTUVWXYZ"`
} //	@name	AttendanceDisplayCreated
