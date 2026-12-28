// Package teaminvite keeps the team invitations (docs/team-invitations.md):
// someone who may change a Team's membership invites an e-mail address to it.
// Core opens no account and never says whether the address has one: the row
// waits, the mail goes out through core's queue, and the person joins on
// their own from the Account center.
//
// The address is kept only while the invitation waits; every ending empties
// it in the same write. The decline link's key goes into the mail alone, core
// keeps its SHA-256. No address, key or client IP is ever logged.
package teaminvite

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	_ "time/tzdata" // An invitation ends at the end of an Istanbul day whatever the image carries.

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/consent"
)

const (
	// ModeEnv switches the invitations: off (or unset, the default) or on.
	// Off, the routes answer 404 and no mail goes; waiting invitations still
	// end on their day.
	ModeEnv = "TEAM_INVITATIONS"
	// TTLEnv is how long an invitation waits, DefaultTTL when unset. It ends
	// at the end of the Istanbul day it falls on.
	TTLEnv = "TEAM_INVITATION_TTL"

	// DefaultTTL is two weeks: an exam week never swallows an invitation.
	DefaultTTL = 14 * 24 * time.Hour
	minTTL     = 24 * time.Hour
	maxTTL     = 90 * 24 * time.Hour
)

// The limits (docs/team-invitations.md, "Limits").
const (
	// InvitesPerDay is how many invitations a person may open in 24 hours.
	InvitesPerDay = 20
	// OpenPerTeam is how many may wait in one Team.
	OpenPerTeam = 50
	// PerAddress is how many an address may get, club-wide, in AddressWindow
	// Istanbul days, its "+tag"s together.
	PerAddress    = 3
	AddressWindow = 30
	// MaxResends is how often one invitation's mail may be sent again, no
	// sooner than ResendInterval after the last one.
	MaxResends     = 2
	ResendInterval = 24 * time.Hour
	// RecentPeriod is how long a finished invitation stays listed and kept
	// (retention rule team_invitations_age).
	RecentPeriod = 90 * 24 * time.Hour
)

// Status is an invitation's state.
type Status string

const (
	StatusPending  Status = "pending"
	StatusAccepted Status = "accepted"
	StatusDeclined Status = "declined"
	StatusExpired  Status = "expired"
	StatusRevoked  Status = "revoked"
	// StatusVoid: it can no longer be kept: the inviter's account was erased
	// or the Team is gone.
	StatusVoid Status = "void"
)

// The refusals' problem codes (docs/problem-codes.md, "Team invitations").
const (
	CodeTarget = "invitation_target"
	CodeEmail  = "invitation_email"
	CodeRate   = "invitation_rate"
	CodeFull   = "invitation_team_full"
	CodeClosed = "invitation_closed"
)

// ErrNotFound: no invitation of that id.
var ErrNotFound = errors.New("teaminvite: not found")

// RefusalError is a refused request: the answer's status and code. It names
// neither the address nor which limit was met.
type RefusalError struct {
	Status int
	Code   string
}

func (e *RefusalError) Error() string { return "teaminvite: " + e.Code }

func refusal(status int, code string) *RefusalError { return &RefusalError{Status: status, Code: code} }

var (
	errTarget = refusal(http.StatusBadRequest, CodeTarget)
	errEmail  = refusal(http.StatusBadRequest, CodeEmail)
	errRate   = refusal(http.StatusTooManyRequests, CodeRate)
	errFull   = refusal(http.StatusConflict, CodeFull)
	errClosed = refusal(http.StatusConflict, CodeClosed)
)

// Invitation is one row.
type Invitation struct {
	ID        uuid.UUID
	GroupID   uuid.UUID
	GroupPath string
	// Email is empty once the invitation is finished.
	Email string
	// InviterID is nil once the inviter's account is erased.
	InviterID  *uuid.UUID
	Status     Status
	CreatedAt  time.Time
	ExpiresAt  time.Time
	FinishedAt *time.Time
	// AcceptedBy is who joined, until their account is erased.
	AcceptedBy  *uuid.UUID
	ResendCount int
	ResentAt    *time.Time
	LastSentAt  *time.Time
	// MailQueuedAt is set while its mail waits to be taken by SkyNotify.
	MailQueuedAt *time.Time
}

// StatusAt is the invitation's state at now: one past its last day is
// expired, whether or not the job has written it yet.
func (i Invitation) StatusAt(now time.Time) Status {
	if i.Status == StatusPending && now.After(i.ExpiresAt) {
		return StatusExpired
	}
	return i.Status
}

// resendable reports whether Resend would queue the mail again at now.
func (i Invitation) resendable(now time.Time) bool {
	return i.StatusAt(now) == StatusPending && i.MailQueuedAt == nil && i.ResendCount < MaxResends &&
		(i.ResentAt == nil || !now.Before(i.ResentAt.Add(ResendInterval))) &&
		(i.LastSentAt == nil || !now.Before(i.LastSentAt.Add(ResendInterval)))
}

// Rules say which Groups are Teams.
type Rules struct {
	PrivilegedRoots []string
	LeaderSubgroups []string
}

// Team reports whether the Group at path is a Team or Sub-team itself, the
// only kind an invitation may name: not a Leader group, a Privileged root,
// an area, the club root or anything outside /UYELER (/ROLLER, /ADMIN).
func (r Rules) Team(path string) bool {
	team, role, ok := authz.TeamOf(path, r.PrivilegedRoots, r.LeaderSubgroups)
	return ok && role == "" && team == path
}

// Settings are the invitations' environment.
type Settings struct {
	Enabled bool
	TTL     time.Duration
	// AccountCenterURL is the Account center's origin
	// (COMMUNICATION_PREFERENCE_ACCOUNT_CENTER_URL), whose /davetler accepts
	// and /davet/reddet declines.
	AccountCenterURL string
	// NoticeURL is the privacy notice the mail links
	// (CONTACT_CONSENT_NOTICE_URL).
	NoticeURL string
}

// SettingsFromEnv reads the settings; an error names the variable, never its
// value.
func SettingsFromEnv(getenv func(string) string) (Settings, error) {
	s := Settings{TTL: DefaultTTL}
	switch strings.TrimSpace(getenv(ModeEnv)) {
	case "", "off":
	case "on":
		s.Enabled = true
	default:
		return Settings{}, fmt.Errorf("%s must be on or off", ModeEnv)
	}
	if raw := strings.TrimSpace(getenv(TTLEnv)); raw != "" {
		ttl, err := time.ParseDuration(raw)
		if err != nil || ttl < minTTL || ttl > maxTTL {
			return Settings{}, fmt.Errorf("%s must be a duration from 24h to 2160h", TTLEnv)
		}
		s.TTL = ttl
	}
	var err error
	if s.AccountCenterURL, err = AccountCenterURL(getenv); err != nil {
		return Settings{}, err
	}
	if s.NoticeURL, err = address(getenv, consent.NoticeURLEnv, consent.DefaultNoticeURL); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// AccountCenterURL reads the Account center's origin, without a slash at its
// end.
func AccountCenterURL(getenv func(string) string) (string, error) {
	center, err := address(getenv, commpref.AccountCenterURLEnv, commpref.DefaultAccountCenterURL)
	return strings.TrimRight(center, "/"), err
}

func address(getenv func(string) string, name, fallback string) (string, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return fallback, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("%s must be an http(s) address", name)
	}
	return raw, nil
}

var istanbul = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		return time.FixedZone("Europe/Istanbul", 3*60*60)
	}
	return loc
}()

// lastMoment is the end, 23:59:59 in Istanbul, of the day at falls on.
func lastMoment(at time.Time) time.Time {
	y, m, d := at.In(istanbul).Date()
	return time.Date(y, m, d, 23, 59, 59, 0, istanbul)
}

// today is now's Istanbul day, as a DATE column takes it.
func today(now time.Time) time.Time {
	y, m, d := now.In(istanbul).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
