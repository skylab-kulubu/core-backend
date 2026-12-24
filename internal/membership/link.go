package membership

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

// Waiting is a record that stands and has a name and an address, no account
// yet. Whose the address is, is not decided here (internal/guestlink).
type Waiting struct {
	ID      uuid.UUID
	Address string
	// DuplicateOf is the record this one was marked to repeat, DuplicateOwner
	// the account that has it; uuid.Nil for none. DuplicateStands is false
	// once that record is cancelled.
	DuplicateOf, DuplicateOwner uuid.UUID
	DuplicateStands             bool
}

// Waiting are the records that wait for their person's account, the first
// recorded first.
func (s *PostgresStore) Waiting(ctx context.Context) ([]Waiting, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id, m.person_email, m.duplicate_of, d.user_id, COALESCE(d.cancelled_at IS NULL AND d.user_id IS NOT NULL, false)
		FROM club_memberships m LEFT JOIN club_memberships d ON d.id = m.duplicate_of
		WHERE m.person_email IS NOT NULL AND `+standing+`
		ORDER BY m.recorded_at, m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Waiting
	for rows.Next() {
		var w Waiting
		var of, owner uuid.NullUUID
		if err := rows.Scan(&w.ID, &w.Address, &of, &owner, &w.DuplicateStands); err != nil {
			return nil, err
		}
		w.DuplicateOf, w.DuplicateOwner = of.UUID, owner.UUID
		out = append(out, w)
	}
	return out, rows.Err()
}

// LinkOutcome is what Link did.
type LinkOutcome int

const (
	// NotLinkedChanged: the record no longer waits with that address.
	NotLinkedChanged LinkOutcome = iota
	// NotLinkedInactive: the account is not active.
	NotLinkedInactive
	// NotLinkedDuplicate: the account has another record that stands in the
	// year; this one is marked to repeat it.
	NotLinkedDuplicate
	// Linked: the record is the account's, its name and address are gone.
	Linked
)

// Link gives the record that waits with address to owner, whose address it
// is. The account's lock is held, so neither a record made on the account nor
// its erasure passes in between: one of the two sees the other.
func (s *PostgresStore) Link(ctx context.Context, id, owner uuid.UUID, address string) (LinkOutcome, error) {
	outcome := NotLinkedChanged
	err := s.write(ctx, []uuid.UUID{owner}, func(tx pgx.Tx) error {
		active, err := isActive(ctx, tx, owner)
		if err != nil {
			return err
		}
		if !active {
			outcome = NotLinkedInactive
			return nil
		}
		var season uuid.UUID
		err = tx.QueryRow(ctx, `SELECT m.season_id FROM club_memberships m
			WHERE m.id = $1 AND m.person_email = $2 AND `+standing+` FOR UPDATE`, id, address).Scan(&season)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var existing uuid.UUID
		err = tx.QueryRow(ctx, `SELECT m.id FROM club_memberships m WHERE m.season_id = $1 AND m.user_id = $2 AND `+standing, season, owner).Scan(&existing)
		if err == nil {
			outcome = NotLinkedDuplicate
			_, err = tx.Exec(ctx, `UPDATE club_memberships SET duplicate_of = $2 WHERE id = $1`, id, existing)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		outcome = Linked
		_, err = tx.Exec(ctx, `
			UPDATE club_memberships
			SET user_id = $2, linked_at = $3, link_source = $4, person_name = NULL, person_email = NULL, duplicate_of = NULL
			WHERE id = $1`, id, owner, s.now(), string(LinkSync))
		return err
	})
	if subjectlock.IsInactiveAccountReference(err) {
		return NotLinkedInactive, nil
	}
	if err != nil {
		return NotLinkedChanged, err
	}
	return outcome, nil
}

// ClearDuplicate takes back w's mark, once its address is no longer that
// account's: the record is another person's, and the account's erasure must
// not take it. While that erasure is under way the mark stays, since the
// address leaves the account in the course of it.
func (s *PostgresStore) ClearDuplicate(ctx context.Context, w Waiting) (cleared bool, err error) {
	err = s.write(ctx, []uuid.UUID{w.DuplicateOwner}, func(tx pgx.Tx) error {
		if w.DuplicateOwner != uuid.Nil {
			active, err := isActive(ctx, tx, w.DuplicateOwner)
			if err != nil || !active {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE club_memberships SET duplicate_of = NULL WHERE id = $1 AND duplicate_of = $2`, w.ID, w.DuplicateOf)
		cleared = tag.RowsAffected() == 1
		return err
	})
	return cleared && err == nil, err
}

// isActive is whether the account is active and no erasure of it is asked
// for.
func isActive(ctx context.Context, tx pgx.Tx, id uuid.UUID) (active bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users u WHERE u.id = $1 AND u.account_state = 'active'
		AND NOT EXISTS (SELECT 1 FROM account_deletion_requests r WHERE r.subject_id = u.id))`, id).Scan(&active)
	return active, err
}
