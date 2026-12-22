package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionAuditVersion = "20261223100000"
	competitionAuditDown    = competitionAuditVersion + "_competition_audit.down.sql"
)

// A row of the lifecycle record is only added: no edit, no deletion, no
// second actor. Its actor is an active account and is forgotten when the
// account goes. Down refuses while a row exists; on an empty record it
// drops everything, and Apply brings it back.
func TestCompetitionAuditMigration(t *testing.T) {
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
	if err := exec(readDown(t, competitionAuditDown)); err != nil {
		t.Fatalf("down on an empty record: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version = ` + competitionAuditVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionAuditVersion) {
		t.Fatalf("up again: %v", err)
	}

	row := uuid.New()
	if err := exec(`INSERT INTO competition_audit_events (id, competition_id, kind, actor_id, actor_basis, data)
		VALUES ($1, $2, 'status', $3, 'leader', '{"from": "draft", "to": "open"}')`, row, r.competition, r.user); err != nil {
		t.Fatal(err)
	}
	other := uuid.New()
	if err := exec(`INSERT INTO users (id, email) VALUES ($1, 'other@example.test')`, other); err != nil {
		t.Fatal(err)
	}
	for name, q := range map[string]string{
		"edit":          `UPDATE competition_audit_events SET data = '{}' WHERE id = '` + row.String() + `'`,
		"redate":        `UPDATE competition_audit_events SET at = now() - interval '1 day' WHERE id = '` + row.String() + `'`,
		"another actor": `UPDATE competition_audit_events SET actor_id = '` + other.String() + `' WHERE id = '` + row.String() + `'`,
		"edit and forget the actor": `UPDATE competition_audit_events SET actor_id = NULL, kind = 'archived'
			WHERE id = '` + row.String() + `'`,
		"delete": `DELETE FROM competition_audit_events WHERE id = '` + row.String() + `'`,
	} {
		if _, constraint := pgCode(exec(q)); constraint != "competition_audit_append_only" {
			t.Errorf("%s: %q, want the append-only refusal", name, constraint)
		}
	}
	for name, q := range map[string]string{
		"unknown kind":     `VALUES (gen_random_uuid(), $1, 'deleted', NULL, NULL, '{}')`,
		"unknown basis":    `VALUES (gen_random_uuid(), $1, 'created', NULL, 'everyone', '{}')`,
		"data not a field": `VALUES (gen_random_uuid(), $1, 'created', NULL, NULL, '[]')`,
	} {
		if err := exec(`INSERT INTO competition_audit_events (id, competition_id, kind, actor_id, actor_basis, data) `+q, r.competition); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := exec(`DELETE FROM users WHERE id = $1`, r.user); err != nil {
		t.Fatalf("purge the actor: %v", err)
	}
	var actor *uuid.UUID
	var basis string
	if err := pool.QueryRow(ctx, `SELECT actor_id, actor_basis FROM competition_audit_events WHERE id = $1`, row).Scan(&actor, &basis); err != nil ||
		actor != nil || basis != "leader" {
		t.Fatalf("after the purge: %v %q %v", actor, basis, err)
	}
	if err := exec(readDown(t, competitionAuditDown)); err == nil || !strings.Contains(err.Error(), "competition audit rows exist") {
		t.Fatalf("down with a row: %v", err)
	}
}
