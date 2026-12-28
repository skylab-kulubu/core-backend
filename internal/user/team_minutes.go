package user

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// clearTeamTexts applies the free text rule of account erasure
// (docs/account-erasure-command.md §8) to the team meetings' minutes, the
// team polls, the courses and resources of the Teams, their notices and the
// notes on News (clearNewsNotes): a field that holds one of the person's
// addresses or their full name is deleted whole; the case and the Turkish
// letters do not matter, and a name of one word is not looked for. It runs
// before the person's row loses their names.
func clearTeamTexts(ctx context.Context, tx pgx.Tx, id uuid.UUID, addresses []string, at time.Time, counts map[string]int64) error {
	var first, last string
	if err := tx.QueryRow(ctx, `SELECT first_name, last_name FROM users WHERE id = $1`, id).Scan(&first, &last); err != nil {
		return err
	}
	var needles []string
	if first, last = strings.TrimSpace(first), strings.TrimSpace(last); first != "" && last != "" {
		needles = append(needles, FoldName(first+" "+last))
	}
	for _, address := range normalizedAddresses(addresses) {
		if address != "" {
			needles = append(needles, FoldName(address))
		}
	}
	counts[NewsNotesClearedCount] = 0
	if len(needles) == 0 {
		return nil
	}
	if err := clearTeamMinutes(ctx, tx, needles, at); err != nil {
		return err
	}
	if err := clearTeamPolls(ctx, tx, needles); err != nil {
		return err
	}
	if err := clearTeamNotices(ctx, tx, needles); err != nil {
		return err
	}
	if err := clearNewsNotes(ctx, tx, needles, counts); err != nil {
		return err
	}
	return clearTeamLearning(ctx, tx, needles)
}

// clearTeamNotices clears the notices, archived ones too, that hold a needle.
func clearTeamNotices(ctx context.Context, tx pgx.Tx, needles []string) error {
	_, err := tx.Exec(ctx, `UPDATE team_notices SET body = $2
		WHERE EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(body), n) > 0)`, needles, erasedText)
	return err
}

// clearTeamMinutes clears the notes and the decisions that hold a needle. The
// version is raised, so an editor still open cannot write the text back.
func clearTeamMinutes(ctx context.Context, tx pgx.Tx, needles []string, at time.Time) error {
	_, err := tx.Exec(ctx, `
		WITH cleared AS (
			SELECT mn.meeting_id,
				CASE WHEN EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(mn.notes), n) > 0)
					THEN '' ELSE mn.notes END AS notes,
				ARRAY(SELECT d.line FROM unnest(mn.decisions) WITH ORDINALITY AS d(line, position)
					WHERE NOT EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(d.line), n) > 0)
					ORDER BY d.position) AS decisions
			FROM team_meeting_minutes mn
		)
		UPDATE team_meeting_minutes mn
		SET notes = c.notes, decisions = c.decisions, version = mn.version + 1, updated_at = $2
		FROM cleared c
		WHERE c.meeting_id = mn.meeting_id AND (c.notes <> mn.notes OR c.decisions <> mn.decisions)`, needles, at)
	return err
}
