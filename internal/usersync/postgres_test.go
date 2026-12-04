package usersync_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/usersync"
)

type pageDir []identity.Person

func (d pageDir) UsersPage(_ context.Context, first, max int) ([]identity.Person, error) {
	if first >= len(d) {
		return nil, nil
	}
	return d[first:min(first+max, len(d))], nil
}

type sentMail struct {
	sent []user.User
	keys []string
}

func (m *sentMail) Welcome(_ context.Context, key string, u user.User) mail.WelcomeOutcome {
	m.sent = append(m.sent, u)
	m.keys = append(m.keys, key)
	return mail.WelcomeSent
}

// On PostgreSQL: the pass opens the missing row with a Sky number, fills a
// row's blanks without overwriting, and marks each mail it sends once.
func TestPostgresPass(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := user.NewPostgresStore(pool)
	accounts := user.NewService(store)
	since := time.Date(2026, 10, 18, 21, 0, 0, 0, time.UTC)
	created := since.Add(time.Hour)

	missing := identity.Person{ID: uuid.New(), Email: "new@example.com", FirstName: "Ada", LastName: "Lovelace", Username: "ada.lovelace", Enabled: true, CreatedAt: &created}
	blank := identity.Person{ID: uuid.New(), Email: "blank@example.com", FirstName: "Grace", LastName: "Hopper", Enabled: true, CreatedAt: &created}
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, last_name, sky_number) VALUES ($1, 'Kept', 'SKY-0000900')`, blank.ID); err != nil {
		t.Fatal(err)
	}
	mailer := &sentMail{}
	w := usersync.New(pageDir{missing, blank}, accounts, usersync.NewPostgres(pool), mailer,
		usersync.Config{Enabled: true, Interval: time.Minute, WelcomeSince: since}, nil)
	for range 2 {
		if _, err := w.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.Get(ctx, missing.ID)
	if err != nil || got.SkyNumber == "" || got.Email != "new@example.com" || got.FirstName != "Ada" {
		t.Fatalf("opened row %+v %v", got, err)
	}
	got, err = store.Get(ctx, blank.ID)
	if err != nil || got.Email != "blank@example.com" || got.FirstName != "Grace" || got.LastName != "Kept" || got.SkyNumber != "SKY-0000900" {
		t.Fatalf("filled row %+v %v", got, err)
	}
	if len(mailer.sent) != 2 {
		t.Fatalf("sent %d mails, want 2 over two passes", len(mailer.sent))
	}
	// Each mail under its own try's key, which names nobody.
	if mailer.keys[0] == mailer.keys[1] || !strings.HasPrefix(mailer.keys[0], "core:welcome:") ||
		strings.Contains(mailer.keys[0]+mailer.keys[1], missing.ID.String()) || strings.Contains(mailer.keys[0]+mailer.keys[1], blank.ID.String()) {
		t.Fatalf("keys %q", mailer.keys)
	}
	var marked int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE welcome_sent_at IS NOT NULL AND id = ANY($1)`, []uuid.UUID{missing.ID, blank.ID}).Scan(&marked); err != nil || marked != 2 {
		t.Fatalf("marked %d %v", marked, err)
	}
}

// The try and the mark: the first try is noted once and answered as first
// only then; a forget takes back only its own note; the mark ends the tries;
// a row being erased or without an e-mail is never tried.
func TestPostgresWelcomeTryAndMark(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rows := usersync.NewPostgres(pool)
	id, pending, noEmail := uuid.New(), uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, first_name, username, school_email, sky_number) VALUES
		($1, 'a@example.com', 'Ada', 'ada.lovelace', 'ada@std.yildiz.edu.tr', 'SKY-0000001'),
		($2, 'p@example.com', 'Pen', '', '', 'SKY-0000002'),
		($3, '', 'Nil', '', '', 'SKY-0000003')`, id, pending, noEmail); err != nil {
		t.Fatal(err)
	}
	if _, err := user.NewPostgresStore(pool).RequestDeletion(ctx, pending, nil); err != nil {
		t.Fatal(err)
	}

	u, try, ok, err := rows.TryWelcome(ctx, id)
	if err != nil || !ok || !try.First || try.At.IsZero() || try.ID == uuid.Nil || try.ID == id || u.Email != "a@example.com" || u.Username != "ada.lovelace" || u.SchoolEmail != "ada@std.yildiz.edu.tr" || u.SkyNumber != "SKY-0000001" {
		t.Fatalf("first try %+v %+v %v %v", u, try, ok, err)
	}
	_, again, ok, err := rows.TryWelcome(ctx, id)
	if err != nil || !ok || again.First || !again.At.Equal(try.At) || again.ID != try.ID {
		t.Fatalf("second try %+v %v %v (first %s)", again, ok, err, try.At)
	}
	if err := rows.ForgetWelcomeTry(ctx, id, try.At.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, kept, _, err := rows.TryWelcome(ctx, id); err != nil || kept.First {
		t.Fatalf("another try's forget must not clear it: %+v %v", kept, err)
	}
	if err := rows.ForgetWelcomeTry(ctx, id, try.At); err != nil {
		t.Fatal(err)
	}
	_, fresh, ok, err := rows.TryWelcome(ctx, id)
	if err != nil || !ok || !fresh.First || fresh.ID == try.ID {
		t.Fatalf("try after a forget %+v %v %v", fresh, ok, err)
	}
	if states, err := rows.States(ctx, []uuid.UUID{id}); err != nil || states[id].Welcomed {
		t.Fatalf("a try is no mark: %+v %v", states, err)
	}
	if err := rows.MarkWelcome(ctx, id); err != nil {
		t.Fatal(err)
	}
	var tried *time.Time
	var tryID *uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT welcome_tried_at, welcome_try_id FROM users WHERE id = $1`, id).Scan(&tried, &tryID); err != nil || tried != nil || tryID != nil {
		t.Fatalf("the mark keeps the try: %v %v %v", tried, tryID, err)
	}
	if states, err := rows.States(ctx, []uuid.UUID{id}); err != nil || !states[id].Welcomed {
		t.Fatalf("not marked: %+v %v", states, err)
	}
	if _, _, ok, err := rows.TryWelcome(ctx, id); ok || err != nil {
		t.Fatalf("a marked row tried: %v %v", ok, err)
	}

	// Old tries end whatever the row's state; a newer one and a marked row
	// stay as they are.
	oldTry, newTry := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, account_state, welcome_tried_at) VALUES
		($1, 'old@example.com', 'active', now() - interval '49 hours'),
		($2, 'new@example.com', 'active', now() - interval '1 hour')`, oldTry, newTry); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET welcome_tried_at = now() - interval '50 hours' WHERE id = $1`, pending); err != nil {
		t.Fatal(err)
	}
	n, err := rows.ExpireWelcomeTries(ctx, time.Now().Add(-48*time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("expired %d %v, want the old try and the row being erased", n, err)
	}
	var endedOld, endedPending, keptNew bool
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT welcome_sent_at IS NOT NULL AND welcome_tried_at IS NULL FROM users WHERE id = $1),
		(SELECT welcome_sent_at IS NOT NULL AND welcome_tried_at IS NULL FROM users WHERE id = $2),
		(SELECT welcome_sent_at IS NULL AND welcome_tried_at IS NOT NULL FROM users WHERE id = $3)`, oldTry, pending, newTry).Scan(&endedOld, &endedPending, &keptNew); err != nil || !endedOld || !endedPending || !keptNew {
		t.Fatalf("old %v, being erased %v, new kept %v, %v", endedOld, endedPending, keptNew, err)
	}
	for _, other := range []uuid.UUID{pending, noEmail} {
		if _, _, ok, err := rows.TryWelcome(ctx, other); ok || err != nil {
			t.Fatalf("%s tried: %v %v", other, ok, err)
		}
	}
	states, err := rows.States(ctx, []uuid.UUID{id, pending, noEmail, uuid.New()})
	if err != nil || len(states) != 3 || states[pending].Active || !states[noEmail].Active {
		t.Fatalf("states %+v %v", states, err)
	}
	if filled, err := rows.FillMissing(ctx, pending, "", "", "Late"); filled || err != nil {
		t.Fatalf("a row being erased was filled: %v %v", filled, err)
	}
	if filled, err := rows.FillMissing(ctx, id, "other@example.com", "Other", ""); filled || err != nil {
		t.Fatalf("nothing blank to fill: %v %v", filled, err)
	}
}

// One pass at a time across cores: the lock is the database's.
func TestPostgresLockIsExclusive(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	first, second := usersync.NewPostgres(pool), usersync.NewPostgres(pool)
	release, ok, err := first.Lock(ctx)
	if err != nil || !ok {
		t.Fatalf("first lock %v %v", ok, err)
	}
	if _, ok, err := second.Lock(ctx); ok || err != nil {
		t.Fatalf("second lock while held %v %v", ok, err)
	}
	release()
	release2, ok, err := second.Lock(ctx)
	if err != nil || !ok {
		t.Fatalf("second lock after release %v %v", ok, err)
	}
	release2()
}
