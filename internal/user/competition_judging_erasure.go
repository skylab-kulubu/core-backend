package user

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// eraseCompetitionJudging takes the comments out of core that the person
// wrote as a judge, and those on emptied, the versions
// eraseCompetitionSubmissions took something of theirs out of
// (docs/competition-judging.md "Account erasure"). tickets are theirs, before
// they lose their owner. The scores stay, but for the ones they gave an Entrant
// they are in: those never counted, and nothing says they are their own once
// the account is gone.
func eraseCompetitionJudging(ctx context.Context, tx pgx.Tx, id uuid.UUID, tickets, emptied []uuid.UUID) error {
	if _, err := tx.Exec(ctx, `
		UPDATE competition_judge_scores SET comment = '' WHERE comment <> '' AND (
			version_id = ANY($2::uuid[]) OR judge_id IN (SELECT id FROM competition_judges WHERE user_id = $1))`, id, emptied); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		UPDATE competition_judge_scores s SET revoked_at = now() FROM competition_submission_versions v
		WHERE v.id = s.version_id AND s.revoked_at IS NULL AND s.judge_id IN (SELECT id FROM competition_judges WHERE user_id = $1)
			AND EXISTS (SELECT 1 FROM competition_entrant_members m WHERE m.entrant_id = v.entrant_id AND m.ticket_id = ANY($2::uuid[]))`, id, tickets)
	return err
}
