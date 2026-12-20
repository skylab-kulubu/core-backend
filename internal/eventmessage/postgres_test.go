package eventmessage

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/guestlink"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type pgMessages struct {
	pool   *pgxpool.Pool
	store  *PostgresStore
	svc    *Service
	ctx    context.Context
	ev     uuid.UUID
	editor authz.Principal
	holder ticket.Ticket
	// proofs is the verified address directory. Absent addresses are nobody's.
	proofs map[string]commpref.VerifiedAddress
}

func postgresMessages(t *testing.T) *pgMessages {
	t.Helper()
	pool := testpostgres.Start(t)
	ctx := t.Context()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	events := event.NewPostgresStore(pool)
	ev, err := events.Create(ctx, event.Event{Name: "Kulüp günü", OwnerTeam: "WEBLAB", Location: "Salon", Status: event.StatusPublished})
	if err != nil {
		t.Fatal(err)
	}
	dir := identity.NewMemory()
	team := identity.Group{ID: uuid.NewString(), Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"}
	dir.PutGroup(team)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	audit := ticket.NewService(ticket.NewPostgresStore(pool), events, az, dir, teamaudit.NewPostgres(pool)).(ticket.EventAuditor)
	store := NewPostgresStore(pool)
	f := &pgMessages{pool: pool, store: store, ctx: ctx, ev: ev.ID, proofs: map[string]commpref.VerifiedAddress{}}
	tickets := ticket.NewPostgresStore(pool)
	source := &deliverySource{
		event: events.GetIncludingArchived, tickets: tickets.ListByEventStatus, accounts: user.NewPostgresStore(pool).Accounts,
		address: func(_ context.Context, email string) (commpref.VerifiedAddress, bool, error) {
			v := f.proofs[email]
			return v, len(v.Holders) > 0, nil
		},
		current: store.deliveryCheck, page: ticket.PageConfig{URL: "https://example.org/bilet/{key}"}, preferencesURL: "https://example.org/preferences", now: time.Now,
	}
	f.svc = &Service{Store: store, Authz: az, Audit: audit, Audience: source}
	f.editor = authz.Principal{ID: f.person(t).String(), Groups: []string{team.Path + "/LIDERLER"}}
	f.ctx = teamaudit.WithActor(ctx, teamaudit.Actor{ID: uuid.MustParse(f.editor.ID), Client: "core-frontend"})
	f.holder = f.member(t)
	return f
}

func (f *pgMessages) person(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, _, err := user.NewPostgresStore(f.pool).Upsert(f.ctx, user.User{ID: id, Email: id.String() + "@example.org", FirstName: "Test", LastName: "Kişi"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *pgMessages) member(t *testing.T) ticket.Ticket {
	t.Helper()
	id := f.person(t)
	v, err := ticket.NewPostgresStore(f.pool).Create(f.ctx, ticket.Ticket{EventID: f.ev, TicketType: ticket.Registered, OwnerID: &id})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (f *pgMessages) guest(t *testing.T) ticket.Ticket {
	t.Helper()
	v, err := ticket.NewPostgresStore(f.pool).Create(f.ctx, ticket.Ticket{EventID: f.ev, TicketType: ticket.Guest, GuestEmail: uuid.NewString() + "@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (f *pgMessages) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(f.ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *pgMessages) send(t *testing.T) Item {
	t.Helper()
	d := validDraft()
	d.Audience = []Group{Active}
	m, err := f.svc.Send(f.ctx, f.editor, f.ev, d, "")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *pgMessages) due(t *testing.T, id uuid.UUID) {
	t.Helper()
	f.exec(t, `UPDATE event_messages SET created_at=now()-interval '61 seconds',due_at=now()-interval '1 second',
        next_attempt_at=now()-interval '1 second' WHERE id=$1`, id)
}

func (f *pgMessages) claim(t *testing.T, id uuid.UUID) Job {
	t.Helper()
	j, ok, err := f.store.Claim(f.ctx, time.Minute)
	if err != nil || !ok || j.ID != id || j.Status != Sending || j.Token == uuid.Nil {
		t.Fatalf("claim ok=%t, %v", ok, err)
	}
	return j
}

// Replaying a key never consumes another slot. Concurrent writers for the
// fifth slot use different actors, so only the Event lock serializes them.
func TestPostgresEventMessageSubmit(t *testing.T) {
	f := postgresMessages(t)
	ctx := f.ctx
	first, err := f.svc.Send(ctx, f.editor, f.ev, validDraft(), "request")
	if err != nil || first.CreatedBy.Name != "Test Kişi" || first.SendsAt.Sub(first.CreatedAt) != time.Minute {
		t.Fatalf("initial message: %v", err)
	}
	var stored string
	want, _ := ticket.RequestHash("request")
	if err := f.pool.QueryRow(ctx, `SELECT request_hash FROM event_messages WHERE id=$1`, first.ID).Scan(&stored); err != nil || stored != want {
		t.Fatal("expected only a digest")
	}
	for range 3 {
		f.send(t)
	}
	other := authz.Principal{ID: f.person(t).String(), Groups: f.editor.Groups}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, p := range []authz.Principal{f.editor, other} {
		wg.Go(func() {
			_, errs[i] = f.svc.Send(asActor(ctx, p), p, f.ev, validDraft(), "fifth")
		})
	}
	wg.Wait()
	var limited, success int
	for _, err := range errs {
		var limit *RateLimitError
		switch {
		case err == nil:
			success++
		case errors.As(err, &limit) && limit.RetryAfter > 0:
			limited++
		default:
			t.Fatalf("submit: %v", err)
		}
	}
	if success != 1 || limited != 1 {
		t.Fatal("not exactly one final slot")
	}
	again, err := f.svc.Send(ctx, f.editor, f.ev, validDraft(), " request ")
	if err != nil || again.ID != first.ID {
		t.Fatalf("replay at quota: %v", err)
	}
	if err := f.svc.Cancel(ctx, f.editor, f.ev, first.ID); err != nil {
		t.Fatal(err)
	}
	f.send(t)
	if err := f.svc.Cancel(ctx, f.editor, f.ev, first.ID); !errors.Is(err, ErrAlreadySending) {
		t.Fatalf("second undo: %v", err)
	}
	// Failed messages count, expired slots and cancelled messages do not.
	f.exec(t, `UPDATE event_messages SET status='failed' WHERE status='queued'`)
	if _, err := f.svc.Send(ctx, f.editor, f.ev, validDraft(), ""); !errors.As(err, new(*RateLimitError)) {
		t.Fatal("failures did not count")
	}
	f.exec(t, `UPDATE event_messages SET created_at=created_at-interval '24 hours',due_at=due_at-interval '24 hours',
        next_attempt_at=next_attempt_at-interval '24 hours' WHERE status='failed'`)
	f.send(t)
	var safe bool
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE action='event.message.cancel' AND outcome='ok')=1
        AND count(*) FILTER (WHERE action='event.message.send' AND outcome='ok')=7
        AND bool_and((after::jsonb-'eventId')='{}'::jsonb AND before IS NULL)
        FROM team_audit_records WHERE action LIKE 'event.message.%'`).Scan(&safe); err != nil || !safe {
		t.Fatalf("audit shape or count: %v", err)
	}
}

// Wait until the writer is actually queued on our actor lock, then record
// the database time immediately before releasing it. No sleep determines
// the outcome of the race.
func TestPostgresEventMessageActorClock(t *testing.T) {
	f := postgresMessages(t)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := subjectlock.Lock(ctx, tx, uuid.MustParse(f.editor.ID)); err != nil {
		t.Fatal(err)
	}
	var item Item
	done := make(chan error, 1)
	go func() {
		var err error
		item, err = f.svc.Send(ctx, f.editor, f.ev, validDraft(), "")
		done <- err
	}()
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
            SELECT 1 FROM pg_locks waiter JOIN pg_locks owner
            USING (locktype,database,classid,objid,objsubid)
            WHERE owner.pid=pg_backend_pid() AND owner.locktype='advisory'
            AND owner.granted AND NOT waiter.granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("did not wait for actor: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	var release time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&release); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if item.CreatedAt.Before(release) || item.SendsAt.Before(release.Add(time.Minute)) {
		t.Fatal("actor wait shortened the undo window")
	}
}

func TestPostgresEventMessageClaimCancel(t *testing.T) {
	f := postgresMessages(t)
	early := f.send(t)
	if _, ok, err := f.store.Claim(f.ctx, time.Minute); ok || err != nil {
		t.Fatalf("early claim: %v", err)
	}
	if err := f.svc.Cancel(f.ctx, f.editor, f.ev, early.ID); err != nil {
		t.Fatal(err)
	}
	f.due(t, early.ID)
	m := f.send(t)
	f.due(t, m.ID)
	var wg sync.WaitGroup
	var cancelErr error
	wg.Go(func() { cancelErr = f.svc.Cancel(f.ctx, f.editor, f.ev, m.ID) })
	jobs := make([]Job, 2)
	errs := make([]error, 2)
	for i := range jobs {
		wg.Go(func() { jobs[i], _, errs[i] = f.store.Claim(f.ctx, time.Minute) })
	}
	wg.Wait()
	if !errors.Is(cancelErr, ErrAlreadySending) {
		t.Fatalf("late undo: %v", cancelErr)
	}
	var winner Job
	for i, j := range jobs {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if j.ID != uuid.Nil {
			if winner.ID != uuid.Nil || j.ID != m.ID {
				t.Fatal("double claim or cancelled item won")
			}
			winner = j
		}
	}
	// A concurrent late undo may briefly lock the row so both workers skip it.
	if winner.ID == uuid.Nil {
		winner = f.claim(t, m.ID)
	}
	if winner.Attempts != 1 {
		t.Fatal("attempt number")
	}
	f.exec(t, `UPDATE event_messages SET claimed_until=now(),next_attempt_at=now() WHERE id=$1`, m.ID)
	next := f.claim(t, m.ID)
	if next.Token == winner.Token || next.Attempts != 2 || !next.StartedAt.Equal(winner.StartedAt) {
		t.Fatal("claim fencing or cutoff")
	}
	if err := f.store.Finish(f.ctx, winner, Sent); !errors.Is(err, ErrLeaseLost) {
		t.Fatal("old worker finished")
	}
	if err := f.store.Retry(f.ctx, next, 0); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE events SET archived_at=now() WHERE id=$1`, f.ev)
	if _, ok, err := f.store.Claim(f.ctx, time.Minute); err != nil || ok {
		t.Fatalf("archived event claimed: %v", err)
	}
	var status Status
	if err := f.pool.QueryRow(f.ctx, `SELECT status FROM event_messages WHERE id=$1`, m.ID).Scan(&status); err != nil || status != Failed {
		t.Fatal("event failure did not persist")
	}
}

func TestPostgresEventMessageDelivery(t *testing.T) {
	f := postgresMessages(t)
	ctx := f.ctx
	m := f.send(t)
	// These Tickets were created during the undo window.
	secondary, guest, refused := f.guest(t), f.guest(t), f.guest(t)
	f.due(t, m.ID)
	j := f.claim(t, m.ID)
	late := f.member(t)
	member := Recipient{Sub: *f.holder.OwnerID, TicketIDs: []uuid.UUID{f.holder.ID, secondary.ID}}
	visitor := Recipient{Email: guest.GuestEmail, TicketIDs: []uuid.UUID{guest.ID}}
	other := Recipient{Email: refused.GuestEmail, TicketIDs: []uuid.UUID{refused.ID}}
	versions := map[uuid.UUID]TicketVersion{}
	for _, v := range []ticket.Ticket{f.holder, secondary, guest, refused, late} {
		versions[v.ID] = ticketVersion(v)
	}
	reserve := func(r Recipient, off, allow, newAttempt bool) {
		t.Helper()
		ok, fresh, err := f.store.Reserve(ctx, j, r, versions, time.Minute, off)
		if err != nil || ok != allow || fresh != newAttempt {
			t.Fatalf("reserved %t, fresh %t: %v", ok, fresh, err)
		}
	}
	reserve(member, true, true, true)
	reserve(visitor, false, true, true)
	// A definite refusal before any accepted request releases only its
	// own fresh reservation. A permanent refusal closes it without a count.
	reserve(other, false, true, true)
	if err := f.store.Release(ctx, j, other); err != nil {
		t.Fatal(err)
	}
	reserve(other, false, true, true)
	if err := f.store.RecordSend(ctx, j, other, false, false, false); err != nil {
		t.Fatal(err)
	}
	old := j
	if err := f.store.Retry(ctx, j, 0); err != nil {
		t.Fatal(err)
	}
	j = f.claim(t, m.ID)
	if err := f.store.Release(ctx, old, visitor); !errors.Is(err, ErrLeaseLost) {
		t.Fatal("old claim released reservation")
	}
	if err := f.store.RecordSend(ctx, old, member, true, true, false); !errors.Is(err, ErrLeaseLost) {
		t.Fatal("old claim counted")
	}
	reserve(other, false, false, false)
	// Different representative, address, member and guest-to-member
	// changes cannot hijack a previous attempt.
	reserve(Recipient{TicketIDs: []uuid.UUID{secondary.ID}, Email: secondary.GuestEmail}, false, false, false)
	reserve(Recipient{TicketIDs: visitor.TicketIDs, Email: "changed@example.org"}, false, false, false)
	reserve(Recipient{TicketIDs: visitor.TicketIDs, Sub: *late.OwnerID}, false, false, false)
	reserve(Recipient{TicketIDs: []uuid.UUID{secondary.ID}, Sub: *late.OwnerID}, false, false, false)
	// An unrelated update forces one fresh read. It must not prevent the
	// same identity retrying with the current Ticket version.
	var updated time.Time
	if err := f.pool.QueryRow(ctx, `UPDATE tickets SET updated_at=clock_timestamp() WHERE id=$1 RETURNING updated_at`, f.holder.ID).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := f.store.Reserve(ctx, j, member, versions, time.Minute, false); ok || !errors.Is(err, ErrTicketChanged) {
		t.Fatalf("stale snapshot: %v", err)
	}
	versions[f.holder.ID] = TicketVersion{OwnerID: f.holder.OwnerID, UpdatedAt: updated}
	reserve(member, false, true, false)
	// The remote endpoint accepted the first attempt, with e-mail off.
	if err := f.store.RecordSend(ctx, j, member, true, false, true); err != nil {
		t.Fatal(err)
	}
	reserve(member, false, false, false)
	reserve(visitor, false, true, false)
	if err := f.store.RecordSend(ctx, j, visitor, true, false, false); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := f.store.Reserve(ctx, j, Recipient{Sub: *late.OwnerID, TicketIDs: []uuid.UUID{late.ID}}, versions, time.Minute, false); ok || !errors.Is(err, ErrTicketChanged) {
		t.Fatal("late Ticket joined retry")
	}
	if err := f.store.Finish(ctx, j, Sent); err != nil {
		t.Fatal(err)
	}
	full, err := f.svc.List(ctx, f.editor, f.ev)
	if err != nil || len(full) != 1 || full[0].Details == nil || full[0].Counts != (Counts{People: 2, Guests: 1, EmailOff: 1}) {
		t.Fatalf("counts: %v", err)
	}
	// A late holder still reads the sent history while in its audience.
	p := authz.Principal{ID: late.OwnerID.String()}
	list, err := f.svc.List(ctx, p, f.ev)
	if err != nil || len(list) != 1 || list[0].ID != m.ID || list[0].Details != nil || list[0].SentAt == nil {
		t.Fatalf("late holder projection: %v", err)
	}
	f.exec(t, `UPDATE tickets SET status='waitlisted' WHERE id=$1`, late.ID)
	if list, err = f.svc.List(ctx, p, f.ev); err != nil || len(list) != 0 {
		t.Fatal("wrong audience saw a message")
	}
	f.exec(t, `UPDATE tickets SET status='cancelled',cancelled_at=now(),cancelled_by='holder' WHERE id=$1`, late.ID)
	if _, err = f.svc.List(ctx, p, f.ev); !errors.Is(err, ErrForbidden) {
		t.Fatal("cancelled holder retained access")
	}
	checkRows := func(want int) {
		t.Helper()
		var n, pending int
		if err := f.pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE pending_hash IS NOT NULL OR pending_email_off IS NOT NULL)
            FROM event_message_sends WHERE message_id=$1`, m.ID).Scan(&n, &pending); err != nil || n != want || pending != 0 {
			t.Fatalf("ledger rows %d, pending %d: %v", n, pending, err)
		}
	}
	checkRows(4)
	f.exec(t, `DELETE FROM tickets WHERE id=$1`, guest.ID)
	checkRows(3)
	f.exec(t, `DELETE FROM event_messages WHERE id=$1`, m.ID)
	checkRows(0)
}

func TestPostgresEventMessageExpiry(t *testing.T) {
	f := postgresMessages(t)
	ctx := f.ctx
	m := f.send(t)
	f.due(t, m.ID)
	j := f.claim(t, m.ID)
	r := Recipient{Sub: *f.holder.OwnerID, TicketIDs: []uuid.UUID{f.holder.ID}}
	ok, _, err := f.store.Reserve(ctx, j, r, map[uuid.UUID]TicketVersion{f.holder.ID: ticketVersion(f.holder)}, time.Minute, false)
	if err != nil || !ok {
		t.Fatalf("reserve: %v", err)
	}
	if err := f.store.Retry(ctx, j, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	var bounded bool
	if err := f.pool.QueryRow(ctx, `SELECT next_attempt_at=created_at+interval '2 hours' FROM event_messages WHERE id=$1`, m.ID).Scan(&bounded); err != nil || !bounded {
		t.Fatal("unbounded retry")
	}
	f.exec(t, `UPDATE event_messages SET created_at=created_at-interval '2 hours',
        due_at=due_at-interval '2 hours',started_at=started_at-interval '2 hours',
        next_attempt_at=next_attempt_at-interval '2 hours' WHERE id=$1`, m.ID)
	if n, err := f.store.Expire(ctx); err != nil || n != 1 {
		t.Fatalf("expired %d: %v", n, err)
	}
	if n, err := f.store.Expire(ctx); err != nil || n != 0 {
		t.Fatalf("repeat sweep: %v", err)
	}
	var cleared bool
	if err := f.pool.QueryRow(ctx, `SELECT status='failed' AND claim_token IS NULL
        AND NOT EXISTS (SELECT 1 FROM event_message_sends WHERE message_id=$1)
        FROM event_messages WHERE id=$1`, m.ID).Scan(&cleared); err != nil || !cleared {
		t.Fatal("abandoned attempt retained")
	}
}

func TestPostgresEventMessageRelease(t *testing.T) {
	f := postgresMessages(t)
	ctx := f.ctx
	m := f.send(t)
	f.due(t, m.ID)
	j := f.claim(t, m.ID)
	r := Recipient{Sub: *f.holder.OwnerID, TicketIDs: []uuid.UUID{f.holder.ID}}
	versions := map[uuid.UUID]TicketVersion{f.holder.ID: ticketVersion(f.holder)}
	reserve := func(wantFresh bool) {
		t.Helper()
		ok, fresh, err := f.store.Reserve(ctx, j, r, versions, time.Minute, false)
		if !ok || fresh != wantFresh || err != nil {
			t.Fatalf("reserve %t fresh %t: %v", ok, fresh, err)
		}
	}
	expireLease := func() {
		t.Helper()
		f.exec(t, `UPDATE event_messages SET claimed_until=now(),next_attempt_at=now() WHERE id=$1`, m.ID)
	}
	reserve(true)
	expireLease()
	if err := f.store.RecordSend(ctx, j, r, true, false, false); !errors.Is(err, ErrLeaseLost) {
		t.Fatal("expired token counted")
	}
	if err := f.store.Release(ctx, j, r); err != nil {
		t.Fatalf("unsent own reservation: %v", err)
	}
	j = f.claim(t, m.ID)
	reserve(true)
	expireLease()
	old := j
	j = f.claim(t, m.ID)
	if err := f.store.Release(ctx, old, r); !errors.Is(err, ErrLeaseLost) {
		t.Fatal("old token released a reclaimed row")
	}
	reserve(false)
	if err := f.store.Release(ctx, j, r); !errors.Is(err, ErrTicketChanged) {
		t.Fatal("new worker released earlier uncertain attempt")
	}
	reserve(false)
	if err := f.store.Finish(ctx, j, Failed); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM event_message_sends WHERE message_id=$1`, m.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal("terminal row kept pending data")
	}
}

// The Event can change while Verify awaits address proofs. Its Ticket's
// versions alone would still allow the now-invalid send.
func TestPostgresEventMessageReserveChecksEvent(t *testing.T) {
	f := postgresMessages(t)
	ctx := f.ctx
	r := Recipient{Sub: *f.holder.OwnerID, TicketIDs: []uuid.UUID{f.holder.ID}}
	versions := map[uuid.UUID]TicketVersion{f.holder.ID: ticketVersion(f.holder)}
	for _, tc := range []struct{ name, change string }{
		{"cancelled", "status='cancelled',cancelled_at=now()"},
		{"draft", "status='draft'"},
		{"archived", "archived_at=now()"},
		{"end", "end_date=now()-interval '168 hours'"},
		{"start only", "start_date=now()-interval '192 hours'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.exec(t, `UPDATE events SET status='published',cancelled_at=NULL,archived_at=NULL,start_date=NULL,end_date=NULL WHERE id=$1`, f.ev)
			m := f.send(t)
			f.due(t, m.ID)
			j := f.claim(t, m.ID)
			check, err := f.store.deliveryCheck(ctx, f.ev, r)
			if err != nil || !check.allowed || messageEvent(check.event).Check(time.Now()) != nil {
				t.Fatalf("initial verification: %v", err)
			}
			f.exec(t, `UPDATE events SET `+tc.change+` WHERE id=$1`, f.ev)
			ok, fresh, err := f.store.Reserve(ctx, j, r, versions, time.Minute, false)
			if ok || fresh || !errors.Is(err, ErrLeaseLost) {
				t.Fatalf("invalid Event reserved: %v", err)
			}
			var stopped bool
			if err := f.pool.QueryRow(ctx, `SELECT status='failed' AND claim_token IS NULL AND claimed_until IS NULL
                AND NOT EXISTS (SELECT 1 FROM event_message_sends WHERE message_id=$1)
                FROM event_messages WHERE id=$1`, m.ID).Scan(&stopped); err != nil || !stopped {
				t.Fatalf("stop did not commit: %v", err)
			}
		})
	}
}

// Real guest links change owner_id without touching updated_at. A
// previously verified holder can never use the old version after an unlink,
// even if the address still resolves to that person's account.
func TestPostgresEventMessageReserveChecksOwner(t *testing.T) {
	f := postgresMessages(t)
	ctx := f.ctx
	guest := f.guest(t)
	a, b := f.person(t), f.person(t)
	links := guestlink.NewPostgres(f.pool)
	link := func(owner uuid.UUID) {
		t.Helper()
		if err := links.SetEnabled(ctx, true); err != nil {
			t.Fatal(err)
		}
		result, err := links.LinkTicket(ctx, guestlink.Link{ID: guest.ID, Owner: owner, Address: guest.GuestEmail}, ticket.LinkSync)
		if err != nil || result != guestlink.Linked {
			t.Fatalf("link: %v", err)
		}
	}
	unlink := func() {
		t.Helper()
		if n, err := links.Unlink(ctx); err != nil || n.Tickets != 1 {
			t.Fatalf("unlink: %v", err)
		}
	}
	link(a)
	m := f.send(t)
	f.due(t, m.ID)
	j := f.claim(t, m.ID)
	r := Recipient{Sub: a, TicketIDs: []uuid.UUID{guest.ID}}
	src := deliverySource{current: f.store.deliveryCheck, now: time.Now,
		address: func(context.Context, string) (commpref.VerifiedAddress, bool, error) {
			return commpref.VerifiedAddress{Enabled: true, Holders: []uuid.UUID{a}}, true, nil
		}}
	check := func(expected *uuid.UUID, change func()) {
		t.Helper()
		versions := map[uuid.UUID]TicketVersion{guest.ID: {OwnerID: expected, UpdatedAt: guest.UpdatedAt}}
		if _, ok, err := src.Verify(ctx, j, r, versions); err != nil || !ok {
			t.Fatalf("verification before change: %v", err)
		}
		change()
		var same bool
		if err := f.pool.QueryRow(ctx, `SELECT updated_at=$2 FROM tickets WHERE id=$1`, guest.ID, guest.UpdatedAt).Scan(&same); err != nil || !same {
			t.Fatal("test changed the version timestamp")
		}
		ok, fresh, err := f.store.Reserve(ctx, j, r, versions, time.Minute, false)
		if !errors.Is(err, ErrTicketChanged) || ok || fresh {
			t.Fatalf("owner changed after verification: %v", err)
		}
	}
	check(&a, unlink)
	check(nil, func() { link(a) })
	unlink()
	check(nil, func() { link(b) })
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM event_message_sends WHERE message_id=$1`, m.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal("owner change left a reservation")
	}
}

// An expiring message is still locked by the last reservation. The expiry
// command starts before that attempt commits and must still erase its data.
func TestPostgresEventMessageExpireWaitsForReservation(t *testing.T) {
	f := postgresMessages(t)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	m := f.send(t)
	f.due(t, m.ID)
	j := f.claim(t, m.ID)
	f.exec(t, `UPDATE event_messages SET created_at=created_at-interval '2 hours',
        due_at=due_at-interval '2 hours',started_at=started_at-interval '2 hours',
        claimed_until=claimed_until-interval '2 hours',next_attempt_at=next_attempt_at-interval '2 hours'
        WHERE id=$1`, j.ID)
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT id FROM event_messages WHERE id=$1 FOR UPDATE`, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO event_message_sends(message_id,ticket_id,pending_hash,pending_email_off,pending_attempt)
        VALUES ($1,$2,decode(repeat('cd',32),'hex'),false,1)`, j.ID, f.holder.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var expired int64
	go func() {
		var err error
		expired, err = f.store.Expire(ctx)
		done <- err
	}()
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
            WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("expiry did not wait for reservation: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || expired != 1 {
		t.Fatalf("expired %d: %v", expired, err)
	}
	var clean bool
	if err := f.pool.QueryRow(ctx, `SELECT status='failed' AND claim_token IS NULL AND claimed_until IS NULL
        AND NOT EXISTS(SELECT 1 FROM event_message_sends WHERE message_id=$1)
        FROM event_messages WHERE id=$1`, j.ID).Scan(&clean); err != nil || !clean {
		t.Fatalf("late reservation survived expiration: %v", err)
	}
}

// The holder's list follows the delivery rule. A member reaches a guest
// Ticket through a second verified address. An unfinished or failed message
// shows where an accepted delivery reached the holder, never a pending or
// refused one. An address shared by two accounts or held by a disabled
// account gives nobody access.
func TestPostgresEventMessageHolderList(t *testing.T) {
	f := postgresMessages(t)
	ctx := f.ctx
	second, third := f.person(t), f.person(t)
	guest := f.guest(t)
	address := recipientEmail(guest.GuestEmail)
	f.proofs[address] = commpref.VerifiedAddress{Holders: []uuid.UUID{second}, Enabled: true}
	viaSecond := Recipient{Sub: second, TicketIDs: []uuid.UUID{guest.ID}}
	own := Recipient{Sub: *f.holder.OwnerID, TicketIDs: []uuid.UUID{f.holder.ID}}
	versions := map[uuid.UUID]TicketVersion{guest.ID: ticketVersion(guest), f.holder.ID: ticketVersion(f.holder)}
	reserve := func(j Job, r Recipient) {
		t.Helper()
		if ok, _, err := f.store.Reserve(ctx, j, r, versions, time.Minute, false); err != nil || !ok {
			t.Fatalf("reserve: %v", err)
		}
	}
	record := func(j Job, r Recipient, accepted bool) {
		t.Helper()
		if err := f.store.RecordSend(ctx, j, r, accepted, false, false); err != nil {
			t.Fatal(err)
		}
	}
	// Delivery reached the second address and was refused for the member,
	// then the message ran out of time.
	failed := f.send(t)
	f.due(t, failed.ID)
	j := f.claim(t, failed.ID)
	reserve(j, viaSecond)
	record(j, viaSecond, true)
	reserve(j, own)
	record(j, own, false)
	if err := f.store.Finish(ctx, j, Failed); err != nil {
		t.Fatal(err)
	}
	sent := f.send(t)
	f.due(t, sent.ID)
	if err := f.store.Finish(ctx, f.claim(t, sent.ID), Sent); err != nil {
		t.Fatal(err)
	}
	// Still sending: pending for the second address, accepted for the member.
	sending := f.send(t)
	f.due(t, sending.ID)
	j = f.claim(t, sending.ID)
	reserve(j, viaSecond)
	reserve(j, own)
	record(j, own, true)
	list := func(who uuid.UUID) ([]uuid.UUID, error) {
		t.Helper()
		items, err := f.svc.List(ctx, authz.Principal{ID: who.String()}, f.ev)
		var ids []uuid.UUID
		for _, i := range items {
			if i.Details != nil {
				t.Fatal("holder saw organizer fields")
			}
			if (i.SentAt != nil) != (i.ID == sent.ID) {
				t.Fatal("sentAt on an unsent message")
			}
			ids = append(ids, i.ID)
		}
		return ids, err
	}
	expect := func(who uuid.UUID, want ...uuid.UUID) {
		t.Helper()
		got, err := list(who)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("list %v, want %v: %v", got, want, err)
		}
	}
	expect(second, sent.ID, failed.ID)
	expect(*f.holder.OwnerID, sending.ID, sent.ID)
	record(j, viaSecond, true)
	expect(second, sending.ID, sent.ID, failed.ID)
	forbidden := func(who uuid.UUID) {
		t.Helper()
		if _, err := list(who); !errors.Is(err, ErrForbidden) {
			t.Fatalf("access without delivery: %v", err)
		}
	}
	forbidden(third)
	f.proofs[address] = commpref.VerifiedAddress{Holders: []uuid.UUID{second, third}, Enabled: true}
	forbidden(second)
	forbidden(third)
	f.proofs[address] = commpref.VerifiedAddress{Holders: []uuid.UUID{second}}
	forbidden(second)
	f.proofs[address] = commpref.VerifiedAddress{Holders: []uuid.UUID{second}, Enabled: true}
	expect(second, sending.ID, sent.ID, failed.ID)
	f.exec(t, `UPDATE tickets SET status='cancelled',cancelled_at=now(),cancelled_by='holder' WHERE id=$1`, guest.ID)
	forbidden(second)
}

// The empty-audience check uses the delivery rule. Tickets the worker would
// skip neither make an audience nor take one of the day's slots.
func TestPostgresEventMessageAudienceCheck(t *testing.T) {
	f := postgresMessages(t)
	f.exec(t, `UPDATE tickets SET status='cancelled',cancelled_at=now(),cancelled_by='holder' WHERE id=$1`, f.holder.ID)
	d := validDraft()
	d.Audience = []Group{Active}
	empty := func(why string) {
		t.Helper()
		if _, err := f.svc.Send(f.ctx, f.editor, f.ev, d, ""); !errors.Is(err, ErrNoRecipients) {
			t.Fatalf("%s: %v", why, err)
		}
	}
	empty("cancelled Ticket")
	guest := f.guest(t)
	address := recipientEmail(guest.GuestEmail)
	f.proofs[address] = commpref.VerifiedAddress{Holders: []uuid.UUID{f.person(t), f.person(t)}, Enabled: true}
	empty("shared address")
	f.proofs[address] = commpref.VerifiedAddress{Holders: []uuid.UUID{f.person(t)}}
	empty("disabled account")
	// Unverified, but the address of a waiting-list member is known.
	delete(f.proofs, address)
	waiting := f.member(t)
	f.exec(t, `UPDATE tickets SET status='waitlisted' WHERE id=$1`, waiting.ID)
	f.exec(t, `UPDATE tickets SET guest_email=$1 WHERE id=$2`, waiting.OwnerID.String()+"@example.org", guest.ID)
	empty("known address")
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM event_messages`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("refused sends stored %d: %v", n, err)
	}
	f.exec(t, `UPDATE tickets SET guest_email=$1 WHERE id=$2`, uuid.NewString()+"@example.org", guest.ID)
	if _, err := f.svc.Send(f.ctx, f.editor, f.ev, d, ""); err != nil {
		t.Fatalf("guest audience: %v", err)
	}
	d.Audience = []Group{Waitlisted}
	if _, err := f.svc.Send(f.ctx, f.editor, f.ev, d, ""); err != nil {
		t.Fatalf("waiting list: %v", err)
	}
}
