package workspace

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// MeetingInput is a meeting written: a nil field keeps the stored value.
// The end is EndsAt, or the start plus DurationMinutes.
type MeetingInput struct {
	Title           *string    `json:"title"`
	StartsAt        *time.Time `json:"startsAt"`
	EndsAt          *time.Time `json:"endsAt"`
	DurationMinutes *int       `json:"durationMinutes"`
	Location        *string    `json:"location"`
	OnlineURL       *string    `json:"onlineUrl"`
	Agenda          *string    `json:"agenda"`
	LeadersIncluded *bool      `json:"leadersIncluded"`
	Scope           *[]string  `json:"scope"`
}

// times reports whether in moves the meeting.
func (in MeetingInput) times() bool {
	return in.StartsAt != nil || in.EndsAt != nil || in.DurationMinutes != nil
}

// applyTo writes in over base and checks every field.
func (in MeetingInput) applyTo(base Meeting) (Meeting, error) {
	out := base
	if in.Title != nil {
		out.Title = cleanText(*in.Title, false)
	}
	duration := base.EndsAt.Sub(base.StartsAt)
	if in.StartsAt != nil {
		out.StartsAt = in.StartsAt.UTC().Truncate(time.Minute)
	}
	switch {
	case in.EndsAt != nil:
		out.EndsAt = in.EndsAt.UTC().Truncate(time.Minute)
	case in.DurationMinutes != nil:
		if *in.DurationMinutes < MinDuration || *in.DurationMinutes > MaxDuration {
			return Meeting{}, invalid("durationMinutes")
		}
		out.EndsAt = out.StartsAt.Add(time.Duration(*in.DurationMinutes) * time.Minute)
	case in.StartsAt != nil && duration > 0:
		out.EndsAt = out.StartsAt.Add(duration)
	}
	if in.Location != nil {
		out.Location = cleanText(*in.Location, false)
	}
	if in.OnlineURL != nil {
		out.OnlineURL = strings.TrimSpace(*in.OnlineURL)
	}
	if in.Agenda != nil {
		out.Agenda = cleanText(*in.Agenda, true)
	}
	if in.LeadersIncluded != nil {
		out.LeadersIncluded = *in.LeadersIncluded
	}
	length := out.EndsAt.Sub(out.StartsAt)
	switch {
	case !validTitle(out.Title):
		return Meeting{}, invalid("title")
	case out.StartsAt.IsZero():
		return Meeting{}, invalid("startsAt")
	case length < MinDuration*time.Minute, length > MaxDuration*time.Minute:
		return Meeting{}, invalid("endsAt")
	case utf8.RuneCountInString(out.Location) > MaxLocation:
		return Meeting{}, invalid("location")
	case !validOnlineURL(out.OnlineURL):
		return Meeting{}, invalid("onlineUrl")
	case utf8.RuneCountInString(out.Agenda) > MaxAgenda:
		return Meeting{}, invalid("agenda")
	}
	return out, nil
}

// MeetingView is a meeting with what the caller may do on it and their
// own attendance.
type MeetingView struct {
	Meeting
	DurationMinutes int             `json:"durationMinutes"`
	Can             map[string]bool `json:"can"`
	// Mine is the caller's own row and absence notice; nil when the caller
	// is in no scope of it.
	Mine *MyAttendance `json:"mine"`
}

// MyAttendance is the caller's own attendance at a meeting.
type MyAttendance struct {
	// Status is their row's, or pending while the meeting is not closed.
	Status   AttendanceStatus `json:"status"`
	Source   string           `json:"source,omitempty"`
	MarkedAt *time.Time       `json:"markedAt,omitempty"`
	Notice   *Notice          `json:"notice"`
	// AwaitingCode: the attendance is open and they have no row: the
	// "Yoklama kodu" field waits for them.
	AwaitingCode bool `json:"awaitingCode"`
}

func viewOf(m Meeting, a Access) MeetingView {
	return MeetingView{Meeting: m, DurationMinutes: m.DurationMinutes(), Can: map[string]bool{
		"manage": a.Manage, "self": a.InScope,
	}}
}

// MeetingQuery narrows a list (GET …/meetings).
type MeetingQuery struct {
	From, To *time.Time
	Statuses []Status
	SeasonID *uuid.UUID
	SeriesID *uuid.UUID
	// Scope keeps the meetings whose scope names this Group (the whole
	// Team: the Team's id).
	Scope    string
	Archived bool
}

// ListMeetings lists the meetings of groupID the caller reads, by start.
func (s *Service) ListMeetings(ctx context.Context, p authz.Principal, groupID string, q MeetingQuery) ([]MeetingView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, err
	}
	all, err := s.store.ListMeetings(ctx, MeetingFilter{
		Teams: []uuid.UUID{uuid.MustParse(team.ID)}, From: q.From, To: q.To, Statuses: q.Statuses,
		SeasonID: q.SeasonID, SeriesID: q.SeriesID, Archived: q.Archived,
	})
	if err != nil {
		return nil, err
	}
	views, err := s.readable(ctx, c, team, all, q.Scope)
	if err != nil {
		return nil, err
	}
	return views, s.withMine(ctx, c, views)
}

// readable keeps the meetings the caller reads, of scope when given.
func (s *Service) readable(ctx context.Context, c *caller, team identity.WorkspaceGroup, all []Meeting, scope string) ([]MeetingView, error) {
	out := []MeetingView{}
	decided := map[string]Access{}
	for _, m := range all {
		if scope != "" {
			if scope == team.ID && len(m.Scope) > 0 || scope != team.ID && !slices.Contains(m.Scope, scope) {
				continue
			}
		}
		key := strings.Join(m.Scope, ",")
		a, ok := decided[key]
		if !ok {
			var err error
			if a, err = s.recordAccess(ctx, c, team, m.Scope); err != nil {
				return nil, err
			}
			decided[key] = a
		}
		if a.Read {
			out = append(out, viewOf(m, a))
		}
	}
	return out, nil
}

// CreateMeeting writes a meeting on its own (no series).
func (s *Service) CreateMeeting(ctx context.Context, p authz.Principal, groupID string, in MeetingInput) (MeetingView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return MeetingView{}, err
	}
	var requested []string
	if in.Scope != nil {
		requested = *in.Scope
	}
	scope, err := s.scopeOf(ctx, team, requested)
	if err != nil {
		return MeetingView{}, err
	}
	a, err := c.access(ctx, team, scope)
	if err != nil {
		return MeetingView{}, err
	}
	if !a.Manage {
		return MeetingView{}, ErrForbidden
	}
	if in.StartsAt == nil {
		return MeetingView{}, invalid("startsAt")
	}
	if in.EndsAt == nil && in.DurationMinutes == nil {
		return MeetingView{}, invalid("endsAt")
	}
	now := s.now().UTC()
	m, err := in.applyTo(Meeting{
		ID: uuid.New(), TeamGroupID: uuid.MustParse(team.ID), Status: StatusScheduled, LeadersIncluded: true,
		LateAfterMinutes: SettingsOf(team.Attributes).LateAfterMinutes, CreatedBy: &c.id, CreatedAt: now,
	})
	if err != nil {
		return MeetingView{}, err
	}
	m.Scope = ids(scope)
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return MeetingView{}, err
	}
	m.SeasonID = seasonFor(seasons, m.StartsAt)
	created, err := s.store.CreateMeeting(ctx, m)
	if err != nil {
		return MeetingView{}, err
	}
	return viewOf(created, a), nil
}

// meeting is a meeting of groupID the caller reads, with their access.
func (s *Service) meeting(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (*caller, identity.WorkspaceGroup, Meeting, Access, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Meeting{}, Access{}, err
	}
	m, err := s.store.GetMeeting(ctx, uuid.MustParse(team.ID), id)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Meeting{}, Access{}, err
	}
	a, err := s.recordAccess(ctx, c, team, m.Scope)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Meeting{}, Access{}, err
	}
	if !a.Read {
		return nil, identity.WorkspaceGroup{}, Meeting{}, Access{}, ErrNotFound
	}
	return c, team, m, a, nil
}

// GetMeeting reads one meeting, with the caller's own attendance.
func (s *Service) GetMeeting(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (MeetingView, error) {
	c, _, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return MeetingView{}, err
	}
	views := []MeetingView{viewOf(m, a)}
	if err := s.withMine(ctx, c, views); err != nil {
		return MeetingView{}, err
	}
	return views[0], nil
}

// UpdateMeeting changes a meeting not yet held: its fields any time before
// the close, its time and scope only while scheduled. A meeting of a series
// changed this way is detached: its series' changes no longer reach it.
func (s *Service) UpdateMeeting(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in MeetingInput) (MeetingView, error) {
	c, team, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return MeetingView{}, err
	}
	if !a.Manage {
		return MeetingView{}, ErrForbidden
	}
	if m.ArchivedAt != nil || m.Status == StatusClosed || m.Status == StatusCancelled ||
		m.Status != StatusScheduled && (in.times() || in.Scope != nil || in.LeadersIncluded != nil) {
		return MeetingView{}, problem(http.StatusConflict, CodeMeetingNotEditable, "only a scheduled meeting moves or changes its scope; a closed or cancelled one does not change")
	}
	next, err := in.applyTo(m)
	if err != nil {
		return MeetingView{}, err
	}
	if in.Scope != nil {
		scope, err := s.scopeOf(ctx, team, *in.Scope)
		if err != nil {
			return MeetingView{}, err
		}
		na, err := c.access(ctx, team, scope)
		if err != nil {
			return MeetingView{}, err
		}
		if !na.Manage {
			return MeetingView{}, ErrForbidden
		}
		next.Scope = ids(scope)
		a = na
	}
	if in.times() {
		seasons, err := s.seasons.List(ctx, false)
		if err != nil {
			return MeetingView{}, err
		}
		next.SeasonID = seasonFor(seasons, next.StartsAt)
	}
	next.Detached = next.SeriesID != nil
	updated, err := s.store.UpdateMeeting(ctx, next, m.Status, c.id, s.now().UTC())
	if errors.Is(err, errConflict) {
		return MeetingView{}, problem(http.StatusConflict, CodeMeetingNotEditable, "the meeting changed meanwhile")
	}
	if err != nil {
		return MeetingView{}, err
	}
	return viewOf(updated, a), nil
}

// CancelMeeting cancels a scheduled meeting (one day of a series too): it
// counts in no attendance rate. RestoreMeeting takes the cancellation back.
func (s *Service) CancelMeeting(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (MeetingView, error) {
	return s.setCancelled(ctx, p, groupID, id, true)
}

func (s *Service) RestoreMeeting(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (MeetingView, error) {
	return s.setCancelled(ctx, p, groupID, id, false)
}

func (s *Service) setCancelled(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, cancel bool) (MeetingView, error) {
	c, _, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return MeetingView{}, err
	}
	if !a.Manage {
		return MeetingView{}, ErrForbidden
	}
	now := s.now().UTC()
	next := m
	switch {
	case m.ArchivedAt != nil:
		return MeetingView{}, ErrNotFound
	case cancel && m.Status != StatusScheduled:
		return MeetingView{}, problem(http.StatusConflict, CodeMeetingNotScheduled, "only a scheduled meeting is cancelled")
	case !cancel && m.Status != StatusCancelled:
		return MeetingView{}, problem(http.StatusConflict, CodeMeetingNotCancelled, "the meeting is not cancelled")
	case cancel:
		next.Status, next.CancelledAt = StatusCancelled, &now
	default:
		next.Status, next.CancelledAt = StatusScheduled, nil
	}
	next.Detached = next.SeriesID != nil
	updated, err := s.store.UpdateMeeting(ctx, next, m.Status, c.id, now)
	if errors.Is(err, errConflict) {
		return MeetingView{}, problem(http.StatusConflict, CodeMeetingNotScheduled, "the meeting changed meanwhile")
	}
	if err != nil {
		return MeetingView{}, err
	}
	return viewOf(updated, a), nil
}

// seasonOpens and seasonCloses are when a Season's first and last day begin
// and end by Istanbul's clock: its dates are kept as UTC midnights, three
// hours into the day. One Season closes the moment the next day's opens.
func seasonOpens(first time.Time) time.Time { return dayOf(first) }

func seasonCloses(last time.Time) time.Time { return dayOf(last).AddDate(0, 0, 1) }

// seasonFor is the Season at falls in (from its start to the end of its
// last day), else the one active Season, else none.
func seasonFor(seasons []season.Season, at time.Time) *uuid.UUID {
	var active []season.Season
	for _, item := range seasons {
		if item.ArchivedAt != nil {
			continue
		}
		if item.StartDate != nil && !at.Before(seasonOpens(*item.StartDate)) && (item.EndDate == nil || at.Before(seasonCloses(*item.EndDate))) {
			id := item.ID
			return &id
		}
		if item.Active {
			active = append(active, item)
		}
	}
	if len(active) == 1 {
		id := active[0].ID
		return &id
	}
	return nil
}

// activeSeasonEnd is the last day of the one active Season whose end is
// still ahead: where a series without an end stops.
func activeSeasonEnd(seasons []season.Season, now time.Time) *time.Time {
	var found []season.Season
	for _, item := range seasons {
		if item.Active && item.ArchivedAt == nil && item.EndDate != nil && now.Before(seasonCloses(*item.EndDate)) {
			found = append(found, item)
		}
	}
	if len(found) != 1 {
		return nil
	}
	end := dayOf(*found[0].EndDate)
	return &end
}
