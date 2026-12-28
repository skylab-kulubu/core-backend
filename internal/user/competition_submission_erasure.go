package user

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// lockCompetitionSubmissions holds the Competitions the person is in, by
// their Tickets, handed something in for or judge. Whoever hands something in
// or scores it holds the same row, shared (competition.PostgresSubmissions,
// competition.PostgresPredictions), so nothing of theirs lands after
// eraseCompetitionSubmissions, eraseCompetitionPredictions and
// eraseCompetitionJudging. Before the Tickets, as a publication takes them.
func lockCompetitionSubmissions(ctx context.Context, tx pgx.Tx, id uuid.UUID, addresses []string) error {
	// So are the Events, Competitions (for their Entrants, scores and judges
	// too) and Series the person made or changed, which the erasure clears
	// their name from: in the order everybody takes them (lockCompetition in
	// internal/competition). Had it the Tickets first, whoever holds one of
	// these and waits for a Ticket would wait for the erasure, and the erasure
	// for them.
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM events WHERE $1 IN (archived_by, published_by, cancelled_by) ORDER BY id FOR NO KEY UPDATE`, id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		SELECT 1 FROM competitions WHERE id IN (
			SELECT m.competition_id FROM competition_entrant_members m JOIN tickets t ON t.id = m.ticket_id
			WHERE t.owner_id = $1 OR (t.owner_id IS NULL AND t.guest_email <> '' AND lower(btrim(t.guest_email)) = ANY($2::text[]))
			UNION SELECT id FROM competitions WHERE $1 IN (created_by, archived_by)
			UNION SELECT competition_id FROM competition_entrants WHERE $1 IN (created_by, status_changed_by)
			UNION SELECT competition_id FROM competition_submissions WHERE $1 IN (recorded_by, revoked_by)
			UNION SELECT competition_id FROM competition_submission_versions WHERE submitted_by = $1
			UNION SELECT competition_id FROM competition_predictions WHERE submitted_by = $1
			UNION SELECT competition_id FROM competition_judges WHERE $1 IN (user_id, assigned_by, revoked_by, scores_excluded_by)
		) ORDER BY id FOR NO KEY UPDATE`, id, addresses)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		SELECT 1 FROM competition_series WHERE $1 IN (created_by, archived_by) ORDER BY id FOR NO KEY UPDATE`, id)
	return err
}

// eraseCompetitionSubmissions takes what the person handed in for a
// Competition out of core (docs/competition-submissions.md "Account
// erasure"). tickets are theirs, before they lose their owner. What goes:
//
//   - the links and files of every version of an Entrant nobody but them is
//     in, or only holders already gone (holderGoneSQL in
//     internal/competition), whoever handed it in;
//   - of a team, the links they handed in, and the files they uploaded
//     whoever handed them in. A teammate's file stays, also in a version of
//     theirs: it may be the one that counts.
//
// A version left with nothing loses its reason too and is marked emptied. Each
// version's number, time and status stay without them. A file let go is
// detached; their own uploads are purged by erase_profile_media
// (media.RecordAccountErasure). What they uploaded or handed in as an organizer
// for somebody else is that Entrant's and stays, also where its people sent it
// again. The versions something was taken out of are the answer.
func eraseCompetitionSubmissions(ctx context.Context, tx pgx.Tx, id uuid.UUID, tickets []uuid.UUID) ([]uuid.UUID, error) {
	const nobodyLeft = `EXISTS (SELECT 1 FROM competition_entrant_members m WHERE m.entrant_id = v.entrant_id AND m.ticket_id = ANY($2::uuid[]))
		AND NOT EXISTS (SELECT 1 FROM competition_entrant_members m JOIN tickets t ON t.id = m.ticket_id
			WHERE m.entrant_id = v.entrant_id AND m.ticket_id <> ALL($2::uuid[]) AND CASE WHEN t.ticket_type = 'REGISTERED'
				THEN EXISTS (SELECT 1 FROM users hu WHERE hu.id = t.owner_id AND hu.account_state = 'active')
				ELSE btrim(COALESCE(t.guest_first_name, '') || COALESCE(t.guest_last_name, '')) <> '' END)`
	var touched []uuid.UUID
	for _, sql := range []string{
		`DELETE FROM competition_submission_files f USING competition_submission_versions v
		WHERE v.id = f.version_id AND (` + nobodyLeft + `
			OR EXISTS (SELECT 1 FROM media u WHERE u.id = f.media_id AND u.uploaded_by = $1)
				AND NOT EXISTS (SELECT 1 FROM competition_submission_files g JOIN competition_submission_versions o ON o.id = g.version_id
					WHERE g.media_id = f.media_id AND o.submitted_as = 'organizer' AND o.submitted_by = $1))
		RETURNING v.id`,
		`UPDATE competition_submission_versions v SET links = '{}'
		WHERE v.content_removed_at IS NULL AND (v.submitted_by = $1 AND v.submitted_as = 'entrant' OR ` + nobodyLeft + `)
		RETURNING v.id`,
	} {
		rows, err := tx.Query(ctx, sql, id, tickets)
		if err != nil {
			return nil, err
		}
		if touched, err = pgx.AppendRows(touched, rows, pgx.RowTo[uuid.UUID]); err != nil {
			return nil, err
		}
	}
	_, err := tx.Exec(ctx, `
		UPDATE competition_submission_versions v SET status_reason = '', content_removed_at = now()
		WHERE v.id = ANY($1) AND v.content_removed_at IS NULL AND v.links = '{}'
			AND NOT EXISTS (SELECT 1 FROM competition_submission_files f WHERE f.version_id = v.id)`, touched)
	return touched, err
}
