package problemreport

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

func TestPostgresProblemReport(t *testing.T) {
	ctx := context.Background()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	person := authz.Principal{ID: uuid.NewString()}
	other := authz.Principal{ID: uuid.NewString()}
	for _, p := range []authz.Principal{person, other} {
		if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,first_name,last_name) VALUES ($1,$2,'A','B')`, p.ID, p.ID+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	team := uuid.New()
	apps := owners{"skyapp": team, "another": uuid.New()}
	s := NewService(NewPostgresStore(pool), apps)
	in := Input{App: "skyapp", Kind: "other", Description: "📱 Ekran boş kaldı.", Context: DeviceContext{"1", "ios", "18", "phone", "tr", "/screen"}}
	// Concurrent retries consume one slot, including when the quota is full.
	var wg sync.WaitGroup
	ids := make([]uuid.UUID, 6)
	for i := range ids {
		wg.Go(func() {
			created, err := s.Create(ctx, person, in, " same ")
			if err != nil || created.ID == uuid.Nil || created.Status != "open" || created.Answer != nil || created.Context != in.Context {
				t.Errorf("creation: %v", err)
				return
			}
			ids[i] = created.ID
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatal("retry inserted a second report")
		}
	}
	var storedTeam uuid.UUID
	var n int
	if err := pool.QueryRow(ctx, `SELECT team_group_id,octet_length(request_hash) FROM problem_reports WHERE id=$1`, ids[0]).Scan(&storedTeam, &n); err != nil || storedTeam != team || n != 32 {
		t.Fatalf("owner or key: %v", err)
	}
	if r, err := s.Create(ctx, other, in, "same"); err != nil || r.ID == ids[0] {
		t.Fatalf("key is not scoped to the reporter: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE problem_reports SET answer='fixed',status='closed' WHERE id=$1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	apps["skyapp"] = uuid.New()
	if r, err := s.Create(ctx, person, in, "same"); err != nil || r.ID != ids[0] {
		t.Fatalf("replay after owner change: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT team_group_id FROM problem_reports WHERE id=$1`, ids[0]).Scan(&storedTeam); err != nil || storedTeam != team {
		t.Fatal("replay reassigned the report")
	}
	mine, err := s.Mine(ctx, person)
	if err != nil || len(mine) != 1 || mine[0].ID != ids[0] || mine[0].Answer == nil || *mine[0].Answer != "fixed" {
		t.Fatalf("mine: %v", err)
	}
	different := in
	different.Context.Screen = "/different"
	if _, err := s.Create(ctx, person, different, "same"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("key reuse: %v", err)
	}
	// Another app counts towards the same personal budget. Two requests
	// with no key at the last slot must not both succeed.
	different.App = "another"
	for range 3 {
		if _, err := s.Create(ctx, person, different, ""); err != nil {
			t.Fatal(err)
		}
	}
	failures := make([]error, 2)
	for i := range failures {
		wg.Go(func() { _, failures[i] = s.Create(ctx, person, in, "") })
	}
	wg.Wait()
	var limited *RateLimitError
	if (failures[0] == nil) == (failures[1] == nil) || !errors.As(errors.Join(failures...), &limited) || limited.RetryAfter <= 0 || limited.RetryAfter > 24*time.Hour {
		t.Fatalf("last slot: %v", failures)
	}
	if r, err := s.Create(ctx, person, in, "same"); err != nil || r.ID != ids[0] {
		t.Fatalf("retry at quota: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE problem_reports SET created_at=now()-interval '24 hours' WHERE id=$1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, person, in, ""); err != nil {
		t.Fatalf("expired slot: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET account_state='deletion_pending',deletion_requested_at=now() WHERE id=$1`, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, other, in, "same"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("inactive replay: %v", err)
	}
	if mine, err := s.Mine(ctx, other); err != nil || len(mine) != 0 {
		t.Fatalf("inactive list: %v", err)
	}
}
