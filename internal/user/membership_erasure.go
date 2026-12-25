package user

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ClubMembershipsErasedCount is the anonymize_core proof's count of the club
// memberships that no longer hold the person as the member
// (docs/club-membership.md "Account erasure").
const ClubMembershipsErasedCount = "club_memberships"

// eraseClubMemberships takes the accounts out of the club memberships. A
// payment stays, with its year, amount, day and method: only who the member
// was goes, from the records linked to them, those that wait with one of
// addresses, and those that repeat one of theirs. Whoever took, recorded or
// cancelled another's payment, or set a year, is forgotten there. members is
// how many records lost their member, actors how many places lost an actor.
// The caller holds the table (SHARE ROW EXCLUSIVE), so no record of theirs is
// being written.
func eraseClubMemberships(ctx context.Context, tx pgx.Tx, ids []uuid.UUID, addresses []string, at time.Time) (members, actors int64, err error) {
	tag, err := tx.Exec(ctx, `
		UPDATE club_memberships
		SET user_id = NULL, person_name = NULL, person_email = NULL, linked_at = NULL, link_source = NULL,
			duplicate_of = NULL, erased_at = $3
		WHERE user_id = ANY($1::uuid[]) OR person_email = ANY($2::text[])
			OR duplicate_of IN (SELECT id FROM club_memberships WHERE user_id = ANY($1::uuid[]))`,
		ids, addresses, at)
	if err != nil {
		return 0, 0, err
	}
	members = tag.RowsAffected()
	// One column at a time: each has its own guard, which would refuse
	// another erased account in a second one.
	for _, statement := range []string{
		`UPDATE seasons SET membership_updated_by = NULL WHERE membership_updated_by = ANY($1::uuid[])`,
		`UPDATE club_memberships SET received_by = NULL WHERE received_by = ANY($1::uuid[])`,
		// The Idempotency-Key's digest is the recorder's.
		`UPDATE club_memberships SET recorded_by = NULL, request_hash = NULL WHERE recorded_by = ANY($1::uuid[])`,
		`UPDATE club_memberships SET cancelled_by = NULL WHERE cancelled_by = ANY($1::uuid[])`,
	} {
		tag, err := tx.Exec(ctx, statement, ids)
		if err != nil {
			return 0, 0, err
		}
		actors += tag.RowsAffected()
	}
	return members, actors, nil
}

// LeftClubMemberships is what EraseLeftClubMemberships found: the anonymized
// accounts the memberships still named, and in how many records and places.
type LeftClubMemberships struct {
	Accounts        int
	Members, Actors int64
}

// EraseLeftClubMemberships takes the accounts anonymized already out of the
// club memberships: those erased while a release that did not know the table
// was running, whose erasure does not run again. A record that waits with an
// address alone cannot be told as theirs any more, the address went with the
// account. Without apply it counts and writes nothing.
func (s *PostgresStore) EraseLeftClubMemberships(ctx context.Context, at time.Time, apply bool) (LeftClubMemberships, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return LeftClubMemberships{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE club_memberships IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return LeftClubMemberships{}, err
	}
	var ids []uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT ARRAY(
		SELECT u.id FROM users u WHERE u.account_state = 'anonymized' AND (
			EXISTS (SELECT 1 FROM club_memberships m WHERE u.id IN (m.user_id, m.received_by, m.recorded_by, m.cancelled_by))
			OR EXISTS (SELECT 1 FROM seasons s WHERE s.membership_updated_by = u.id))
		ORDER BY u.id)`).Scan(&ids); err != nil {
		return LeftClubMemberships{}, err
	}
	left := LeftClubMemberships{Accounts: len(ids)}
	if left.Members, left.Actors, err = eraseClubMemberships(ctx, tx, ids, []string{}, at); err != nil {
		return LeftClubMemberships{}, err
	}
	if !apply {
		return left, nil
	}
	return left, tx.Commit(ctx)
}
