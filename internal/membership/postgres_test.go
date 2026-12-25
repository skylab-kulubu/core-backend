package membership_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// club is a database with the years these tests write to and a clock they
// move.
type club struct {
	t       *testing.T
	pool    *pgxpool.Pool
	store   *membership.PostgresStore
	seasons *season.PostgresStore
	users   *user.PostgresStore
	mu      sync.Mutex
	now     time.Time
}

func newClub(t *testing.T) *club {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	c := &club{t: t, pool: pool, seasons: season.NewPostgresStore(pool), users: user.NewPostgresStore(pool)}
	c.store = membership.NewPostgresStore(pool, func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.now
	})
	c.at("2026-12-24T12:00:00+03:00")
	return c
}

func (c *club) at(moment string) {
	c.t.Helper()
	now, err := time.Parse(time.RFC3339, moment)
	if err != nil {
		c.t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func (c *club) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.pool.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

// person is an account whose first name and address are first's.
func (c *club) person(first string) uuid.UUID {
	c.t.Helper()
	return c.named(first, first+"@example.test")
}

func (c *club) named(first, email string) uuid.UUID {
	c.t.Helper()
	id := uuid.New()
	if _, _, err := user.NewService(c.users).Ensure(c.t.Context(), id, user.Profile{Email: email, FirstName: first, LastName: "Yılmaz"}); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func (c *club) season(name string) uuid.UUID {
	c.t.Helper()
	s, err := c.seasons.Create(c.t.Context(), season.Season{Name: name})
	if err != nil {
		c.t.Fatal(err)
	}
	return s.ID
}

// year is a Season with a membership year of 20 TL.
func (c *club) year(name string, first, last membership.Day, by uuid.UUID) uuid.UUID {
	c.t.Helper()
	id := c.season(name)
	if _, _, err := c.store.SetYear(c.t.Context(), id, membership.YearSettings{StartsOn: first, EndsOn: last, FeeKurus: 2000}, by); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func (c *club) record(e membership.Entry) membership.Membership {
	c.t.Helper()
	if e.Method == "" {
		e.Method = membership.MethodCash
	}
	m, replayed, err := c.store.Record(c.t.Context(), e)
	if err != nil || replayed {
		c.t.Fatalf("%+v: replayed %v, %v", e, replayed, err)
	}
	return m
}

func (c *club) refused(what string, e membership.Entry, want error) {
	c.t.Helper()
	if e.Method == "" {
		e.Method = membership.MethodCash
	}
	if m, _, err := c.store.Record(c.t.Context(), e); !errors.Is(err, want) {
		c.t.Errorf("%s: %+v, %v, want %v", what, m, err, want)
	}
}

// member reports whether the person is a member of the year today is in.
func (c *club) member(id uuid.UUID) bool {
	c.t.Helper()
	readers := membership.Members{Store: c.store, Addresses: &addressBook{owners: map[string]uuid.UUID{}}}
	members, ok, err := readers.MembersToday(c.t.Context(), []uuid.UUID{id, uuid.New()})
	if err != nil {
		c.t.Fatal(err)
	}
	if _, year, err := c.store.CurrentYear(c.t.Context()); err != nil || ok != year || !ok && members != nil {
		c.t.Fatalf("a year today: %v, %v; %v, %v", ok, year, members, err)
	}
	return members[id]
}

func (c *club) summary(seasonID uuid.UUID) membership.YearSummary {
	c.t.Helper()
	years, err := c.store.Years(c.t.Context())
	if err != nil {
		c.t.Fatal(err)
	}
	for _, y := range years {
		if y.SeasonID == seasonID {
			return y
		}
	}
	c.t.Fatalf("no year %s in %+v", seasonID, years)
	return membership.YearSummary{}
}

// row is everything kept of a record but nothing of the accounts it names.
func (c *club) row(id uuid.UUID) string {
	c.t.Helper()
	var row string
	if err := c.pool.QueryRow(c.t.Context(), `SELECT to_jsonb(m)::text FROM club_memberships m WHERE id = $1`, id).Scan(&row); err != nil {
		c.t.Fatal(err)
	}
	return row
}

// blocked waits until a statement of this database waits for a lock.
func (c *club) blocked() {
	c.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var waiting bool
		if err := c.pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			c.t.Fatal(err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			c.t.Fatal("nothing waits for a lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Who is a member is said by the year's own two days alone. The next Season
// becoming the active one, the end of this one moving to end the management
// terms and either being written again change no membership; a day later than
// the last one ends every one of them.
func TestAMembershipReadsOnlyItsYearsOwnDays(t *testing.T) {
	c := newClub(t)
	ctx := t.Context()
	yk, member := c.person("yekta"), c.person("ayse")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	next := c.year("2027-2028", "2027-09-01", "2028-08-31", yk)
	c.record(membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk})

	columns := func() string {
		var row string
		if err := c.pool.QueryRow(ctx, `SELECT string_agg(concat_ws(' ', id, membership_starts_on, membership_ends_on, membership_fee_kurus,
			membership_payment_note, membership_updated_by, membership_updated_at), E'\n' ORDER BY id) FROM seasons`).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := columns()
	ended := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for _, s := range []season.Season{
		// The handover: the next one is active before this one is over.
		{ID: next, Name: "2027-2028", Active: true},
		{ID: year, Name: "2026-2027", Active: false},
		// The management terms end earlier than the memberships do.
		{ID: year, Name: "Güz", EndDate: &ended, Active: true},
	} {
		if _, err := c.seasons.Update(ctx, s); err != nil {
			t.Fatal(err)
		}
		if !c.member(member) {
			t.Fatalf("the membership went with %+v", s)
		}
		if current, ok, err := c.store.CurrentYear(ctx); err != nil || !ok || current.SeasonID != year || current.Label() != "2026–2027" {
			t.Fatalf("after %+v the year is %+v, %v, %v", s, current, ok, err)
		}
		if after := columns(); after != before {
			t.Fatalf("%+v changed a membership column\n%s\n%s", s, before, after)
		}
	}
	for moment, want := range map[string]bool{
		"2026-08-31T23:59:59+03:00": false, "2026-09-01T00:00:00+03:00": true,
		"2027-08-31T23:59:59+03:00": true, "2027-09-01T00:00:00+03:00": false,
	} {
		c.at(moment)
		if got := c.member(member); got != want {
			t.Errorf("at %s the person is a member: %v, want %v", moment, got, want)
		}
	}
	// The record stays theirs once the year is over.
	history, err := c.store.History(ctx, member)
	if err != nil || len(history) != 1 || history[0].Year.Label() != "2026–2027" || history[0].State != membership.StateActive || history[0].AmountKurus != 2000 {
		t.Fatalf("history %+v, %v", history, err)
	}
	// No year is open on a day none has.
	c.at("2029-01-01T00:00:00+03:00")
	if y, ok, err := c.store.CurrentYear(ctx); err != nil || ok {
		t.Fatalf("a year on a day none has: %+v, %v", y, err)
	}
}

// A payment goes to the year it was received in: none before the year's
// first day, a late one to the year that is over, whose member it does not
// make of today.
func TestAPaymentGoesToTheYearItWasReceivedIn(t *testing.T) {
	c := newClub(t)
	yk, early, late := c.person("yekta"), c.person("ayse"), c.person("mert")
	past := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	year := c.year("2027-2028", "2027-09-01", "2028-08-31", yk)
	entry := func(seasonID, member uuid.UUID, receivedOn membership.Day) membership.Entry {
		return membership.Entry{SeasonID: seasonID, UserID: member, ReceivedOn: receivedOn, RecordedBy: yk}
	}

	c.at("2027-08-31T23:59:59+03:00")
	c.refused("a day before the year", entry(year, early, ""), membership.ErrYearNotStarted)
	c.refused("a day before the year, paid on its first", entry(year, early, "2027-09-01"), membership.ErrYearNotStarted)
	c.at("2027-09-01T00:00:00+03:00")
	if m := c.record(entry(year, early, "")); m.ReceivedOn != "2027-09-01" || m.AmountKurus != 2000 || m.State != membership.StateActive {
		t.Fatalf("on the first day: %+v", m)
	}
	if !c.member(early) {
		t.Fatal("no member on the day they paid")
	}

	c.at("2027-09-02T10:00:00+03:00")
	c.refused("the new year's day in the old one", entry(past, late, "2027-09-01"), membership.ErrReceivedOutsideYear)
	c.refused("today in the old one", entry(past, late, ""), membership.ErrReceivedOutsideYear)
	c.refused("the old year's day in the new one", entry(year, late, "2027-08-30"), membership.ErrReceivedOutsideYear)
	c.refused("tomorrow", entry(year, late, "2027-09-03"), membership.ErrReceivedOutsideYear)
	if m := c.record(entry(past, late, "2027-08-30")); m.ReceivedOn != "2027-08-30" || m.SeasonID != past {
		t.Fatalf("entered late: %+v", m)
	}
	if c.member(late) {
		t.Fatal("a payment of the last year made a member of this one")
	}
	if y := c.summary(past); y.Members != 1 || y.State != membership.YearPast {
		t.Fatalf("the last year %+v", y)
	}

	c.refused("a Season without a membership year", entry(c.season("2030"), late, ""), membership.ErrYearNotSet)
	c.refused("no Season", entry(uuid.New(), late, ""), membership.ErrNotFound)
	gone := c.season("2031")
	c.exec(`UPDATE seasons SET archived_at = now() WHERE id = $1`, gone)
	c.refused("an archived Season", entry(gone, late, ""), membership.ErrNotFound)
	c.refused("nobody records it", membership.Entry{SeasonID: year, UserID: late, RecordedBy: uuid.New()}, membership.ErrForbidden)
	for field, e := range map[string]membership.Entry{
		membership.FieldUserID:     {SeasonID: year, UserID: uuid.New(), RecordedBy: yk},
		membership.FieldReceivedBy: {SeasonID: year, UserID: late, ReceivedBy: uuid.New(), RecordedBy: yk},
	} {
		e.Method = membership.MethodCash
		var invalid *membership.InvalidError
		if _, _, err := c.store.Record(t.Context(), e); !errors.As(err, &invalid) || invalid.Field != field || invalid.Reason != membership.ReasonAccount {
			t.Errorf("no account in %s: %v", field, err)
		}
	}
}

// A year's settings: two years share no day, a year that is over does not
// change, and one with records does not begin later. A later fee is the fee
// of later records only.
func TestAYearsSettings(t *testing.T) {
	c := newClub(t)
	ctx := t.Context()
	yk, member := c.person("yekta"), c.person("ayse")
	year, next := c.season("2026-2027"), c.season("2027-2028")
	set := func(id uuid.UUID, first, last membership.Day, fee int) error {
		_, _, err := c.store.SetYear(ctx, id, membership.YearSettings{StartsOn: first, EndsOn: last, FeeKurus: fee}, yk)
		return err
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", what, err, want)
		}
	}

	before, after, err := c.store.SetYear(ctx, year, membership.YearSettings{StartsOn: "2026-10-01", EndsOn: "2027-08-31", FeeKurus: 2000, PaymentNote: "Stanttan elden"}, yk)
	if err != nil || before != nil || after.StartsOn != "2026-10-01" || after.EndsOn != "2027-08-31" || after.FeeKurus != 2000 || after.PaymentNote != "Stanttan elden" ||
		after.UpdatedBy == nil || after.UpdatedBy.ID != yk || after.UpdatedBy.Name != "yekta Yılmaz" || after.UpdatedAt == nil {
		t.Fatalf("the first settings: before %+v, after %+v, %v", before, after, err)
	}
	refused("a day of another year", set(next, "2027-08-31", "2028-08-31", 2000), membership.ErrYearOverlap)
	refused("a year inside another", set(next, "2027-01-01", "2027-02-01", 2000), membership.ErrYearOverlap)
	must(set(next, "2027-09-01", "2028-08-31", 3000))
	refused("up to the next year's first day", set(year, "2026-10-01", "2027-09-01", 2000), membership.ErrYearOverlap)
	if _, err := c.pool.Exec(ctx, `UPDATE seasons SET membership_ends_on = '2027-09-01' WHERE id = $1`, year); err == nil {
		t.Error("the database took two years that share a day")
	}
	refused("a year already over", set(c.season("2025-2026"), "2025-09-01", "2026-08-31", 2000), membership.ErrYearClosed)
	refused("no Season", set(uuid.New(), "2030-09-01", "2031-08-31", 2000), membership.ErrNotFound)

	// Without a record the first day still moves either way.
	must(set(year, "2026-11-01", "2027-08-31", 2000))
	must(set(year, "2026-10-01", "2027-08-31", 2000))
	first := c.record(membership.Entry{SeasonID: year, UserID: member, ReceivedOn: "2026-10-02", RecordedBy: yk})
	refused("a later first day over a record", set(year, "2026-10-02", "2027-08-31", 2000), membership.ErrYearHasPayments)
	before, after, err = c.store.SetYear(ctx, year, membership.YearSettings{StartsOn: "2026-09-15", EndsOn: "2027-06-30", FeeKurus: 2500}, yk)
	if err != nil || before == nil || before.FeeKurus != 2000 || before.StartsOn != "2026-10-01" || after.PaymentNote != "" {
		t.Fatalf("an earlier first day: before %+v, after %+v, %v", before, after, err)
	}
	if m := c.record(membership.Entry{SeasonID: year, Name: "Elif Kaya", Email: "elif@example.test", RecordedBy: yk}); m.AmountKurus != 2500 {
		t.Fatalf("recorded after the change: %+v", m)
	}
	if y := c.summary(year); y.AmountKurus != 4500 || y.Members != 2 {
		t.Fatalf("the year %+v after %+v", y, first)
	}
	refused("to have ended yesterday", set(year, "2026-09-15", "2026-12-23", 2500), membership.ErrYearClosed)
	c.at("2027-07-01T00:00:00+03:00")
	refused("a year that is over", set(year, "2026-09-15", "2027-08-31", 2500), membership.ErrYearClosed)
	c.at("2027-06-30T23:59:59+03:00")
	must(set(year, "2026-09-15", "2027-08-31", 2500))

	years, err := c.store.Years(ctx)
	if err != nil || len(years) != 2 || years[0].SeasonID != next || years[0].State != membership.YearUpcoming || years[1].State != membership.YearCurrent {
		t.Fatalf("the years %+v, %v", years, err)
	}
}

// Two people recording the same person at once: one record stands and the
// other is told of it, on an account and on an address. The same key sent
// twice at once is one record for both.
func TestOneRecordForOnePersonAYear(t *testing.T) {
	c := newClub(t)
	first, second, member := c.person("yekta"), c.person("elif"), c.person("ayse")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", first)
	type answer struct {
		m        membership.Membership
		replayed bool
		err      error
	}
	atOnce := func(entries ...membership.Entry) []answer {
		out := make([]answer, len(entries))
		start := make(chan struct{})
		var done sync.WaitGroup
		for i, e := range entries {
			done.Go(func() {
				<-start
				out[i].m, out[i].replayed, out[i].err = c.store.Record(context.Background(), e)
			})
		}
		close(start)
		done.Wait()
		return out
	}
	for name, e := range map[string]membership.Entry{
		"the account": {SeasonID: year, UserID: member, Method: membership.MethodCash},
		"the address": {SeasonID: year, Name: "Berk Kaya", Email: "Berk@example.test", Method: membership.MethodTransfer},
	} {
		one, two := e, e
		one.RecordedBy, two.RecordedBy = first, second
		answers := atOnce(one, two)
		slices.SortFunc(answers, func(a, b answer) int {
			if (a.err == nil) == (b.err == nil) {
				return 0
			}
			if a.err == nil {
				return -1
			}
			return 1
		})
		var exists *membership.ExistsError
		if answers[0].err != nil || !errors.Is(answers[1].err, membership.ErrExists) || !errors.As(answers[1].err, &exists) ||
			exists.Existing.ID != answers[0].m.ID || exists.Existing.RecordedBy == nil || exists.Existing.ReceivedOn != "2026-12-24" {
			t.Fatalf("%s: %+v", name, answers)
		}
	}
	keyed := membership.Entry{SeasonID: year, Name: "Can Demir", Email: "can@example.test", Method: membership.MethodCash, RecordedBy: first, RequestKey: "stant-1"}
	answers := atOnce(keyed, keyed)
	if answers[0].err != nil || answers[1].err != nil || answers[0].m.ID != answers[1].m.ID || answers[0].replayed == answers[1].replayed {
		t.Fatalf("the same key twice: %+v", answers)
	}

	again, replayed, err := c.store.Record(t.Context(), keyed)
	if err != nil || !replayed || again.ID != answers[0].m.ID {
		t.Fatalf("the same key later: %+v, %v, %v", again, replayed, err)
	}
	other := keyed
	other.Email = "baska@example.test"
	c.refused("the key of another request", other, membership.ErrKeyReused)
	other.RecordedBy = second
	if m := c.record(other); m.ID == again.ID {
		t.Fatal("another person's key answered with the first one's record")
	}
	if y := c.summary(year); y.Members != 4 || y.Unlinked != 3 || y.AmountKurus != 8000 {
		t.Fatalf("the year %+v", y)
	}
	var kept int
	if err := c.pool.QueryRow(t.Context(), `SELECT count(*) FROM club_memberships m WHERE to_jsonb(m)::text LIKE '%stant-1%'`).Scan(&kept); err != nil || kept != 0 {
		t.Fatalf("the key itself is kept: %d, %v", kept, err)
	}
}

// A record waits for a change of the year and takes what the change left: its
// fee, and the day it is once the change is done. A change of the year waits
// for a record under way.
func TestARecordAndAChangeOfTheYearWaitForEachOther(t *testing.T) {
	c := newClub(t)
	ctx := t.Context()
	yk, member, late := c.person("yekta"), c.person("ayse"), c.person("mert")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	// whileHeld runs do in another goroutine while sql holds its locks.
	whileHeld := func(sql string, do func() error, meanwhile func()) error {
		t.Helper()
		tx, err := c.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, sql, year); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- do() }()
		c.blocked()
		meanwhile()
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return <-done
	}
	var recorded membership.Membership
	record := func(member uuid.UUID) func() error {
		return func() (err error) {
			recorded, _, err = c.store.Record(context.Background(), membership.Entry{SeasonID: year, UserID: member, Method: membership.MethodCash, RecordedBy: yk})
			return err
		}
	}
	if err := whileHeld(`UPDATE seasons SET membership_fee_kurus = 2500 WHERE id = $1`, record(member), func() {}); err != nil || recorded.AmountKurus != 2500 {
		t.Fatalf("recorded while the fee changed: %+v, %v", recorded, err)
	}
	c.at("2027-08-31T23:59:59+03:00")
	if err := whileHeld(`SELECT 1 FROM seasons WHERE id = $1 FOR UPDATE`, record(late), func() { c.at("2027-09-01T00:00:00+03:00") }); !errors.Is(err, membership.ErrReceivedOutsideYear) {
		t.Fatalf("a record that waited over midnight: %+v, %v", recorded, err)
	}

	empty := c.season("2028")
	c.at("2027-12-01T12:00:00+03:00")
	if _, _, err := c.store.SetYear(ctx, empty, membership.YearSettings{StartsOn: "2027-11-01", EndsOn: "2028-08-31", FeeKurus: 2000}, yk); err != nil {
		t.Fatal(err)
	}
	year = empty
	err := whileHeld(`WITH held AS (SELECT id FROM seasons WHERE id = $1 FOR SHARE)
		INSERT INTO club_memberships (id, season_id, person_name, person_email, amount_kurus, method, received_on)
		SELECT gen_random_uuid(), id, 'Elif Kaya', 'elif@example.test', 2000, 'cash', '2027-11-01' FROM held`, func() error {
		_, _, err := c.store.SetYear(context.Background(), empty, membership.YearSettings{StartsOn: "2027-11-15", EndsOn: "2028-08-31", FeeKurus: 2000}, yk)
		return err
	}, func() {})
	if !errors.Is(err, membership.ErrYearHasPayments) {
		t.Fatalf("a later first day while a payment is written: %v", err)
	}
}

// A cancelled record is out of the members and the total, for good: it does
// not change again, and the person is recorded anew beside it.
func TestACancelledRecord(t *testing.T) {
	c := newClub(t)
	ctx := t.Context()
	yk, member := c.person("yekta"), c.person("ayse")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	wrong := c.record(membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk})
	c.refused("a second record", membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk}, membership.ErrExists)

	cancelled, err := c.store.Cancel(ctx, wrong.ID, yk)
	if err != nil || cancelled.State != membership.StateCancelled || cancelled.CancelledBy == nil || cancelled.CancelledBy.ID != yk || cancelled.CancelledAt == nil {
		t.Fatalf("cancelled %+v, %v", cancelled, err)
	}
	if c.member(member) {
		t.Fatal("still a member after the cancellation")
	}
	if y := c.summary(year); y.Members != 0 || y.Cancelled != 1 || y.AmountKurus != 0 || len(y.Receivers) != 0 {
		t.Fatalf("the year %+v", y)
	}
	before := c.row(wrong.ID)
	if _, err := c.store.Cancel(ctx, wrong.ID, yk); !errors.Is(err, membership.ErrAlreadyCancelled) {
		t.Fatalf("a second cancellation: %v", err)
	}
	if _, err := c.store.Cancel(ctx, uuid.New(), yk); !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("no record: %v", err)
	}
	if _, err := c.store.Cancel(ctx, wrong.ID, uuid.New()); !errors.Is(err, membership.ErrAlreadyCancelled) && !errors.Is(err, membership.ErrForbidden) {
		t.Fatalf("cancelled by nobody: %v", err)
	}
	right := c.record(membership.Entry{SeasonID: year, UserID: member, Method: membership.MethodTransfer, RecordedBy: yk})
	if after := c.row(wrong.ID); right.ID == wrong.ID || after != before {
		t.Fatalf("the cancelled record changed\n%s\n%s", before, after)
	}
	if !c.member(member) {
		t.Fatal("no member after the new record")
	}
	history, err := c.store.History(ctx, member)
	if err != nil || len(history) != 2 || !slices.ContainsFunc(history, func(m membership.PersonMembership) bool {
		return m.ID == wrong.ID && m.State == membership.StateCancelled
	}) {
		t.Fatalf("history %+v, %v", history, err)
	}
	for _, sql := range []string{
		`UPDATE club_memberships SET cancelled_at = NULL, cancelled_by = NULL WHERE id = $1`,
		`UPDATE club_memberships SET amount_kurus = 1 WHERE id = $1`,
		`DELETE FROM club_memberships WHERE id = $1`,
	} {
		if _, err := c.pool.Exec(ctx, sql, wrong.ID); err == nil {
			t.Errorf("the database took %s", sql)
		}
	}
}

// The year's numbers and the list's views count the same rows: a cancelled
// record is out of the total, an erased member's stays in it, and a record
// that repeats another is a member until it is cancelled.
func TestTheYearsNumbersAndTheList(t *testing.T) {
	c := newClub(t)
	ctx := t.Context()
	yk, taker, member, erased := c.person("yekta"), c.person("mert"), c.named("Işıl", "isil@example.test"), c.person("silinen")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	other := c.year("2027-2028", "2027-09-01", "2028-08-31", yk)
	records := map[string]uuid.UUID{}
	for i, r := range []struct {
		name  string
		entry membership.Entry
	}{
		{"member", membership.Entry{UserID: member, ReceivedBy: taker}},
		{"erased", membership.Entry{UserID: erased, ReceivedBy: taker, Method: membership.MethodTransfer}},
		{"unlinked", membership.Entry{Name: "Şule Çağrı", Email: "sule@example.test", ReceivedBy: taker}},
		{"duplicate", membership.Entry{Name: "Işıl Yılmaz", Email: "isil.kisisel@example.test"}},
		{"cancelled", membership.Entry{Name: "Yanlış Kişi", Email: "yanlis@example.test", ReceivedBy: taker}},
	} {
		c.at(time.Date(2026, 12, 24, 9, i, 0, 0, time.UTC).Format(time.RFC3339))
		r.entry.SeasonID, r.entry.RecordedBy = year, yk
		records[r.name] = c.record(r.entry).ID
	}
	c.exec(`UPDATE club_memberships SET duplicate_of = $2 WHERE id = $1`, records["duplicate"], records["member"])
	if _, err := c.store.Cancel(ctx, records["cancelled"], yk); err != nil {
		t.Fatal(err)
	}
	if _, err := c.users.RequestDeletion(ctx, erased, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.users.AnonymizeAccount(ctx, erased, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}

	y := c.summary(year)
	if y.Members != 3 || y.Unlinked != 2 || y.Duplicates != 1 || y.Cancelled != 1 || y.AmountKurus != 8000 || len(y.Receivers) != 2 {
		t.Fatalf("the year %+v", y)
	}
	if r := y.Receivers[0]; r.Receiver == nil || r.Receiver.ID != taker || r.Receiver.Name != "mert Yılmaz" || r.Payments != 3 || r.AmountKurus != 6000 {
		t.Fatalf("who took the most %+v", r)
	}
	if y := c.summary(other); y.Members != 0 || y.AmountKurus != 0 || y.Receivers == nil {
		t.Fatalf("the other year %+v", y)
	}

	list := func(q membership.ListQuery) ([]string, int) {
		t.Helper()
		if q.Limit == 0 {
			q.Limit = 50
		}
		if q.SeasonID == uuid.Nil {
			q.SeasonID = year
		}
		page, err := c.store.List(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, m := range page.Items {
			for name, id := range records {
				if id == m.ID {
					names = append(names, name)
				}
			}
		}
		return names, page.Total
	}
	for name, want := range map[string]struct {
		q    membership.ListQuery
		want []string
	}{
		"every record":                            {membership.ListQuery{}, []string{"cancelled", "duplicate", "unlinked", "erased", "member"}},
		"the members":                             {membership.ListQuery{State: membership.StateActive}, []string{"duplicate", "unlinked", "member"}},
		"without an account":                      {membership.ListQuery{State: membership.StateUnlinked}, []string{"duplicate", "unlinked"}},
		"repeating another":                       {membership.ListQuery{State: membership.StateDuplicate}, []string{"duplicate"}},
		"the cancelled":                           {membership.ListQuery{State: membership.StateCancelled}, []string{"cancelled"}},
		"a name, other case":                      {membership.ListQuery{Query: " ISIL  yilmaz "}, []string{"duplicate", "member"}},
		"a name, other marks":                     {membership.ListQuery{Query: "sule cagri"}, []string{"unlinked"}},
		"a part of an address without an account": {membership.ListQuery{Query: "KISISEL@"}, []string{"duplicate"}},
		"an account's address, whole":             {membership.ListQuery{Query: "ISIL@example.test"}, []string{"member"}},
		"a part of an account's address":          {membership.ListQuery{Query: "isil@"}, []string{}},
		"no wildcard":                             {membership.ListQuery{Query: "%"}, []string{}},
		"another year":                            {membership.ListQuery{SeasonID: other}, []string{}},
	} {
		if got, total := list(want.q); !slices.Equal(got, want.want) || total != len(want.want) {
			t.Errorf("%s: %v of %d, want %v", name, got, total, want.want)
		}
	}
	if got, total := list(membership.ListQuery{Offset: 1, Limit: 2}); !slices.Equal(got, []string{"duplicate", "unlinked"}) || total != 5 {
		t.Errorf("the second page: %v of %d", got, total)
	}
	if got, total := list(membership.ListQuery{Offset: 5, Limit: 2}); len(got) != 0 || total != 5 {
		t.Errorf("past the last page: %v of %d", got, total)
	}
	page, err := c.store.List(ctx, membership.ListQuery{SeasonID: year, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Items {
		switch m.ID {
		case records["member"]:
			if m.UserID == nil || *m.UserID != member || m.Name != "Işıl Yılmaz" || m.Email != "isil@example.test" || m.LinkSource != membership.LinkWrite || m.LinkedAt == nil {
				t.Errorf("the member %+v", m)
			}
		case records["erased"]:
			if m.State != membership.StateErased || m.UserID != nil || m.Name != "" || m.Email != "" || m.AmountKurus != 2000 || m.Method != membership.MethodTransfer || m.ReceivedOn != "2026-12-24" {
				t.Errorf("the erased one %+v", m)
			}
		case records["duplicate"]:
			if m.State != membership.StateDuplicate || m.DuplicateOf == nil || *m.DuplicateOf != records["member"] {
				t.Errorf("the duplicate %+v", m)
			}
		}
	}

	members, err := c.store.YearMembers(ctx, year, []uuid.UUID{member, erased, yk, uuid.New()})
	if err != nil || !maps.Equal(members, map[uuid.UUID]bool{member: true}) {
		t.Errorf("of the accounts %v, %v", members, err)
	}
	addresses, err := c.store.YearAddresses(ctx, year, []string{" Sule@Example.test", "yanlis@example.test", "silinen@example.test", ""})
	if err != nil || !maps.Equal(addresses, map[string]bool{"sule@example.test": true}) {
		t.Errorf("of the addresses %v, %v", addresses, err)
	}
	c.exec(`UPDATE users SET school_email = ' Isil@STD.example.test' WHERE id = $1`, member)
	held, err := c.store.AccountAddresses(ctx, []string{"ISIL@example.test", "isil@std.example.test", "sule@example.test", ""})
	if err != nil || !maps.Equal(held, map[string]bool{"isil@example.test": true, "isil@std.example.test": true}) {
		t.Errorf("the accounts' addresses %v, %v", held, err)
	}

	// Who can be written to: the duplicate, the cancelled and the erased are
	// nobody, though the numbers count the erased one's payment.
	accounts := func(when string, want []uuid.UUID, wantUnlinked ...string) {
		t.Helper()
		ids, others, err := c.store.YearAccounts(ctx, year)
		var unlinked []string
		for _, m := range others {
			unlinked = append(unlinked, m.Email)
			if at := slices.Index(slices.Collect(maps.Values(records)), m.ID); at < 0 || m.Name == "" {
				t.Errorf("%s: %+v is no record of the year", when, m)
			}
		}
		slices.Sort(unlinked)
		if err != nil || !slices.Equal(ids, want) || !slices.Equal(unlinked, wantUnlinked) {
			t.Errorf("%s: the accounts %v and %v without one, %v; want %v and %v", when, ids, unlinked, err, want, wantUnlinked)
		}
	}
	accounts("the year", []uuid.UUID{member}, "sule@example.test")
	if ids, others, err := c.store.YearAccounts(ctx, uuid.New()); err != nil || len(ids) != 0 || len(others) != 0 {
		t.Errorf("of a year nobody set: %v, %v, %v", ids, others, err)
	}

	// Its first record cancelled, the other repeats nothing any more.
	if _, err := c.store.Cancel(ctx, records["member"], yk); err != nil {
		t.Fatal(err)
	}
	if y := c.summary(year); y.Members != 2 || y.Duplicates != 0 || y.Unlinked != 2 {
		t.Errorf("after the cancellation %+v", y)
	}
	accounts("after the cancellation", []uuid.UUID{}, "isil.kisisel@example.test", "sule@example.test")
}

// One person records so many payments a day, and no more.
func TestTheDailyLimitOfOneRecorder(t *testing.T) {
	c := newClub(t)
	yk, other := c.person("yekta"), c.person("elif")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	c.exec(`INSERT INTO club_memberships (id, season_id, person_name, person_email, amount_kurus, method, received_on, recorded_by, recorded_at)
		SELECT gen_random_uuid(), $1::uuid, 'Kişi ' || n, 'kisi' || n || '@example.test', 2000, 'cash', '2026-12-23', $2::uuid, '2026-12-23T12:00:01+03:00'
		FROM generate_series(1, $3::int) n`, year, yk, membership.RecordsPerDay)
	entry := membership.Entry{SeasonID: year, Name: "Son Kişi", Email: "son@example.test", RecordedBy: yk}
	c.refused("one more", entry, membership.ErrRecordLimit)
	entry.RecordedBy = other
	c.record(entry)
	c.at("2026-12-24T12:00:01+03:00")
	entry.RecordedBy, entry.Email = yk, "ertesi@example.test"
	c.record(entry)
}
