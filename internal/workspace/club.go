package workspace

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// The club's overview (docs/team-workspace.md "Club overview"): every open
// Team side by side, for Privileged readers.

const (
	// DefaultClubWeeks and MaxClubWeeks are how many weeks the series has.
	DefaultClubWeeks = 12
	MaxClubWeeks     = 53
	// ClubTimeout bounds one overview as a whole, Keycloak and the database.
	ClubTimeout = 15 * time.Second
	// CodeAreaInvalid: the area asked for is none of the members' tree.
	CodeAreaInvalid = "area_invalid"
	// CodeClubTimeout: the overview was not ready within ClubTimeout.
	CodeClubTimeout = "club_overview_timeout"
)

// ClubQuery is what the overview is of: a Season (none: the one of now), how
// many weeks the series has (0: DefaultClubWeeks) and one area's Teams alone
// (its Group id; "": all).
type ClubQuery struct {
	SeasonID *uuid.UUID
	Weeks    int
	Area     string
}

// ClubOverview is GET /v1/club/workspaces.
type ClubOverview struct {
	Period ReportPeriod `json:"period"`
	// Areas are every area with an open Team, for the filter.
	Areas []TeamRef `json:"areas"`
	// Club counts every open Team, whatever area is asked for: what a Team
	// is compared with.
	Club ClubTotals `json:"club"`
	// Teams are the area's, the ones with the most alerts first, then by
	// name.
	Teams []TeamOverview `json:"teams"`
}

// ClubTotals are the Teams counted together: a rate is over all their rows,
// not the mean of their rates.
type ClubTotals struct {
	Teams ClubTeams `json:"teams"`
	// Members counts a person of two Teams once.
	Members    ClubMembers      `json:"members"`
	Meetings   int              `json:"meetings"`
	Attendance ReportAttendance `json:"attendance"`
	Tasks      TaskTally        `json:"tasks"`
}

// ClubTeams counts the Teams. Active are those that held a meeting in the
// last 21 days, PreviouslyActive in the 21 before; Alerted have an alert.
type ClubTeams struct {
	Total            int `json:"total"`
	Active           int `json:"active"`
	PreviouslyActive int `json:"previouslyActive"`
	Alerted          int `json:"alerted"`
}

// ClubMembers are people now, and the active ones among them as a report
// counts them (ReportMembers).
type ClubMembers struct {
	Total  int `json:"total"`
	Active int `json:"active"`
}

// TeamOverview is one Team's line. Members, LastMeetingAt, Status and Alerts
// are as of now; Meetings, Attendance and Tasks the period's, counted as the
// Team's own report counts them.
type TeamOverview struct {
	Team     TeamRef     `json:"team"`
	Area     TeamRef     `json:"area"`
	Members  ClubMembers `json:"members"`
	Meetings int         `json:"meetings"`
	// Attendance.Weeks are the same weeks for every Team, oldest first.
	Attendance    ReportAttendance `json:"attendance"`
	Tasks         TaskTally        `json:"tasks"`
	LastMeetingAt *time.Time       `json:"lastMeetingAt"`
	// Status is the last status update; null for none.
	Status *StatusUpdate `json:"status"`
	Alerts []Alert       `json:"alerts"`
}

// ClubOverview answers the overview for a Privileged reader (ADMIN, YK, DK,
// global:read, workspace:manage); anyone else, a service account too, is
// ErrForbidden.
func (s *Service) ClubOverview(ctx context.Context, p authz.Principal, q ClubQuery) (ClubOverview, error) {
	out, _, err := s.clubOverview(ctx, p, q)
	return out, err
}

func (s *Service) clubOverview(ctx context.Context, p authz.Principal, q ClubQuery) (ClubOverview, identity.WorkspaceClub, error) {
	if !s.config.Enabled() {
		return ClubOverview{}, identity.WorkspaceClub{}, ErrNotFound
	}
	if c := s.callerOf(p); !c.person || !c.privRead {
		return ClubOverview{}, identity.WorkspaceClub{}, ErrForbidden
	}
	ctx, cancel := context.WithTimeout(ctx, ClubTimeout)
	defer cancel()
	out, club, err := s.countClub(ctx, q)
	// A Keycloak read the deadline cut short is the overview's time too.
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = problem(http.StatusServiceUnavailable, CodeClubTimeout, "the club's overview took too long; try again")
	}
	return out, club, err
}

func (s *Service) countClub(ctx context.Context, q ClubQuery) (ClubOverview, identity.WorkspaceClub, error) {
	club, err := s.dir.WorkspaceClub(ctx)
	if err != nil {
		return ClubOverview{}, club, unavailable(err)
	}
	if q.Area != "" && !slices.ContainsFunc(club.Areas, func(a identity.WorkspaceArea) bool { return a.ID == q.Area }) {
		return ClubOverview{}, club, problem(http.StatusBadRequest, CodeAreaInvalid, "area is no area of the members' tree")
	}
	period, err := s.reportPeriod(ctx, ReportQuery{SeasonID: q.SeasonID})
	if err != nil {
		return ClubOverview{}, club, err
	}
	teams := make([]identity.WorkspaceGroup, 0, len(club.Teams))
	for _, team := range club.Teams {
		if s.config.Opens(team.Code) {
			teams = append(teams, team)
		}
	}
	facts, err := s.teamFacts(ctx, teams, &period)
	if err != nil {
		return ClubOverview{}, club, err
	}
	if q.Weeks == 0 {
		q.Weeks = DefaultClubWeeks
	}
	now := s.now().UTC()
	out := ClubOverview{Period: period, Areas: []TeamRef{}, Teams: []TeamOverview{}}
	out.Club.Attendance.Weeks = lastWeeks(period.AsOf, q.Weeks)
	people, active := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, team := range teams {
		f, area := facts[team.ID], club.AreaOf[team.ID]
		line := TeamOverview{
			Team: refOf(team), Area: TeamRef{ID: area.ID, Code: area.Code, Path: area.Path, DisplayName: area.DisplayName},
			Members: ClubMembers{Total: len(f.people), Active: len(f.active)}, Meetings: len(f.meetings), Tasks: f.tasks,
			LastMeetingAt: f.lastMeeting, Status: f.status, Alerts: f.alerts(now),
		}
		line.Attendance.Weeks = lastWeeks(period.AsOf, q.Weeks)
		for _, m := range f.meetings {
			line.Attendance.count(m, period.AsOf)
			out.Club.Attendance.count(m, period.AsOf)
		}
		out.Club.add(line, f, now)
		for id := range f.people {
			people[id] = true
		}
		for id := range f.active {
			active[id] = true
		}
		// The Teams come by path, so an area's come together.
		if n := len(out.Areas); n == 0 || out.Areas[n-1].ID != area.ID {
			out.Areas = append(out.Areas, line.Area)
		}
		if q.Area == "" || q.Area == area.ID {
			out.Teams = append(out.Teams, line)
		}
	}
	out.Club.Members = ClubMembers{Total: len(people), Active: len(active)}
	order := collate.New(language.Turkish, collate.IgnoreCase)
	slices.SortStableFunc(out.Teams, func(a, b TeamOverview) int {
		return cmp.Or(len(b.Alerts)-len(a.Alerts), order.CompareString(a.Team.DisplayName.TR, b.Team.DisplayName.TR))
	})
	return out, club, nil
}

// add counts a Team's line, its attendance and people aside.
func (t *ClubTotals) add(line TeamOverview, f *teamFacts, now time.Time) {
	t.Teams.Total++
	if f.heldRecently(now) {
		t.Teams.Active++
	}
	if f.heldBefore {
		t.Teams.PreviouslyActive++
	}
	if len(line.Alerts) > 0 {
		t.Teams.Alerted++
	}
	t.Meetings += line.Meetings
	t.Tasks.merge(line.Tasks)
}

// merge counts b's assignments too.
func (t *TaskTally) merge(b TaskTally) {
	t.OnTime += b.OnTime
	t.Late += b.Late
	t.Missing += b.Missing
	t.Pending += b.Pending
	t.Excused += b.Excused
	t.OutOfScope += b.OutOfScope
	t.rate()
}

// lastWeeks are the n weeks up to the one asOf closes in, oldest first,
// empty.
func lastWeeks(asOf time.Time, n int) []ReportWeek {
	// A period ends at the first instant after it.
	last := mondayOf(asOf.Add(-time.Nanosecond))
	out := make([]ReportWeek, n)
	for i := range out {
		out[i].Week = last.AddDate(0, 0, -7*(n-1-i)).Format(time.DateOnly)
	}
	return out
}

// count adds a meeting to the totals, and to its week when the series has
// it.
func (a *ReportAttendance) count(m meetingCount, asOf time.Time) {
	monday := mondayOf(m.startsAt).Format(time.DateOnly)
	i := slices.IndexFunc(a.Weeks, func(w ReportWeek) bool { return w.Week == monday })
	if i >= 0 {
		a.Weeks[i].Meetings++
	}
	for st, n := range m.rows {
		a.addNAt(st, n, m.startsAt, asOf)
		if i >= 0 {
			a.Weeks[i].addN(st, n)
		}
	}
}

// ExportClub is the overview as a file: ExportData.Club.
const ExportClub = "club"

// BeginClubExport reads the overview for its CSV file, for whoever reads it,
// and opens the download's workspace.export row on the members' tree;
// FinishExport closes it.
func (s *Service) BeginClubExport(ctx context.Context, p authz.Principal, format string, q ClubQuery) (*ExportData, error) {
	overview, club, err := s.clubOverview(ctx, p, q)
	if err != nil {
		return nil, err
	}
	out := &ExportData{Report: ExportClub, Format: format, Group: TeamRef{ID: club.RootID, Path: club.RootPath}, Club: &overview}
	if s.audit == nil {
		return out, nil
	}
	actor, ok := teamaudit.ActorFrom(ctx)
	if !ok {
		return nil, teamaudit.ErrUnavailable
	}
	actor.Basis, actor.ViaGroupID = teamaudit.BasisPrivileged, ""
	out.audit, err = s.beginExport(ctx, actor, out)
	if err != nil {
		return nil, err
	}
	return out, nil
}
