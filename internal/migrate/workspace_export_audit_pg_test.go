package migrate_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// The Team audit record takes a workspace.export row and every action
// before it, its check validated; the older release's rollback leaves the
// check wide, as rows of the new action may be there.
func TestWorkspaceExportAuditMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	reapply := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version IN (20261222200000, 20261222201000)`); err != nil {
			t.Fatal(err)
		}
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(report.Applied) != 0 {
			t.Fatalf("applied %v: %v", report.Applied, err)
		}
	}
	reapply()
	audit := teamaudit.NewPostgres(pool)
	group := uuid.NewString()
	for _, actor := range []teamaudit.Actor{
		{ID: uuid.New(), Basis: teamaudit.BasisLeader, ViaGroupID: group, Client: "test"},
		{ID: uuid.New(), Basis: teamaudit.BasisPrivileged, Client: "test"},
	} {
		id, err := audit.Begin(ctx, teamaudit.Record{Actor: actor, Action: teamaudit.ActionWorkspaceExport, GroupID: group, GroupPath: "/UYELER/ARGE/AIRLAB"})
		if err != nil {
			t.Fatal(err)
		}
		if err := audit.Finish(ctx, id, teamaudit.OutcomeOK, "", &teamaudit.State{Export: &teamaudit.ExportInfo{Report: "attendance", Format: "csv", Rows: 3}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, action := range teamaudit.Actions {
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT convalidated AND pg_get_constraintdef(oid) LIKE '%''' || $1 || '''%' FROM pg_constraint
			WHERE conrelid = 'team_audit_records'::regclass AND conname = 'team_audit_records_action_check'`, string(action)).Scan(&ok); err != nil || !ok {
			t.Errorf("the validated action check leaves out %s (%v)", action, err)
		}
	}
	for _, name := range []string{"20261222201000_workspace_export_audit_validate.down.sql", "20261222200000_workspace_export_audit.down.sql"} {
		if _, err := pool.Exec(ctx, readDown(t, name)); err != nil {
			t.Fatal(err)
		}
	}
	reapply()
}
