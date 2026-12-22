package user

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// clearTeamLearning clears the texts of the courses, modules and resources,
// archived ones too, that hold a needle; a tag that holds one goes.
func clearTeamLearning(ctx context.Context, tx pgx.Tx, needles []string) error {
	holds := func(column string) string {
		return `EXISTS (SELECT 1 FROM unnest($1::text[]) n WHERE strpos(core_name_fold(` + column + `), n) > 0)`
	}
	cleared := func(column, to string) string {
		return column + ` = CASE WHEN ` + holds(column) + ` THEN ` + to + ` ELSE ` + column + ` END`
	}
	for _, sql := range []string{
		`UPDATE team_courses SET ` + cleared("title", "$2") + `, ` + cleared("summary", "''") + ` WHERE ` + holds("title") + ` OR ` + holds("summary"),
		`UPDATE team_course_modules SET ` + cleared("title", "$2") + `, ` + cleared("summary", "''") + ` WHERE ` + holds("title") + ` OR ` + holds("summary"),
		`UPDATE team_resources SET ` + cleared("title", "$2") + `, ` + cleared("url", "''") + `, ` + cleared("note", "''") + `,
			tags = ARRAY(SELECT tag FROM unnest(tags) WITH ORDINALITY AS each_tag(tag, position) WHERE NOT ` + holds("tag") + ` ORDER BY position)
			WHERE ` + holds("title") + ` OR ` + holds("url") + ` OR ` + holds("note") + ` OR ` + holds("array_to_string(tags, E'\\n')"),
	} {
		if _, err := tx.Exec(ctx, sql, needles, erasedText); err != nil {
			return err
		}
	}
	return nil
}
