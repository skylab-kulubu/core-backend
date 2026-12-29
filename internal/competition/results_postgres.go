package competition

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// latestResults are the last published versions of the Competitions that
// have one.
func latestResults(ctx context.Context, q querier, ids []uuid.UUID) (map[uuid.UUID]*LatestResult, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT ON (competition_id) competition_id, version, published_at, standings_hash
		FROM competition_results WHERE competition_id = ANY($1)
		ORDER BY competition_id, version DESC`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]*LatestResult{}
	for rows.Next() {
		var id uuid.UUID
		var latest LatestResult
		if err := rows.Scan(&id, &latest.Version, &latest.PublishedAt, &latest.standingsHash); err != nil {
			return nil, err
		}
		latest.names = map[uuid.UUID]string{}
		out[id] = &latest
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	names, err := q.Query(ctx, `
		SELECT r.competition_id, w.named, w.display_name FROM (
			SELECT result_id, entrant_id AS named, display_name, name_state FROM competition_result_rows
			UNION ALL
			SELECT result_id, ticket_id, display_name, name_state FROM competition_result_members
		) w
		JOIN competition_results r ON r.id = w.result_id
		WHERE r.competition_id = ANY($1) AND w.name_state = 'shown'
		  AND r.version = (SELECT max(l.version) FROM competition_results l WHERE l.competition_id = r.competition_id)`, ids)
	if err != nil {
		return nil, err
	}
	defer names.Close()
	for names.Next() {
		var id, named uuid.UUID
		var name string
		if err := names.Scan(&id, &named, &name); err != nil {
			return nil, err
		}
		if latest := out[id]; latest != nil {
			latest.names[named] = name
		}
	}
	return out, names.Err()
}

// lockToPublish holds the Competition alone, for a publication within tx, and
// returns it with its Stages and last version. Then its Series and the
// Tickets of its Entrants: a person's erasure holds those too before it takes
// their name off the published results, so it either has cleared the name that
// is published here or finds it.
func lockToPublish(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Competition, error) {
	c, err := lockCompetition(ctx, tx, id)
	if err != nil {
		return Competition{}, err
	}
	if c.ArchivedAt != nil || !allowed(c.Status, publishStatuses) {
		return Competition{}, ErrStatus
	}
	for _, sql := range []string{
		`SELECT 1 FROM competition_series WHERE id = (SELECT series_id FROM competitions WHERE id = $1) FOR SHARE`,
		`SELECT 1 FROM tickets
		WHERE id IN (SELECT ticket_id FROM competition_entrant_members WHERE competition_id = $1)
		ORDER BY id FOR SHARE`,
	} {
		if _, err := tx.Exec(ctx, sql, id); err != nil {
			return Competition{}, err
		}
	}
	list, err := withRelated(ctx, tx, []Competition{c})
	if err != nil {
		return Competition{}, err
	}
	return list[0], nil
}

func queryLedger(ctx context.Context, q querier, competitionID uuid.UUID) (l stageLedger, err error) {
	if l.entrants, err = queryEntrants(ctx, q, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.entries, err = queryEntries(ctx, q, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.adjustments, err = queryAdjustments(ctx, q, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.awards, err = queryAwards(ctx, q, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.judged, err = queryJudgedScores(ctx, q, competitionID); err != nil {
		return stageLedger{}, err
	}
	if l.predictions, err = queryPredictions(ctx, q, `p.competition_id = $1 ORDER BY p.submitted_at, p.id`, competitionID); err != nil {
		return stageLedger{}, err
	}
	return l, nil
}

func (s *PostgresStore) Publish(ctx context.Context, p Publication) (Result, error) {
	version := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := lockToPublish(ctx, tx, p.CompetitionID)
		if err != nil {
			return err
		}
		l, err := queryLedger(ctx, tx, c.ID)
		if err != nil {
			return err
		}
		d, err := l.organizers().draft(c)
		if err != nil {
			return err
		}
		if err := d.refuse(p, c.LatestResult); err != nil {
			return err
		}
		version = nextVersion(c.LatestResult)
		if err := insertResult(ctx, tx, p, version, d); err != nil {
			return err
		}
		if err := keepSeriesNames(ctx, tx, c.ID); err != nil {
			return err
		}
		if err := s.tellPublished(ctx, tx, version, d.rows); err != nil {
			return err
		}
		if c.Status != StatusClosed {
			if _, err := tx.Exec(ctx, `UPDATE competitions SET status = $2, closed_at = `+closedAtSQL+`, updated_at = now() WHERE id = $1`,
				c.ID, string(StatusClosed)); err != nil {
				return err
			}
			if err := audit.Record(ctx, tx, c.ID, audit.Status, p.By,
				audit.Data{From: string(c.Status), To: string(StatusClosed)}); err != nil {
				return err
			}
		}
		return audit.Record(ctx, tx, c.ID, audit.Published, p.By, audit.Data{Version: version, Reason: p.Reason})
	})
	if err != nil {
		return Result{}, writeErr(err)
	}
	return s.Result(ctx, p.CompetitionID, version)
}

// tellPublished queues, in the publication's transaction, that the first
// version is out, one notice for each Entrant of it. A correction tells
// nobody.
func (s *PostgresStore) tellPublished(ctx context.Context, tx pgx.Tx, version int, rows []ResultRow) error {
	if !s.tellResults || version != 1 {
		return nil
	}
	entrants := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		entrants[i] = row.EntrantID
	}
	_, err := mailoutbox.EnqueueAfter(ctx, tx, mailoutbox.KindCompetitionResultPublished, entrants, mailoutbox.RecordNoticeDelay)
	return err
}

func insertResult(ctx context.Context, tx pgx.Tx, p Publication, version int, d draft) error {
	id := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, published_by, actor_basis, reason, standings_hash, composite)
		VALUES ($1, $2, $3, $4, $5, (SELECT id FROM users WHERE id = $6), $7, $8, $9, $10)`,
		id, p.CompetitionID, version, d.stage.ID, d.stage.Strategy, p.By.ID, p.By.Basis, p.Reason, d.standingsHash, d.composite); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	for _, row := range d.rows {
		var name *string
		if row.NameState == NameShown {
			name = &row.DisplayName
		}
		tieKeys := row.tieKeys
		if tieKeys == nil {
			tieKeys = map[scoring.TieRule]int64{}
		}
		keys, err := json.Marshal(tieKeys)
		if err != nil {
			return err
		}
		breakdown, err := json.Marshal(row.ScoreBreakdown)
		if err != nil {
			return err
		}
		awards, err := json.Marshal(row.Awards)
		if err != nil {
			return err
		}
		batch.Queue(`
			INSERT INTO competition_result_rows (result_id, position, rank, entrant_id, display_name, name_state, team_name, score, tie_keys, breakdown, awards)
			VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, $9, $10, $11)`,
			id, row.Position, row.Rank, row.EntrantID, name, row.NameState, row.TeamName, int64(row.Score), keys, breakdown, awards)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return insertResultMembers(ctx, tx, id, d.rows)
}

const resultVersionSQL = `
	SELECT r.id, r.competition_id, r.version, r.stage_id, r.strategy, r.composite, r.published_at, r.published_by, r.actor_basis, r.reason,
		(SELECT count(*) FROM competition_result_rows n WHERE n.result_id = r.id),
		COALESCE(u.account_state, ''), COALESCE(u.first_name, ''), COALESCE(u.last_name, '')
	FROM competition_results r
	LEFT JOIN users u ON u.id = r.published_by
	WHERE r.competition_id = $1`

func scanResultVersion(row pgx.Row) (ResultVersion, error) {
	var v ResultVersion
	var state, first, last string
	err := row.Scan(&v.ID, &v.CompetitionID, &v.Version, &v.StageID, &v.Strategy, &v.Composite, &v.PublishedAt, &v.PublishedBy, &v.Basis, &v.Reason,
		&v.Entrants, &state, &first, &last)
	v.publisher(user.AccountState(state), first, last)
	return v, err
}

func (s *PostgresStore) Results(ctx context.Context, competitionID uuid.UUID) ([]ResultVersion, error) {
	rows, err := s.pool.Query(ctx, resultVersionSQL+` ORDER BY r.version DESC`, competitionID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ResultVersion, error) { return scanResultVersion(row) })
}

func (s *PostgresStore) Result(ctx context.Context, competitionID uuid.UUID, version int) (Result, error) {
	v, err := scanResultVersion(s.pool.QueryRow(ctx, resultVersionSQL+` AND r.version = $2`, competitionID, version))
	if errors.Is(err, pgx.ErrNoRows) {
		return Result{}, ErrNotFound
	}
	if err != nil {
		return Result{}, err
	}
	out := Result{ResultVersion: v}
	out.Rows, err = queryResultRows(ctx, s.pool, v.ID)
	return out, err
}

// nameStateSQL is the state of the name of a competition_result_rows w now:
// see queryResultRows.
const nameStateSQL = `CASE WHEN w.name_state = 'shown' AND EXISTS (
				SELECT 1 FROM competition_entrants e
				JOIN competition_entrant_members m ON m.entrant_id = e.id
				JOIN tickets t ON t.id = m.ticket_id
				JOIN users u ON u.id = t.owner_id
				WHERE e.id = w.entrant_id AND e.kind = 'individual' AND u.account_state <> 'active'
			) THEN 'erased' ELSE w.name_state END`

// queryResultRows are a version's rows in order. The name of a person whose
// account is being deleted already reads as erased: the account's own reads
// show it so too (docs/account-lifecycle.md), and the row loses it when the
// account is anonymized. The scores are read as numbers: a sum may be more
// than one value in a request may be (scoring.MaxPoints).
func queryResultRows(ctx context.Context, q querier, resultID uuid.UUID) ([]ResultRow, error) {
	rows, err := q.Query(ctx, `
		SELECT w.position, w.rank, w.entrant_id, COALESCE(w.display_name, ''),
			`+nameStateSQL+`,
			COALESCE(w.team_name, ''), w.score,
			((w.breakdown -> 'rawScore')::numeric * $2)::bigint, ((w.breakdown -> 'adjustments')::numeric * $2)::bigint,
			w.breakdown - 'rawScore' - 'adjustments', w.awards
		FROM competition_result_rows w WHERE w.result_id = $1 ORDER BY w.position`, resultID, scoring.Scale)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ResultRow, error) {
		var r ResultRow
		var name string
		var breakdown, awards []byte
		if err := row.Scan(&r.Position, &r.Rank, &r.EntrantID, &name, &r.NameState, &r.TeamName, &r.Score, &r.RawScore, &r.Adjustments, &breakdown, &awards); err != nil {
			return r, err
		}
		r.showName(name)
		if err := json.Unmarshal(awards, &r.Awards); err != nil {
			return r, err
		}
		return r, json.Unmarshal(breakdown, &r.ScoreBreakdown)
	})
	if err != nil {
		return nil, err
	}
	if err := readResultMembers(ctx, q, resultID, out); err != nil {
		return nil, err
	}
	of, err := collectIDs(ctx, q, `SELECT competition_id FROM competition_results WHERE id = $1`, resultID)
	if err != nil {
		return nil, err
	}
	hidden, err := hiddenInSeries(ctx, q, of...)
	if err != nil {
		return nil, err
	}
	hidden.markRows(out)
	return out, nil
}

func (s *PostgresStore) HideName(ctx context.Context, in NameHiding) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// A publication holds the same row: it either comes first, and its
		// row is hidden here, or sees the mark.
		if _, err := lockCompetition(ctx, tx, in.CompetitionID); err != nil {
			return err
		}
		var hidden bool
		err := tx.QueryRow(ctx, `SELECT name_hidden FROM competition_entrants WHERE id = $1 AND competition_id = $2 FOR UPDATE`,
			in.EntrantID, in.CompetitionID).Scan(&hidden)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || hidden {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE competition_entrants SET name_hidden = true, updated_at = clock_timestamp() WHERE id = $1`, in.EntrantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_result_rows SET display_name = NULL, name_state = 'hidden'
			WHERE entrant_id = $1 AND name_state = 'shown'`, in.EntrantID); err != nil {
			return err
		}
		return audit.Record(ctx, tx, in.CompetitionID, audit.NameHidden, in.By,
			audit.Data{EntrantID: &in.EntrantID, Reason: in.Reason})
	}))
}
