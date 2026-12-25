package workspace

import (
	"context"
	"math"

	"github.com/google/uuid"
)

// MinAverageTeams is how many Teams with a record, the reader's own among
// them, a club average needs: a Leader knows their own Team's numbers, so
// from an average of two they would work out the other's.
const MinAverageTeams = 5

// ClubAverage is what a Team is compared with in its own report: the rates of
// ClubOverview.Club over the Season, in whole percents. It says neither which
// Teams nor how many it counts; a rate fewer than MinAverageTeams Teams have
// a record for is null.
type ClubAverage struct {
	Attendance *float64 `json:"attendance"`
	// OnTime is the rate of TaskTally.
	OnTime *float64 `json:"onTime"`
}

// clubAverage is the average beside a Team's report of period; nil without
// either rate, and unless the period is a whole Season. A narrower one is not answered: the difference of
// two of them would tell of the few Teams that met in between.
func (s *Service) clubAverage(ctx context.Context, period ReportPeriod) (*ClubAverage, error) {
	if period.SeasonID == nil || period.From != nil || period.To != nil {
		return nil, nil
	}
	club, err := s.dir.WorkspaceClub(ctx)
	if err != nil {
		return nil, unavailable(err)
	}
	var ids []uuid.UUID
	for _, t := range club.Teams {
		if s.config.Opens(t.Code) {
			ids = append(ids, uuid.MustParse(t.ID))
		}
	}
	if len(ids) < MinAverageTeams {
		return nil, nil
	}
	now := s.now().UTC()
	meetings, err := s.store.MeetingCounts(ctx, ids, now, period.SeasonID)
	if err != nil {
		return nil, err
	}
	var attendance AttendanceTally
	met := map[uuid.UUID]bool{}
	for _, m := range meetings {
		if m.season == nil || *m.season != *period.SeasonID {
			continue
		}
		var one AttendanceTally
		for st, n := range m.rows {
			one.addN(st, n)
			attendance.addN(st, n)
		}
		if one.Rate != nil {
			met[m.team] = true
		}
	}
	assignments, err := s.store.AssignmentCounts(ctx, ids, now, period.SeasonID)
	if err != nil {
		return nil, err
	}
	var tasks TaskTally
	due := map[uuid.UUID]bool{}
	for _, c := range assignments {
		if c.task.SeasonID == nil || *c.task.SeasonID != *period.SeasonID {
			continue
		}
		c.assignment.fill(c.task, now)
		var one TaskTally
		one.addN(c.assignment, c.n)
		tasks.merge(one)
		if one.Rate != nil {
			due[c.team] = true
		}
	}
	if len(met) < MinAverageTeams {
		attendance.Rate = nil
	}
	if len(due) < MinAverageTeams {
		tasks.Rate = nil
	}
	if attendance.Rate == nil && tasks.Rate == nil {
		return nil, nil
	}
	return &ClubAverage{Attendance: wholePercent(attendance.Rate), OnTime: wholePercent(tasks.Rate)}, nil
}

// wholePercent rounds a rate to 0.01, so the average does not give the counts
// behind it away.
func wholePercent(rate *float64) *float64 {
	if rate == nil {
		return nil
	}
	rounded := math.Round(*rate*100) / 100
	return &rounded
}
