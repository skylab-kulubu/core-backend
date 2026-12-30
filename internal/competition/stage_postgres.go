package competition

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// queryItems are the Items of the Stages, the archived ones included, each
// Stage's in order.
func queryItems(ctx context.Context, q querier, stageIDs []uuid.UUID) (map[uuid.UUID][]Item, error) {
	rows, err := q.Query(ctx, `
		SELECT id, stage_id, position, key, name, config, archived_at, created_at, updated_at
		FROM competition_items WHERE stage_id = ANY($1) ORDER BY stage_id, position, created_at, id`, stageIDs)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Item, error) {
		var i Item
		err := row.Scan(&i.ID, &i.StageID, &i.Position, &i.Key, &i.Name, &i.Config, &i.ArchivedAt, &i.CreatedAt, &i.UpdatedAt)
		return i, err
	})
	out := map[uuid.UUID][]Item{}
	for _, i := range items {
		out[i.StageID] = append(out[i.StageID], i)
	}
	return out, err
}

// itemsOf reads the Items of the list's Stages that are scored by them.
func itemsOf(ctx context.Context, q querier, list []Competition) error {
	var ids []uuid.UUID
	for _, c := range list {
		for _, st := range c.Stages {
			if st.takesItems() {
				ids = append(ids, st.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	items, err := queryItems(ctx, q, ids)
	if err != nil {
		return err
	}
	for _, c := range list {
		for i := range c.Stages {
			c.Stages[i].items = items[c.Stages[i].ID]
		}
	}
	return nil
}

// queryStage is the Competition's Stage with its Items, whatever its
// strategy.
func queryStage(ctx context.Context, q querier, competitionID, stageID uuid.UUID) (Stage, error) {
	st, err := scanStage(q.QueryRow(ctx, `SELECT `+stageCols+` FROM competition_stages WHERE id = $2 AND competition_id = $1 AND archived_at IS NULL`,
		competitionID, stageID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Stage{}, ErrStageNotFound
	}
	if err != nil {
		return Stage{}, err
	}
	if err := readAdvanced(ctx, q, &st); err != nil {
		return Stage{}, err
	}
	items, err := queryItems(ctx, q, []uuid.UUID{stageID})
	st.items = items[stageID]
	return st, err
}

// takesScores is the Stage with who is in it, and nothing else of it:
// ErrStageNotManual when it is not scored by typed in scores any more, and
// ErrUnknownStage when it is archived. Both change under the Competition's
// row, which the caller holds.
func takesScores(ctx context.Context, tx pgx.Tx, stageID uuid.UUID) (Stage, error) {
	st := Stage{ID: stageID}
	err := tx.QueryRow(ctx, `SELECT strategy, position FROM competition_stages WHERE id = $1 AND archived_at IS NULL`, stageID).Scan(&st.Strategy, &st.Position)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stage{}, ErrUnknownStage
	}
	if err != nil {
		return Stage{}, err
	}
	if st.Strategy != scoring.SourceManual {
		return Stage{}, ErrStageNotManual
	}
	return st, readAdvanced(ctx, tx, &st)
}

func (s *PostgresStore) Items(ctx context.Context, competitionID, stageID uuid.UUID) ([]Item, error) {
	st, err := queryStage(ctx, s.pool, competitionID, stageID)
	if err != nil {
		return nil, err
	}
	return append([]Item{}, st.items...), nil
}

func (s *PostgresStore) ChangeStage(ctx context.Context, competitionID, stageID uuid.UUID, by audit.Actor, change StageChange) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := lockCompetition(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		if c.ArchivedAt != nil {
			return ErrNotFound
		}
		if !allowed(c.Status, scoreStatuses) {
			return ErrStatus
		}
		if err := holdOwnSeries(ctx, tx, competitionID); err != nil {
			return err
		}
		list := []Competition{c}
		if err := errors.Join(seriesOf(ctx, tx, list), stagesOf(ctx, tx, list)); err != nil {
			return err
		}
		old, err := queryStage(ctx, tx, competitionID, stageID)
		if err != nil {
			return err
		}
		var ledger stageLedger
		if ledger.entries, err = queryEntries(ctx, tx, competitionID); err != nil {
			return err
		}
		if ledger.judged, err = queryJudgedScores(ctx, tx, competitionID); err != nil {
			return err
		}
		if ledger.predictions, err = queryPredictions(ctx, tx, `p.stage_id = $1 ORDER BY p.submitted_at, p.id`, stageID); err != nil {
			return err
		}
		st := old
		st.items = append([]Item{}, old.items...)
		changed, err := change(list[0], &st, ledger)
		if err != nil || len(changed) == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_stages SET strategy = $2, config = $3, config_version = $4, starts_at = $5, ends_at = $6,
				visibility = $7, freeze_at = $8, name = $9, updated_at = now()
			WHERE id = $1`, stageID, st.Strategy, []byte(st.Config), st.ConfigVersion, st.StartsAt, st.EndsAt, st.Visibility, st.FreezeAt, st.Name); err != nil {
			return err
		}
		if keepsPast(old, st, ledger.entries) {
			if err := keepPast(ctx, tx, old); err != nil {
				return err
			}
		}
		if err := writeItems(ctx, tx, old.items, st.items); err != nil {
			return err
		}
		for _, data := range changed {
			if err := audit.Record(ctx, tx, competitionID, audit.Updated, by, data); err != nil {
				return err
			}
		}
		return nil
	}))
}

// writeItems turns the old list into items, numbered in their order, and
// writes only what differs. No Item is ever taken off the list.
func writeItems(ctx context.Context, tx pgx.Tx, old, items []Item) error {
	batch := &pgx.Batch{}
	for i, item := range items {
		item.Position = i + 1
		at := itemIndex(old, item.ID)
		if at < 0 {
			batch.Queue(`INSERT INTO competition_items (id, stage_id, position, key, name, config) VALUES ($1, $2, $3, $4, $5, $6)`,
				item.ID, item.StageID, item.Position, item.Key, item.Name, []byte(item.Config))
		} else if !item.sameRow(old[at]) {
			batch.Queue(`
				UPDATE competition_items SET position = $2, key = $3, name = $4, config = $5, archived_at = $6, updated_at = now()
				WHERE id = $1`, item.ID, item.Position, item.Key, item.Name, []byte(item.Config), item.ArchivedAt)
		}
	}
	return tx.SendBatch(ctx, batch).Close()
}

// copyItems gives the copied Stage the source's live Items.
func copyItems(ctx context.Context, tx pgx.Tx, source, copied uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO competition_items (id, stage_id, position, key, name, config)
		SELECT gen_random_uuid(), $2, row_number() OVER (ORDER BY position, created_at, id), key, name, config
		FROM competition_items WHERE stage_id = $1 AND archived_at IS NULL`, source, copied)
	return err
}

func (s *PostgresStore) AddVerdict(ctx context.Context, w VerdictWrite) (Entry, error) {
	var out Entry
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Alone: the Stage's setting stays as it is read here, and of two
		// requests with one key the second finds the first one's row.
		c, err := lockCompetition(ctx, tx, w.CompetitionID)
		if err != nil {
			return err
		}
		if c.ArchivedAt != nil {
			return ErrNotFound
		}
		if w.RequestHash != "" {
			rows, err := tx.Query(ctx, `SELECT `+entryCols+` FROM competition_submissions
				WHERE competition_id = $1 AND recorded_by = $2 AND request_hash = $3 LIMIT 2`, w.CompetitionID, w.Actor, w.RequestHash)
			if err != nil {
				return err
			}
			written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) { return scanEntry(row) })
			if err != nil {
				return err
			}
			// Its first answer may have been lost, and the Competition
			// changed since.
			if prior, found, err := w.prior(written); err != nil || found {
				out = prior
				return err
			}
		}
		if err := lockToWrite(ctx, tx, w.CompetitionID, scoreStatuses, &w.EntrantID); err != nil {
			return err
		}
		stage, err := queryStage(ctx, tx, w.CompetitionID, w.StageID)
		if err != nil {
			return err
		}
		if err := w.check(c.Status, stage); err != nil {
			return err
		}
		if w.RestoresID != nil {
			ledger, err := queryEntries(ctx, tx, w.CompetitionID)
			if err != nil {
				return err
			}
			if isBack(ledger, *w.RestoresID) {
				return ErrConflict
			}
		}
		at, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		var subtasks []int64
		for _, p := range w.Subtasks {
			subtasks = append(subtasks, int64(p))
		}
		out, err = scanEntry(tx.QueryRow(ctx, `
			INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, item_id, verdict, occurred_at, recorded_by,
				actor_basis, request_hash, restores_id, restore_reason, subtasks, recorded_at)
			VALUES ($1, $2, $3, $4, 'manual', $5, $6, $7, $8, NULLIF($9, ''), NULLIF($10, ''), $11, NULLIF($12, ''), $13, $14)
			RETURNING `+entryCols,
			uuid.New(), w.CompetitionID, w.StageID, w.EntrantID, w.ItemID, string(w.Verdict), w.OccurredAt, w.Actor,
			w.Basis, w.RequestHash, w.RestoresID, w.Reason, subtasks, at))
		return err
	})
	if err != nil {
		return Entry{}, writeErr(err)
	}
	return out, nil
}
