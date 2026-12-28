package user

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// clearTeamStatusNotes applies the free text rule of account erasure
// (docs/account-erasure-command.md §8) to the Teams' status updates: a note
// that holds one of the person's addresses or their full name is deleted
// whole; the case and the Turkish letters do not matter, and a name of one
// word is not looked for. It runs before the person's row loses their names.
func clearTeamStatusNotes(ctx context.Context, tx pgx.Tx, id uuid.UUID, addresses []string) error {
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
	if len(needles) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE team_status_updates SET note = ''
		WHERE note <> '' AND EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(note), n) > 0)`, needles)
	return err
}
