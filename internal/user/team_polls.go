package user

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// erasedText is what a text that cannot be empty holds once it is deleted.
const erasedText = "[silindi]"

// clearTeamPolls clears the texts of the polls and their options, archived
// ones too, that hold a needle; the counts stay.
func clearTeamPolls(ctx context.Context, tx pgx.Tx, needles []string) error {
	holds := func(column string) string {
		return `EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(` + column + `), n) > 0)`
	}
	cleared := func(column, to string) string {
		return column + ` = CASE WHEN ` + holds(column) + ` THEN ` + to + ` ELSE ` + column + ` END`
	}
	for _, sql := range []string{
		`UPDATE team_polls SET ` + cleared("title", "$2") + `, ` + cleared("description", "''") + `, ` + cleared("outcome", "''") + `
			WHERE ` + holds("title") + ` OR ` + holds("description") + ` OR ` + holds("outcome"),
		`UPDATE team_poll_options SET ` + cleared("title", "$2") + `, ` + cleared("description", "''") + `, ` + cleared("link", "''") + `
			WHERE ` + holds("title") + ` OR ` + holds("description") + ` OR ` + holds("link"),
	} {
		if _, err := tx.Exec(ctx, sql, needles, erasedText); err != nil {
			return err
		}
	}
	return nil
}
