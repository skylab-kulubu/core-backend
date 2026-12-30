package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// The Team audit record takes user.delete and user.logout beside every
// action before them. The down runs with such rows there and keeps them: the
// check before comes back NOT VALID, refusing only new ones. The migrations
// then run again over those rows.
func TestPersonDeleteLogoutAuditMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const versions = "20261231100000, 20261231100100"
	reapply := func(want int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version IN (`+versions+`)`); err != nil {
			t.Fatal(err)
		}
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(report.Applied) != want {
			t.Fatalf("applied %v, want %d: %v", report.Applied, want, err)
		}
	}
	reapply(0)
	audit := teamaudit.NewPostgres(pool)
	write := func(action teamaudit.Action) error {
		id, err := audit.Begin(ctx, teamaudit.Record{
			Actor:  teamaudit.Actor{ID: uuid.New(), Basis: teamaudit.BasisPrivileged, Client: "test"},
			Action: action, TargetUserID: uuid.New(),
		})
		if err != nil {
			return err
		}
		return audit.Finish(ctx, id, teamaudit.OutcomeOK, "", nil)
	}
	added := []teamaudit.Action{teamaudit.ActionUserDelete, teamaudit.ActionUserLogout}
	for _, action := range append([]teamaudit.Action{teamaudit.ActionUserDisable, teamaudit.ActionUserRoles}, added...) {
		if err := write(action); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	for _, name := range []string{"20261231100100_person_delete_logout_audit_validate.down.sql", "20261231100000_person_delete_logout_audit.down.sql"} {
		if _, err := pool.Exec(ctx, readDown(t, name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM team_audit_records WHERE action IN ('user.delete', 'user.logout')`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("%d rows after the down, want 2: %v", rows, err)
	}
	for _, action := range added {
		if write(action) == nil {
			t.Errorf("the down left %s", action)
		}
	}
	if err := write(teamaudit.ActionUserDisable); err != nil {
		t.Fatalf("the down lost an earlier action: %v", err)
	}
	reapply(2)
	for _, action := range teamaudit.Actions {
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT convalidated AND pg_get_constraintdef(oid) LIKE '%''' || $1 || '''%' FROM pg_constraint
			WHERE conrelid = 'team_audit_records'::regclass AND conname = 'team_audit_records_action_check'`, string(action)).Scan(&ok); err != nil || !ok {
			t.Errorf("the validated action check leaves out %s (%v)", action, err)
		}
	}
}
