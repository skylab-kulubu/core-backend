package user_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Account erasure in the texts of the polls and their options, archived ones
// too: one that holds the person's full name or address goes whole, a title,
// which cannot be empty, as "[silindi]"; every other text and the counts stay.
func TestAnonymizationClearsThePollsThatNameThePerson(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person := uuid.New()
	if _, _, err := user.NewService(users).Ensure(ctx, person, user.Profile{Email: "isil.oz@example.test", FirstName: "Işıl", LastName: "Öz"}); err != nil {
		t.Fatal(err)
	}
	named, other, option, plain := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO team_polls (id, team_group_id, title, description, outcome, kind, closes_at, closed_at, voters, archived_at)
			VALUES ($1, gen_random_uuid(), 'IŞIL ÖZ için hediye', 'isil.oz@example.test adresine yazın', 'Işıl Öz seçildi', 'ideas', now(), now(), 3, now())`, []any{named}},
		{`INSERT INTO team_polls (id, team_group_id, title, description, outcome, kind, closes_at)
			VALUES ($1, gen_random_uuid(), 'Işıl gelsin mi', 'Öz bir açıklama', '', 'ideas', now())`, []any{other}},
		{`INSERT INTO team_poll_options (id, poll_id, position, title, description, link)
			VALUES ($1, $2, 0, 'Işıl Öz', 'Drone', 'https://example.test/?q=ISIL.OZ@example.test')`, []any{option, named}},
		{`INSERT INTO team_poll_options (id, poll_id, position, title, description, link)
			VALUES ($1, $2, 1, 'Drone', 'işıl öz önerdi', 'https://example.test/drone')`, []any{plain, named}},
		{`INSERT INTO team_poll_option_totals (option_id, support, neutral, against) VALUES ($1, 2, 0, 1)`, []any{option}},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uuid.UUID]string{named: "[silindi]||", other: "Işıl gelsin mi|Öz bir açıklama|"} {
		var got string
		if err := pool.QueryRow(ctx, `SELECT concat_ws('|', title, description, outcome) FROM team_polls WHERE id = $1`, id).Scan(&got); err != nil || got != want {
			t.Errorf("poll %q (%v), want %q", got, err, want)
		}
	}
	for id, want := range map[uuid.UUID]string{option: "[silindi]|Drone||2", plain: "Drone||https://example.test/drone|0"} {
		var got string
		if err := pool.QueryRow(ctx, `SELECT concat_ws('|', o.title, o.description, o.link, COALESCE(t.support, 0))
			FROM team_poll_options o LEFT JOIN team_poll_option_totals t ON t.option_id = o.id WHERE o.id = $1`, id).Scan(&got); err != nil || got != want {
			t.Errorf("option %q (%v), want %q", got, err, want)
		}
	}
}
