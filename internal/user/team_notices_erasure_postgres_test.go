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

// Account erasure in the Teams' notices, archived ones too: they stay
// without the person; one that holds their full name or address becomes
// "[silindi]", whoever wrote it.
func TestAnonymizationForgetsThePersonInTheTeamNotices(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, other := uuid.New(), uuid.New()
	for id, p := range map[uuid.UUID]user.Profile{
		person: {Email: "isil.oz@example.test", FirstName: "Işıl", LastName: "Öz"}, other: {Email: "baska@example.test", FirstName: "Başka", LastName: "Kişi"},
	} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, p); err != nil {
			t.Fatal(err)
		}
	}
	want := map[uuid.UUID]string{}
	for _, n := range []struct {
		body, want string
		by         uuid.UUID
	}{
		{"Toplantı Zoom'da", "Toplantı Zoom'da", person}, {"IŞIL ÖZ bu hafta yok", "[silindi]", other},
		{"Soru: ISIL.OZ@example.test", "[silindi]", person}, {"Işıl gelsin", "Işıl gelsin", other},
	} {
		id := uuid.New()
		want[id] = n.want
		if _, err := pool.Exec(ctx, `INSERT INTO team_notices (id, team_group_id, body, created_by, updated_by, archived_at, archived_by) VALUES ($1, $2, $3, $4, $4, now(), $4)`,
			id, uuid.New(), n.body, n.by); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	for id, text := range want {
		var got string
		if err := pool.QueryRow(ctx, `SELECT body FROM team_notices WHERE id = $1`, id).Scan(&got); err != nil || got != text {
			t.Errorf("notice %q (%v), want %q", got, err, text)
		}
	}
	var hers, others int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE $1 IN (created_by, updated_by, archived_by)),
		count(*) FILTER (WHERE created_by = $2 AND updated_by = $2 AND archived_by = $2) FROM team_notices`, person, other).Scan(&hers, &others); err != nil || hers != 0 || others != 2 {
		t.Errorf("%d still name the person, %d the other (%v)", hers, others, err)
	}
}
