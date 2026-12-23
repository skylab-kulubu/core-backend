package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	certificateAwardsVersion         = "20261224700000"
	certificateAwardsValidateVersion = "20261224700100"
	certificateAwardsDown            = certificateAwardsVersion + "_certificate_awards.down.sql"
)

// undoCertificateAwards rolls the Award certificates back, which build on
// the Competitions' results and Awards; the next Apply brings them again.
func undoCertificateAwards(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, sql := range []string{
		readDown(t, certificateAwardsDown),
		`DELETE FROM schema_migrations WHERE version IN (` + certificateAwardsVersion + `, ` + certificateAwardsValidateVersion + `)`,
	} {
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatalf("undo the award certificates: %v", err)
		}
	}
}

// A Ticket has one active participation certificate, as before, and one per
// Award beside it; an Award's row names all it prints. What the release
// before wrote is a participation certificate. Down refuses while an Award
// certificate exists.
func TestCertificateAwardsMigration(t *testing.T) {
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
	ticket := uuid.New()
	if err := exec(`INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email)
		SELECT $1, event_id, 'GUEST', 'Ada', 'Lovelace', 'award@example.test' FROM competitions WHERE id = $2`, ticket, r.competition); err != nil {
		t.Fatal(err)
	}
	undoCertificateAwards(t, pool)
	// The insert of the release before, on both schemas.
	participation := func() error {
		return exec(`INSERT INTO certificates (id, event_id, ticket_id, serial, recipient_name, recipient_email, event_name, owner_team, verify_url)
			SELECT gen_random_uuid(), event_id, id, gen_random_uuid()::text, 'Ada', '', 'E', 'AGC', '' FROM tickets WHERE id = $1`, ticket)
	}
	if err := participation(); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, certificateAwardsVersion) ||
		!recorded(t, pool, certificateAwardsValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	var kind string
	if err := pool.QueryRow(ctx, `SELECT kind FROM certificates WHERE ticket_id = $1`, ticket).Scan(&kind); err != nil || kind != "participation" {
		t.Errorf("a certificate from before: %q %v", kind, err)
	}
	if _, constraint := pgCode(participation()); constraint != "certificates_event_ticket_participation_key" {
		t.Errorf("a second participation certificate: %q", constraint)
	}

	result, first, second := uuid.New(), uuid.New(), uuid.New()
	if err := exec(`INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, actor_basis, standings_hash)
		VALUES ($1, $2, 1, $3, 'manual', 'leader', repeat('a', 64))`, result, r.competition, r.stage); err != nil {
		t.Fatal(err)
	}
	for i, id := range []uuid.UUID{first, second} {
		if err := exec(`INSERT INTO competition_awards (id, competition_id, title, kind, position) VALUES ($1, $2, 'Ödül', 'manual', $3)`, id, r.competition, i+1); err != nil {
			t.Fatal(err)
		}
	}
	award := func(id uuid.UUID, title any) error {
		return exec(`INSERT INTO certificates (id, event_id, ticket_id, serial, recipient_name, recipient_email, event_name, owner_team, verify_url,
				kind, competition_id, competition_result_id, award_id, award_title, award_rank, competition_name, team_name)
			SELECT gen_random_uuid(), event_id, id, gen_random_uuid()::text, 'Ada', '', 'E', 'AGC', '',
				'award', $2, $3, $4, $5, 1, 'Hafta 5', '' FROM tickets WHERE id = $1`, ticket, r.competition, result, id, title)
	}
	for _, id := range []uuid.UUID{first, second} {
		if err := award(id, "Birincilik"); err != nil {
			t.Fatalf("an award's certificate beside the participation one: %v", err)
		}
	}
	for want, err := range map[string]error{
		"certificates_award_ticket_key":       award(first, "Birincilik"),
		"certificates_award_check":            award(first, nil),
		"certificates_competition_award_fkey": award(uuid.New(), "Birincilik"),
	} {
		if _, constraint := pgCode(err); constraint != want {
			t.Errorf("refused by %q (%v), want %q", constraint, err, want)
		}
	}
	if err := exec(`UPDATE certificates SET revoked_at = now() WHERE award_id = $1`, first); err != nil {
		t.Fatal(err)
	}
	if err := award(first, "Birincilik"); err != nil {
		t.Errorf("again after it was revoked: %v", err)
	}
	if err := exec(readDown(t, certificateAwardsDown)); err == nil || !strings.Contains(err.Error(), "award certificates exist") {
		t.Fatalf("down with an award certificate: %v", err)
	}
}
