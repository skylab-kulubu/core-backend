package guestlink_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/guestlink"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// payments is newWorld with two membership years, cem recording.
type payments struct {
	*world
	t          *testing.T
	records    *membership.PostgresStore
	users      *user.PostgresStore
	year, last uuid.UUID
}

func newPayments(t *testing.T) payments {
	t.Helper()
	p := payments{world: newWorld(t), t: t}
	p.records, p.users = membership.NewPostgresStore(p.pool, nil), user.NewPostgresStore(p.pool)
	now := time.Now()
	set := func(name string, first, end time.Time) uuid.UUID {
		t.Helper()
		s, err := season.NewPostgresStore(p.pool).Create(t.Context(), season.Season{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		exec(t, p.pool, `UPDATE seasons SET membership_starts_on = $2::date, membership_ends_on = $3::date, membership_fee_kurus = 2000 WHERE id = $1`,
			s.ID, string(membership.DayOf(first)), string(membership.DayOf(end)))
		return s.ID
	}
	p.last = set("Geçen yıl", now.AddDate(0, 0, -300), now.AddDate(0, 0, -30))
	p.year = set("Bu yıl", now.AddDate(0, 0, -29), now.AddDate(0, 0, 200))
	return p
}

func (p payments) entry(address string) membership.Entry {
	return membership.Entry{SeasonID: p.year, Name: "Kayıt Adı", Email: address, Method: membership.MethodCash, RecordedBy: p.cem}
}

func (p payments) record(e membership.Entry) uuid.UUID {
	p.t.Helper()
	m, _, err := p.records.Record(p.t.Context(), e)
	if err != nil {
		p.t.Fatalf("%+v: %v", e, err)
	}
	return m.ID
}

func (p payments) on(owner uuid.UUID) uuid.UUID {
	p.t.Helper()
	return p.record(membership.Entry{SeasonID: p.year, UserID: owner, Method: membership.MethodCash, RecordedBy: p.cem})
}

func (p payments) pass(addrs map[string]commpref.VerifiedAddress) guestlink.MembershipReport {
	p.t.Helper()
	report, err := guestlink.LinkMemberships(p.t.Context(), p.records, p.store, addrs)
	if err != nil {
		p.t.Fatal(err)
	}
	return report
}

type kept struct {
	Owner         *uuid.UUID
	Name, Address string
	Source        string
	DuplicateOf   *uuid.UUID
	Standing      bool
}

func (p payments) kept(id uuid.UUID) kept {
	p.t.Helper()
	var k kept
	if err := p.pool.QueryRow(context.Background(), `SELECT user_id, COALESCE(person_name, ''), COALESCE(person_email, ''), COALESCE(link_source, ''),
		duplicate_of, cancelled_at IS NULL AND erased_at IS NULL FROM club_memberships WHERE id = $1`, id).
		Scan(&k.Owner, &k.Name, &k.Address, &k.Source, &k.DuplicateOf, &k.Standing); err != nil {
		p.t.Fatal(err)
	}
	return k
}

// linked: the record is owner's, and holds no name or address any more.
func (p payments) linked(what string, id, owner uuid.UUID) {
	p.t.Helper()
	if k := p.kept(id); k.Owner == nil || *k.Owner != owner || k.Name != "" || k.Address != "" || k.Source != "sync" || k.DuplicateOf != nil {
		p.t.Errorf("%s: %+v, want it linked to %s", what, k, owner)
	}
}

// waits: the record is as it was entered, marked to repeat of (uuid.Nil: not
// marked).
func (p payments) waits(what string, id uuid.UUID, of uuid.UUID) {
	p.t.Helper()
	k := p.kept(id)
	if k.Owner != nil || k.Name != "Kayıt Adı" || k.Address == "" || k.Source != "" || (k.DuplicateOf == nil) != (of == uuid.Nil) || (k.DuplicateOf != nil && *k.DuplicateOf != of) {
		p.t.Errorf("%s: %+v, want it to wait, repeating %s", what, k, of)
	}
}

func (p payments) duplicates() []uuid.UUID {
	p.t.Helper()
	page, err := p.records.List(p.t.Context(), membership.ListQuery{SeasonID: p.year, State: membership.StateDuplicate, Limit: 50})
	if err != nil {
		p.t.Fatal(err)
	}
	var out []uuid.UUID
	for _, m := range page.Items {
		out = append(out, m.ID)
	}
	return out
}

func sole(id uuid.UUID) commpref.VerifiedAddress {
	return commpref.VerifiedAddress{Holders: []uuid.UUID{id}, Kind: commpref.AddressPrimary, Enabled: true}
}

func with(addrs map[string]commpref.VerifiedAddress, address string, v commpref.VerifiedAddress) map[string]commpref.VerifiedAddress {
	out := maps.Clone(addrs)
	out[address] = v
	return out
}

// Only the one enabled, active account that holds the address verified gets
// the record, in whatever year; every other record waits as it was entered.
func TestAMembershipGoesOnlyToTheAccountOfItsVerifiedAddress(t *testing.T) {
	p := newPayments(t)
	p.addrs["kapali@example.test"] = commpref.VerifiedAddress{Holders: []uuid.UUID{p.bob}, Kind: commpref.AddressPersonal}
	stranger := uuid.New()
	p.addrs["yeni@example.test"] = sole(stranger)
	school := p.record(p.entry(" Ada@STD.yildiz.edu.tr"))
	past := p.entry("ada@example.test")
	past.SeasonID, past.ReceivedOn = p.last, membership.DayOf(time.Now().AddDate(0, 0, -40))
	late := p.record(past)
	waiting := map[string]uuid.UUID{}
	for what, address := range map[string]string{
		"not verified":           "unverified@example.test",
		"verified by two":        "ortak@example.test",
		"the account disabled":   "kapali@example.test",
		"the account going":      "dan@example.test",
		"the account not in yet": "yeni@example.test",
	} {
		waiting[what] = p.record(p.entry(address))
	}
	mistake := p.record(p.entry("bob@example.test"))
	if _, err := p.records.Cancel(t.Context(), mistake, p.cem); err != nil {
		t.Fatal(err)
	}

	report := p.pass(p.addrs)
	if report.Total() != 2 || report.Linked[guestlink.KindSchool] != 1 || report.Linked[guestlink.KindPrimary] != 1 ||
		report.Unmatched != 1 || report.Ambiguous != 1 || report.Disabled != 1 || report.Inactive != 2 || report.Duplicate+report.Marked+report.Cleared+report.Changed != 0 {
		t.Fatalf("the pass %+v", report)
	}
	p.linked("a school address", school, p.ada)
	p.linked("a year that is over", late, p.ada)
	for what, id := range waiting {
		p.waits(what, id, uuid.Nil)
	}
	p.waits("a cancelled one", mistake, uuid.Nil)
	if members, err := p.records.YearMembers(t.Context(), p.year, []uuid.UUID{p.ada, p.bob, p.dan}); err != nil || !maps.Equal(members, map[uuid.UUID]bool{p.ada: true}) {
		t.Fatalf("the members %v, %v", members, err)
	}
	if again := p.pass(p.addrs); again.Total() != 0 {
		t.Fatalf("a second pass %+v", again)
	}
	// Verified since, and by one of the two only.
	p.addrs["unverified@example.test"], p.addrs["ortak@example.test"] = sole(p.bob), sole(p.cem)
	p.pass(p.addrs)
	p.linked("verified later", waiting["not verified"], p.bob)
	p.linked("one of the two let go", waiting["verified by two"], p.cem)
}

// The second record of one person in a year is a duplicate until one of the
// two is cancelled; the mark follows whose the address is.
func TestASecondRecordOfOnePersonIsADuplicate(t *testing.T) {
	p := newPayments(t)
	ctx := t.Context()
	first, second := p.record(p.entry("ada@example.test")), p.record(p.entry("ada@std.yildiz.edu.tr"))
	own := p.on(p.bob)
	repeated := p.record(p.entry("bob@kisisel.org"))

	if report := p.pass(p.addrs); report.Total() != 1 || report.Duplicate != 2 || report.Marked != 2 {
		t.Fatalf("the pass %+v", report)
	}
	p.linked("the first of two addresses", first, p.ada)
	p.waits("the second of two addresses", second, first)
	p.waits("an address of a member", repeated, own)
	if got := p.duplicates(); len(got) != 2 {
		t.Fatalf("the duplicates %v", got)
	}
	if report := p.pass(p.addrs); report.Total() != 0 || report.Duplicate != 2 || report.Marked != 0 {
		t.Fatalf("a second pass %+v", report)
	}

	// The record on the account was the mistake: the other takes its place.
	if _, err := p.records.Cancel(ctx, own, p.cem); err != nil {
		t.Fatal(err)
	}
	p.pass(p.addrs)
	p.linked("the one left", repeated, p.bob)

	// The address is nobody's, or somebody else's, now.
	delete(p.addrs, "ada@std.yildiz.edu.tr")
	if report := p.pass(p.addrs); report.Cleared != 1 {
		t.Fatalf("an address let go %+v", report)
	}
	p.waits("an address let go", second, uuid.Nil)
	p.pass(with(p.addrs, "ada@std.yildiz.edu.tr", sole(p.ada)))
	p.waits("the address back", second, first)
	p.pass(with(p.addrs, "ada@std.yildiz.edu.tr", sole(p.cem)))
	p.linked("another's now", second, p.cem)
}

// While the account a record repeats is being erased the mark stays, and the
// erasure takes that record too; one cleared before is not the person's.
func TestAMarkStaysForTheErasureOfItsAccount(t *testing.T) {
	p := newPayments(t)
	ctx := t.Context()
	p.on(p.ada)
	theirs, let := p.record(p.entry("ada@std.yildiz.edu.tr")), p.record(p.entry("birakilan@example.test"))
	p.pass(with(p.addrs, "birakilan@example.test", sole(p.ada)))
	p.pass(p.addrs)
	p.waits("let go before", let, uuid.Nil)
	if _, err := p.users.RequestDeletion(ctx, p.ada, nil); err != nil {
		t.Fatal(err)
	}
	if report := p.pass(map[string]commpref.VerifiedAddress{}); report.Cleared != 0 {
		t.Fatalf("cleared during the erasure %+v", report)
	}
	if err := p.users.AnonymizeAccount(ctx, p.ada, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	if k := p.kept(theirs); k.Standing || k.Address != "" || k.Name != "" {
		t.Fatalf("left after the erasure %+v", k)
	}
	p.waits("another person's", let, uuid.Nil)
}

// atOnce holds the accounts' locks until both wait for one, then lets them
// go.
func (p payments) atOnce(accounts []uuid.UUID, a, b func()) {
	p.t.Helper()
	ctx := context.Background()
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := subjectlock.LockMany(ctx, tx, accounts...); err != nil {
		p.t.Fatal(err)
	}
	var both sync.WaitGroup
	for _, do := range []func(){a, b} {
		both.Go(do)
	}
	deadline := time.Now().Add(30 * time.Second)
	for waiting := 0; waiting < 2; time.Sleep(10 * time.Millisecond) {
		if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			p.t.Fatal(err)
		}
		if time.Now().After(deadline) {
			p.t.Fatal("the two do not wait")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		p.t.Fatal(err)
	}
	both.Wait()
}

// The address is proven while the person is recorded on their account: one
// record is on the account, whichever came first.
func TestALinkAndARecordOfOneAccountAtOnce(t *testing.T) {
	p := newPayments(t)
	waiting := p.record(p.entry("ada@example.test"))
	var recordErr error
	var made membership.Membership
	var report guestlink.MembershipReport
	var passErr error
	p.atOnce([]uuid.UUID{p.ada}, func() {
		made, _, recordErr = p.records.Record(context.Background(), membership.Entry{SeasonID: p.year, UserID: p.ada, Method: membership.MethodCash, RecordedBy: p.cem})
	}, func() {
		report, passErr = guestlink.LinkMemberships(context.Background(), p.records, p.store, p.addrs)
	})
	if passErr != nil {
		t.Fatal(passErr)
	}
	var exists *membership.ExistsError
	switch {
	case recordErr == nil && report.Marked == 1:
		p.waits("recorded first", waiting, made.ID)
	case errors.As(recordErr, &exists) && report.Total() == 1:
		p.linked("linked first", waiting, p.ada)
		if exists.Existing.ID != waiting {
			t.Errorf("refused for %s, want %s", exists.Existing.ID, waiting)
		}
	default:
		t.Fatalf("recorded %v, linked %+v", recordErr, report)
	}
	if members, err := p.records.YearMembers(t.Context(), p.year, []uuid.UUID{p.ada}); err != nil || !members[p.ada] {
		t.Fatalf("no member: %v, %v", members, err)
	}

	// An address whose record was linked just before it was recorded again:
	// the next pass finds the two are one person's.
	first := p.record(p.entry("bob@example.test"))
	p.pass(p.addrs)
	p.linked("the first of one address", first, p.bob)
	again := p.record(p.entry("bob@example.test"))
	p.pass(p.addrs)
	p.waits("the address recorded again", again, first)
}

// Two accounts prove one address at the same time. A pass that sees both
// links neither; of two passes that each saw one, one account gets it, once.
func TestTwoAccountsProveOneAddressAtOnce(t *testing.T) {
	p := newPayments(t)
	id := p.record(p.entry("ikisi@example.test"))
	both := commpref.VerifiedAddress{Holders: []uuid.UUID{p.ada, p.bob}, Kind: commpref.AddressPersonal, Enabled: true}
	if report := p.pass(with(p.addrs, "ikisi@example.test", both)); report.Ambiguous != 1 || report.Total() != 0 {
		t.Fatalf("both %+v", report)
	}
	p.waits("both", id, uuid.Nil)

	var reports [2]guestlink.MembershipReport
	var errs [2]error
	see := func(i int, holder uuid.UUID) func() {
		return func() {
			reports[i], errs[i] = guestlink.LinkMemberships(context.Background(), p.records, p.store, with(p.addrs, "ikisi@example.test", sole(holder)))
		}
	}
	p.atOnce([]uuid.UUID{p.ada, p.bob}, see(0, p.ada), see(1, p.bob))
	if errs[0] != nil || errs[1] != nil || reports[0].Total()+reports[1].Total() != 1 || reports[0].Changed+reports[1].Changed != 1 {
		t.Fatalf("two passes %+v %v", reports, errs)
	}
	owner := p.ada
	if reports[1].Total() == 1 {
		owner = p.bob
	}
	p.linked("two passes", id, owner)
	// A link is made once: who holds the address later changes nothing.
	p.pass(with(p.addrs, "ikisi@example.test", both))
	p.linked("both later", id, owner)
}

// An account whose erasure is asked for as the pass links to it: linked or
// not, nothing of the person is left once it is done.
func TestALinkAndAnErasureAtOnce(t *testing.T) {
	p := newPayments(t)
	ctx := t.Context()
	id := p.record(p.entry("ada@example.test"))
	var report guestlink.MembershipReport
	var passErr, requestErr error
	p.atOnce([]uuid.UUID{p.ada}, func() {
		_, requestErr = p.users.RequestDeletion(context.Background(), p.ada, nil)
	}, func() {
		report, passErr = guestlink.LinkMemberships(context.Background(), p.records, p.store, p.addrs)
	})
	if passErr != nil || requestErr != nil || report.Total()+report.Inactive != 1 {
		t.Fatalf("%+v, %v, %v", report, passErr, requestErr)
	}
	// Asked for already: no link, whatever the pass read before.
	if outcome, err := p.records.Link(ctx, id, p.ada, "ada@example.test"); err != nil || outcome != membership.NotLinkedInactive {
		t.Fatalf("a link after the request: %v, %v", outcome, err)
	}
	if err := p.users.AnonymizeAccount(ctx, p.ada, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	if k := p.kept(id); k.Standing || k.Owner != nil || k.Name != "" || k.Address != "" {
		t.Fatalf("left after the erasure %+v", k)
	}
	if outcome, err := p.records.Link(ctx, id, p.bob, "ada@example.test"); err != nil || outcome != membership.NotLinkedChanged {
		t.Fatalf("a link after the erasure: %v, %v", outcome, err)
	}
}

// stuck fails for some of the records, every time.
type stuck struct {
	guestlink.Memberships
	link, clear uuid.UUID
}

func (s stuck) Link(ctx context.Context, id, owner uuid.UUID, address string) (membership.LinkOutcome, error) {
	if id == s.link {
		return membership.NotLinkedChanged, errors.New("this one cannot be written")
	}
	return s.Memberships.Link(ctx, id, owner, address)
}

func (s stuck) ClearDuplicate(ctx context.Context, w membership.Waiting) (bool, error) {
	if w.ID == s.clear {
		return false, errors.New("nor this one")
	}
	return s.Memberships.ClearDuplicate(ctx, w)
}

// A record that fails at every pass holds up none of those after it, and a
// pass warns once, however many failed.
func TestARecordThatFailsHoldsUpNoOther(t *testing.T) {
	p := newPayments(t)
	ctx := t.Context()
	own := p.on(p.cem)
	marked := p.record(p.entry("eski@example.test"))
	p.pass(with(p.addrs, "eski@example.test", sole(p.cem)))
	first, second := p.record(p.entry("ada@example.test")), p.record(p.entry("bob@example.test"))

	var lines []string
	linker := guestlink.NewLinker(p.store, fakeDirectory{addrs: p.addrs}, func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
	linker.SetMemberships(stuck{p.records, first, marked})
	linker.LinkGuests(ctx)
	p.linked("after the two that fail", second, p.bob)
	p.waits("the one that fails", first, uuid.Nil)
	p.waits("the mark that fails", marked, own)
	if len(lines) != 2 || lines[0] != `{"event":"club_membership_link_failed","level":"warn","failed":2,"error":"nor this one"}` ||
		!strings.Contains(lines[1], `"linked":1,`) || !strings.Contains(lines[1], `"failed":2}`) {
		t.Fatalf("log lines %q", lines)
	}
	lines = nil
	linker.LinkGuests(ctx)
	if len(lines) != 1 {
		t.Fatalf("the next pass %q", lines)
	}
	p.pass(p.addrs)
	p.linked("once it can be written", first, p.ada)
	p.waits("the mark taken back", marked, uuid.Nil)
}

// The memberships have their own switch: the guest Tickets' one neither
// starts nor stops them, and taking the Tickets' links back leaves theirs.
func TestTheGuestTicketsSwitchLeavesTheMemberships(t *testing.T) {
	p := newPayments(t)
	ctx := t.Context()
	var lines []string
	logf := func(format string, args ...any) {
		line := format
		if len(args) == 1 {
			if s, ok := args[0].(string); ok {
				line += " " + s
			}
		}
		lines = append(lines, line)
	}
	id := p.record(p.entry("ada@example.test"))
	plain := guestlink.NewLinker(p.store, fakeDirectory{addrs: p.addrs}, logf)
	if err := p.store.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	plain.LinkGuests(ctx)
	p.waits("the memberships off", id, uuid.Nil)
	p.wantOwner(t, "tickets", "the memberships off", p.adaE1, &p.ada, "sync")
	if _, err := p.store.Unlink(ctx); err != nil {
		t.Fatal(err)
	}

	lines = nil
	down := guestlink.NewLinker(p.store, fakeDirectory{fail: true}, logf)
	down.SetMemberships(p.records)
	down.LinkGuests(ctx)
	p.waits("no directory", id, uuid.Nil)
	linker := guestlink.NewLinker(p.store, fakeDirectory{addrs: p.addrs}, logf)
	linker.SetMemberships(p.records)
	linker.LinkGuests(ctx)
	linker.LinkGuests(ctx)
	p.linked("the Tickets' switch off", id, p.ada)
	p.wantOwner(t, "tickets", "the Tickets' switch off", p.adaE1, nil, "")
	if len(lines) != 2 || !strings.Contains(lines[1], `"event":"club_membership_link","source":"sync","linked":1,"primary":1`) || strings.Contains(strings.Join(lines, ""), "example.test") {
		t.Fatalf("log lines %q", lines)
	}

	if err := p.store.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := guestlink.Run(ctx, p.store, p.addrs, ticket.LinkBulk, true); err != nil {
		t.Fatal(err)
	}
	if err := p.store.SetEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	p.linked("after -off", id, p.ada)
	if undone, err := p.store.Unlink(ctx); err != nil || undone.Tickets == 0 {
		t.Fatalf("undone %+v, %v", undone, err)
	}
	p.linked("after -undo", id, p.ada)
}
