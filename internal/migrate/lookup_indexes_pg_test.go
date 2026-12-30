package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// lookupIndexes are the indexes a User and a guest's Tickets are found by
// e-mail with, and an Event's certificate jobs, by migration.
var lookupIndexes = map[string]string{
	"20261231200000": "users_email_idx",
	"20261231200100": "users_school_email_idx",
	"20261231200200": "tickets_guest_email_idx",
	"20261231200300": "certificate_jobs_event_idx",
}

// A build that stopped midway leaves an invalid index; the next start drops
// it and builds it again.
func TestApplyBuildsTheLookupIndexesAndRepairsAnInvalidOne(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	valid := func(index string) bool {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('public.' || $1::text) AND indisvalid)`, index).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for version, index := range lookupIndexes {
		if !valid(index) {
			t.Errorf("%s is not there, or not valid", index)
		}
		for name, damage := range map[string]string{
			"left invalid": `UPDATE pg_index SET indisvalid = false WHERE indexrelid = to_regclass('public.` + index + `')`,
			"gone":         `DROP INDEX ` + index,
		} {
			for _, statement := range []string{`DELETE FROM schema_migrations WHERE version = ` + version, damage} {
				if _, err := pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			if err := migrate.Apply(ctx, pool); err != nil {
				t.Fatal(err)
			}
			if !valid(index) {
				t.Errorf("%s %s was not built again", index, name)
			}
		}
	}
}

// A build holds up no write: while it waits for a transaction that wrote to
// the table before it, others go on writing. A plain CREATE INDEX would keep
// them waiting behind it.
func TestBuildingALookupIndexHoldsUpNoWrite(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for version, index := range lookupIndexes {
		t.Run(index, func(t *testing.T) {
			var table string
			if err := pool.QueryRow(ctx, `SELECT indrelid::regclass::text FROM pg_index WHERE indexrelid = to_regclass('public.' || $1::text)`, index).Scan(&table); err != nil {
				t.Fatal(err)
			}
			for _, statement := range []string{`DELETE FROM schema_migrations WHERE version = ` + version, `DROP INDEX ` + index} {
				if _, err := pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			// The lock every INSERT, UPDATE and DELETE takes.
			write := `LOCK TABLE ` + table + ` IN ROW EXCLUSIVE MODE`
			before, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer before.Rollback(ctx)
			if _, err := before.Exec(ctx, write); err != nil {
				t.Fatal(err)
			}
			built := make(chan error, 1)
			go func() { built <- migrate.Apply(ctx, pool) }()
			testpostgres.WaitForBlockedQuery(t, pool, "INDEX CONCURRENTLY IF NOT EXISTS "+index)

			if _, err := pool.Exec(ctx, `SET LOCAL lock_timeout = '3s'; `+write); err != nil {
				t.Errorf("a write during the build: %v", err)
			}
			if err := before.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-built; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// queryLog keeps the queries a store sends.
type queryLog struct{ queries []pgx.TraceQueryStartData }

func (l *queryLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if sql := strings.TrimSpace(data.SQL); strings.HasPrefix(sql, "SELECT") || strings.HasPrefix(sql, "WITH") {
		l.queries = append(l.queries, data)
	}
	return ctx
}

func (*queryLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The queries the stores send find their rows through the indexes: an index
// whose expression or condition differs from the query's is never used.
func TestTheStoresQueriesUseTheLookupIndexes(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// 4000 Users, half with a school e-mail; 40 Events with 100 guests
	// each and a certificate job for every guest; 4000 members' Tickets.
	for _, statement := range []string{
		`INSERT INTO users (id, email, school_email, first_name, last_name)
			SELECT gen_random_uuid(), 'Uye' || n || '@example.com', CASE WHEN n % 2 = 0 THEN 'uye' || n || '@std.yildiz.edu.tr' ELSE '' END, 'Ada', 'Lovelace'
			FROM generate_series(1, 4000) n`,
		`INSERT INTO events (id, name, location, owner_team) SELECT gen_random_uuid(), 'Etkinlik ' || n, 'YTÜ', 'WEBLAB' FROM generate_series(1, 40) n`,
		`INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email)
			SELECT gen_random_uuid(), e.id, 'GUEST', 'Grace', 'Hopper', 'Misafir' || n || '@example.com' FROM events e, generate_series(1, 100) n`,
		`INSERT INTO tickets (id, event_id, ticket_type, owner_id)
			SELECT gen_random_uuid(), (SELECT id FROM events ORDER BY id LIMIT 1), 'REGISTERED', id FROM users`,
		// The plans read no template: the batches name one that is not there.
		`SET LOCAL session_replication_role = replica;
			INSERT INTO certificate_batches (id, event_id, template_version_id, template_source, reason)
			SELECT gen_random_uuid(), id, gen_random_uuid(), 'event', 'manual' FROM events`,
		`INSERT INTO certificate_jobs (id, batch_id, event_id, ticket_id)
			SELECT gen_random_uuid(), b.id, t.event_id, t.id FROM tickets t JOIN certificate_batches b ON b.event_id = t.event_id WHERE t.ticket_type = 'GUEST'`,
		`ANALYZE`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var eventID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM events ORDER BY id DESC LIMIT 1`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}

	sent := &queryLog{}
	config := pool.Config()
	config.ConnConfig.Tracer = sent
	traced, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer traced.Close()
	users, tickets, certificates := user.NewPostgresStore(traced), ticket.NewPostgresStore(traced), certificate.NewPostgresStore(traced)
	for _, lookup := range []struct {
		name, index string
		// run asks the store and reports how many rows it found.
		run  func() (int, error)
		want int
	}{
		{"a User by e-mail", "users_email_idx", func() (int, error) {
			found, err := users.FindByEmail(ctx, "uye7@EXAMPLE.com")
			return len(found), err
		}, 1},
		{"a User by school e-mail", "users_school_email_idx", func() (int, error) {
			found, err := users.FindBySchoolEmail(ctx, "UYE8@std.yildiz.edu.tr")
			return len(found), err
		}, 1},
		{"a guest's Tickets", "tickets_guest_email_idx", func() (int, error) {
			found, err := tickets.ListByGuestEmail(ctx, "misafir9@EXAMPLE.com")
			return len(found), err
		}, 40},
		{"an Event's job counts", "certificate_jobs_event_idx", func() (int, error) {
			queued, _, err := certificates.JobCounts(ctx, eventID)
			return queued, err
		}, 100},
		{"an Event's attendance list", "certificate_jobs_event_idx", func() (int, error) {
			_, err := certificates.EventAttendance(ctx, eventID)
			return 0, err
		}, 0},
	} {
		t.Run(lookup.name, func(t *testing.T) {
			sent.queries = nil
			got, err := lookup.run()
			if err != nil || got != lookup.want {
				t.Fatalf("found %d, want %d, err %v", got, lookup.want, err)
			}
			var plans strings.Builder
			for _, query := range sent.queries {
				rows, err := pool.Query(ctx, `EXPLAIN `+query.SQL, query.Args...)
				if err != nil {
					t.Fatal(err)
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				plans.WriteString(strings.Join(lines, "\n") + "\n\n")
			}
			if !strings.Contains(plans.String(), lookup.index) {
				t.Fatalf("%s is not used:\n%s", lookup.index, plans.String())
			}
			t.Logf("\n%s", plans.String())
		})
	}
	// No address is no guest: a blank one finds none of the members' Tickets.
	if found, err := tickets.ListByGuestEmail(ctx, ""); err != nil || len(found) != 0 {
		t.Fatalf("a blank address found %d Tickets, err %v", len(found), err)
	}
}
