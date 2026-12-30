package eventmail

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/sessionlock"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestPostgresListedEvents(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	list := uuid.New()
	event := func(name string, start, end *time.Time, list *uuid.UUID) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(`INSERT INTO events (id, name, location, owner_team, start_date, end_date, mail_list_id) VALUES ($1, $2, 'YTÜ', 'WEBLAB', $3, $4, $5)`,
			id, name, start, end, list)
		return id
	}
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	current := event("current", at(-time.Hour), at(time.Hour), &list)
	undated := event("undated", nil, nil, &list)
	noEnd := event("no end date", at(-23*time.Hour), nil, &list)
	event("ended", at(-3*time.Hour), at(-time.Hour), &list)
	event("ended, no end date", at(-25*time.Hour), nil, &list)
	event("no list", at(time.Hour), at(2*time.Hour), nil)
	archived := event("archived", at(time.Hour), at(2*time.Hour), &list)
	exec(`UPDATE events SET archived_at = now() WHERE id = $1`, archived)

	states := NewPostgresListedEvents(pool)
	read := func() map[uuid.UUID]string {
		t.Helper()
		rows, err := states.ListedEvents(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		out := map[uuid.UUID]string{}
		for _, row := range rows {
			if row.MailListID != list {
				t.Fatalf("list %v", row.MailListID)
			}
			out[row.EventID] = row.State
		}
		return out
	}
	first := read()
	if len(first) != 3 || first[current] == "" || first[undated] == "" || first[noEnd] == "" {
		t.Fatalf("listed %v", first)
	}

	last := first[current]
	changed := func(what string, want bool) {
		t.Helper()
		got := read()
		if (got[current] != last) != want {
			t.Fatalf("%s: the state changed %v, want %v", what, !want, want)
		}
		if got[undated] != first[undated] {
			t.Fatalf("%s: another Event's state changed", what)
		}
		last = got[current]
	}
	member, guest := uuid.New(), uuid.New()
	exec(`INSERT INTO users (id, email, first_name, last_name) VALUES ($1, 'grace@example.com', 'Grace', 'Hopper')`, member)
	insert := `INSERT INTO tickets (id, event_id, ticket_type, owner_id, guest_first_name, guest_last_name, guest_email, guest_phone_number, access_key, code)
		VALUES ($1, $2, $3, $4, '', '', $5, '', $6, $7)`
	exec(insert, guest, current, "GUEST", nil, "Ada@example.com", "AAAAAAAAAAAAAAAAAAAAAAAAAA", "AAAAAAAA")
	changed("a guest registers", true)
	exec(insert, uuid.New(), current, "REGISTERED", member, "", "BBBBBBBBBBBBBBBBBBBBBBBBBB", "BBBBBBBB")
	changed("a member registers", true)
	exec(`UPDATE users SET first_name = 'Amazing' WHERE id = $1`, member)
	changed("a name changes", false)
	exec(`UPDATE users SET email = 'hopper@example.com' WHERE id = $1`, member)
	changed("an address changes", true)
	exec(`UPDATE tickets SET status = 'waitlisted', waitlisted_at = now() WHERE id = $1`, guest)
	changed("a Ticket is no longer active", true)
	exec(`UPDATE tickets SET status = 'active' WHERE id = $1`, guest)
	changed("a Ticket is active again", true)
	exec(`UPDATE tickets SET guest_email = 'ada@example.com' WHERE id = $1`, guest)
	changed("an address's case changes", false)

	// An account being erased leaves with its Ticket, and a guest Ticket
	// under its address with it.
	store := user.NewPostgresStore(pool)
	exec(`UPDATE users SET school_email = 'Ada@example.com' WHERE id = $1`, member)
	changed("a school address", false)
	addresses := []string{"ada@example.com", "hopper@example.com", "other@example.com"}
	if got, err := store.ErasingAddresses(ctx, addresses); err != nil || len(got) != 0 {
		t.Fatalf("erasing %v err %v", got, err)
	}
	if _, err := store.RequestDeletion(ctx, member, nil); err != nil {
		t.Fatal(err)
	}
	changed("an erasure begins", true)
	if last != first[current] {
		t.Fatalf("the person is still counted: %s", last)
	}
	if got, err := store.ErasingAddresses(ctx, addresses); err != nil || len(got) != 2 {
		t.Fatalf("erasing %v err %v", got, err)
	}
}

// Two replicas: one keeps the lists, the other takes over when it stops.
func TestPostgresOneReplicaKeepsTheLists(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	f := newKeeperFixture(t)
	replica := func() *Keeper {
		lock := sessionlock.New(pool, "event mail lists test")
		t.Cleanup(lock.Release)
		return NewKeeper(f.listed, f.tickets, f.users, f.lists, lock)
	}
	first, second := replica(), replica()
	keep := func(k *Keeper) int {
		t.Helper()
		reads := f.lists.reads
		if err := k.Keep(t.Context()); err != nil {
			t.Fatal(err)
		}
		return f.lists.reads - reads
	}
	if keep(first) == 0 || keep(second) != 0 {
		t.Fatal("the first replica keeps the lists, the second one waits")
	}
	f.register("grace")
	first.lock.Release()
	deadline := time.Now().Add(10 * time.Second)
	for keep(second) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the second replica never took over")
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.wantOnList(f.list, "ada", "grace")
}
