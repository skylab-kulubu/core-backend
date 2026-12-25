package workspace

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// WorkWindow is how far ahead "İşlerim" lists meetings.
const WorkWindow = 14 * 24 * time.Hour

// Work is GET /v1/users/me/work: the caller's workspaces and their
// meetings of today and the next two weeks (spec "API").
type Work struct {
	Teams    []WorkTeam    `json:"teams"`
	Meetings []WorkMeeting `json:"meetings"`
	// AttendanceRates are the caller's own rates per Team and Season, from
	// the closed meetings (ADR 0096): in the Teams' order, each
	// Team's by Season start, oldest first; current marks today's Season.
	AttendanceRates []Rate `json:"attendanceRates"`
	// Tasks are the caller's open assignments (assigned, submitted,
	// returned) of published tasks due from 30 days ago on, by the
	// person's own due.
	Tasks []WorkTask `json:"tasks"`
	// Polls are the open polls the caller may vote in, the first to close
	// first.
	Polls []WorkPoll `json:"polls"`
	// Notices are the notices the caller reads, pinned now or written
	// in the last two weeks: the pinned ones first, then the newest, at
	// most ten. Empty while the Teams have no notices (TEAM_NOTICES off).
	Notices []WorkNotice `json:"notices"`
}

// WorkTask is an open assignment in "İşlerim", with its task and Team.
type WorkTask struct {
	ID             uuid.UUID      `json:"id"`
	Title          string         `json:"title"`
	DueAt          time.Time      `json:"dueAt"`
	CloseAt        *time.Time     `json:"closeAt"`
	SubmissionType SubmissionType `json:"submissionType"`
	MaxScore       *int           `json:"maxScore"`
	Team           TeamRef        `json:"team"`
	Assignment     Assignment     `json:"assignment"`
}

// WorkMeeting is a meeting in "İşlerim", with its Team.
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
	out := Work{Teams: teams, Meetings: []WorkMeeting{}, AttendanceRates: []Rate{}, Tasks: []WorkTask{}, Polls: []WorkPoll{}, Notices: []WorkNotice{}}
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
		tasks, err := s.workTasks(ctx, c, team, now)
		if err != nil {
			return Work{}, err
		}
		out.Tasks = append(out.Tasks, tasks...)
		polls, err := s.workPolls(ctx, c, team, now)
		if err != nil {
			return Work{}, err
		}
		out.Polls = append(out.Polls, polls...)
		notices, err := s.workNotices(ctx, c, team, now)
		if err != nil {
			return Work{}, err
		}
		out.Notices = append(out.Notices, notices...)
	}
	out.Notices = orderWorkNotices(out.Notices)
	slices.SortStableFunc(out.Polls, func(a, b WorkPoll) int { return a.ClosesAt.Compare(b.ClosesAt) })
	slices.SortStableFunc(out.Tasks, func(a, b WorkTask) int { return a.Assignment.DueAt.Compare(b.Assignment.DueAt) })
	sortWork(out.Meetings)
	ids := make([]uuid.UUID, 0, len(teams))
	for _, t := range teams {
		ids = append(ids, uuid.MustParse(t.ID))
	}
	if out.AttendanceRates, err = s.store.Rates(ctx, c.id, ids); err != nil {
		return Work{}, err
	}
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return Work{}, err
	}
	orderRates(out.AttendanceRates, ids, seasons, seasonFor(seasons, now))
	return out, nil
}

// workTasks are the caller's open assignments of team's published tasks
// due from WorkTaskLookback ago on: theirs opened first where the task is
// for them now (ensureMine).
func (s *Service) workTasks(ctx context.Context, c *caller, team identity.WorkspaceGroup, now time.Time) ([]WorkTask, error) {
	from := now.Add(-WorkTaskLookback)
	tasks, err := s.store.ListTasks(ctx, TaskFilter{Teams: []uuid.UUID{uuid.MustParse(team.ID)}, Statuses: []TaskStatus{TaskPublished}, DueFrom: &from})
	if err != nil || len(tasks) == 0 {
		return nil, err
	}
	if err := s.ensureMine(ctx, c, team, tasks); err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	mine, err := s.store.MyAssignments(ctx, c.id, ids)
	if err != nil {
		return nil, err
	}
	var out []WorkTask
	for _, t := range tasks {
		a, ok := mine[t.ID]
		if !ok || a.Status == AssignmentAccepted || a.Status == AssignmentExcused {
			continue
		}
		a.fill(t, now)
		if err := s.markSubmit(ctx, team, t, &a, c.id); err != nil {
			return nil, err
		}
		out = append(out, WorkTask{ID: t.ID, Title: t.Title, DueAt: t.DueAt, CloseAt: t.CloseAt, SubmissionType: t.SubmissionType,
			MaxScore: t.MaxScore, Team: refOf(team), Assignment: a})
	}
	return out, nil
}

// orderRates marks the rates of the current Season and puts them in the
// Teams' order, each Team's by its Seasons' start, oldest first; a Season
// without a start, then none, last.
func orderRates(rates []Rate, teams []uuid.UUID, seasons []season.Season, current *uuid.UUID) {
	starts := map[uuid.UUID]time.Time{}
	for _, item := range seasons {
		if item.StartDate != nil {
			starts[item.ID] = *item.StartDate
		}
	}
	rank := func(r Rate) (int, int, time.Time) {
		team := slices.Index(teams, r.TeamID)
		if r.SeasonID == nil {
			return team, 2, time.Time{}
		}
		start, ok := starts[*r.SeasonID]
		if !ok {
			return team, 1, time.Time{}
		}
		return team, 0, start
	}
	for i := range rates {
		rates[i].Current = current != nil && rates[i].SeasonID != nil && *rates[i].SeasonID == *current
	}
	slices.SortStableFunc(rates, func(a, b Rate) int {
		ta, ka, sa := rank(a)
		tb, kb, sb := rank(b)
		if c := cmp.Compare(ta, tb); c != 0 {
			return c
		}
		if c := cmp.Compare(ka, kb); c != 0 {
			return c
		}
		return sa.Compare(sb)
	})
}

func sortWork(meetings []WorkMeeting) {
	for i := 1; i < len(meetings); i++ {
		for j := i; j > 0 && meetings[j].StartsAt.Before(meetings[j-1].StartsAt); j-- {
			meetings[j], meetings[j-1] = meetings[j-1], meetings[j]
		}
	}
}
