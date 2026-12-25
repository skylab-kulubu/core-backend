package migrate_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const teamLogoVersion = "20261223160000"

// A Team's logo: the role takes a team_logo Media alone, and no legacy one;
// the attachment keeps the Media, and removing it detaches it. The down
// removes the attachments and the role and keeps every other role; Apply
// brings the role back.
func TestTeamLogoMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	fits := func(role, purpose string) bool {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT media_purpose_fits_role('core', $1, $2)`, role, purpose).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !fits("team_logo", "team_logo") || fits("team_logo", "legacy") || fits("team_logo", "event_cover") ||
		!fits("problem_report_image", "problem_report_image") || fits("problem_report_image", "legacy") {
		t.Fatal("the role tables")
	}

	// The migration recorded anew finds its work done.
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+teamLogoVersion); err != nil {
		t.Fatal(err)
	}
	if report, err := migrate.ApplyReport(ctx, pool); err != nil || len(report.Applied) != 0 || !recorded(t, pool, teamLogoVersion) {
		t.Fatalf("recorded anew: %v %v", report, err)
	}

	group := uuid.NewString()
	link := func(id uuid.UUID) error {
		_, err := pool.Exec(ctx, `INSERT INTO media_attachments (media_id, owner_service, owner_type, owner_id, role)
			VALUES ($1, 'core', 'group', $2, 'team_logo')`, id, group)
		return err
	}
	status := func(id uuid.UUID) string {
		t.Helper()
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM media WHERE id = $1`, id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	logo := posterMedia(t, pool, "team_logo", "image/png")
	for _, purpose := range []string{"event_cover", "legacy"} {
		if err := link(posterMedia(t, pool, purpose, "image/png")); err == nil {
			t.Errorf("a %s Media became a logo", purpose)
		}
	}
	if err := link(logo); err != nil {
		t.Fatal(err)
	}
	if got := status(logo); got != "attached" {
		t.Fatalf("a linked logo is %s", got)
	}

	undoTeamLogo(t, pool)
	if got := status(logo); got != "detached" {
		t.Fatalf("after the down the logo is %s", got)
	}
	if fits("team_logo", "team_logo") || !fits("problem_report_image", "problem_report_image") || !fits("event_map", "event_map") {
		t.Fatal("after the down: the role tables")
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if !fits("team_logo", "team_logo") || fits("team_logo", "legacy") {
		t.Fatal("after Apply: the role tables")
	}
}

// undoTeamLogo rolls back the Team logo's role, so that an older down
// migration, which writes the role tables back as they were, can run;
// applying again brings it back.
func undoTeamLogo(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), readDown(t, teamLogoVersion+"_team_logo.down.sql")); err != nil {
		t.Fatalf("team logo down: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM schema_migrations WHERE version = `+teamLogoVersion); err != nil {
		t.Fatal(err)
	}
}
