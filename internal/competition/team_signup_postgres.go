package competition

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// lastMemberLeft is the reason of a team its last member left.
const lastMemberLeft = "Takımın son üyesi ayrıldı."

// PostgresTeamSignup is TeamSignupStore on PostgreSQL. Its writes take the
// Competition's row alone, before the Entrants' and the Tickets', as an
// organizer's change of a team does.
type PostgresTeamSignup struct {
	pool *pgxpool.Pool
}

func NewPostgresTeamSignup(pool *pgxpool.Pool) *PostgresTeamSignup {
	return &PostgresTeamSignup{pool: pool}
}

func (s *PostgresTeamSignup) MyTeams(ctx context.Context, person uuid.UUID) (out []MyTeam, err error) {
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		out, err = queryMyTeams(ctx, tx, person, nil)
		return err
	})
	return out, err
}

// queryMyTeams are the person's Competitions with their team in each: those
// that take teams now or that they are in a team of, or competitionID alone,
// whatever it takes. A person has one Ticket of an Event.
func queryMyTeams(ctx context.Context, q querier, person uuid.UUID, competitionID *uuid.UUID) ([]MyTeam, error) {
	rows, err := q.Query(ctx, `
		SELECT c.id, c.name, c.status, c.entrant_mode, c.team_min, c.team_max, ev.id, ev.name, ev.start_date, ev.end_date,
			e.id, COALESCE(e.kind, ''), COALESCE(e.team_name, ''), COALESCE(e.status, ''), COALESCE(e.opened_by_member, false),
			(SELECT i.expires_at FROM competition_team_invites i WHERE i.entrant_id = e.id AND i.expires_at > clock_timestamp()),
			EXISTS (SELECT 1 FROM competition_judges j WHERE j.competition_id = c.id AND j.user_id = $1
				AND (j.revoked_at IS NULL OR j.scores_excluded_at IS NULL
					AND EXISTS (SELECT 1 FROM competition_judge_scores s WHERE s.judge_id = j.id AND s.revoked_at IS NULL))),
			(SELECT count(*) FROM competition_entrants o WHERE o.competition_id = c.id AND o.created_by = $1 AND o.opened_by_member)
		FROM tickets t
		JOIN events ev ON ev.id = t.event_id
		JOIN competitions c ON c.event_id = ev.id
		LEFT JOIN competition_entrant_members m ON m.competition_id = c.id AND m.ticket_id = t.id
		LEFT JOIN competition_entrants e ON e.id = m.entrant_id
		WHERE t.owner_id = $1 AND t.status = 'active'
		  AND c.status <> 'draft' AND c.archived_at IS NULL AND c.status_before_event_cancel IS DISTINCT FROM 'draft'
		  AND ev.status <> 'draft' AND ev.archived_at IS NULL
		  AND CASE WHEN $2::uuid IS NULL
			THEN e.kind = 'team' OR c.status = 'open' AND c.entrant_mode <> 'individual'
			ELSE c.id = $2 END
		ORDER BY ev.start_date DESC NULLS LAST, c.created_at DESC, c.id`, person, competitionID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (m MyTeam, err error) {
		var mode, kind string
		var team OwnTeam
		var entrant *uuid.UUID
		var judge bool
		if err := row.Scan(&m.Competition.ID, &m.Competition.Name, &m.Competition.Status, &mode, &m.Competition.TeamMin, &m.Competition.TeamMax,
			&m.Event.ID, &m.Event.Name, &m.Event.StartDate, &m.Event.EndDate,
			&entrant, &kind, &team.TeamName, &team.Status, &team.openedByMember, &team.InviteExpiresAt, &judge, &m.opened); err != nil {
			return MyTeam{}, err
		}
		m.entered = entrant != nil
		m.EnterRefusal = m.enterRefusal(mode, judge)
		m.CanEnter = m.EnterRefusal == ""
		if kind == KindTeam {
			team.ID, team.Members = *entrant, []TeamMate{}
			team.LeaveRefusal = team.leaveRefusal(m.Competition.Status)
			team.CanLeave = team.LeaveRefusal == ""
			m.Team = &team
		}
		return m, nil
	})
	if err != nil {
		return nil, err
	}
	return out, readTeamMates(ctx, q, person, out)
}

// captainable is whether the member with the Ticket t may be their team's
// captain: they have an account to act with. The first such member is.
const captainable = `t.status = 'active' AND EXISTS (SELECT 1 FROM users cu WHERE cu.id = t.owner_id AND cu.account_state = 'active')`

// readTeamMates gives each team of list its members, and says who the captain
// is. A team an organizer made has none.
func readTeamMates(ctx context.Context, q querier, person uuid.UUID, list []MyTeam) error {
	var ids []uuid.UUID
	index := map[uuid.UUID]*OwnTeam{}
	for _, m := range list {
		if m.Team != nil {
			ids, index[m.Team.ID] = append(ids, m.Team.ID), m.Team
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `
		SELECT m.entrant_id, t.ticket_type, COALESCE(u.account_state, ''), COALESCE(u.first_name, ''), COALESCE(u.last_name, ''),
			COALESCE(t.guest_first_name, ''), COALESCE(t.guest_last_name, ''), COALESCE(t.owner_id = $2, false), `+captainable+`
		FROM competition_entrant_members m
		JOIN tickets t ON t.id = m.ticket_id
		LEFT JOIN users u ON u.id = t.owner_id
		WHERE m.entrant_id = ANY($1)
		ORDER BY m.entrant_id, m.created_at, m.ticket_id`, ids, person)
	if err != nil {
		return err
	}
	var entrant uuid.UUID
	var ticketType, state, first, last, guestFirst, guestLast string
	var me, may bool
	led := map[uuid.UUID]bool{}
	_, err = pgx.ForEachRow(rows, []any{&entrant, &ticketType, &state, &first, &last, &guestFirst, &guestLast, &me, &may}, func() error {
		team := index[entrant]
		mate := TeamMate{DisplayName: memberName(ticketType, user.AccountState(state), first, last, guestFirst, guestLast), Me: me}
		if may && team.openedByMember && !led[entrant] {
			led[entrant], mate.Captain = true, true
			team.Captain = me
		}
		team.Members = append(team.Members, mate)
		return nil
	})
	for _, team := range index {
		if !team.Captain {
			team.InviteExpiresAt = nil
		}
	}
	return err
}

// scoredSQL is whether the Entrant e has a score, of any kind, or a prediction
// that waits for one. Every table that
// gives an Entrant one is here (TestPostgresEveryScoreOfAnEntrantIsKnown).
const scoredSQL = `(EXISTS (SELECT 1 FROM competition_submissions l WHERE l.entrant_id = e.id AND l.revoked_at IS NULL)
	OR EXISTS (SELECT 1 FROM competition_adjustments a WHERE a.entrant_id = e.id AND a.revoked_at IS NULL)
	OR EXISTS (SELECT 1 FROM competition_judge_scores s JOIN competition_submission_versions v ON v.id = s.version_id
		WHERE v.entrant_id = e.id AND s.revoked_at IS NULL)
	OR EXISTS (SELECT 1 FROM competition_predictions p WHERE p.entrant_id = e.id AND p.state <> 'failed'))`

// change runs do on by's place in the Competition, whose row it holds alone, and
// answers the place it leaves.
func (s *PostgresTeamSignup) change(ctx context.Context, competitionID uuid.UUID, by TeamChanger, do func(tx pgx.Tx, m MyTeam) error) (out MyTeam, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockCompetition(ctx, tx, competitionID); err != nil {
			return err
		}
		place := func() (MyTeam, error) {
			list, err := queryMyTeams(ctx, tx, *by.ID, &competitionID)
			if err != nil {
				return MyTeam{}, err
			}
			if len(list) == 0 {
				return MyTeam{}, ErrNotFound
			}
			return list[0].changedBy(by), nil
		}
		m, err := place()
		if err != nil {
			return err
		}
		if err := do(tx, m); err != nil {
			return err
		}
		out, err = place()
		return err
	})
	if err != nil {
		return MyTeam{}, writeErr(err)
	}
	return out, nil
}

// holdOwnTicket holds the person's Ticket of the Competition's Event and
// answers it. One cancelled since is no Ticket.
func holdOwnTicket(ctx context.Context, tx pgx.Tx, competitionID, person uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT t.id FROM tickets t JOIN competitions c ON c.event_id = t.event_id
		WHERE c.id = $1 AND t.owner_id = $2`, competitionID, person).Scan(&id)
	if err == nil {
		err = holdTickets(ctx, tx, []uuid.UUID{id})
	}
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrTicketInvalid) {
		return uuid.Nil, ErrNotFound
	}
	return id, err
}

func (s *PostgresTeamSignup) OpenTeam(ctx context.Context, competitionID uuid.UUID, by TeamChanger, name string) (MyTeam, error) {
	return s.change(ctx, competitionID, by, func(tx pgx.Tx, m MyTeam) error {
		switch {
		case m.EnterRefusal != "":
			return m.EnterRefusal
		case m.opened >= MaxTeamsOpened:
			return TeamRefusedLimit
		}
		if err := freeTeamNames(ctx, tx, competitionID, uuid.Nil, name); err != nil {
			return err
		}
		ticket, err := holdOwnTicket(ctx, tx, competitionID, *by.ID)
		if err != nil {
			return err
		}
		id := uuid.New()
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_entrants (id, competition_id, kind, team_name, opened_by_member, created_by, created_at, updated_at)
			VALUES ($1, $2, 'team', $3, true, $4, clock_timestamp(), clock_timestamp())`, id, competitionID, name, by.ID); err != nil {
			return err
		}
		if err := insertMembers(ctx, tx, competitionID, id, []uuid.UUID{ticket}); err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, audit.MemberJoined, by.Actor, audit.Data{EntrantID: &id, TicketID: &ticket})
	})
}

func (s *PostgresTeamSignup) JoinTeam(ctx context.Context, competitionID uuid.UUID, by TeamChanger, codeHash string) (MyTeam, error) {
	return s.change(ctx, competitionID, by, func(tx pgx.Tx, m MyTeam) error {
		if m.EnterRefusal != "" && m.EnterRefusal != TeamRefusedTaken {
			return m.EnterRefusal
		}
		var team uuid.UUID
		var members int
		var scored bool
		err := tx.QueryRow(ctx, `
			SELECT e.id, (SELECT count(*) FROM competition_entrant_members m JOIN tickets t ON t.id = m.ticket_id
				WHERE m.entrant_id = e.id AND NOT (`+holderGoneSQL+`)), `+scoredSQL+`
			FROM competition_team_invites i JOIN competition_entrants e ON e.id = i.entrant_id
			WHERE i.code_hash = $2 AND i.expires_at > clock_timestamp() AND e.competition_id = $1 AND e.status = 'active'
			  AND EXISTS (SELECT 1 FROM competition_entrant_members m JOIN tickets t ON t.id = m.ticket_id
				WHERE m.entrant_id = e.id AND `+captainable+`)`, competitionID, codeHash).Scan(&team, &members, &scored)
		if errors.Is(err, pgx.ErrNoRows) {
			return TeamRefusedInvite
		}
		if err != nil {
			return err
		}
		most := MaxTeamSize
		if m.Competition.TeamMax != nil {
			most = *m.Competition.TeamMax
		}
		switch {
		// Asked again, the first answer lost.
		case m.Team != nil && m.Team.ID == team:
			return nil
		case m.EnterRefusal != "":
			return m.EnterRefusal
		case scored:
			return TeamRefusedScored
		case members >= most:
			return TeamRefusedFull
		}
		ticket, err := holdOwnTicket(ctx, tx, competitionID, *by.ID)
		if err != nil {
			return err
		}
		if err := insertMembers(ctx, tx, competitionID, team, []uuid.UUID{ticket}); err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, audit.MemberJoined, by.Actor, audit.Data{EntrantID: &team, TicketID: &ticket})
	})
}

func (s *PostgresTeamSignup) LeaveTeam(ctx context.Context, competitionID uuid.UUID, by TeamChanger) (MyTeam, error) {
	return s.change(ctx, competitionID, by, func(tx pgx.Tx, m MyTeam) error {
		switch {
		case m.Team == nil:
			return TeamRefusedNoTeam
		case m.Team.LeaveRefusal != "":
			return m.Team.LeaveRefusal
		}
		team := m.Team.ID
		var ticket uuid.UUID
		if err := tx.QueryRow(ctx, `
			DELETE FROM competition_entrant_members m USING tickets t
			WHERE m.entrant_id = $1 AND t.id = m.ticket_id AND t.owner_id = $2
			RETURNING m.ticket_id`, team, by.ID).Scan(&ticket); err != nil {
			return err
		}
		if err := audit.Record(ctx, tx, competitionID, audit.MemberLeft, by.Actor, audit.Data{EntrantID: &team, TicketID: &ticket}); err != nil {
			return err
		}
		if err := dropTeamInvite(ctx, tx, team); err != nil || len(m.Team.Members) > 1 {
			return err
		}
		// An Entrant is never deleted: with nobody in it the team is out.
		if _, err := tx.Exec(ctx, `
			UPDATE competition_entrants SET status = $2, status_reason = $3, status_changed_at = clock_timestamp(),
				status_changed_by = $4, status_basis = NULL, updated_at = clock_timestamp()
			WHERE id = $1`, team, EntrantWithdrawn, lastMemberLeft, by.ID); err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, audit.EntrantStatus, by.Actor,
			audit.Data{EntrantID: &team, From: EntrantActive, To: EntrantWithdrawn, Reason: lastMemberLeft})
	})
}

func (s *PostgresTeamSignup) InviteToTeam(ctx context.Context, competitionID, person uuid.UUID, codeHash string, ttl time.Duration) (expires time.Time, err error) {
	_, err = s.change(ctx, competitionID, TeamChanger{Actor: competitorActor(person)}, func(tx pgx.Tx, m MyTeam) error {
		if refusal := m.inviteRefusal(); refusal != "" {
			return refusal
		}
		return tx.QueryRow(ctx, `
			INSERT INTO competition_team_invites AS i (entrant_id, code_hash, created_at, expires_at)
			SELECT $1, $2, at, at + $3::bigint * interval '1 second' FROM clock_timestamp() AS at
			ON CONFLICT (entrant_id) DO UPDATE SET code_hash = EXCLUDED.code_hash, created_at = EXCLUDED.created_at, expires_at = EXCLUDED.expires_at
			RETURNING expires_at`, m.Team.ID, codeHash, int64(ttl/time.Second)).Scan(&expires)
	})
	return expires, err
}

func (s *PostgresTeamSignup) DropTeamInvite(ctx context.Context, competitionID, person uuid.UUID) error {
	_, err := s.change(ctx, competitionID, TeamChanger{Actor: competitorActor(person)}, func(tx pgx.Tx, m MyTeam) error {
		if refusal := m.inviteRefusal(); refusal != "" {
			return refusal
		}
		return dropTeamInvite(ctx, tx, m.Team.ID)
	})
	return err
}

// competitorActor is person changing their own team, on no organizer's right.
func competitorActor(person uuid.UUID) audit.Actor {
	return audit.Actor{ID: &person, Basis: audit.BasisEntrant}
}

// dropTeamInvite ends the team's code: whoever leaves a team or is taken out of
// it does not come back with the code they have.
func dropTeamInvite(ctx context.Context, tx pgx.Tx, entrantID uuid.UUID) error {
	_, err := tx.Exec(ctx, `DELETE FROM competition_team_invites WHERE entrant_id = $1`, entrantID)
	return err
}
