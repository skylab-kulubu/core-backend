package user

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// lockCompetitionSubmissions holds the Competitions the person is in, by
// their Tickets, handed something in for or judge. Whoever hands something in
// or scores it holds the same row, shared (competition.PostgresSubmissions), so
// nothing of theirs lands after eraseCompetitionSubmissions and
// eraseCompetitionJudging. Before the Tickets, as a
// publication takes them.
func lockCompetitionSubmissions(ctx context.Context, tx pgx.Tx, id uuid.UUID, addresses []string) error {
	_, err := tx.Exec(ctx, `
		SELECT 1 FROM competitions WHERE id IN (
			SELECT m.competition_id FROM competition_entrant_members m JOIN tickets t ON t.id = m.ticket_id
			WHERE t.owner_id = $1 OR (t.owner_id IS NULL AND t.guest_email <> '' AND lower(btrim(t.guest_email)) = ANY($2::text[]))
			UNION SELECT competition_id FROM competition_submission_versions WHERE submitted_by = $1
			UNION SELECT competition_id FROM competition_judges WHERE user_id = $1
		) ORDER BY id FOR NO KEY UPDATE`, id, addresses)
	return err
}

// eraseCompetitionSubmissions takes what the person handed in for a
// Competition out of core (docs/competition-submissions.md "Account
// erasure"). tickets are theirs, before they lose their owner. The links,
// files and reasons go of every version
//
//   - of an Entrant nobody but them is in, or only holders already gone
//     (holderGoneSQL in internal/competition), whoever handed it in;
//   - they handed in as one of a team.
//
// A file of theirs that a teammate or an organizer handed in again goes too,
// and that version's links stay. Each version's number, time and status stay without
// them. A file let go is detached; their own uploads are purged by
// erase_profile_media (media.RecordAccountErasure). What they uploaded or
// handed in as an organizer for somebody else is that Entrant's and stays,
// also where its people sent it again.
func eraseCompetitionSubmissions(ctx context.Context, tx pgx.Tx, id uuid.UUID, tickets []uuid.UUID) error {
	const theirs = `(v.submitted_by = $1 AND v.submitted_as = 'entrant'
		OR EXISTS (SELECT 1 FROM competition_entrant_members m WHERE m.entrant_id = v.entrant_id AND m.ticket_id = ANY($2::uuid[]))
			AND NOT EXISTS (SELECT 1 FROM competition_entrant_members m JOIN tickets t ON t.id = m.ticket_id
				WHERE m.entrant_id = v.entrant_id AND m.ticket_id <> ALL($2::uuid[]) AND CASE WHEN t.ticket_type = 'REGISTERED'
					THEN EXISTS (SELECT 1 FROM users hu WHERE hu.id = t.owner_id AND hu.account_state = 'active')
					ELSE btrim(COALESCE(t.guest_first_name, '') || COALESCE(t.guest_last_name, '')) <> '' END))`
	for _, sql := range []string{
		`DELETE FROM competition_submission_files f USING competition_submission_versions v
		WHERE v.id = f.version_id AND (` + theirs + `
			OR EXISTS (SELECT 1 FROM media u WHERE u.id = f.media_id AND u.uploaded_by = $1)
				AND NOT EXISTS (SELECT 1 FROM competition_submission_files g JOIN competition_submission_versions o ON o.id = g.version_id
					WHERE g.media_id = f.media_id AND o.submitted_as = 'organizer' AND o.submitted_by = $1))`,
		`UPDATE competition_submission_versions v SET links = '{}', status_reason = '', content_removed_at = now()
		WHERE v.content_removed_at IS NULL AND ` + theirs,
	} {
		if _, err := tx.Exec(ctx, sql, id, tickets); err != nil {
			return err
		}
	}
	return nil
}
