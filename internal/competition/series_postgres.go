package competition

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

const seriesCols = `id, slug, name, owner_team, aggregation, best_n, rank_points, tie_rule, score_presets, public,
	created_by, archived_at, archived_by, created_at, updated_at,
	(SELECT COALESCE(jsonb_agg(jsonb_build_object('slug', p.slug, 'name', p.name, 'startsOn', p.starts_on, 'endsOn', p.ends_on)
		ORDER BY p.starts_on), '[]') FROM competition_series_periods p WHERE p.series_id = competition_series.id)`

func scanSeries(row pgx.Row) (Series, error) {
	var sr Series
	var rankPoints, presets, periods []byte
	err := row.Scan(&sr.ID, &sr.Slug, &sr.Name, &sr.OwnerTeam, &sr.Aggregation, &sr.BestN, &rankPoints, &sr.TieRule, &presets,
		&sr.Public, &sr.CreatedBy, &sr.ArchivedAt, &sr.ArchivedBy, &sr.CreatedAt, &sr.UpdatedAt, &periods)
	if errors.Is(err, pgx.ErrNoRows) {
		return Series{}, ErrNotFound
	}
	if err != nil {
		return Series{}, err
	}
	return sr, errors.Join(json.Unmarshal(rankPoints, &sr.RankPoints), json.Unmarshal(presets, &sr.ScorePresets),
		json.Unmarshal(periods, &sr.Periods))
}

// pointsJSON is list as the database keeps it, never null.
func pointsJSON(list []scoring.Points) ([]byte, error) {
	return json.Marshal(append([]scoring.Points{}, list...))
}

func (s *PostgresStore) CreateSeries(ctx context.Context, sr Series, by audit.Actor) (Series, error) {
	rankPoints, err := pointsJSON(sr.RankPoints)
	if err != nil {
		return Series{}, err
	}
	presets, err := pointsJSON(sr.ScorePresets)
	if err != nil {
		return Series{}, err
	}
	var out Series
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if out, err = scanSeries(tx.QueryRow(ctx, `
			INSERT INTO competition_series (id, slug, name, owner_team, aggregation, best_n, rank_points, tie_rule, score_presets, public, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			RETURNING `+seriesCols,
			uuid.New(), sr.Slug, sr.Name, sr.OwnerTeam, sr.Aggregation, sr.BestN, rankPoints, sr.TieRule, presets, sr.Public, by.ID)); err != nil {
			return err
		}
		return audit.RecordSeries(ctx, tx, out.ID, audit.Created, by, audit.Data{})
	})
	return out, writeErr(err)
}

func (s *PostgresStore) GetSeries(ctx context.Context, id uuid.UUID) (Series, error) {
	return scanSeries(s.pool.QueryRow(ctx, `SELECT `+seriesCols+` FROM competition_series WHERE id = $1`, id))
}

func (s *PostgresStore) ListSeries(ctx context.Context, ownerTeam string, visibility lifecycle.Visibility) ([]Series, error) {
	q := `SELECT ` + seriesCols + ` FROM competition_series WHERE ($1 = '' OR owner_team = $1)`
	if condition := visibility.SQLCondition("archived_at"); condition != "" {
		q += ` AND ` + condition
	}
	rows, err := s.pool.Query(ctx, q+` ORDER BY name, id`, ownerTeam)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Series, error) { return scanSeries(row) })
}

// lockSeries reads the Series for a change to it within tx, archived or not;
// whoever changes it, or puts a Competition into it, at the same time waits.
func lockSeries(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Series, error) {
	return scanSeries(tx.QueryRow(ctx, `SELECT `+seriesCols+` FROM competition_series WHERE id = $1 FOR NO KEY UPDATE`, id))
}

// holdSeries keeps the Series as it is until tx, which puts a Competition into
// it, ends. So is the one the Competition comes from, nil for none: both in the
// order of their ids, as everybody takes several.
func holdSeries(ctx context.Context, tx pgx.Tx, id uuid.UUID, from *uuid.UUID) error {
	held, err := collectIDs(ctx, tx, `SELECT id FROM competition_series
		WHERE id = $1 AND archived_at IS NULL OR id = $2 ORDER BY id FOR SHARE`, id, from)
	if err == nil && !slices.Contains(held, id) {
		return ErrSeriesNotFound
	}
	return err
}

// holdOwnSeries keeps the Series the Competition is in, if it is in one, as it
// is until tx, which changes how the Competition is scored, ends.
func holdOwnSeries(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM competition_series WHERE id = (SELECT series_id FROM competitions WHERE id = $1) FOR SHARE`, competitionID)
	return err
}

// scoredInSeries is ErrSeriesAddsScores when one of the list cannot be in its
// Series, which tx holds.
func scoredInSeries(ctx context.Context, tx pgx.Tx, list []Competition) error {
	if err := errors.Join(seriesOf(ctx, tx, list), stagesOf(ctx, tx, list)); err != nil {
		return err
	}
	if slices.ContainsFunc(list, Competition.breaksSeries) {
		return ErrSeriesAddsScores
	}
	return nil
}

// changeSeries runs change on the locked Series, which writes it and names the
// fields it changed, and records them; nothing changed is no row.
func (s *PostgresStore) changeSeries(ctx context.Context, id uuid.UUID, by audit.Actor, change func(pgx.Tx, Series) ([]string, error)) (Series, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := lockSeries(ctx, tx, id)
		if err != nil {
			return err
		}
		if old.ArchivedAt != nil {
			return ErrNotFound
		}
		fields, err := change(tx, old)
		if err != nil || len(fields) == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE competition_series SET updated_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.RecordSeries(ctx, tx, id, audit.Updated, by, audit.Data{Fields: fields})
	})
	if err != nil {
		return Series{}, writeErr(err)
	}
	return s.GetSeries(ctx, id)
}

func (s *PostgresStore) UpdateSeries(ctx context.Context, id uuid.UUID, in SeriesInput, by audit.Actor) (Series, error) {
	return s.changeSeries(ctx, id, by, func(tx pgx.Tx, old Series) ([]string, error) {
		sr, fields, err := in.apply(old)
		if err != nil {
			return nil, err
		}
		rankPoints, err := pointsJSON(sr.RankPoints)
		if err != nil {
			return nil, err
		}
		presets, err := pointsJSON(sr.ScorePresets)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `
			UPDATE competition_series SET slug = $2, name = $3, aggregation = $4, best_n = $5, rank_points = $6, tie_rule = $7,
				score_presets = $8, public = $9
			WHERE id = $1`, id, sr.Slug, sr.Name, sr.Aggregation, sr.BestN, rankPoints, sr.TieRule, presets, sr.Public)
		if err != nil || !slices.Contains(fields, "aggregation") {
			return fields, err
		}
		// Read with the new rule. An archived one may come back, and one that
		// its Event cancelled; one cancelled on its own does not, and can
		// neither be scored otherwise nor taken out.
		rows, err := tx.Query(ctx, `SELECT `+competitionCols+` FROM competitions
			WHERE series_id = $1 AND (status <> 'cancelled' OR cancelled_with_event_at IS NOT NULL)`, id)
		if err != nil {
			return nil, err
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Competition, error) { return scanCompetition(row) })
		if err != nil {
			return nil, err
		}
		return fields, scoredInSeries(ctx, tx, list)
	})
}

func (s *PostgresStore) SetSeriesPeriods(ctx context.Context, id uuid.UUID, periods []SeriesPeriod, basedOn *time.Time, by audit.Actor) (Series, error) {
	return s.changeSeries(ctx, id, by, func(tx pgx.Tx, old Series) ([]string, error) {
		if basedOn != nil && !basedOn.Equal(old.UpdatedAt) {
			return nil, ErrSeriesChanged
		}
		if slices.Equal(old.Periods, periods) {
			return nil, nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM competition_series_periods WHERE series_id = $1`, id); err != nil {
			return nil, err
		}
		batch := &pgx.Batch{}
		for _, p := range periods {
			batch.Queue(`INSERT INTO competition_series_periods (id, series_id, slug, name, starts_on, ends_on)
				VALUES ($1, $2, $3, $4, $5::text::date, $6::text::date)`, uuid.New(), id, p.Slug, p.Name, p.StartsOn, p.EndsOn)
		}
		return []string{"periods"}, tx.SendBatch(ctx, batch).Close()
	})
}

func (s *PostgresStore) ArchiveSeries(ctx context.Context, id uuid.UUID, by audit.Actor) error {
	return s.setSeriesArchived(ctx, id, true, by)
}

func (s *PostgresStore) RestoreSeries(ctx context.Context, id uuid.UUID, by audit.Actor) error {
	return s.setSeriesArchived(ctx, id, false, by)
}

func (s *PostgresStore) setSeriesArchived(ctx context.Context, id uuid.UUID, archived bool, by audit.Actor) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := lockSeries(ctx, tx, id)
		if err != nil || (old.ArchivedAt != nil) == archived {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_series SET archived_at = CASE WHEN $2 THEN now() END,
				archived_by = CASE WHEN $2 THEN $3::uuid END, updated_at = now()
			WHERE id = $1`, id, archived, by.ID); err != nil {
			return err
		}
		kind := audit.Restored
		if archived {
			kind = audit.Archived
		}
		return audit.RecordSeries(ctx, tx, id, kind, by, audit.Data{})
	}))
}

func (s *PostgresStore) SeriesHistory(ctx context.Context, id uuid.UUID) ([]HistoryEvent, error) {
	return s.history(ctx, "series_id", id)
}

func (s *PostgresStore) SetSeries(ctx context.Context, competitionID uuid.UUID, from, seriesID *uuid.UUID, by audit.Actor) (Competition, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := lockCompetition(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		if old.ArchivedAt != nil {
			return ErrNotFound
		}
		if old.Status == StatusCancelled {
			return ErrStatus
		}
		if sameSeries(old.SeriesID, seriesID) {
			return nil
		}
		if !sameSeries(old.SeriesID, from) {
			return errSeriesMoved
		}
		if seriesID != nil {
			if err := holdSeries(ctx, tx, *seriesID, old.SeriesID); err != nil {
				return err
			}
			to := old
			to.SeriesID = seriesID
			if err := scoredInSeries(ctx, tx, []Competition{to}); err != nil {
				return err
			}
		}
		if old.SeriesID != nil {
			// Its marks go with it: what they hide in the others is marked there.
			rounds, err := collectIDs(ctx, tx, `SELECT id FROM competitions WHERE series_id = $1`, old.SeriesID)
			if err != nil {
				return err
			}
			if err := keepSeriesNames(ctx, tx, rounds...); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE competitions SET series_id = $2, updated_at = now() WHERE id = $1`, competitionID, seriesID); err != nil {
			return err
		}
		if err := keepSeriesNames(ctx, tx, competitionID); err != nil {
			return err
		}
		if old.SeriesID != nil {
			if err := audit.Record(ctx, tx, competitionID, audit.SeriesDetached, by, audit.Data{SeriesID: old.SeriesID}); err != nil {
				return err
			}
		}
		if seriesID == nil {
			return nil
		}
		return audit.Record(ctx, tx, competitionID, audit.SeriesAttached, by, audit.Data{SeriesID: seriesID})
	})
	if err != nil {
		return Competition{}, writeErr(err)
	}
	return s.Get(ctx, competitionID)
}

// seriesOf fills what each Competition of list has of its Series.
func seriesOf(ctx context.Context, q querier, list []Competition) error {
	index := map[uuid.UUID][]int{}
	ids := []uuid.UUID{}
	for i, c := range list {
		if c.SeriesID != nil {
			index[*c.SeriesID] = append(index[*c.SeriesID], i)
			ids = append(ids, *c.SeriesID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `SELECT id, owner_team, score_presets, archived_at IS NOT NULL, aggregation FROM competition_series WHERE id = ANY($1)`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var team string
		var raw []byte
		var archived bool
		var aggregation string
		if err := rows.Scan(&id, &team, &raw, &archived, &aggregation); err != nil {
			return err
		}
		var presets []scoring.Points
		if err := json.Unmarshal(raw, &presets); err != nil {
			return err
		}
		for _, i := range index[id] {
			list[i].ScorePresets, list[i].seriesTeam, list[i].seriesArchived, list[i].seriesAggregation = presets, team, archived, aggregation
		}
	}
	return rows.Err()
}

func (s *PostgresStore) Rounds(ctx context.Context, seriesID uuid.UUID) ([]Round, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.event_id, c.name, e.start_date, e.season_id, r.version, r.published_at, c.public_results, r.id
		FROM competitions c
		JOIN events e ON e.id = c.event_id
		JOIN LATERAL (
			SELECT id, version, published_at FROM competition_results
			WHERE competition_id = c.id ORDER BY version DESC LIMIT 1
		) r ON true
		WHERE c.series_id = $1 AND c.archived_at IS NULL AND c.status <> 'cancelled'
		  AND e.status = 'published' AND e.archived_at IS NULL
		ORDER BY e.start_date NULLS LAST, c.created_at, c.id`, seriesID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Round, error) {
		var r Round
		err := row.Scan(&r.CompetitionID, &r.EventID, &r.Name, &r.StartsAt, &r.SeasonID, &r.Version, &r.PublishedAt, &r.PublicResults, &r.resultID)
		return r, err
	})
}

func (s *PostgresStore) roundRows(ctx context.Context, rounds []Round) ([][]roundRow, error) {
	out := make([][]roundRow, len(rounds))
	index := make(map[uuid.UUID]int, len(rounds))
	ids := make([]uuid.UUID, len(rounds))
	for i, r := range rounds {
		index[r.resultID], ids[i] = i, r.resultID
	}
	rows, err := s.pool.Query(ctx, `
		SELECT w.result_id, w.entrant_id, w.rank, COALESCE(w.display_name, ''), `+nameStateSQL+`, w.score, w.awards,
			n.kind, held.owner_id, COALESCE(held.guest_email, '')
		FROM competition_result_rows w
		JOIN competition_entrants n ON n.id = w.entrant_id
		LEFT JOIN LATERAL (
			SELECT t.owner_id, t.guest_email FROM competition_entrant_members m
			JOIN tickets t ON t.id = m.ticket_id WHERE m.entrant_id = n.id LIMIT 1
		) held ON n.kind = 'individual'
		WHERE w.result_id = ANY($1) ORDER BY w.result_id, w.position`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type read struct {
		ResultRow
		result      uuid.UUID
		kind, email string
		owner       *uuid.UUID
	}
	list := []read{}
	for rows.Next() {
		var row read
		var name string
		var score int64
		var awards []byte
		if err := rows.Scan(&row.result, &row.EntrantID, &row.Rank, &name, &row.NameState, &score, &awards, &row.kind, &row.owner, &row.email); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(awards, &row.Awards); err != nil {
			return nil, err
		}
		row.Score = scoring.Points(score)
		row.showName(name)
		list = append(list, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	competitions := make([]uuid.UUID, len(rounds))
	for i, r := range rounds {
		competitions[i] = r.CompetitionID
	}
	hidden, err := hiddenInSeries(ctx, s.pool, competitions...)
	if err != nil {
		return nil, err
	}
	for _, row := range list {
		row.NameHiddenInSeries = hidden.person(row.EntrantID)
		out[index[row.result]] = append(out[index[row.result]], newRoundRow(row.ResultRow, row.kind, personKey(row.kind, row.ResultRow, row.owner, row.email)))
	}
	return out, nil
}
