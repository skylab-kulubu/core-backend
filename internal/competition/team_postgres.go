package competition

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// holdTickets holds the Tickets, shared, and checks that each still is
// active and somebody's: one cancelled since the service looked is refused,
// and a cancellation that comes later sees the Entrant.
func holdTickets(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) error {
	tag, err := tx.Exec(ctx, `
		SELECT 1 FROM tickets t WHERE t.id = ANY($1) AND t.status = 'active' AND NOT (`+holderGoneSQL+`)
		ORDER BY t.id FOR SHARE OF t`, ids)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(len(ids)) {
		return ErrTicketInvalid
	}
	return nil
}

// checkKind refuses an Entrant the Competition, held by tx, does not take.
func checkKind(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, kind string) error {
	var mode string
	if err := tx.QueryRow(ctx, `SELECT entrant_mode FROM competitions WHERE id = $1`, competitionID).Scan(&mode); err != nil {
		return err
	}
	return takesKind(mode, kind)
}

// freeTeamNames refuses a name another team of the Competition than except
// has (teamNameKey). The caller holds the Competition's row alone, so no
// other team comes before it writes; the unique index alone would let the
// cases of a Turkish i through.
func freeTeamNames(ctx context.Context, tx pgx.Tx, competitionID, except uuid.UUID, names ...string) error {
	rows, err := tx.Query(ctx, `SELECT team_name FROM competition_entrants
		WHERE competition_id = $1 AND kind = 'team' AND id <> $2`, competitionID, except)
	if err != nil {
		return err
	}
	others, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	taken := make(map[string]bool, len(others))
	for _, name := range others {
		taken[teamNameKey(name)] = true
	}
	for _, name := range names {
		if taken[teamNameKey(name)] {
			return ErrTeamNameTaken
		}
	}
	return nil
}

func insertMembers(ctx context.Context, tx pgx.Tx, competitionID, entrantID uuid.UUID, ticketIDs []uuid.UUID) error {
	batch := &pgx.Batch{}
	for _, id := range ticketIDs {
		// clock_timestamp keeps the Tickets' order.
		batch.Queue(`INSERT INTO competition_entrant_members (entrant_id, competition_id, ticket_id, created_at)
			VALUES ($1, $2, $3, clock_timestamp())`, entrantID, competitionID, id)
	}
	return tx.SendBatch(ctx, batch).Close()
}

func (s *PostgresStore) AddTeams(ctx context.Context, competitionID uuid.UUID, teams []TeamWrite, actor *uuid.UUID) ([]uuid.UUID, error) {
	ids := make([]uuid.UUID, len(teams))
	var tickets []uuid.UUID
	var names []string
	for _, team := range teams {
		tickets, names = append(tickets, team.TicketIDs...), append(names, team.Name)
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockAlone(ctx, tx, competitionID, entrantStatuses); err != nil {
			return err
		}
		if err := checkKind(ctx, tx, competitionID, KindTeam); err != nil {
			return err
		}
		if err := freeTeamNames(ctx, tx, competitionID, uuid.Nil, names...); err != nil {
			return err
		}
		if err := holdTickets(ctx, tx, tickets); err != nil {
			return err
		}
		for i, team := range teams {
			ids[i] = uuid.New()
			if _, err := tx.Exec(ctx, `
				INSERT INTO competition_entrants (id, competition_id, kind, team_name, created_by, created_at, updated_at)
				VALUES ($1, $2, 'team', $3, $4, clock_timestamp(), clock_timestamp())`,
				ids[i], competitionID, team.Name, actor); err != nil {
				return err
			}
			if err := insertMembers(ctx, tx, competitionID, ids[i], team.TicketIDs); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, writeErr(err)
	}
	return ids, nil
}

func (s *PostgresStore) TicketsByEmail(ctx context.Context, eventID uuid.UUID, emails []string) (map[string][]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `
		WITH held AS (
			SELECT id, owner_id, CASE WHEN ticket_type = 'GUEST' THEN lower(btrim(guest_email)) END AS guest_email
			FROM tickets WHERE event_id = $1 AND status = 'active'
		), addresses AS (
			SELECT id, guest_email AS email FROM held
			UNION
			SELECT h.id, lower(btrim(address)) FROM held h
			JOIN users u ON u.id = h.owner_id AND u.account_state = 'active'
			CROSS JOIN LATERAL unnest(ARRAY[u.email, u.school_email]) AS address
		)
		SELECT email, id FROM addresses WHERE email <> '' AND email = ANY($2) ORDER BY email, id`, eventID, emails)
	if err != nil {
		return nil, err
	}
	out := map[string][]uuid.UUID{}
	var email string
	var id uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&email, &id}, func() error {
		out[email] = append(out[email], id)
		return nil
	})
	return out, err
}

func (s *PostgresStore) ChangeTeam(ctx context.Context, in TeamChange) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := lockCompetition(ctx, tx, in.CompetitionID)
		if err != nil {
			return err
		}
		if c.ArchivedAt != nil {
			return ErrNotFound
		}
		if !allowed(c.Status, in.statuses()) {
			return ErrStatus
		}
		var kind, name, status string
		err = tx.QueryRow(ctx, `SELECT kind, team_name, status FROM competition_entrants
			WHERE id = $2 AND competition_id = $1 FOR NO KEY UPDATE`, in.CompetitionID, in.EntrantID).Scan(&kind, &name, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if kind != KindTeam {
			return ErrNotTeam
		}
		record := func(kind audit.Kind, ticketID *uuid.UUID) error {
			return audit.Record(ctx, tx, in.CompetitionID, kind, in.By,
				audit.Data{EntrantID: &in.EntrantID, TicketID: ticketID, Reason: in.Reason})
		}
		if in.Name != nil && *in.Name != name {
			if err := freeTeamNames(ctx, tx, in.CompetitionID, in.EntrantID, *in.Name); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE competition_entrants SET team_name = $2, updated_at = clock_timestamp()
				WHERE id = $1`, in.EntrantID, *in.Name); err != nil {
				return err
			}
			if err := record(audit.EntrantRenamed, nil); err != nil {
				return err
			}
		}
		if len(in.RemoveTicketIDs) > 0 {
			// The row is who is in the team now; that they were is in the
			// history, whose rows are never deleted.
			tag, err := tx.Exec(ctx, `DELETE FROM competition_entrant_members WHERE entrant_id = $1 AND ticket_id = ANY($2)`,
				in.EntrantID, in.RemoveTicketIDs)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != int64(len(in.RemoveTicketIDs)) {
				return ErrTicketNotMember
			}
			for _, id := range in.RemoveTicketIDs {
				if err := record(audit.MemberLeft, &id); err != nil {
					return err
				}
			}
		}
		if len(in.AddTicketIDs) > 0 {
			if err := holdTickets(ctx, tx, in.AddTicketIDs); err != nil {
				return err
			}
			if err := insertMembers(ctx, tx, in.CompetitionID, in.EntrantID, in.AddTicketIDs); err != nil {
				return err
			}
			for _, id := range in.AddTicketIDs {
				if err := record(audit.MemberJoined, &id); err != nil {
					return err
				}
			}
			return nil
		}
		// A withdrawn team lets its last member go to another one.
		if status == EntrantWithdrawn {
			return nil
		}
		var left bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM competition_entrant_members WHERE entrant_id = $1)`,
			in.EntrantID).Scan(&left); err != nil {
			return err
		}
		if !left {
			return ErrTeamEmpty
		}
		return nil
	}))
}

// insertResultMembers writes the teams' members as the version shows them.
func insertResultMembers(ctx context.Context, tx pgx.Tx, resultID uuid.UUID, rows []ResultRow) error {
	batch := &pgx.Batch{}
	for _, row := range rows {
		for i, m := range row.Members {
			var name *string
			if m.NameState == NameShown {
				name = &m.DisplayName
			}
			batch.Queue(`
				INSERT INTO competition_result_members (result_id, entrant_id, ticket_id, position, display_name, name_state)
				VALUES ($1, $2, $3, $4, $5, $6)`, resultID, row.EntrantID, m.TicketID, i+1, name, m.NameState)
		}
	}
	return tx.SendBatch(ctx, batch).Close()
}

// readResultMembers fills the rows' Members. The name of a person whose
// account is being deleted already reads as erased, as in resultRows.
func readResultMembers(ctx context.Context, q querier, resultID uuid.UUID, rows []ResultRow) error {
	at := make(map[uuid.UUID]int, len(rows))
	for i, row := range rows {
		at[row.EntrantID] = i
	}
	found, err := q.Query(ctx, `
		SELECT w.entrant_id, w.ticket_id, COALESCE(w.display_name, ''),
			CASE WHEN w.name_state = 'shown' AND u.account_state <> 'active' THEN 'erased' ELSE w.name_state END,
			`+memberHiddenInSeriesSQL+`
		FROM competition_result_members w
		JOIN competition_results r ON r.id = w.result_id
		JOIN competitions nc ON nc.id = r.competition_id
		JOIN tickets t ON t.id = w.ticket_id
		LEFT JOIN users u ON u.id = t.owner_id
		WHERE w.result_id = $1 ORDER BY w.entrant_id, w.position`, resultID)
	if err != nil {
		return err
	}
	var entrant uuid.UUID
	var m ResultMember
	var name string
	_, err = pgx.ForEachRow(found, []any{&entrant, &m.TicketID, &name, &m.NameState, &m.hiddenInSeries}, func() error {
		if i, ok := at[entrant]; ok {
			m.DisplayName = shownName(m.NameState, name)
			rows[i].Members = append(rows[i].Members, m)
		}
		return nil
	})
	return err
}

func (s *PostgresStore) HideMemberName(ctx context.Context, in NameHiding, ticketID uuid.UUID) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// In a publication's order, as HideName.
		if _, err := lockCompetition(ctx, tx, in.CompetitionID); err != nil {
			return err
		}
		var member bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM competition_entrants e
				WHERE e.id = $1 AND e.competition_id = $2 AND e.kind = 'team' AND (
					EXISTS (SELECT 1 FROM competition_entrant_members m WHERE m.entrant_id = e.id AND m.ticket_id = $3)
					OR EXISTS (SELECT 1 FROM competition_result_members w WHERE w.entrant_id = e.id AND w.ticket_id = $3)))`,
			in.EntrantID, in.CompetitionID, ticketID).Scan(&member); err != nil {
			return err
		}
		if !member {
			return ErrNotFound
		}
		tag, err := tx.Exec(ctx, `INSERT INTO competition_hidden_members (competition_id, ticket_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, in.CompetitionID, ticketID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_result_members w SET display_name = NULL, name_state = 'hidden'
			FROM competition_results r
			WHERE r.id = w.result_id AND r.competition_id = $1 AND w.ticket_id = $2 AND w.name_state = 'shown'`,
			in.CompetitionID, ticketID); err != nil {
			return err
		}
		return audit.Record(ctx, tx, in.CompetitionID, audit.NameHidden, in.By,
			audit.Data{EntrantID: &in.EntrantID, TicketID: &ticketID, Reason: in.Reason})
	}))
}

// shownName is a published name as its state lets it be shown.
func shownName(state, stored string) string {
	switch state {
	case NameShown:
		return stored
	case NameHidden:
		return HiddenDisplayName
	default:
		return user.DeletedDisplayName
	}
}
