package migrate_test

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/db"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestEventMessagesMigration(t *testing.T) {
	const version = "20261219160000"
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	down := readDown(t, version+"_event_messages.down.sql")
	reapply := func(want int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version=`+version); err != nil {
			t.Fatal(err)
		}
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(report.Applied) != want {
			t.Fatalf("applied %d, want %d: %v", len(report.Applied), want, err)
		}
	}
	reapply(0)
	ev, err := event.NewPostgresStore(pool).Create(ctx, event.Event{Name: "Kulüp", Location: "Salon"})
	if err != nil {
		t.Fatal(err)
	}
	insert := func(audience []string, key string) error {
		_, err := pool.Exec(ctx, `INSERT INTO event_messages(id,event_id,title,body,audience,request_hash,created_at,due_at,next_attempt_at)
            VALUES($1,$2,'Konu','Metin',$3,NULLIF($4,''),now(),now()+interval '1 minute',now()+interval '1 minute')`, uuid.New(), ev.ID, audience, key)
		return err
	}
	if insert([]string{"active", "active"}, "") == nil || insert([]string{"all"}, "") == nil || insert([]string{"active"}, "raw-key") == nil {
		t.Fatal("invalid audience or raw key accepted")
	}
	if err := insert([]string{"waitlisted", "active"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "refusing to drop Event messages") {
		t.Fatalf("unsafe down: %v", err)
	}
	audit := teamaudit.NewPostgres(pool)
	for _, a := range []teamaudit.Action{teamaudit.ActionEventMessageSend, teamaudit.ActionEventMessageCancel} {
		r := teamaudit.Record{Actor: teamaudit.Actor{ID: uuid.New(), Basis: teamaudit.BasisEventEditor, Client: "test"}, Action: a, After: &teamaudit.State{EventID: ev.ID.String()}}
		id, err := audit.Begin(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if err := audit.Finish(ctx, id, teamaudit.OutcomeOK, "", r.After); err != nil {
			t.Fatal(err)
		}
	}
	// Use fresh rows. The audit trigger would reject any attempt to
	// change a completed row, regardless of the target constraints.
	raffle := func(group any) error {
		_, err := pool.Exec(ctx, `INSERT INTO team_audit_records
            (id,occurred_at,actor_id,actor_basis,action,group_id,group_path,outcome)
            VALUES ($1,now(),$2,'privileged','raffle.draw',$3,'/UYELER/ARGE/WEBLAB','ok')`, uuid.New(), uuid.New(), group)
		return err
	}
	if err := raffle(uuid.New()); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err := raffle(nil); !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "team_audit_records_group_id_check" {
		t.Fatalf("expected the raffle group constraint: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM event_messages WHERE event_id=$1`, ev.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	var absent bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('event_messages') IS NULL AND to_regclass('event_message_sends') IS NULL AND to_regprocedure('public.event_messages_guard_author()') IS NULL AND (SELECT count(*) FROM team_audit_records WHERE action LIKE 'event.message.%')=2`).Scan(&absent); err != nil || !absent {
		t.Fatalf("rollback lost history or left tables: %v", err)
	}
	// A release goes on while something reads Events and Tickets: the keys
	// of the new tables do not wait for the reader.
	reader, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	if _, err := reader.Exec(ctx, `SELECT (SELECT count(*) FROM events), (SELECT count(*) FROM tickets)`); err != nil {
		t.Fatal(err)
	}
	reapply(1)
	reapply(0)

	// The audit checks are widened without a scan, then validated by the
	// migration after, with the event.message rows above in the record.
	validated := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint
			WHERE conrelid='team_audit_records'::regclass AND convalidated
			  AND pg_get_constraintdef(oid) LIKE '%event.message.send%'`).Scan(&got); err != nil || got != want {
			t.Fatalf("%d validated audit checks, want %d: %v", got, want, err)
		}
	}
	validated(4)
	up, err := fs.ReadFile(db.UpSQL, "migrations/"+version+"_event_messages.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(up)); err != nil {
		t.Fatal(err)
	}
	validated(0)
	reapply(0)
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version=20261219161000`); err != nil {
		t.Fatal(err)
	}
	report, err := migrate.ApplyReport(ctx, pool)
	if err != nil || len(report.Applied) != 1 || report.Applied[0] != 20261219161000 {
		t.Fatalf("applied %v: %v", report.Applied, err)
	}
	validated(4)
}

// SQL bypassing the service shares the durable erasure marker. A subject
// without a local user row can organize an Event until that marker exists.
func TestEventMessagesAuthorGuard(t *testing.T) {
	pool := postgresPool(t)
	ctx := t.Context()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	repair := func(damage string) {
		t.Helper()
		exec(damage)
		exec(`DELETE FROM schema_migrations WHERE version=20261219160000`)
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(report.Applied) != 1 || report.Applied[0] != 20261219160000 {
			t.Fatalf("schema drift not repaired: %v", err)
		}
	}
	repair(`ALTER TABLE event_messages DISABLE TRIGGER event_messages_require_active_author`)
	repair(`CREATE OR REPLACE FUNCTION public.event_messages_guard_author() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$`)
	repair(`ALTER TABLE event_messages DROP CONSTRAINT event_messages_request_author_check;
        ALTER TABLE event_messages ADD CONSTRAINT event_messages_request_author_check CHECK (true)`)
	ev, actor, remote := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO events(id,name,location,owner_team) VALUES ($1,'Event','Hall','WEBLAB')`, ev)
	exec(`INSERT INTO users(id,email,first_name,last_name) VALUES ($1,'author@example.org','Test','User')`, actor)
	insert := func(author any) (uuid.UUID, error) {
		id := uuid.New()
		_, err := pool.Exec(ctx, `INSERT INTO event_messages(id,event_id,created_by,title,body,audience,created_at,due_at,next_attempt_at)
            VALUES($1,$2,$3,'Title','Body',ARRAY['active'],now(),now()+interval '1 minute',now()+interval '1 minute')`, id, ev, author)
		return id, err
	}
	if _, err := insert(remote); err != nil {
		t.Fatalf("uncached organizer: %v", err)
	}
	detached, err := insert(nil)
	if err != nil {
		t.Fatalf("detached history: %v", err)
	}
	var pgErr *pgconn.PgError
	if _, err := pool.Exec(ctx, `UPDATE event_messages SET request_hash=repeat('a',64) WHERE id=$1`, detached); !errors.As(err, &pgErr) || pgErr.ConstraintName != "event_messages_request_author_check" {
		t.Fatal("detached row took a request digest")
	}
	current, err := insert(actor)
	if err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	if _, err := users.RequestDeletion(ctx, actor, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE event_messages SET request_hash=repeat('b',64) WHERE id=$1`, current); !subjectlock.IsInactiveAccountReference(err) {
		t.Fatal("inactive actor took a request digest")
	}
	blocked := func() {
		t.Helper()
		if _, err := insert(actor); !subjectlock.IsInactiveAccountReference(err) {
			t.Fatal("erased organizer inserted")
		}
		if _, err := pool.Exec(ctx, `UPDATE event_messages SET created_by=$1 WHERE id=$2`, actor, detached); !subjectlock.IsInactiveAccountReference(err) {
			t.Fatal("erased organizer reattached")
		}
	}
	blocked()
	if err := users.AnonymizeAccount(ctx, actor, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	blocked()
	exec(`UPDATE account_deletion_requests SET status='completed',completed_at=now() WHERE subject_id=$1`, actor)
	if err := users.HardPurgeAccount(ctx, actor); err != nil {
		t.Fatal(err)
	}
	blocked()
}
