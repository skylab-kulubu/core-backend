package competition

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

// keepPast keeps how the Stage was scored, with its Items, until now.
func keepPast(ctx context.Context, tx pgx.Tx, old Stage) error {
	items, err := json.Marshal(append([]Item{}, old.items...))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO competition_stage_past_settings (id, stage_id, config_version, strategy, config, starts_at, ends_at, items)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		uuid.New(), old.ID, old.ConfigVersion, old.Strategy, []byte(old.Config), old.StartsAt, old.EndsAt, items)
	return err
}

func (s *PostgresStore) Past(ctx context.Context, competitionID uuid.UUID) (Past, error) {
	return queryPast(ctx, s.pool, competitionID)
}

func queryPast(ctx context.Context, q querier, competitionID uuid.UUID) (Past, error) {
	rows, err := q.Query(ctx, `
		SELECT p.stage_id, p.config_version, p.strategy, p.config, p.starts_at, p.ends_at, p.items, p.replaced_at
		FROM competition_stage_past_settings p
		JOIN competition_stages st ON st.id = p.stage_id
		WHERE st.competition_id = $1 ORDER BY p.replaced_at, p.config_version`, competitionID)
	if err != nil {
		return Past{}, err
	}
	var out Past
	if out.settings, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pastStage, error) {
		var p pastStage
		var config, items []byte
		st := &p.stage
		if err := row.Scan(&st.ID, &st.ConfigVersion, &st.Strategy, &config, &st.StartsAt, &st.EndsAt, &items, &p.until); err != nil {
			return p, err
		}
		st.Config = config
		return p, json.Unmarshal(items, &st.items)
	}); err != nil {
		return Past{}, err
	}
	rows, err = q.Query(ctx, `
		SELECT (data->>'entrantId')::uuid, data->>'from', at FROM competition_audit_events
		WHERE competition_id = $1 AND kind = $2 ORDER BY at, id`, competitionID, string(audit.EntrantStatus))
	if err != nil {
		return Past{}, err
	}
	if out.statuses, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pastStatus, error) {
		var p pastStatus
		err := row.Scan(&p.entrant, &p.status, &p.until)
		return p, err
	}); err != nil {
		return Past{}, err
	}
	out.advancements, err = queryAdvancements(ctx, q, competitionID)
	return out, err
}

// tableOpenedSQL is whether the organizers ever chose a table for everyone for
// the Competition $1, or it started with one it was copied with: a copy's own
// setting says nothing before that.
const tableOpenedSQL = `(EXISTS (SELECT 1 FROM competition_audit_events WHERE competition_id = $1 AND kind = 'updated' AND (
		data->'changes' @> '[{"field": "visibility", "to": "live"}]'
		OR data->'changes' @> '[{"field": "visibility", "to": "frozen"}]'))
	OR EXISTS (SELECT 1 FROM competition_audit_events WHERE competition_id = $1 AND kind = 'status' AND data->>'to' = 'running')
	AND (EXISTS (SELECT 1 FROM competition_stages WHERE competition_id = $1 AND visibility IN ('live', 'frozen'))
		OR EXISTS (SELECT 1 FROM competition_audit_events WHERE competition_id = $1 AND kind = 'updated' AND (
			data->'changes' @> '[{"field": "visibility", "from": "live"}]'
			OR data->'changes' @> '[{"field": "visibility", "from": "frozen"}]'))))`

// tableForEveryoneSQL is what a Competition c has to be for anyone to see its
// table: tableView decides, this keeps the ones it would refuse from costing
// more than a slug nobody has.
const tableForEveryoneSQL = ` AND c.public_results AND c.status IN ('running', 'closed')
	AND EXISTS (SELECT 1 FROM events e WHERE e.id = c.event_id AND e.status = 'published' AND e.archived_at IS NULL)
	AND (EXISTS (SELECT 1 FROM competition_results r WHERE r.competition_id = c.id)
		OR (c.status = 'running' OR c.closed_at IS NOT NULL)
			AND (` + shownVisibilitySQL + `) IN ('live', 'frozen'))`

// shownVisibilitySQL is the visibility of the Competition c's shownStage.
const shownVisibilitySQL = `SELECT st.visibility FROM competition_stages st
	CROSS JOIN LATERAL (SELECT COALESCE(LEAST(CASE WHEN st.visibility = 'frozen' THEN st.freeze_at END, c.closed_at), 'infinity') AS table_ends) t
	WHERE st.competition_id = c.id AND st.archived_at IS NULL AND (st.position = 1 OR EXISTS (
		SELECT 1 FROM competition_advancements a
		WHERE a.to_stage_id = st.id AND a.recorded_at <= t.table_ends AND (a.revoked_at IS NULL OR a.revoked_at > t.table_ends)))
	ORDER BY st.position DESC LIMIT 1`

func (s *PostgresStore) visibleTable(ctx context.Context, slug, asks string, now time.Time) (PublicLeaderboard, error) {
	one := `SELECT ` + competitionCols + ` FROM competitions c WHERE slug = $1 AND archived_at IS NULL`
	if asks == AudienceEveryone {
		one += tableForEveryoneSQL
	}
	var out PublicLeaderboard
	// One snapshot: a freeze that is set, or a name that is hidden, meanwhile
	// is all there or not at all.
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		c, err := scanCompetition(tx.QueryRow(ctx, one, slug))
		if err != nil {
			return err
		}
		var ev PublicEvent
		var ownerTeam string
		if err := tx.QueryRow(ctx, `SELECT name, start_date, COALESCE(owner_team, '') FROM events
			WHERE id = $1 AND status = 'published' AND archived_at IS NULL`, c.EventID).Scan(&ev.Name, &ev.StartsAt, &ownerTeam); err != nil {
			return err
		}
		list, err := withRelated(ctx, tx, []Competition{c})
		if err != nil {
			return err
		}
		c = list[0]
		out, err = newVisibleTable(c, ev, ownerTeam, asks, now, func() ([]ResultRow, error) {
			var result uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT id FROM competition_results WHERE competition_id = $1 AND version = $2`,
				c.ID, c.LatestResult.Version).Scan(&result); err != nil {
				return nil, err
			}
			return queryResultRows(ctx, tx, result)
		}, func() (stageLedger, Past, error) {
			past, err := queryPast(ctx, tx, c.ID)
			if err != nil {
				return stageLedger{}, Past{}, err
			}
			l, err := queryLedger(ctx, tx, c.ID)
			return l, past, err
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return out, err
}

func (s *PostgresStore) entrantSlug(ctx context.Context, competitionID, owner uuid.UUID) (string, error) {
	var slug string
	err := s.pool.QueryRow(ctx, `
		SELECT c.slug FROM competitions c
		WHERE c.id = $1 AND EXISTS (
			SELECT 1 FROM competition_entrants e
			JOIN competition_entrant_members m ON m.entrant_id = e.id
			JOIN tickets t ON t.id = m.ticket_id
			WHERE e.competition_id = c.id AND e.status = 'active' AND t.owner_id = $2 AND t.status = 'active')`,
		competitionID, owner).Scan(&slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return slug, err
}
