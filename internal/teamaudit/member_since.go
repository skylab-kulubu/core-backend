package teamaudit

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MemberAdd is when a person was last added to a Group.
type MemberAdd struct {
	GroupID uuid.UUID
	UserID  uuid.UUID
	At      time.Time
}

// Removal is the last time a person was taken out of a Group (GroupID) or an
// app role was taken off them (Client, Role), and the way it came.
type Removal struct {
	UserID       uuid.UUID
	GroupID      uuid.UUID
	Client, Role string
	Via          Via
}

// LastRemovals are the last removals of people the record holds since a
// moment, one for each Group and each app role. A pending row counts: its
// write's answer was lost, so Keycloak may have made it. The caller knows
// that the person is out.
func (p *Postgres) LastRemovals(ctx context.Context, people []uuid.UUID, since time.Time) ([]Removal, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	rows, err := p.pool.Query(ctx, `
		SELECT DISTINCT ON (target_user_id, group_id, after->>'client', after->>'role') target_user_id,
			COALESCE(group_id, '00000000-0000-0000-0000-000000000000'), COALESCE(after->>'client', ''), COALESCE(after->>'role', ''), COALESCE(via, '')
		FROM team_audit_records
		WHERE target_user_id = ANY($1) AND occurred_at >= $2 AND outcome IN ('ok', 'pending') AND action IN ('member.remove', 'app.unassign')
		ORDER BY target_user_id, group_id, after->>'client', after->>'role', occurred_at DESC, id DESC`, people, since)
	if err != nil {
		return nil, errors.New("teamaudit: read: " + dbErrorCode(err))
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Removal])
	if err != nil {
		return nil, errors.New("teamaudit: read: " + dbErrorCode(err))
	}
	return out, nil
}

// LastMemberAdds are the last adds the record holds of people to groups
// (docs/access-reviews.md, "since"). One whose latest row is a removal is
// left out: whoever put the person back did it outside core. Of an add and a
// removal at the same moment the add is the latest: an Access review then
// leaves the person where they are.
func (p *Postgres) LastMemberAdds(ctx context.Context, groups, people []uuid.UUID) ([]MemberAdd, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	rows, err := p.pool.Query(ctx, `
		SELECT group_id, target_user_id, occurred_at FROM (
			SELECT DISTINCT ON (group_id, target_user_id) group_id, target_user_id, occurred_at, action
			FROM team_audit_records
			WHERE target_user_id = ANY($2) AND group_id = ANY($1) AND outcome = 'ok' AND action IN ('member.add', 'member.remove')
			ORDER BY group_id, target_user_id, occurred_at DESC, (action = 'member.add') DESC, id DESC
		) latest WHERE action = 'member.add'`, groups, people)
	if err != nil {
		return nil, errors.New("teamaudit: read: " + dbErrorCode(err))
	}
	defer rows.Close()
	out := []MemberAdd{}
	for rows.Next() {
		var add MemberAdd
		if err := rows.Scan(&add.GroupID, &add.UserID, &add.At); err != nil {
			return nil, errors.New("teamaudit: read: " + dbErrorCode(err))
		}
		out = append(out, add)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("teamaudit: read: " + dbErrorCode(err))
	}
	return out, nil
}
