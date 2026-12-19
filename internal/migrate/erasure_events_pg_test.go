package migrate_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The erasure events' migration: rows from before it read as confirmed over
// HTTP, it goes back while nothing was published, and refuses to once an
// event or a reply is part of the completion proof.
func TestErasureEventsMigration(t *testing.T) {
	const version, validation = "20261220110000", "20261220110100"
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.ApplyBefore(ctx, pool, 20261220110000); err != nil {
		t.Fatal(err)
	}
	store := user.NewPostgresStore(pool)
	subject := uuid.New()
	if _, _, err := user.NewService(store).Ensure(ctx, subject, user.Profile{Email: "erasure-events@example.test"}); err != nil {
		t.Fatal(err)
	}
	request, err := store.RequestDeletion(ctx, subject, nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO account_deletion_steps (request_id, step, counts) VALUES ($1, 'erase_skynotify', '{"rows":1}')`, request.ID)
	apply := func() {
		t.Helper()
		if err := migrate.Apply(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if !recorded(t, pool, version) || !recorded(t, pool, validation) {
			t.Fatal("the migration is not recorded")
		}
	}
	apply()
	var transport string
	var replied bool
	if err := pool.QueryRow(ctx, `SELECT transport, reply_received_at IS NOT NULL FROM account_deletion_steps WHERE request_id = $1`, request.ID).Scan(&transport, &replied); err != nil || transport != "http" || replied {
		t.Fatalf("an older row: transport %q, replied %v, %v", transport, replied, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE account_deletion_steps SET transport = 'fax'`); err == nil {
		t.Fatal("the CHECK took an unknown transport")
	}

	down := readDown(t, version+"_account_erasure_events.down.sql")
	exec(readDown(t, validation+"_validate_account_erasure_events.down.sql"))
	exec(down)
	exec(`DELETE FROM schema_migrations WHERE version IN (` + version + `,` + validation + `)`)
	apply()

	exec(`INSERT INTO account_deletion_dispatches (request_id, event_id, dispatched_at, steps) VALUES ($1, $2, now(), '{erase_skymail}')`, request.ID, uuid.New())
	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "completion proof") {
		t.Fatalf("down over a published event: %v", err)
	}
	// With the records lost the shape alone proves the migration ran.
	exec(`DELETE FROM schema_migrations WHERE version IN (` + version + `,` + validation + `)`)
	report, err := migrate.ApplyReport(ctx, pool)
	if err != nil || len(report.Applied) != 0 || !slices.Equal(report.Recorded, []int64{20261220110000, 20261220110100}) {
		t.Fatalf("a start without the records: %+v %v", report, err)
	}
}
