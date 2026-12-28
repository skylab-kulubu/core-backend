package user

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// eraseCompetitionPredictions takes the files of predictions the person sent
// for a Competition out of core (docs/competition-predictions.md "Account
// erasure"). The scores stay with their Entrant, a team's result is the team's;
// a file nobody scored yet is not scored any more. The files themselves are the
// person's uploads, which erase_profile_media purges
// (media.RecordAccountErasure).
func eraseCompetitionPredictions(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		UPDATE competition_predictions SET media_id = NULL, submitted_by = NULL, claimed_until = NULL,
			failure = CASE state WHEN 'queued' THEN 'removed' ELSE failure END,
			final_at = CASE state WHEN 'queued' THEN NULL ELSE final_at END,
			state = CASE state WHEN 'queued' THEN 'failed' ELSE state END
		WHERE submitted_by = $1`, id)
	return err
}
