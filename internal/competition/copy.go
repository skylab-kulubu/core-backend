package competition

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

// CopyForEvent copies the source Event's current Competitions and their
// stages into the copy Event, inside the caller's transaction (event copy;
// copying one Competition into another Event is to use it too). A copied Competition starts as a draft with
// its name, description, entrant mode and whether its results are public;
// each stage keeps its position,
// name, strategy, config and config version, its dates moved by shift, and
// its Items but the archived ones.
// Entrants and their members, submissions, adjustments, results, the
// cancel reason and archived Competitions are not copied. by is who
// copies: the copies' creator when they have an account row, and the actor
// of their lifecycle record's first row.
func CopyForEvent(ctx context.Context, tx pgx.Tx, source, copy uuid.UUID, shift func(time.Time) time.Time, by *uuid.UUID) error {
	rows, err := tx.Query(ctx, `
		SELECT id, name, description, entrant_mode, public_results FROM competitions
		WHERE event_id = $1 AND archived_at IS NULL
		ORDER BY created_at, id`, source)
	if err != nil {
		return err
	}
	competitions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Competition, error) {
		var c Competition
		err := row.Scan(&c.ID, &c.Name, &c.Description, &c.EntrantMode, &c.PublicResults)
		return c, err
	})
	if err != nil {
		return err
	}
	for _, c := range competitions {
		copiedID := uuid.New()
		if _, err := tx.Exec(ctx, `
			INSERT INTO competitions (id, event_id, name, description, entrant_mode, status, public_results, created_by)
			VALUES ($1, $2, $3, $4, $5, 'draft', $6, (SELECT id FROM users WHERE id = $7))`,
			copiedID, copy, c.Name, c.Description, c.EntrantMode, c.PublicResults, by); err != nil {
			return err
		}
		if err := audit.Record(ctx, tx, copiedID, audit.CopiedFrom, audit.Actor{ID: by},
			audit.Data{CompetitionID: &c.ID, EventID: &source}); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT id, position, name, strategy, config, config_version, starts_at, ends_at
			FROM competition_stages WHERE competition_id = $1 ORDER BY position`, c.ID)
		if err != nil {
			return err
		}
		stages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Stage, error) {
			var st Stage
			err := row.Scan(&st.ID, &st.Position, &st.Name, &st.Strategy, &st.Config, &st.ConfigVersion, &st.StartsAt, &st.EndsAt)
			return st, err
		})
		if err != nil {
			return err
		}
		for _, st := range stages {
			copiedStage := uuid.New()
			if _, err := tx.Exec(ctx, `
				INSERT INTO competition_stages (id, competition_id, position, name, strategy, config, config_version, starts_at, ends_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				copiedStage, copiedID, st.Position, st.Name, st.Strategy, []byte(st.Config), st.ConfigVersion,
				moved(st.StartsAt, shift), moved(st.EndsAt, shift)); err != nil {
				return err
			}
			if err := copyItems(ctx, tx, st.ID, copiedStage); err != nil {
				return err
			}
		}
	}
	return nil
}

func moved(t *time.Time, shift func(time.Time) time.Time) *time.Time {
	if t == nil {
		return nil
	}
	m := shift(*t)
	return &m
}
