package workspace

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// JobInterval is how often the workspace job runs: every series' meetings
// of the next eight weeks are made (spec "Seri": the night's job; it runs
// more often, so a Season's new end is seen the same day), the attendances
// left open two hours past their end are closed (those still open a day
// past it, with the rows they have), every published task whose due is
// ahead opens the assignments of who joined its scope and marks who left,
// the polls past their date are closed and their counts written, the
// notices told two months ago are forgotten (these two with the switch off
// too), and the wrong code records an hour old go. A run inserts only the days
// that have no meeting
// yet and closes only what is still open: replicas running it at once
// change nothing twice.
const JobInterval = 15 * time.Minute

// Maintain runs the job at once and every interval until ctx ends; the
// channel closes when it has stopped.
func (s *Service) Maintain(ctx context.Context, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RunOnce(ctx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.RunOnce(ctx)
			}
		}
	}()
	return done
}

// RunOnce is one run of the job. A series whose Team cannot be read, or
// whose workspace is closed now, is left for the next run.
func (s *Service) RunOnce(ctx context.Context) {
	// Whatever the switch says and became of the poll's Team: who gave which
	// vote is kept until 30 days after the close.
	if closed, err := s.store.CloseDuePolls(ctx, s.now().UTC()); err != nil {
		s.logf("team workspace: poll job: %v", err)
	} else if closed > 0 {
		s.logf("team workspace: poll job closed %d polls at their date", closed)
	}
	if err := s.store.PruneWorkNotices(ctx, s.now().UTC()); err != nil {
		s.logf("team workspace: work notice cleanup: %v", err)
	}
	if !s.config.Enabled() {
		return
	}
	all, err := s.store.ActiveSeries(ctx)
	if err != nil {
		s.logf("team workspace: series job: %v", err)
		return
	}
	made := 0
	for _, series := range all {
		if ctx.Err() != nil {
			return
		}
		team, err := s.team(ctx, series.TeamGroupID.String())
		if err != nil {
			continue
		}
		made += s.materialize(ctx, series, team)
	}
	if made > 0 {
		s.logf("team workspace: series job made %d meetings", made)
	}
	if closed := s.closeDue(ctx); closed > 0 {
		s.logf("team workspace: closed %d attendances left open two hours past their end", closed)
	}
	s.closeStale(ctx)
	if opened := s.syncTasks(ctx); opened > 0 {
		s.logf("team workspace: task job opened %d assignments for people who joined a task's scope", opened)
	}
	if err := s.store.PruneFailures(ctx, s.now().UTC().Add(-time.Hour)); err != nil {
		s.logf("team workspace: wrong code record cleanup: %v", err)
	}
}

// materialize makes series' meetings of the next eight weeks that do not
// exist yet, and answers how many. A failure is logged: the job tries
// again.
func (s *Service) materialize(ctx context.Context, series Series, team identity.WorkspaceGroup) int {
	meetings, err := s.plan(ctx, series, team, s.now().UTC())
	if err != nil {
		s.logf("team workspace: series %s: seasons: %v", series.ID, err)
		return 0
	}
	made, err := s.store.Materialize(ctx, series, meetings)
	if err != nil {
		s.logf("team workspace: series %s: %v", series.ID, err)
	}
	return made
}

// plan is series' meetings of the next eight weeks (up to its end, or the
// active Season's when it has none) that are not over, each with a new id,
// its Season and the Team's late setting: what the series makes, and what
// its edit brings its meetings to come to.
func (s *Service) plan(ctx context.Context, series Series, team identity.WorkspaceGroup, now time.Time) ([]Meeting, error) {
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return nil, err
	}
	to := now.Add(Horizon)
	if series.EndsOn == nil {
		if end := activeSeasonEnd(seasons, now); end != nil && end.Before(to) {
			to = *end
		}
	}
	late := SettingsOf(team.Attributes).LateAfterMinutes
	var meetings []Meeting
	for _, o := range occurrences(series, now, to, now) {
		day := o.Day
		meetings = append(meetings, Meeting{
			ID: uuid.New(), TeamGroupID: series.TeamGroupID, OccurrenceDate: &day, SeasonID: seasonFor(seasons, o.StartsAt),
			Title: series.Title, StartsAt: o.StartsAt, EndsAt: o.EndsAt, Location: series.Location, OnlineURL: series.OnlineURL,
			LateAfterMinutes: late, LeadersIncluded: series.LeadersIncluded, CreatedAt: now,
		})
	}
	return meetings, nil
}
