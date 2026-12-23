package attendeeexport

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// MakeWorkspace writes a Team's attendance matrix or task table
// (docs/team-workspace.md "Report") in d's format, named after the Team or
// the Sub-team, the report and now.
func MakeWorkspace(d *workspace.ExportData, now time.Time) (File, error) {
	var t Table
	slug := ""
	switch d.Report {
	case workspace.ExportAttendance:
		t, slug = attendanceMatrix(d), "yoklama"
	case workspace.ExportTasks:
		t, slug = taskTable(d), "gorevler"
	case workspace.ExportClub:
		return write(clubTable(d.Club), d.Format, stamped("kulup", "ekipler", d.Format, now))
	default:
		return File{}, fmt.Errorf("attendeeexport: unknown report %q", d.Report)
	}
	name := Slug(d.Group.DisplayName.TR)
	if name == "" {
		name = Slug(d.Group.Code)
	}
	return write(t, d.Format, stamped(name, slug, d.Format, now))
}

var attendanceLabels = map[workspace.AttendanceStatus]string{
	workspace.AttendancePresent: "Var",
	workspace.AttendanceLate:    "Geç",
	workspace.AttendanceExcused: "Mazeretli",
	workspace.AttendanceAbsent:  "Yok",
}

func membership(former bool) string {
	if former {
		return "Eski üye"
	}
	return "Üye"
}

// attendanceMatrix is person × meeting: the status in each, empty where
// they were not expected, then the totals.
func attendanceMatrix(d *workspace.ExportData) Table {
	cols := []Column{{Header: "Ad", Width: 16}, {Header: "Soyad", Width: 16}, {Header: "Üyelik", Width: 10}}
	for _, m := range d.Meetings {
		cols = append(cols, Column{Header: m.StartsAt.In(istanbul).Format("02.01.2006") + " " + m.Title, Width: 16})
	}
	cols = append(cols,
		Column{Header: "Var", Kind: Number, Width: 8},
		Column{Header: "Geç", Kind: Number, Width: 8},
		Column{Header: "Mazeretli", Kind: Number, Width: 10},
		Column{Header: "Yok", Kind: Number, Width: 8},
		Column{Header: "Devam oranı (%)", Kind: Number, Width: 12},
	)
	rows := make([][]any, 0, len(d.People))
	for _, p := range d.People {
		row := []any{p.FirstName, p.LastName, membership(p.Former)}
		for _, m := range d.Meetings {
			row = append(row, attendanceLabels[p.Meetings[m.ID]])
		}
		a := p.Attendance
		rows = append(rows, append(row, a.Present, a.Late, a.Excused, a.Absent, percent(a.Rate)))
	}
	return Table{Sheet: "Yoklama", Columns: cols, Rows: rows}
}

// percent is a rate as a whole percent, nil (an empty cell) for none.
func percent(rate *float64) any {
	if rate == nil {
		return nil
	}
	return int(math.Round(*rate * 100))
}

var stateLabels = map[string]string{
	workspace.StateAssigned:  "Atandı",
	workspace.StateMissing:   "Eksik",
	workspace.StateSubmitted: "Teslim edildi",
	workspace.StateLate:      "Geç teslim edildi",
	workspace.StateReturned:  "Düzeltme istendi",
	workspace.StateAccepted:  "Kabul edildi",
	workspace.StateExcused:   "Muaf",
}

// taskTable is a row per person and task.
func taskTable(d *workspace.ExportData) Table {
	cols := []Column{
		{Header: "Görev", Width: 32},
		{Header: "Son tarih", Kind: DateTime, Width: 17},
		{Header: "Ad", Width: 16},
		{Header: "Soyad", Width: 16},
		{Header: "Üyelik", Width: 10},
		{Header: "Durum", Width: 18},
		{Header: "Teslim zamanı", Kind: DateTime, Width: 17},
		{Header: "Geç", Width: 8},
		{Header: "Puan", Kind: Number, Width: 8},
		{Header: "En yüksek puan", Kind: Number, Width: 10},
	}
	rows := make([][]any, 0, len(d.Tasks))
	for _, r := range d.Tasks {
		a := r.Assignment
		due := a.DueAt
		state, late := stateLabels[a.State], ""
		if a.OutOfScope {
			state = "Kapsam dışı"
		}
		if a.SubmittedAt != nil {
			late = yesNo(a.Late)
		}
		rows = append(rows, []any{
			r.Task.Title, &due, r.Person.FirstName, r.Person.LastName, membership(r.Person.Former), state,
			a.SubmittedAt, late, number(a.Score), number(r.MaxScore),
		})
	}
	return Table{Sheet: "Görevler", Columns: cols, Rows: rows}
}

func number(n *int) any {
	if n == nil {
		return nil
	}
	return *n
}

var statusLabels = map[string]string{
	workspace.StatusOnTrack:  "Yolunda",
	workspace.StatusAtRisk:   "Riskli",
	workspace.StatusOffTrack: "Yolunda değil",
}

var alertLabels = map[string]string{
	workspace.AlertNoRecentMeeting: "Son toplantı eski",
	workspace.AlertLowAttendance:   "Devam düşük",
	workspace.AlertAttendanceDrop:  "Devam düştü",
	workspace.AlertLowOnTime:       "Zamanında teslim düşük",
	workspace.AlertNoLeader:        "Lider yok ya da süresi dolmuş",
	workspace.AlertNoStatus:        "Ekip durumu güncel değil",
}

// clubTable is a row per Team, then one of the whole club: the period's
// counts, how the Team stands now, and each week's rate.
func clubTable(o *workspace.ClubOverview) Table {
	cols := []Column{
		{Header: "Alan", Width: 18},
		{Header: "Ekip", Width: 22},
		{Header: "Üye", Kind: Number, Width: 8},
		{Header: "Etkin üye", Kind: Number, Width: 10},
		{Header: "Toplantı", Kind: Number, Width: 10},
		{Header: "Devam oranı (%)", Kind: Number, Width: 12},
		{Header: "Son dört hafta (%)", Kind: Number, Width: 12},
		{Header: "Önceki dört hafta (%)", Kind: Number, Width: 12},
		{Header: "Zamanında", Kind: Number, Width: 10},
		{Header: "Geç", Kind: Number, Width: 8},
		{Header: "Eksik", Kind: Number, Width: 8},
		{Header: "Zamanında teslim (%)", Kind: Number, Width: 12},
		{Header: "Son toplantı", Kind: DateTime, Width: 17},
		{Header: "Durum", Width: 14},
		{Header: "Durum notu", Width: 40},
		{Header: "Durum tarihi", Kind: DateTime, Width: 17},
		{Header: "Uyarılar", Width: 40},
	}
	for _, w := range o.Club.Attendance.Weeks {
		name := w.Week
		if day, err := time.Parse(time.DateOnly, w.Week); err == nil {
			name = day.Format("02.01.2006")
		}
		cols = append(cols, Column{Header: name + " haftası (%)", Kind: Number, Width: 12})
	}
	row := func(area, team string, m workspace.ClubMembers, meetings int, a workspace.ReportAttendance, t workspace.TaskTally, now []any) []any {
		out := []any{area, team, m.Total, m.Active, meetings, percent(a.Rate), percent(a.Recent.Rate), percent(a.Previous.Rate),
			t.OnTime, t.Late, t.Missing, percent(t.Rate)}
		out = append(out, now...)
		for _, w := range a.Weeks {
			out = append(out, percent(w.Rate))
		}
		return out
	}
	rows := make([][]any, 0, len(o.Teams)+1)
	for _, t := range o.Teams {
		var alerts []string
		for _, a := range t.Alerts {
			alerts = append(alerts, alertLabels[a.Code])
		}
		now := []any{t.LastMeetingAt, "", "", nil, strings.Join(alerts, ", ")}
		if t.Status != nil {
			now[1], now[2], now[3] = statusLabels[t.Status.Status], t.Status.Note, &t.Status.WrittenAt
		}
		rows = append(rows, row(t.Area.DisplayName.TR, t.Team.DisplayName.TR, t.Members, t.Meetings, t.Attendance, t.Tasks, now))
	}
	c := o.Club
	rows = append(rows, row("", "Kulüp geneli", c.Members, c.Meetings, c.Attendance, c.Tasks, []any{nil, "", "", nil, ""}))
	return Table{Sheet: "Ekipler", Columns: cols, Rows: rows}
}
