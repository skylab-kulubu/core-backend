package user

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The anonymize_core proof's counts of the person in News
// (docs/news-workflow.md "Retention and erasure"): numbers only.
const (
	// NewsDraftsErasedCount: their drafts deleted.
	NewsDraftsErasedCount = "news_drafts_deleted"
	// NewsRecordsErasedCount: the News those drafts were all of.
	NewsRecordsErasedCount = "news_records_deleted"
	// NewsRowsAnonymizedCount: the records, versions, removals, site answers
	// and pins that no longer name them.
	NewsRowsAnonymizedCount = "news_rows_anonymized"
	// NewsEventsAnonymizedCount: the audit events, the same.
	NewsEventsAnonymizedCount = "news_events_anonymized"
	// NewsNoticesErasedCount: the notices to them.
	NewsNoticesErasedCount = "news_notices_deleted"
	// NewsNotesClearedCount: others' notes that held their name or address.
	NewsNotesClearedCount = "news_notes_cleared"
)

// lockNews locks the News that name the person, before their users row as the
// publisher does (it holds the News, then reads who sent it). A transition
// under way ends first: it may still copy the person to a new draft or notice.
func lockNews(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM news n
		WHERE $1 IN (n.created_by, n.trashed_by, n.unpublished_by, n.archived_by)
			OR n.id IN (SELECT news_id FROM news_versions
				WHERE $1 IN (created_by, updated_by, submitted_by, leader_reviewed_by, decided_by)
				UNION ALL SELECT news_id FROM news_surface_requests WHERE decided_by = $1
				UNION ALL SELECT news_id FROM news_surface_pins WHERE pinned_by = $1
				UNION ALL SELECT news_id FROM news_media_removals WHERE removed_by = $1)
		ORDER BY n.id FOR NO KEY UPDATE`, id)
	return err
}

// eraseNews takes the person out of News (lockNews holds them). What they
// wrote for the club stays: every version that was sent, and what the surfaces
// show; inscribed names no person and is not called. A draft of theirs never
// sent goes only when it is known that nobody else wrote any of it
// (others_wrote false; NULL is not known), and no import made it.
// A Media that a deleted draft alone showed is purged as any other
// (docs/news-workflow.md "Media").
func eraseNews(ctx context.Context, tx pgx.Tx, id uuid.UUID, counts map[string]int64) error {
	// The revision goes up: an editor open on the draft is refused, not
	// written over nothing.
	var drafts int64
	if err := tx.QueryRow(ctx, `
		WITH drafts AS (
			DELETE FROM news_versions v USING news n
			WHERE n.id = v.news_id AND n.source <> 'import' AND v.state = 'draft' AND v.submitted_at IS NULL
				AND v.created_by = $1 AND v.others_wrote IS FALSE
			RETURNING v.news_id
		), touched AS (
			UPDATE news SET revision = revision + 1 WHERE id IN (SELECT news_id FROM drafts) RETURNING 1
		)
		SELECT count(*) FROM drafts`, id).Scan(&drafts); err != nil {
		return err
	}
	counts[NewsDraftsErasedCount] = drafts
	tag, err := tx.Exec(ctx, `DELETE FROM news n
		WHERE n.created_by = $1 AND n.live_version_id IS NULL AND n.published_slug IS NULL AND n.inscribed_state = 'none'
			AND NOT EXISTS (SELECT 1 FROM news_versions v WHERE v.news_id = n.id)`, id)
	if err != nil {
		return err
	}
	counts[NewsRecordsErasedCount] = tag.RowsAffected()
	for _, statement := range []struct{ count, sql string }{
		{NewsRowsAnonymizedCount, `UPDATE news SET created_by = NULLIF(created_by, $1), trashed_by = NULLIF(trashed_by, $1),
				unpublished_by = NULLIF(unpublished_by, $1), archived_by = NULLIF(archived_by, $1)
			WHERE $1 IN (created_by, trashed_by, unpublished_by, archived_by)`},
		// The decision's note is its writer's: YK's, else the Leader's.
		{NewsRowsAnonymizedCount, `UPDATE news_versions SET created_by = NULLIF(created_by, $1), updated_by = NULLIF(updated_by, $1),
				submitted_by = NULLIF(submitted_by, $1), leader_reviewed_by = NULLIF(leader_reviewed_by, $1), decided_by = NULLIF(decided_by, $1),
				decision_note = CASE WHEN COALESCE(decided_by, leader_reviewed_by) = $1 THEN NULL ELSE decision_note END
			WHERE $1 IN (created_by, updated_by, submitted_by, leader_reviewed_by, decided_by)`},
		{NewsRowsAnonymizedCount, `UPDATE news_media_removals SET removed_by = NULL, reason = NULL WHERE removed_by = $1`},
		{NewsRowsAnonymizedCount, `UPDATE news_surface_requests SET decided_by = NULL, note = NULL WHERE decided_by = $1`},
		{NewsRowsAnonymizedCount, `UPDATE news_surface_pins SET pinned_by = NULL WHERE pinned_by = $1`},
		{NewsEventsAnonymizedCount, `UPDATE news_events SET actor_id = NULL, note = NULL WHERE actor_id = $1`},
		{NewsNoticesErasedCount, `DELETE FROM news_notices WHERE person_id = $1`},
	} {
		tag, err := tx.Exec(ctx, statement.sql, id)
		if err != nil {
			return err
		}
		counts[statement.count] += tag.RowsAffected()
	}
	return nil
}

// clearNewsNotes drops the notes others left on News that hold a needle: the
// decisions', the sites' answers', the removals' reasons and the audit
// events'. What a version shows, or showed, is not a note and stays.
func clearNewsNotes(ctx context.Context, tx pgx.Tx, needles []string, counts map[string]int64) error {
	for _, statement := range []string{
		`UPDATE news_versions SET decision_note = NULL
		WHERE EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(decision_note), n) > 0)`,
		`UPDATE news_surface_requests SET note = NULL
		WHERE EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(note), n) > 0)`,
		`UPDATE news_media_removals SET reason = NULL
		WHERE EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(reason), n) > 0)`,
		`UPDATE news_events SET note = NULL
		WHERE EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(note), n) > 0)`,
	} {
		tag, err := tx.Exec(ctx, statement, needles)
		if err != nil {
			return err
		}
		counts[NewsNotesClearedCount] += tag.RowsAffected()
	}
	return nil
}
