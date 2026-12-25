package user_test

import (
	"context"
	"strings"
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

type membershipErasure struct {
	t             *testing.T
	pool          *pgxpool.Pool
	users         *user.PostgresStore
	store         *membership.PostgresStore
	person, other uuid.UUID
	year          uuid.UUID
}

func newMembershipErasure(t *testing.T) membershipErasure {
	t.Helper()
	ctx := t.Context()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	e := membershipErasure{t: t, pool: pool, users: user.NewPostgresStore(pool), store: membership.NewPostgresStore(pool, nil), person: uuid.New(), other: uuid.New()}
	for id, profile := range map[uuid.UUID]user.Profile{
		e.person: {Email: "Silinecek@example.test", SchoolEmail: "silinecek@std.yildiz.edu.tr", FirstName: "Silinecek", LastName: "Kişi"},
		e.other:  {Email: "kalan@example.test", FirstName: "Kalan", LastName: "Kişi"},
	} {
		if _, _, err := user.NewService(e.users).Ensure(ctx, id, profile); err != nil {
			t.Fatal(err)
		}
	}
	s, err := season.NewPostgresStore(pool).Create(ctx, season.Season{Name: "Bu yıl"})
	if err != nil {
		t.Fatal(err)
	}
	e.year = s.ID
	today := membership.DayOf(time.Now())
	last := membership.DayOf(time.Now().AddDate(0, 6, 0))
	if _, _, err := e.store.SetYear(ctx, e.year, membership.YearSettings{StartsOn: today, EndsOn: last, FeeKurus: 2000}, e.person); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e membershipErasure) record(in membership.Entry) uuid.UUID {
	e.t.Helper()
	in.SeasonID, in.Method = e.year, membership.MethodCash
	m, _, err := e.store.Record(e.t.Context(), in)
	if err != nil {
		e.t.Fatal(err)
	}
	return m.ID
}

func (e membershipErasure) cancel(id, by uuid.UUID) {
	e.t.Helper()
	if _, err := e.store.Cancel(e.t.Context(), id, by); err != nil {
		e.t.Fatal(err)
	}
}

// kept is the whole of the table and the years' own columns, as text.
func (e membershipErasure) kept() string {
	e.t.Helper()
	var kept string
	if err := e.pool.QueryRow(e.t.Context(), `SELECT COALESCE((SELECT string_agg(to_jsonb(m)::text, E'\n' ORDER BY m.id) FROM club_memberships m), '')
		|| (SELECT string_agg(COALESCE(s.membership_updated_by::text, ''), '') FROM seasons s)`).Scan(&kept); err != nil {
		e.t.Fatal(err)
	}
	return kept
}

func (e membershipErasure) scan(sql string, dest ...any) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.t.Context(), sql).Scan(dest...); err != nil {
		e.t.Fatal(err)
	}
}

// The erasure takes the person out of the club memberships and leaves the
// payments: the one on their account, those that wait with any address of
// theirs, the one that repeats theirs, and every place that names them as the
// one who took, recorded or cancelled another's, or set the year. Another
// person's record loses nothing of its own.
func TestAnonymizationForgetsThePersonInClubMemberships(t *testing.T) {
	e := newMembershipErasure(t)
	ctx := t.Context()
	own := e.record(membership.Entry{UserID: e.person, RecordedBy: e.person, RequestKey: "kendi"})
	addresses := []string{"silinecek@example.test", "silinecek@std.yildiz.edu.tr", "kisisel@example.test"}
	gone := []uuid.UUID{own}
	for _, address := range addresses {
		gone = append(gone, e.record(membership.Entry{Name: "Silinecek Kişi", Email: address, RecordedBy: e.other}))
	}
	// One of theirs cancelled, and entered again.
	e.cancel(gone[1], e.other)
	gone = append(gone, e.record(membership.Entry{Name: "Silinecek Kişi", Email: addresses[0], RecordedBy: e.other}))
	// An address the erasure is not told of, known as theirs by the record it
	// repeats.
	repeated := e.record(membership.Entry{Name: "Silinecek Kişi", Email: "eski@example.test", RecordedBy: e.other})
	if _, err := e.pool.Exec(ctx, `UPDATE club_memberships SET duplicate_of = $2 WHERE id = $1`, repeated, own); err != nil {
		t.Fatal(err)
	}
	gone = append(gone, repeated)
	theirs := e.record(membership.Entry{UserID: e.other, ReceivedBy: e.person, RecordedBy: e.other, RequestKey: "kalan"})
	waiting := e.record(membership.Entry{Name: "Bekleyen Kişi", Email: "bekleyen@example.test", ReceivedBy: e.other, RecordedBy: e.person, RequestKey: "bekleyen"})
	mistaken := e.record(membership.Entry{Name: "Yanlış Kişi", Email: "yanlis@example.test", RecordedBy: e.other})
	e.cancel(mistaken, e.person)

	if _, err := e.users.RequestDeletion(ctx, e.person, nil); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	counts, err := e.users.AnonymizeAccountCounted(ctx, e.person, at, []string{" Kisisel@example.test "})
	if err != nil {
		t.Fatal(err)
	}
	if counts[user.ClubMembershipsErasedCount] != int64(len(gone)) {
		t.Fatalf("the proof counts %d, want %d", counts[user.ClubMembershipsErasedCount], len(gone))
	}
	kept := e.kept()
	for _, trace := range append(addresses, e.person.String(), "Silinecek", "eski@example.test") {
		if strings.Contains(kept, trace) {
			t.Errorf("%s is left in\n%s", trace, kept)
		}
	}
	var rows, erased, total, keyed int
	if err := e.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE erased_at = $1 AND amount_kurus = 2000 AND received_on IS NOT NULL AND method = 'cash'),
		sum(amount_kurus) FILTER (WHERE cancelled_at IS NULL), count(request_hash) FROM club_memberships`, at).Scan(&rows, &erased, &total, &keyed); err != nil {
		t.Fatal(err)
	}
	if rows != len(gone)+3 || erased != len(gone) || total != 14000 || keyed != 1 {
		t.Fatalf("%d records, %d erased, %d kuruş, %d with a key", rows, erased, total, keyed)
	}
	for _, left := range []struct {
		id    uuid.UUID
		name  string
		state membership.State
		by    [3]bool // ReceivedBy, RecordedBy, CancelledBy
	}{
		{theirs, "Kalan Kişi", membership.StateActive, [3]bool{false, true, false}},
		{waiting, "Bekleyen Kişi", membership.StateUnlinked, [3]bool{true, false, false}},
		{mistaken, "Yanlış Kişi", membership.StateCancelled, [3]bool{true, true, false}},
	} {
		page, err := e.store.List(ctx, membership.ListQuery{SeasonID: e.year, Query: left.name, Limit: 10})
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("%s: %+v, %v", left.name, page, err)
		}
		m := page.Items[0]
		if got := [3]bool{m.ReceivedBy != nil, m.RecordedBy != nil, m.CancelledBy != nil}; m.ID != left.id || m.State != left.state || got != left.by {
			t.Errorf("%s: %+v", left.name, m)
		}
	}
	// A second pass of the worker changes nothing.
	if err := e.users.AnonymizeAccount(ctx, e.person, at.Add(time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if again := e.kept(); again != kept {
		t.Fatalf("the second pass changed\n%s\n%s", kept, again)
	}
}

// A payment being recorded for the person's address when the erasure begins
// is waited for and cleared with the rest; one after it cannot name the
// account.
func TestAnonymizationWaitsForAPaymentUnderWay(t *testing.T) {
	e := newMembershipErasure(t)
	ctx := t.Context()
	if _, err := e.users.RequestDeletion(ctx, e.person, nil); err != nil {
		t.Fatal(err)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO club_memberships (id, season_id, person_name, person_email, amount_kurus, method, received_on)
		VALUES (gen_random_uuid(), $1, 'Silinecek Kişi', 'silinecek@example.test', 2000, 'cash', now())`, e.year); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		counts, err := e.users.AnonymizeAccountCounted(context.Background(), e.person, time.Now().UTC(), nil)
		if err == nil && counts[user.ClubMembershipsErasedCount] != 1 {
			t.Errorf("the proof %v", counts)
		}
		done <- err
	}()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		e.scan(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')`, &waiting)
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the erasure did not wait")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if kept := e.kept(); strings.Contains(kept, "ilinecek") {
		t.Fatalf("the payment under way kept the person: %s", kept)
	}
	if _, _, err := e.store.Record(ctx, membership.Entry{SeasonID: e.year, UserID: e.person, Method: membership.MethodCash, RecordedBy: e.other}); err == nil {
		t.Fatal("a payment was recorded on an erased account")
	}
}

// What a release that did not know the table left of the accounts it erased:
// counted first, cleared when asked, and nothing left to do after. A person
// who is not erased, or not yet, is left alone.
func TestClubMembershipsOfAccountsErasedBefore(t *testing.T) {
	e := newMembershipErasure(t)
	ctx := t.Context()
	own := e.record(membership.Entry{UserID: e.person, RecordedBy: e.person, RequestKey: "kendi"})
	repeated := e.record(membership.Entry{Name: "Silinecek Kişi", Email: "eski@example.test", RecordedBy: e.other})
	theirs := e.record(membership.Entry{UserID: e.other, ReceivedBy: e.person, RecordedBy: e.other})
	for _, sql := range []string{
		`UPDATE club_memberships SET duplicate_of = '` + own.String() + `' WHERE id = '` + repeated.String() + `'`,
		// As that release leaves it: the account erased, the table not read.
		`UPDATE users SET account_state = 'anonymized', email = '', school_email = '', first_name = '', last_name = '', anonymized_at = now() WHERE id = '` + e.person.String() + `'`,
	} {
		if _, err := e.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	before := e.kept()
	// The year they set, their own record (taken and recorded by them) and
	// the other's they took.
	want := user.LeftClubMemberships{Accounts: 1, Members: 2, Actors: 4}
	if left, err := e.users.EraseLeftClubMemberships(ctx, time.Now().UTC(), false); err != nil || left != want {
		t.Fatalf("counted %+v, %v, want %+v", left, err, want)
	}
	if after := e.kept(); after != before {
		t.Fatalf("a dry run wrote\n%s\n%s", before, after)
	}
	if left, err := e.users.EraseLeftClubMemberships(ctx, time.Now().UTC(), true); err != nil || left != want {
		t.Fatalf("cleared %+v, %v, want %+v", left, err, want)
	}
	kept := e.kept()
	for _, trace := range []string{e.person.String(), "Silinecek", "eski@example.test"} {
		if strings.Contains(kept, trace) {
			t.Errorf("%s is left in\n%s", trace, kept)
		}
	}
	var linked bool
	e.scan(`SELECT EXISTS (SELECT 1 FROM club_memberships WHERE id = '`+theirs.String()+`' AND user_id = '`+e.other.String()+`' AND received_by IS NULL AND recorded_by IS NOT NULL)`, &linked)
	if !linked {
		t.Fatalf("the other's record changed: %s", kept)
	}
	if left, err := e.users.EraseLeftClubMemberships(ctx, time.Now().UTC(), true); err != nil || left != (user.LeftClubMemberships{}) {
		t.Fatalf("a second run %+v, %v", left, err)
	}
}
