package migrate_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	competitionSlugVersion = "20261223230000"
	competitionSlugDown    = competitionSlugVersion + "_competition_slug.down.sql"
)

// Every Competition has an address of its own: the ones already there, and
// one written without it, as the release before does. Down refuses while a
// result is published.
func TestCompetitionSlugMigration(t *testing.T) {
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
	if err := exec(readDown(t, competitionSlugDown)); err != nil {
		t.Fatalf("down without a result: %v", err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version = ` + competitionSlugVersion); err != nil {
		t.Fatal(err)
	}
	insert := func(name string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if err := exec(`INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, $3)`, id, r.event, name); err != nil {
			t.Fatal(err)
		}
		return id
	}
	shapes := map[uuid.UUID]string{
		r.competition:         `agc-hafta-1`,
		insert("AGC Hafta 1"): `agc-hafta-1`,
		insert("  ÇĞIİÖŞÜ — çğıiöşü!"):           `cgiiosu-cgiiosu`,
		insert("Ödül 🏆"):                         `odul`,
		insert("日本"):                             `yarisma`,
		insert(strings.Repeat("a", 47) + " bcd"): strings.Repeat("a", 47),
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, competitionSlugVersion) {
		t.Fatalf("up again: %v", err)
	}
	shapes[insert("Şifre Çözme")] = `sifre-cozme`
	for id, base := range shapes {
		var slug string
		if err := pool.QueryRow(ctx, `SELECT slug FROM competitions WHERE id = $1`, id).Scan(&slug); err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`^` + base + `-[0-9a-f]{6}$`).MatchString(slug) {
			t.Errorf("slug %q, want %s and six characters", slug, base)
		}
	}
	for _, bad := range []string{"", "Büyük", "a--b", "-a", "a b", strings.Repeat("a", 101)} {
		if err := exec(`UPDATE competitions SET slug = $2 WHERE id = $1`, r.competition, bad); err == nil {
			t.Errorf("slug %q accepted", bad)
		}
	}

	if err := exec(`INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, actor_basis, standings_hash)
		VALUES ($1, $2, 1, $3, 'manual', 'leader', repeat('a', 64))`, uuid.New(), r.competition, r.stage); err != nil {
		t.Fatal(err)
	}
	if err := exec(readDown(t, competitionSlugDown)); err == nil || !strings.Contains(err.Error(), "published competition results exist") {
		t.Fatalf("down with a result: %v", err)
	}
}
