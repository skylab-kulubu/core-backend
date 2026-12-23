package workspace

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// The reports a Team downloads (docs/team-workspace.md "Report").
const (
	ExportAttendance = "attendance"
	ExportTasks      = "tasks"
)

// ExportData is what a download writes (package attendeeexport makes the
// file): the same people and records as the Report of the same query. An
// anonymous row is in the counts only, so in no file.
type ExportData struct {
	Report string
	Format string
	// Group is the report's scope: the Team, or the Sub-team.
	Group TeamRef
	// Meetings and People are the attendance matrix's columns and rows.
	Meetings []ReportMeeting
	People   []ReportPerson
	// Tasks are the task table's rows: each task's people by name.
	Tasks []ExportTaskRow
	// Club is the club's overview (ExportClub), and then the only data.
	Club *ClubOverview

	audit uuid.UUID
}

// ExportTaskRow is one person's assignment of a task.
type ExportTaskRow struct {
	Task       ReportTask
	MaxScore   *int
	Person     ReportPerson
	Assignment Assignment
}

// BeginExport reads the data of a download of report, for whoever reads
// that Report, and opens its workspace.export row; FinishExport closes it.
// A row that cannot be opened is teamaudit.ErrUnavailable: no file.
func (s *Service) BeginExport(ctx context.Context, p authz.Principal, groupID, report, format string, q ReportQuery) (*ExportData, error) {
	c, team, scope, err := s.reportScope(ctx, p, groupID, q.Scope)
	if err != nil {
		return nil, err
	}
	d, err := s.reportData(ctx, team, scope, q)
	if err != nil {
		return nil, err
	}
	group := team
	if scope != nil {
		group = *scope
	}
	counted := d.report()
	out := &ExportData{Report: report, Format: format, Group: refOf(group)}
	switch report {
	case ExportAttendance:
		out.Meetings, out.People = counted.Meetings, counted.People
	case ExportTasks:
		out.Tasks = d.taskRows(counted)
	default:
		return nil, ErrNotFound
	}
	if s.audit == nil {
		return out, nil
	}
	actor, ok := teamaudit.ActorFrom(ctx)
	if !ok {
		return nil, teamaudit.ErrUnavailable
	}
	actor.Basis, actor.ViaGroupID = teamaudit.BasisPrivileged, ""
	if !c.privRead && !c.privMgr {
		if actor.Basis, actor.ViaGroupID, err = s.leaderBasis(ctx, c, team, group); err != nil {
			return nil, err
		}
	}
	if out.audit, err = s.beginExport(ctx, actor, out); err != nil {
		return nil, err
	}
	return out, nil
}

// beginExport opens d's workspace.export row, on d's Group.
func (s *Service) beginExport(ctx context.Context, actor teamaudit.Actor, d *ExportData) (uuid.UUID, error) {
	return s.audit.Begin(ctx, teamaudit.Record{
		Actor: actor, Action: teamaudit.ActionWorkspaceExport, GroupID: d.Group.ID, GroupPath: d.Group.Path,
		After: &teamaudit.State{Export: &teamaudit.ExportInfo{Report: d.Report, Format: d.Format}},
	})
}

// leaderBasis names the Team whose Leader group lets the caller manage
// group: the top Team, or the Sub-team above it (or itself) they lead.
func (s *Service) leaderBasis(ctx context.Context, c *caller, team, group identity.WorkspaceGroup) (teamaudit.Basis, string, error) {
	if ok, err := c.leads(ctx, team); err != nil {
		return "", "", err
	} else if ok {
		return teamaudit.BasisLeader, team.ID, nil
	}
	led, err := s.ledTeams(ctx, c, team)
	if err != nil {
		return "", "", err
	}
	if i := slices.IndexFunc(led, func(g identity.WorkspaceGroup) bool { return g.Contains(group.Path) }); i >= 0 {
		return teamaudit.BasisLeader, led[i].ID, nil
	}
	return teamaudit.BasisLeader, group.ID, nil
}

// FinishExport closes the download's audit row: ok with the file's rows, or
// failed when the file was not made.
func (s *Service) FinishExport(ctx context.Context, d *ExportData, rows int, cause error) {
	if d == nil || s.audit == nil {
		return
	}
	outcome, code := teamaudit.OutcomeOK, ""
	if cause != nil {
		outcome, code = teamaudit.OutcomeFailed, "failed"
	}
	after := teamaudit.State{Export: &teamaudit.ExportInfo{Report: d.Report, Format: d.Format, Rows: rows}}
	if err := s.audit.Finish(ctx, d.audit, outcome, code, &after); err != nil {
		s.logf("team workspace: audit record %s stays pending", d.audit)
	}
}

// taskRows are the named assignments, by task (by due) and person (as the
// report's lines).
func (d *reportData) taskRows(counted Report) []ExportTaskRow {
	place := make(map[uuid.UUID]int, len(counted.People))
	for i, p := range counted.People {
		place[p.UserID] = i
	}
	out := []ExportTaskRow{}
	for i, t := range d.tasks {
		var rows []ExportTaskRow
		for _, a := range d.assignments[t.ID] {
			if a.UserID != nil {
				rows = append(rows, ExportTaskRow{Task: counted.Tasks.Items[i], MaxScore: t.MaxScore, Person: counted.People[place[*a.UserID]], Assignment: a})
			}
		}
		slices.SortFunc(rows, func(a, b ExportTaskRow) int { return place[a.Person.UserID] - place[b.Person.UserID] })
		out = append(out, rows...)
	}
	return out
}
