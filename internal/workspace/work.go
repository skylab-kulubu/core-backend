package workspace

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// WorkWindow is how far ahead "Benim işlerim" lists meetings.
const WorkWindow = 14 * 24 * time.Hour

// Work is GET /v1/users/me/work: the caller's workspaces and their
// meetings of today and the next two weeks (spec "API").
type Work struct {
	Teams    []WorkTeam    `json:"teams"`
	Meetings []WorkMeeting `json:"meetings"`
	// AttendanceRates are the caller's own rates per Team and Season, from
	// the closed meetings (ADR 0096 karar 4).
	AttendanceRates []Rate `json:"attendanceRates"`
}

// WorkMeeting is a meeting in "Benim işlerim", with its Team.
type WorkMeeting struct {
	MeetingView
	Team TeamRef `json:"team"`
}

// MyWork answers the caller's work. With the workspace off, ErrNotFound.
func (s *Service) MyWork(ctx context.Context, p authz.Principal) (Work, error) {
	if !s.config.Enabled() {
		return Work{}, ErrNotFound
	}
	c := s.callerOf(p)
	if !c.person {
		return Work{}, ErrForbidden
	}
	teams, err := s.workTeams(ctx, c)
	if err != nil {
		return Work{}, err
	}
	out := Work{Teams: teams, Meetings: []WorkMeeting{}, AttendanceRates: []Rate{}}
	if len(teams) == 0 {
		return out, nil
	}
	now := s.now().UTC()
	from, to := dayOf(now).UTC(), now.Add(WorkWindow)
	for _, t := range teams {
		team, err := s.team(ctx, t.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return Work{}, err
		}
		all, err := s.store.ListMeetings(ctx, MeetingFilter{
			Teams: []uuid.UUID{uuid.MustParse(team.ID)}, From: &from, To: &to,
			Statuses: []Status{StatusScheduled, StatusOpen},
		})
		if err != nil {
			return Work{}, err
		}
		views, err := s.readable(ctx, c, team, all, "")
		if err != nil {
			return Work{}, err
		}
		if err := s.withMine(ctx, c, views); err != nil {
			return Work{}, err
		}
		for _, v := range views {
			out.Meetings = append(out.Meetings, WorkMeeting{MeetingView: v, Team: refOf(team)})
		}
	}
	sortWork(out.Meetings)
	ids := make([]uuid.UUID, 0, len(teams))
	for _, t := range teams {
		ids = append(ids, uuid.MustParse(t.ID))
	}
	if out.AttendanceRates, err = s.store.Rates(ctx, c.id, ids); err != nil {
		return Work{}, err
	}
	return out, nil
}

func sortWork(meetings []WorkMeeting) {
	for i := 1; i < len(meetings); i++ {
		for j := i; j > 0 && meetings[j].StartsAt.Before(meetings[j-1].StartsAt); j-- {
			meetings[j], meetings[j-1] = meetings[j-1], meetings[j]
		}
	}
}
