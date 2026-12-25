package membership_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// addressBook is the accounts' verified addresses. meanwhile runs once,
// inside the next question.
type addressBook struct {
	mu        sync.Mutex
	owners    map[string]uuid.UUID
	meanwhile func()
	// silent never answers.
	silent bool
}

func (b *addressBook) verify(address string, id uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.owners[address] = id
}

func (b *addressBook) asked() {
	b.mu.Lock()
	do := b.meanwhile
	b.meanwhile = nil
	b.mu.Unlock()
	if do != nil {
		do()
	}
}

func (b *addressBook) Owner(_ context.Context, address string) (uuid.UUID, bool, error) {
	b.asked()
	b.mu.Lock()
	defer b.mu.Unlock()
	id, ok := b.owners[address]
	return id, ok, nil
}

func (b *addressBook) Of(ctx context.Context, accounts ...uuid.UUID) (map[uuid.UUID][]string, error) {
	if b.silent {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	b.asked()
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[uuid.UUID][]string{}
	for address, id := range b.owners {
		if slices.Contains(accounts, id) {
			out[id] = append(out[id], address)
		}
	}
	return out, nil
}

// auditBook is an audit record. opened runs once, after the next row opens.
type auditBook struct {
	*teamaudit.Memory
	mu     sync.Mutex
	opened func()
}

func (a *auditBook) Begin(ctx context.Context, r teamaudit.Record) (uuid.UUID, error) {
	id, err := a.Memory.Begin(ctx, r)
	a.mu.Lock()
	do := a.opened
	a.opened = nil
	a.mu.Unlock()
	if do != nil {
		do()
	}
	return id, err
}

func (c *club) service(addresses *addressBook, audit teamaudit.Writer) *membership.Service {
	policy := authz.DefaultPolicy()
	policy.ClubMembership = true
	return &membership.Service{Store: c.store, Authz: authz.NewAuthorizer(policy), Addresses: addresses, Audit: audit,
		PrivilegedRoots: policy.PrivilegedRoots, LeaderSubgroups: policy.LeaderSubgroups, Logf: c.t.Logf}
}

func board(id uuid.UUID) authz.Principal {
	return authz.Principal{ID: id.String(), Groups: []string{"/YK"}}
}

// A request sent twice, its second one asked while the first is written, is
// one record and two answers with it. "Already a member" would have the desk
// give the money back.
func TestARequestSentTwiceAtOnce(t *testing.T) {
	t.Parallel()
	c := newClub(t)
	ctx := t.Context()
	yk, other := c.person("yk"), c.person("other")
	year := c.year("2026", "2026-10-01", "2027-09-30", yk)
	book := &addressBook{owners: map[string]uuid.UUID{}}
	svc := c.service(book, teamaudit.NewMemory())
	account := func(name, key string) membership.Entry {
		return membership.Entry{SeasonID: year, UserID: c.person(name), Method: membership.MethodCash, RequestKey: key}
	}
	address := func(name, key string) membership.Entry {
		return membership.Entry{SeasonID: year, Name: name + " Kaya", Email: name + "@posta.test", Method: membership.MethodCash, RequestKey: key}
	}
	// second sends in while first, by first's sender, is written in between
	// its two looks.
	second := func(in membership.Entry, by uuid.UUID, first membership.Entry, then func()) (membership.Membership, membership.Membership, bool, error) {
		t.Helper()
		var written membership.Membership
		book.meanwhile = func() {
			m, replayed, err := svc.Record(ctx, board(by), first)
			if err != nil || replayed {
				t.Fatalf("the first request: replayed %v, %v", replayed, err)
			}
			written = m
			then()
		}
		m, replayed, err := svc.Record(ctx, board(yk), in)
		return written, m, replayed, err
	}

	in := account("ayse", "stant-1")
	if first, m, replayed, err := second(in, yk, in, func() {}); err != nil || !replayed || m.ID != first.ID {
		t.Errorf("an account: %+v, replayed %v, %v; want %s again", m, replayed, err, first.ID)
	}
	in = address("mert", "stant-2")
	owner := c.person("mert")
	if first, m, replayed, err := second(in, yk, in, func() { book.verify("mert@posta.test", owner) }); err != nil || !replayed || m.ID != first.ID {
		t.Errorf("an address verified meanwhile: %+v, replayed %v, %v; want %s again", m, replayed, err, first.ID)
	}

	// Another request for the person is a second record all the same.
	var exists *membership.ExistsError
	in = account("elif", "stant-3")
	again := in
	again.RequestKey = "stant-4"
	if first, _, _, err := second(again, yk, in, func() {}); !errors.As(err, &exists) || exists.Existing.ID != first.ID {
		t.Errorf("another key: %v", err)
	}
	in = account("can", "stant-5")
	if first, _, _, err := second(in, other, in, func() {}); !errors.As(err, &exists) || exists.Existing.ID != first.ID {
		t.Errorf("another recorder's key: %v", err)
	}
	in = account("deniz", "stant-6")
	reused := in
	reused.Method = membership.MethodTransfer
	if _, _, _, err := second(reused, yk, in, func() {}); !errors.Is(err, membership.ErrKeyReused) {
		t.Errorf("the key for another payment: %v", err)
	}

	for _, in := range []membership.Entry{account("ece", "stant-7"), address("efe", "stant-8")} {
		const requests = 8
		type answer struct {
			id       uuid.UUID
			replayed bool
			err      error
		}
		answers := make(chan answer, requests)
		start := make(chan struct{})
		for range requests {
			go func() {
				<-start
				m, replayed, err := svc.Record(ctx, board(yk), in)
				answers <- answer{m.ID, replayed, err}
			}()
		}
		close(start)
		ids, written := map[uuid.UUID]bool{}, 0
		for range requests {
			a := <-answers
			if a.err != nil {
				t.Errorf("%s: %v", in.RequestKey, a.err)
				continue
			}
			ids[a.id] = true
			if !a.replayed {
				written++
			}
		}
		if len(ids) != 1 || written != 1 {
			t.Errorf("%s: %d records, %d of them new", in.RequestKey, len(ids), written)
		}
	}
}

// Of two changes of a year at once the second waits for the first, and its
// audit row begins with what the first one wrote.
func TestAChangeOfAYearIsAuditedFromWhatItReplaces(t *testing.T) {
	t.Parallel()
	c := newClub(t)
	yk, other := c.person("yk"), c.person("other")
	year := c.year("2026", "2026-10-01", "2027-09-30", yk)
	audit := &auditBook{Memory: teamaudit.NewMemory()}
	svc := c.service(&addressBook{}, audit)
	ctx := teamaudit.WithActor(t.Context(), teamaudit.Actor{ID: yk, Basis: teamaudit.BasisPrivileged, Client: "admin"})
	set := func(by uuid.UUID, fee int, note string) error {
		_, _, err := svc.SetYear(ctx, board(by), year, membership.YearSettings{StartsOn: "2026-10-01", EndsOn: "2027-09-30", FeeKurus: fee, PaymentNote: note})
		return err
	}
	done := make(chan error, 1)
	audit.opened = func() {
		go func() { done <- set(other, 4000, "Elden") }()
		c.blocked()
	}
	if err := set(yk, 3000, "Elden"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	rows := audit.Rows()
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	first, second := rows[0], rows[1]
	if first.Before.MembershipYear.FeeKurus != 2000 || first.After.MembershipYear.FeeKurus != 3000 || !first.After.MembershipYear.NoteChanged {
		t.Errorf("the first: %+v, %+v", first.Before.MembershipYear, first.After.MembershipYear)
	}
	if second.Before.MembershipYear.FeeKurus != 3000 || second.After.MembershipYear.FeeKurus != 4000 || second.After.MembershipYear.NoteChanged {
		t.Errorf("the second: %+v, %+v", second.Before.MembershipYear, second.After.MembershipYear)
	}

	// A Season that is not there leaves no row, and without a row there is
	// no change.
	if _, _, err := svc.SetYear(ctx, board(yk), uuid.New(), membership.YearSettings{StartsOn: "2030-10-01", EndsOn: "2031-09-30", FeeKurus: 1}); !errors.Is(err, membership.ErrNotFound) {
		t.Errorf("no Season: %v", err)
	}
	audit.SetUnavailable(true)
	if err := set(yk, 5000, ""); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Errorf("no audit record: %v", err)
	}
	if got, err := c.store.Year(t.Context(), year); err != nil || got.FeeKurus != 4000 || got.PaymentNote != "Elden" || len(audit.Rows()) != 2 {
		t.Errorf("after both: %+v, %v, %d rows", got, err, len(audit.Rows()))
	}
}

// A search does not wait for addresses that do not come: it answers without
// the records that wait with one.
func TestAPeopleSearchAnswersWithoutTheAddresses(t *testing.T) {
	t.Parallel()
	c := newClub(t)
	yk := c.person("yk")
	year := c.year("2026", "2026-10-01", "2027-09-30", yk)
	member, waiting := c.person("ayse"), c.person("aylin")
	c.record(membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk})
	c.record(membership.Entry{SeasonID: year, Name: "Aylin", Email: "aylin@posta.test", RecordedBy: yk})
	book := &addressBook{owners: map[string]uuid.UUID{"aylin@posta.test": waiting}}
	svc := c.service(book, teamaudit.NewMemory())
	search := func() map[uuid.UUID]bool {
		t.Helper()
		people, err := svc.People(t.Context(), board(yk), "yılmaz")
		if err != nil || len(people) != 3 {
			t.Fatalf("%+v, %v", people, err)
		}
		out := map[uuid.UUID]bool{}
		for _, person := range people {
			out[person.ID] = person.YearMember
		}
		return out
	}
	if got := search(); !got[member] || !got[waiting] || got[yk] {
		t.Errorf("with the addresses: %v", got)
	}
	book.silent = true
	began := time.Now()
	if got := search(); !got[member] || got[waiting] || got[yk] {
		t.Errorf("without them: %v", got)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("it waited %s", took)
	}
	book.silent = false
	var exists *membership.ExistsError
	if _, _, err := svc.Record(t.Context(), board(yk), membership.Entry{SeasonID: year, UserID: waiting, Method: membership.MethodCash}); !errors.As(err, &exists) {
		t.Errorf("recording the one it did not know of: %v", err)
	}
}
