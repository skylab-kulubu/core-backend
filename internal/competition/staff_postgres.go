package competition

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func (s *PostgresStore) Staff(ctx context.Context, competitionID uuid.UUID) ([]StaffMember, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT st.user_id, u.account_state, u.first_name, u.last_name, st.granted_at,
			g.id, COALESCE(g.account_state, ''), COALESCE(g.first_name, ''), COALESCE(g.last_name, '')
		FROM competition_staff st
		JOIN users u ON u.id = st.user_id
		LEFT JOIN users g ON g.id = st.granted_by
		WHERE st.competition_id = $1 AND st.revoked_at IS NULL
		ORDER BY st.granted_at, st.id`, competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StaffMember{}
	for rows.Next() {
		var m StaffMember
		var person, granter user.User
		if err := rows.Scan(&m.UserID, &person.AccountState, &person.FirstName, &person.LastName, &m.GrantedAt,
			&m.GrantedBy, &granter.AccountState, &granter.FirstName, &granter.LastName); err != nil {
			return nil, err
		}
		m.name(person, granter)
		out = append(out, m)
	}
	return out, rows.Err()
}

// name fills the names m is shown with; a zero granter is one without an
// account.
func (m *StaffMember) name(person, granter user.User) {
	m.Name = actorName(person.AccountState, person.FirstName, person.LastName)
	m.GrantedByName = actorName(granter.AccountState, granter.FirstName, granter.LastName)
	if granter.AccountState != user.AccountActive {
		m.GrantedBy = nil
	}
}

func (s *PostgresStore) IsStaff(ctx context.Context, competitionID, userID uuid.UUID) (bool, error) {
	var staff bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM competition_staff st JOIN users u ON u.id = st.user_id
			WHERE st.competition_id = $1 AND st.user_id = $2 AND st.revoked_at IS NULL AND u.account_state = 'active')`,
		competitionID, userID).Scan(&staff)
	return staff, err
}

func (s *PostgresStore) GrantStaff(ctx context.Context, competitionID, userID uuid.UUID, by audit.Actor) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockToWrite(ctx, tx, competitionID, scoreStatuses, nil); err != nil {
			return err
		}
		active, err := activeAccount(ctx, tx, userID)
		if err != nil {
			return err
		}
		if !active {
			return ErrStaffNoAccount
		}
		id := uuid.New()
		tag, err := tx.Exec(ctx, `
			INSERT INTO competition_staff (id, competition_id, user_id, granted_by, granted_at)
			VALUES ($1, $2, $3, (SELECT id FROM users WHERE id = $4), clock_timestamp())
			ON CONFLICT (competition_id, user_id) WHERE revoked_at IS NULL DO NOTHING`,
			id, competitionID, userID, by.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrStaffAssigned
		}
		return audit.Record(ctx, tx, competitionID, audit.StaffGranted, by, audit.Data{StaffID: &id})
	}))
}

// activeAccount is whether the person has an account that nobody asked to
// delete.
func activeAccount(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (active bool, err error) {
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND account_state = 'active')
			AND NOT EXISTS (SELECT 1 FROM account_deletion_requests WHERE subject_id = $1)`, userID).Scan(&active)
	return active, err
}

func (s *PostgresStore) RevokeStaff(ctx context.Context, competitionID, userID uuid.UUID, by audit.Actor) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `
			UPDATE competition_staff
			SET revoked_at = clock_timestamp(), revoked_by = (SELECT id FROM users WHERE id = $3)
			WHERE competition_id = $1 AND user_id = $2 AND revoked_at IS NULL
			RETURNING id`, competitionID, userID, by.ID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStaffNotFound
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, audit.StaffRevoked, by, audit.Data{StaffID: &id})
	}))
}

func (s *PostgresStore) StaffCompetitions(ctx context.Context, userID uuid.UUID) ([]MyStaffCompetition, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.name, c.status, ev.id, ev.name, ev.start_date, ev.end_date, st.granted_at
		FROM competition_staff st
		JOIN competitions c ON c.id = st.competition_id
		JOIN events ev ON ev.id = c.event_id
		WHERE st.user_id = $1 AND st.revoked_at IS NULL
		  AND c.archived_at IS NULL AND ev.archived_at IS NULL AND ev.status <> 'draft'
		ORDER BY ev.start_date DESC NULLS LAST, c.created_at DESC, c.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MyStaffCompetition{}
	for rows.Next() {
		var m MyStaffCompetition
		if err := rows.Scan(&m.Competition.ID, &m.Competition.Name, &m.Competition.Status,
			&m.Event.ID, &m.Event.Name, &m.Event.StartDate, &m.Event.EndDate, &m.GrantedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
