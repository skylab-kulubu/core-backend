package competition

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// stagesOf reads the list's Stages without their Items: the ones that count,
// in order and numbered from 1, each with who is in it.
func stagesOf(ctx context.Context, q querier, list []Competition) error {
	ids := make([]uuid.UUID, len(list))
	index := make(map[uuid.UUID]int, len(list))
	for i, c := range list {
		ids[i], index[c.ID] = c.ID, i
	}
	rows, err := q.Query(ctx, `SELECT `+stageCols+` FROM competition_stages
		WHERE competition_id = ANY($1) AND archived_at IS NULL ORDER BY competition_id, position`, ids)
	if err != nil {
		return err
	}
	stages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Stage, error) { return scanStage(row) })
	if err != nil {
		return err
	}
	var several []uuid.UUID
	for _, st := range stages {
		c := &list[index[st.CompetitionID]]
		st.Position = len(c.Stages) + 1
		c.Stages = append(c.Stages, st)
		if st.Position == 2 {
			several = append(several, c.ID)
			c.showComposite()
		}
	}
	if len(several) == 0 {
		return nil
	}
	rows, err = q.Query(ctx, `
		SELECT a.competition_id, a.to_stage_id, a.recorded_at, a.revoked_at,
			ARRAY(SELECT e.entrant_id FROM competition_advancement_entrants e WHERE e.advancement_id = a.id AND a.revoked_at IS NULL)
		FROM competition_advancements a
		JOIN competition_stages st ON st.id = a.to_stage_id AND st.archived_at IS NULL
		WHERE a.competition_id = ANY($1)`, several)
	if err != nil {
		return err
	}
	var a Advancement
	_, err = pgx.ForEachRow(rows, []any{&a.CompetitionID, &a.ToStageID, &a.RecordedAt, &a.RevokedAt, &a.EntrantIDs}, func() error {
		c := &list[index[a.CompetitionID]]
		at, err := c.stageAt(a.ToStageID)
		if err != nil {
			return err
		}
		st := &c.Stages[at]
		st.into = append(st.into, Advancement{RecordedAt: a.RecordedAt, RevokedAt: a.RevokedAt})
		if a.RevokedAt == nil {
			st.advanced = advancedTo(st.ID, []Advancement{a}, time.Time{})
		}
		return nil
	})
	return err
}

// readAdvanced fills who is in the Stage; nothing for the first one, which has
// everybody.
func readAdvanced(ctx context.Context, q querier, st *Stage) error {
	if st.Position <= 1 {
		return nil
	}
	ids, err := collectIDs(ctx, q, `
		SELECT e.entrant_id FROM competition_advancements a
		JOIN competition_advancement_entrants e ON e.advancement_id = a.id
		WHERE a.to_stage_id = $1 AND a.revoked_at IS NULL`, st.ID)
	if err != nil {
		return err
	}
	st.advanced = make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		st.advanced[id] = true
	}
	return nil
}

func (s *PostgresStore) Advancements(ctx context.Context, competitionID uuid.UUID) ([]Advancement, error) {
	return queryAdvancements(ctx, s.pool, competitionID)
}

// queryAdvancements are the Competition's, the latest first. An Advancement's
// Entrants keep the order they were written in.
func queryAdvancements(ctx context.Context, q querier, competitionID uuid.UUID) ([]Advancement, error) {
	rows, err := q.Query(ctx, `
		SELECT a.id, a.competition_id, a.stage_id, a.to_stage_id, a.rule, a.top_n, a.threshold,
			ARRAY(SELECT e.entrant_id FROM competition_advancement_entrants e WHERE e.advancement_id = a.id ORDER BY e.position),
			a.reason, a.recorded_at, a.recorded_by, COALESCE(a.actor_basis, ''),
			a.revoked_at, a.revoked_by, COALESCE(a.revoke_reason, ''), COALESCE(a.revoked_basis, '')
		FROM competition_advancements a WHERE a.competition_id = $1 ORDER BY a.recorded_at DESC, a.id`, competitionID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Advancement, error) {
		var a Advancement
		err := row.Scan(&a.ID, &a.CompetitionID, &a.StageID, &a.ToStageID, &a.Rule, &a.N, &a.Threshold, &a.EntrantIDs,
			&a.Reason, &a.RecordedAt, &a.RecordedBy, &a.Basis, &a.RevokedAt, &a.RevokedBy, &a.RevokeReason, &a.RevokedBasis)
		return a, err
	})
}

func (s *PostgresStore) ChangeStages(ctx context.Context, competitionID uuid.UUID, by audit.Actor, change StagesChange) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := lockCompetition(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		if c.ArchivedAt != nil {
			return ErrNotFound
		}
		if err := holdOwnSeries(ctx, tx, competitionID); err != nil {
			return err
		}
		list, err := withRelated(ctx, tx, []Competition{c})
		if err != nil {
			return err
		}
		l, err := queryLedger(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		past, err := queryAdvancements(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		w, err := change(list[0], l.organizers(), past)
		if err != nil || w.Kind == "" {
			return err
		}
		if err := writeStages(ctx, tx, competitionID, w); err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, w.Kind, by, w.Data)
	}))
}

func writeStages(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, w StagesWrite) error {
	if st := w.Add; st != nil {
		// An archived Stage keeps its place, so the new one is not only after
		// the ones that count.
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_stages (id, competition_id, position, name, strategy, config, config_version, starts_at, ends_at, weight)
			VALUES ($1, $2, (SELECT max(position) + 1 FROM competition_stages WHERE competition_id = $2), $3, $4, $5, $6, $7, $8, $9)`,
			st.ID, competitionID, st.Name, st.Strategy, []byte(st.Config), st.ConfigVersion, st.StartsAt, st.EndsAt, st.Weight); err != nil {
			return err
		}
	}
	if w.Archive != nil {
		if _, err := tx.Exec(ctx, `UPDATE competition_stages SET archived_at = now(), weight = NULL, updated_at = now() WHERE id = $1`, *w.Archive); err != nil {
			return err
		}
	}
	if w.Composite != nil {
		if err := writeComposite(ctx, tx, competitionID, *w.Composite, w.Weights); err != nil {
			return err
		}
	}
	if a := w.Revoke; a != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE competition_advancements SET revoked_at = clock_timestamp(), revoked_by = (SELECT id FROM users WHERE id = $2),
				revoke_reason = $3, revoked_basis = NULLIF($4, '')
			WHERE id = $1`, a.ID, a.RevokedBy, a.RevokeReason, a.RevokedBasis); err != nil {
			return err
		}
	}
	if a := w.Advance; a != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_advancements (id, competition_id, stage_id, to_stage_id, rule, top_n, threshold, reason, recorded_at, recorded_by, actor_basis)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, clock_timestamp(), (SELECT id FROM users WHERE id = $9), NULLIF($10, ''))`,
			a.ID, competitionID, a.StageID, a.ToStageID, a.Rule, a.N, a.Threshold, a.Reason, a.RecordedBy, a.Basis); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_advancement_entrants (advancement_id, competition_id, entrant_id, position)
			SELECT $1, $2, id, n FROM unnest($3::uuid[]) WITH ORDINALITY AS e (id, n)`, a.ID, competitionID, a.EntrantIDs); err != nil {
			return err
		}
	}
	return nil
}

// writeComposite writes the rule and every Stage's weight; the last Stage's own
// ranking is written as no rule.
func writeComposite(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, rule Composite, weights map[uuid.UUID]scoring.Points) error {
	stored := &rule
	if rule.Kind == scoring.LastStage {
		stored = nil
	}
	if _, err := tx.Exec(ctx, `UPDATE competitions SET composite = $2, updated_at = now() WHERE id = $1`, competitionID, stored); err != nil {
		return err
	}
	ids, values := []uuid.UUID{}, []int64{}
	for id, weight := range weights {
		ids, values = append(ids, id), append(values, int64(weight))
	}
	_, err := tx.Exec(ctx, `
		UPDATE competition_stages st SET weight = (SELECT w.weight FROM unnest($2::uuid[], $3::bigint[]) AS w (id, weight) WHERE w.id = st.id)
		WHERE st.competition_id = $1 AND st.archived_at IS NULL`, competitionID, ids, values)
	return err
}
