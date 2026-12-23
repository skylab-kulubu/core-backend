package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionImportsVersion             = "20261224410000"
	competitionImportsValidateVersion     = "20261224410100"
	competitionImportsDown                = competitionImportsVersion + "_competition_imports.down.sql"
	competitionImportKindsVersion         = "20261224760000"
	competitionImportKindsValidateVersion = "20261224760100"
	competitionImportKindsDown            = competitionImportKindsVersion + "_competition_import_kinds.down.sql"
)

// An imported row names its import, of its own Stage, and says something; it
// is the Entrant's one live score like a typed one. An import is only taken
// back, once. The release before writes as it did. Down refuses while an
// import exists; without one the rules before are back.
func TestCompetitionImportsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	r := seedCompetition(t, ctx, pool)
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	refused := func(what, constraint string, err error) {
		t.Helper()
		if _, got := pgCode(err); got != constraint {
			t.Errorf("%s: %v, want a violation of %s", what, err, constraint)
		}
	}
	if err := exec(readDown(t, competitionImportsDown)); err != nil {
		t.Fatalf("down without an import: %v", err)
	}
	if err := exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value) VALUES (gen_random_uuid(), $1, $2, $3, 'manual', 1)`,
		r.competition, r.stage, r.entrant); err != nil {
		t.Fatal(err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + competitionImportsVersion + `, ` + competitionImportsValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionImportsVersion) || !recorded(t, pool, competitionImportsValidateVersion) {
		t.Fatalf("up again: %v", err)
	}

	id := uuid.New()
	sha := strings.Repeat("a", 64)
	batch := `INSERT INTO competition_imports (id, competition_id, stage_id, format, file_sha256, based_on, row_count, written_count) VALUES ($1, $2, $3, $4, $5, $5, $6, 1)`
	if err := exec(batch, id, r.competition, r.stage, "csv", sha, 1); err != nil {
		t.Fatal(err)
	}
	refused("an unknown format", "competition_imports_format_check", exec(batch, uuid.New(), r.competition, r.stage, "xlsx", sha, 1))
	refused("more written than read", "competition_imports_check", exec(batch, uuid.New(), r.competition, r.stage, "csv", sha, 0))

	row := func(source string, batch *uuid.UUID, value, rank *int) error {
		return exec(`INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, import_id, value, external_rank)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7)`, r.competition, r.stage, r.entrant, source, batch, value, rank)
	}
	imported, unknown := "import:"+id.String(), uuid.New()
	refused("an import that is not named", "competition_submissions_import_check", row(imported, nil, new(1), nil))
	refused("an import on a typed row", "competition_submissions_import_check", row("manual", &id, new(1), nil))
	refused("a row that says nothing", "competition_submissions_import_check", row(imported, &id, nil, nil))
	refused("place 0", "competition_submissions_external_rank_check", row(imported, &id, new(1), new(0)))
	refused("an imported score beside a typed one", "competition_submissions_live_manual_idx", row(imported, &id, new(1), new(1)))
	if err := exec(`UPDATE competition_submissions SET revoked_at = now(), revoke_reason = 'x'`); err != nil {
		t.Fatal(err)
	}
	refused("an import that is not there", "competition_submissions_import_id_fkey", row("import:"+unknown.String(), &unknown, new(1), nil))
	if err := row(imported, &id, new(1), new(1)); err != nil {
		t.Fatal(err)
	}
	refused("a typed score beside an imported one", "competition_submissions_live_manual_idx", row("manual", nil, new(2), nil))
	refused("an edited place", "competition_ledger_append_only", exec(`UPDATE competition_submissions SET external_rank = 2 WHERE import_id IS NOT NULL`))

	refused("an edited import", "competition_ledger_append_only", exec(`UPDATE competition_imports SET written_count = 1, format = 'ctfd'`))
	refused("a deleted import", "competition_ledger_append_only", exec(`DELETE FROM competition_imports`))
	refused("taken back without a reason", "competition_imports_revocation_check", exec(`UPDATE competition_imports SET revoked_at = now()`))
	if err := exec(`UPDATE competition_imports SET revoked_at = now(), revoke_reason = 'Yanlış dosya', revoked_basis = 'leader'`); err != nil {
		t.Fatal(err)
	}
	refused("taken back twice", "competition_ledger_append_only", exec(`UPDATE competition_imports SET revoke_reason = 'Başka'`))

	if err := exec(readDown(t, competitionImportsDown)); err == nil || !strings.Contains(err.Error(), "imported competition results exist") {
		t.Fatalf("down with an import: %v", err)
	}

	if err := exec(readDown(t, competitionImportKindsDown)); err != nil {
		t.Fatalf("kinds down without a row: %v", err)
	}
	event := `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, 'results_imported', '{}')`
	refused("the kind after down", "competition_audit_events_kind_check", exec(event, r.competition))
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + competitionImportKindsVersion + `, ` + competitionImportKindsValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("kinds up again: %v", err)
	}
	if err := exec(event, r.competition); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, competitionImportKindsDown)); err == nil || !strings.Contains(err.Error(), "imports or exports") {
		t.Fatalf("kinds down with a row: %v", err)
	}
}
