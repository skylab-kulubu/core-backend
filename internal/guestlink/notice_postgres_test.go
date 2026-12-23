package guestlink_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/guestlink"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/recordnotice"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type toldCounts map[uuid.UUID]int

func (c toldCounts) RecordNotice(_ context.Context, typ, _ string, person uuid.UUID, vars map[string]any) error {
	if typ != mail.GuestItemsLinkedType || len(vars) != 1 || c[person] != 0 {
		return &mail.SendError{Status: 400}
	}
	c[person] = vars["Count"].(int)
	return nil
}

func (toldCounts) RecordMail(context.Context, string, string, string, string, map[string]string) error {
	return &mail.SendError{Status: 400}
}

func (w *world) link(t *testing.T, source ticket.LinkSource) {
	t.Helper()
	if _, err := guestlink.Run(t.Context(), w.store, w.addrs, source, true); err != nil {
		t.Fatal(err)
	}
}

func (w *world) queued(t *testing.T) (rows, due int) {
	t.Helper()
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE next_attempt_at <= now()) FROM mail_outbox WHERE done_at IS NULL`).Scan(&rows, &due); err != nil {
		t.Fatal(err)
	}
	return rows, due
}

func (w *world) told(t *testing.T, want toldCounts) {
	t.Helper()
	got := toldCounts{}
	notices, err := recordnotice.New(w.pool, got, identity.NewMemory())
	if err != nil {
		t.Fatal(err)
	}
	exec(t, w.pool, `UPDATE mail_outbox SET next_attempt_at = now() WHERE done_at IS NULL`)
	if _, err := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(w.pool), notices.Deliverers(), t.Logf).Pass(t.Context(), 100); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("told %v, want %v", got, want)
	}
	if rows, _ := w.queued(t); rows != 0 {
		t.Fatalf("%d rows left", rows)
	}
}

// One notice a person for all that a pass links; a Ticket written linked
// meanwhile is not in it, a repeated pass and the setting off queue nothing.
func TestLinkedGuestRecordsAreToldOnce(t *testing.T) {
	w := newWorld(t)
	if err := w.store.SetEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	w.store.NotifyLinks(true)
	w.link(t, ticket.LinkSync)
	if rows, due := w.queued(t); rows != 3 || due != 0 {
		t.Fatalf("%d rows, %d due already; want 3 waiting", rows, due)
	}
	exec(t, w.pool, `INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'Jam', 'YTÜ', 'WEBLAB')`, w.dan)
	guest := func(source any) {
		t.Helper()
		exec(t, w.pool, `
			INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email, owner_id, owner_link_source, owner_linked_at)
			VALUES (gen_random_uuid(), $1, 'GUEST', 'Ada', 'Konuk', 'ada@example.test', CASE WHEN $3::text IS NOT NULL THEN $2::uuid END, $3, CASE WHEN $3::text IS NOT NULL THEN now() END)`,
			w.dan, w.ada, source)
	}
	guest("write")
	// ada: two Tickets and a certificate; bob: a certificate, his Ticket is a
	// second one on its Event; cem: one of his two.
	w.told(t, toldCounts{w.ada: 3, w.bob: 1, w.cem: 1})

	w.link(t, ticket.LinkSync)
	w.told(t, toldCounts{})

	// A later pass tells of its own alone.
	exec(t, w.pool, `DELETE FROM tickets WHERE event_id = $1`, w.dan)
	guest(nil)
	w.link(t, ticket.LinkSync)
	w.told(t, toldCounts{w.ada: 1})

	exec(t, w.pool, `DELETE FROM tickets WHERE event_id = $1`, w.dan)
	guest(nil)
	w.store.NotifyLinks(false)
	w.link(t, ticket.LinkSync)
	if owner, _ := w.owner(t, "tickets", w.adaE1); owner == nil {
		t.Fatal("not linked")
	}
	w.told(t, toldCounts{})
}

// The one-time command tells nobody, links taken back are not told, nor is
// a person whose erasure was asked for; the erased account's rows go.
func TestLinkedGuestRecordsNotTold(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.store.NotifyLinks(true)
	on := func() {
		t.Helper()
		if err := w.store.SetEnabled(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	on()
	w.link(t, ticket.LinkBulk)
	if rows, _ := w.queued(t); rows != 0 {
		t.Fatalf("the one-time command queued %d", rows)
	}
	undo := func() {
		t.Helper()
		if _, err := w.store.Unlink(ctx); err != nil {
			t.Fatal(err)
		}
	}
	undo()
	on()
	w.link(t, ticket.LinkSync)
	undo()
	w.told(t, toldCounts{})

	on()
	w.link(t, ticket.LinkSync)
	users := user.NewPostgresStore(w.pool)
	if _, err := users.RequestDeletion(ctx, w.cem, nil); err != nil {
		t.Fatal(err)
	}
	w.told(t, toldCounts{w.ada: 3, w.bob: 1})

	undo()
	on()
	w.link(t, ticket.LinkSync)
	if _, err := users.RequestDeletion(ctx, w.bob, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, w.bob, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM mail_outbox WHERE ref_id = $1`, w.bob).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d rows name the erased person: %v", left, err)
	}
	w.told(t, toldCounts{w.ada: 3})
}
