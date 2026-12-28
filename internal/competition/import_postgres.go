package competition

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

func queryImports(ctx context.Context, q querier, competitionID uuid.UUID) ([]Import, error) {
	rows, err := q.Query(ctx, `
		SELECT i.id, i.competition_id, i.stage_id, i.format, i.file_sha256, i.based_on, i.row_count, i.written_count,
			(SELECT count(*) FROM competition_submissions s WHERE s.import_id = i.id AND s.revoked_at IS NULL),
			i.recorded_at, i.recorded_by, COALESCE(i.actor_basis, ''), COALESCE(i.request_hash, ''),
			i.revoked_at, i.revoked_by, COALESCE(i.revoke_reason, ''), COALESCE(i.revoked_basis, '')
		FROM competition_imports i WHERE i.competition_id = $1 ORDER BY i.recorded_at DESC, i.id`, competitionID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Import, error) {
		var i Import
		err := row.Scan(&i.ID, &i.CompetitionID, &i.StageID, &i.Format, &i.FileSHA256, &i.basedOn, &i.Rows, &i.Written, &i.Live,
			&i.RecordedAt, &i.RecordedBy, &i.Basis, &i.requestHash, &i.RevertedAt, &i.RevertedBy, &i.RevertReason, &i.RevertedBasis)
		return i, err
	})
}

func (s *PostgresStore) Imports(ctx context.Context, competitionID uuid.UUID) ([]Import, error) {
	return queryImports(ctx, s.pool, competitionID)
}

func (s *PostgresStore) AddImport(ctx context.Context, w ImportWrite) (Import, error) {
	out := w.Import
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := lockCompetition(ctx, tx, out.CompetitionID)
		if err != nil {
			return err
		}
		if c.ArchivedAt != nil {
			return ErrNotFound
		}
		state := ImportState{Status: c.Status}
		if state.Imports, err = queryImports(ctx, tx, c.ID); err != nil {
			return err
		}
		if prior, found, err := w.priorImport(state.Imports); err != nil || found {
			out = prior
			return err
		}
		if !allowed(c.Status, scoreStatuses) {
			return ErrStatus
		}
		if state.Stage, err = queryStage(ctx, tx, c.ID, out.StageID); err != nil {
			return err
		}
		if state.Entrants, err = queryEntrants(ctx, tx, c.ID); err != nil {
			return err
		}
		if state.Ledger, err = queryEntries(ctx, tx, c.ID); err != nil {
			return err
		}
		rows, results, err := w.Plan(state)
		if err != nil {
			return err
		}
		out.Rows, out.Written, out.Live = results, len(rows), len(rows)
		if out.RecordedAt, err = writtenAt(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_imports (id, competition_id, stage_id, format, file_sha256, based_on, row_count, written_count,
				recorded_by, actor_basis, request_hash, recorded_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, ''), NULLIF($11, ''), $12)`,
			out.ID, out.CompetitionID, out.StageID, string(out.Format), out.FileSHA256, out.basedOn, out.Rows, out.Written,
			out.RecordedBy, out.Basis, out.requestHash, out.RecordedAt); err != nil {
			return err
		}
		if err := insertImported(ctx, tx, out, rows); err != nil {
			return err
		}
		return audit.Record(ctx, tx, c.ID, audit.ResultsImported, w.By, audit.Data{ImportID: &out.ID, StageID: &out.StageID, Rows: out.Written})
	})
	if err != nil {
		return Import{}, writeErr(err)
	}
	return out, nil
}

// insertImported writes the rows in one statement: a gym's submissions are
// thousands. occurred_at tells them apart; those of one moment are ordered by
// their id, which means nothing, as two typed in together.
func insertImported(ctx context.Context, tx pgx.Tx, i Import, rows []Entry) error {
	var basis *string
	if i.Basis != "" {
		basis = &i.Basis
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"competition_submissions"},
		[]string{"id", "competition_id", "stage_id", "entrant_id", "source", "import_id", "value", "external_rank", "item_id", "verdict",
			"occurred_at", "recorded_at", "recorded_by", "actor_basis"},
		pgx.CopyFromSlice(len(rows), func(at int) ([]any, error) {
			row := rows[at]
			var value *int64
			if row.Points != nil {
				value = new(int64(*row.Points))
			}
			var verdict *string
			if row.Verdict != "" {
				verdict = new(string(row.Verdict))
			}
			return []any{uuid.New(), i.CompetitionID, i.StageID, row.EntrantID, scoring.SourceImport(i.ID), i.ID, value, row.ExternalRank, row.ItemID, verdict,
				row.OccurredAt, i.RecordedAt, i.RecordedBy, basis}, nil
		}))
	return err
}

func (s *PostgresStore) RevertImport(ctx context.Context, competitionID, importID uuid.UUID, by audit.Actor, reason string) (Import, error) {
	var out Import
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockAlone(ctx, tx, competitionID, scoreStatuses); err != nil {
			return err
		}
		var reverted bool
		err := tx.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM competition_imports WHERE id = $1 AND competition_id = $2`,
			importID, competitionID).Scan(&reverted)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrImportNotFound
		case err != nil:
			return err
		case reverted:
			return ErrImportReverted
		}
		at, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_imports SET revoked_at = $5, revoked_by = $2, revoked_basis = NULLIF($3, ''), revoke_reason = $4
			WHERE id = $1`, importID, by.ID, by.Basis, reason, at); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE competition_submissions SET revoked_at = $5, revoked_by = $2, revoked_basis = NULLIF($3, ''), revoke_reason = $4
			WHERE import_id = $1 AND revoked_at IS NULL`, importID, by.ID, by.Basis, reason, at)
		if err != nil {
			return err
		}
		imports, err := queryImports(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		out = importByID(imports, importID)
		return audit.Record(ctx, tx, competitionID, audit.ImportReverted, by,
			audit.Data{ImportID: &importID, StageID: &out.StageID, Rows: int(tag.RowsAffected()), Reason: reason})
	})
	if err != nil {
		return Import{}, writeErr(err)
	}
	return out, nil
}

func importByID(imports []Import, id uuid.UUID) Import {
	for _, i := range imports {
		if i.ID == id {
			return i
		}
	}
	return Import{}
}
