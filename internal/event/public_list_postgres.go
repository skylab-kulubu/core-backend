package event

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// publicSQL is an Event anyone may see in a public read: current (not
// archived) and published or cancelled, never a draft.
const publicSQL = `e.archived_at IS NULL AND e.status IN ('published', 'cancelled')`

// pastAtSQL is pastAt in SQL: the past list's order.
const pastAtSQL = `COALESCE(e.start_date, e.end_date)`

// publicFilters adds q's team and Season to where and args.
func publicFilters(where []string, args []any, team string, season *uuid.UUID) ([]string, []any) {
	if team = strings.TrimSpace(team); team != "" {
		args = append(args, team)
		where = append(where, teamListSQL(len(args)))
	}
	if season != nil {
		args = append(args, *season)
		where = append(where, fmt.Sprintf(`e.season_id = $%d::uuid`, len(args)))
	}
	return where, args
}

func (s *PostgresStore) ListPast(ctx context.Context, q PastQuery) ([]Event, error) {
	where := []string{publicSQL, endsAtSQL + ` <= now()`}
	where, args := publicFilters(where, []any{}, q.Team, q.SeasonID)
	if !q.Before.IsZero() {
		args = append(args, q.Before.At, q.Before.ID)
		where = append(where, fmt.Sprintf(`(`+pastAtSQL+`, e.id) < ($%d::timestamptz, $%d::uuid)`, len(args)-1, len(args)))
	}
	args = append(args, q.Limit)
	query := `SELECT ` + eventCols + ` FROM ` + eventFrom + ` WHERE ` + strings.Join(where, ` AND `) +
		` ORDER BY ` + pastAtSQL + ` DESC, e.id DESC LIMIT $` + fmt.Sprint(len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return s.scanListed(ctx, rows)
}

func (s *PostgresStore) ListCalendar(ctx context.Context, q CalendarQuery, limit int) ([]Event, error) {
	window := fmt.Sprintf(`interval '%d hours'`, int(CalendarPastWindow.Hours()))
	where := []string{publicSQL, `e.start_date IS NOT NULL`, endsAtSQL + ` > now() - ` + window}
	where, args := publicFilters(where, []any{}, q.Team, q.SeasonID)
	args = append(args, limit)
	query := `SELECT ` + eventCols + ` FROM ` + eventFrom + ` WHERE ` + strings.Join(where, ` AND `) +
		` ORDER BY e.start_date, e.id LIMIT $` + fmt.Sprint(len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return s.scanListed(ctx, rows)
}
