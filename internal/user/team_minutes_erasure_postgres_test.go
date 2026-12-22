package user_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Account erasure in the team meetings' minutes: they forget the person as
// their writer, and the notes or a decision that hold their full name or
// address go whole; every other text stays as it was.
func TestAnonymizationClearsTheMinutesThatNameThePerson(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, single := uuid.New(), uuid.New()
	for id, p := range map[uuid.UUID]user.Profile{
		person: {Email: "isil.oz@example.test", FirstName: "Işıl", LastName: "Öz"},
		single: {Email: "tek@example.test", FirstName: "Kararlar"},
	} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, p); err != nil {
			t.Fatal(err)
		}
	}
	type text struct {
		notes     string
		decisions []string
	}
	before := []text{
		{"Katılanlar: IŞIL ÖZ, Ali", []string{"Bütçe onaylandı", "işıl öz fiyat alacak"}},
		{"Işıl geldi. Kararlar aşağıda", []string{"ISIL.OZ@example.test adresine yazılacak", "Kararlar yayımlandı"}},
		{"Kimse adı yok", []string{}},
	}
	after := []text{
		{"", []string{"Bütçe onaylandı"}},
		{"Işıl geldi. Kararlar aşağıda", []string{"Kararlar yayımlandı"}},
		before[2],
	}
	ids := make([]uuid.UUID, len(before))
	for i, b := range before {
		ids[i] = uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO team_meetings (id, team_group_id, title, starts_at, ends_at)
			VALUES ($1, gen_random_uuid(), 'Haftalık', now(), now() + interval '1 hour')`, ids[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO team_meeting_minutes (meeting_id, notes, decisions, created_by, updated_by, published_at, published_by,
				corrected_at, corrected_by, chair_id)
			VALUES ($1, $2, $3, $4, $4, now(), $4, now(), $4, $4)`, ids[i], b.notes, b.decisions, person); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uuid.UUID{single, person} {
		if _, err := users.RequestDeletion(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		if err := users.AnonymizeAccount(ctx, id, time.Now().UTC(), nil); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range after {
		var got text
		var version int
		var named, published bool
		if err := pool.QueryRow(ctx, `SELECT notes, decisions, version,
			COALESCE(created_by, updated_by, published_by, corrected_by, chair_id) IS NOT NULL,
			published_at IS NOT NULL FROM team_meeting_minutes WHERE meeting_id = $1`, ids[i]).
			Scan(&got.notes, &got.decisions, &version, &named, &published); err != nil {
			t.Fatal(err)
		}
		wantVersion := 1
		if want.notes != before[i].notes || !slices.Equal(want.decisions, before[i].decisions) {
			wantVersion = 2
		}
		if got.notes != want.notes || !slices.Equal(got.decisions, want.decisions) || version != wantVersion || named || !published {
			t.Errorf("minutes %d: %+v version %d named %v published %v, want %+v version %d", i, got, version, named, published, want, wantVersion)
		}
	}
}
