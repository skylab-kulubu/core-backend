package user

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// eraseCompetitionJudging takes the comments out of core that the person
// wrote as a judge, and those on what eraseCompetitionSubmissions emptied of
// theirs (docs/competition-judging.md "Account erasure"). tickets are theirs,
// before they lose their owner. The scores stay, but for the ones they gave an
// Entrant they are in: those never counted, and nothing says they are their
// own once the account is gone.
func eraseCompetitionJudging(ctx context.Context, tx pgx.Tx, id uuid.UUID, tickets []uuid.UUID) error {
	for _, sql := range []string{
		`UPDATE competition_judge_scores s SET comment = '' FROM competition_submission_versions v
		WHERE v.id = s.version_id AND s.comment <> '' AND (
			s.judge_id IN (SELECT id FROM competition_judges WHERE user_id = $1)
			OR v.content_removed_at IS NOT NULL AND (v.submitted_by = $1
				OR EXISTS (SELECT 1 FROM competition_entrant_members m WHERE m.entrant_id = v.entrant_id AND m.ticket_id = ANY($2::uuid[]))))`,
		`UPDATE competition_judge_scores s SET revoked_at = now() FROM competition_submission_versions v
		WHERE v.id = s.version_id AND s.revoked_at IS NULL AND s.judge_id IN (SELECT id FROM competition_judges WHERE user_id = $1)
			AND EXISTS (SELECT 1 FROM competition_entrant_members m WHERE m.entrant_id = v.entrant_id AND m.ticket_id = ANY($2::uuid[]))`,
	} {
		if _, err := tx.Exec(ctx, sql, id, tickets); err != nil {
			return err
		}
	}
	return nil
}
