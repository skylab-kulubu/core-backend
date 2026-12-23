package teamaudit

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// MemberAdd is when a person was last added to a Group.
type MemberAdd struct {
	GroupID uuid.UUID
	UserID  uuid.UUID
	At      time.Time
}

// LastMemberAdds are the last adds the record holds of people to groups
// (docs/access-reviews.md, "since"). One whose latest row is a removal is
// left out: whoever put the person back did it outside core.
func (p *Postgres) LastMemberAdds(ctx context.Context, groups, people []uuid.UUID) ([]MemberAdd, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	rows, err := p.pool.Query(ctx, `
		SELECT group_id, target_user_id, occurred_at FROM (
			SELECT DISTINCT ON (group_id, target_user_id) group_id, target_user_id, occurred_at, action
			FROM team_audit_records
			WHERE target_user_id = ANY($2) AND group_id = ANY($1) AND outcome = 'ok' AND action IN ('member.add', 'member.remove')
			ORDER BY group_id, target_user_id, occurred_at DESC, id DESC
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
