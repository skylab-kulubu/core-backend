package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionTeamsVersion         = "20261224100000"
	competitionTeamsValidateVersion = "20261224100100"
	competitionTeamsDown            = competitionTeamsVersion + "_competition_teams.down.sql"
)

// A team has a name of its own in its Competition, case aside; a member's
// published name goes once and nothing else changes. The release before
// writes its rows as it did. Down refuses while a team exists; without one
// Apply brings everything back.
func TestCompetitionTeamsMigration(t *testing.T) {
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
	if err := exec(readDown(t, competitionTeamsDown)); err != nil {
		t.Fatalf("down without a team: %v", err)
	}
	joined := `INSERT INTO competition_audit_events (id, competition_id, kind, data) VALUES (gen_random_uuid(), $1, 'member_joined', '{}')`
	if err := exec(joined, r.competition); err == nil {
		t.Error("after down a team's change is accepted")
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version IN (` + competitionTeamsVersion + `, ` + competitionTeamsValidateVersion + `)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionTeamsVersion) ||
		!recorded(t, pool, competitionTeamsValidateVersion) {
		t.Fatalf("up again: %v", err)
	}

	team := `INSERT INTO competition_entrants (id, competition_id, kind, team_name) VALUES ($1, $2, 'team', $3)`
	first := uuid.New()
	if err := exec(team, first, r.competition, "Kediler"); err != nil {
		t.Fatal(err)
	}
	if _, constraint := pgCode(exec(team, uuid.New(), r.competition, "kediler")); constraint != "competition_entrants_team_name_key" {
		t.Errorf("the name twice: %q", constraint)
	}
	for name, err := range map[string]error{
		"a team without a name":      exec(team, uuid.New(), r.competition, " "),
		"a name of 101 characters":   exec(team, uuid.New(), r.competition, strings.Repeat("ş", 101)),
		"a least above the most":     exec(`UPDATE competitions SET team_min = 3, team_max = 2 WHERE id = $1`, r.competition),
		"a team of nobody at least":  exec(`UPDATE competitions SET team_min = 0 WHERE id = $1`, r.competition),
		"an unknown kind of change":  exec(strings.Replace(joined, "member_joined", "member_lost", 1), r.competition),
		"rolling back with the team": exec(readDown(t, competitionTeamsDown)),
	} {
		if err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := exec(`UPDATE competitions SET team_min = 2 WHERE id = $1`, r.competition); err != nil {
		t.Errorf("a least alone: %v", err)
	}

	result := uuid.New()
	if err := exec(`INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, actor_basis, standings_hash)
		VALUES ($1, $2, 1, $3, 'manual', 'leader', repeat('a', 64))`, result, r.competition, r.stage); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO competition_result_rows (result_id, position, rank, entrant_id, display_name, team_name, score)
		VALUES ($1, 1, 1, $2, 'Kediler', 'Kediler', 1000)`, result, first); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO competition_result_members (result_id, entrant_id, ticket_id, position, display_name)
		SELECT $1, $2, ticket_id, 1, 'Ada' FROM competition_entrant_members WHERE entrant_id = $3`, result, first, r.entrant); err != nil {
		t.Fatal(err)
	}
	for name, sql := range map[string]string{
		"another name":     `UPDATE competition_result_members SET display_name = 'Grace'`,
		"another place":    `UPDATE competition_result_members SET position = 2`,
		"deleting the row": `DELETE FROM competition_result_members`,
	} {
		if _, constraint := pgCode(exec(sql)); constraint != "competition_result_members_append_only" {
			t.Errorf("%s: %q", name, constraint)
		}
	}
	gone := `UPDATE competition_result_members SET display_name = NULL, name_state = 'erased'`
	if err := exec(gone); err != nil {
		t.Errorf("a name goes: %v", err)
	}
	if err := exec(gone); err == nil {
		t.Error("a name goes twice")
	}
}
