package identity_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// clubRealm is the members' tree with a team, both YK roots (/YK at the top
// with a subgroup, /UYELER/YK), DK, a Group named YK outside every root and
// a Group outside /UYELER. Keys are paths.
func clubRealm(t *testing.T) (*identity.Memory, map[string]string) {
	t.Helper()
	m := identity.NewMemory()
	ids := map[string]string{}
	for _, path := range []string{
		"/UYELER", "/UYELER/ARGE", "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/YK",
		"/UYELER/YK", "/UYELER/YK/LIDERLER", "/UYELER/DK",
		"/YK", "/YK/BASKAN", "/YKX", "/UYELERX", "/MISAFIR",
	} {
		id := uuid.NewString()
		ids[path] = id
		m.PutGroup(identity.Group{ID: id, Name: lastSegment(path), Path: path})
	}
	return m, ids
}

type clubPerson struct {
	first, last string
	groups      []string
	disabled    bool
	service     bool
}

func putClubPerson(t *testing.T, m *identity.Memory, ids map[string]string, p clubPerson) uuid.UUID {
	t.Helper()
	id := uuid.New()
	m.PutUser(identity.Person{ID: id, Email: id.String() + "@example.test", FirstName: p.first, LastName: p.last, ServiceAccount: p.service})
	for _, path := range p.groups {
		if err := m.AddMember(context.Background(), ids[path], id); err != nil {
			t.Fatal(err)
		}
	}
	if p.disabled {
		if err := m.DisableUser(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func renderStatus(s identity.ClubMemberStatus) string {
	switch {
	case !s.Found:
		return "unknown"
	case s.Erasing:
		return fmt.Sprintf("erasing member=%t yk=%t enabled=%t name=%q", s.Member, s.YK, s.Enabled, s.FirstName+s.LastName)
	}
	return fmt.Sprintf("member=%t yk=%t enabled=%t name=%q", s.Member, s.YK, s.Enabled, strings.TrimSpace(s.FirstName+" "+s.LastName))
}

// Each subject is answered in the order asked: a Member is in the /UYELER
// tree, YK is either YK root or a Group under one (a Group merely named YK
// is not), the account's enabled flag as Keycloak has it, and the names
// only for a Member or YK. A person core is erasing (a deletion request
// open) is found and erasing, with every flag false and no names, whatever
// Keycloak holds; a person core has erased (anonymized), the deleted-user
// placeholder, a service account and a subject Keycloak does not know are
// not found.
func TestClubMembersResolve(t *testing.T) {
	t.Parallel()
	m, ids := clubRealm(t)
	users := user.NewMemoryStore()
	people := map[string]uuid.UUID{
		"member":     putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Yılmaz", groups: []string{"/UYELER/ARGE/WEBLAB"}}),
		"root":       putClubPerson(t, m, ids, clubPerson{first: "Kök", last: "Üye", groups: []string{"/UYELER"}}),
		"ykMember":   putClubPerson(t, m, ids, clubPerson{first: "Kağan", last: "Kıvanç", groups: []string{"/UYELER/YK/LIDERLER"}}),
		"ykTop":      putClubPerson(t, m, ids, clubPerson{first: "Üst", last: "Kurul", groups: []string{"/YK/BASKAN"}}),
		"fakeYK":     putClubPerson(t, m, ids, clubPerson{first: "Takım", last: "Yk", groups: []string{"/UYELER/ARGE/WEBLAB/YK", "/YKX"}}),
		"dk":         putClubPerson(t, m, ids, clubPerson{first: "Denetim", last: "Kurulu", groups: []string{"/UYELER/DK"}}),
		"disabled":   putClubPerson(t, m, ids, clubPerson{first: "Kapalı", last: "Hesap", groups: []string{"/UYELER/YK"}, disabled: true}),
		"outsider":   putClubPerson(t, m, ids, clubPerson{first: "Dış", last: "Kişi", groups: []string{"/MISAFIR"}}),
		"lookalike":  putClubPerson(t, m, ids, clubPerson{first: "Benzer", last: "Ad", groups: []string{"/UYELERX"}}),
		"purged":     putClubPerson(t, m, ids, clubPerson{first: "Kazınmış", last: "Kişi", groups: []string{"/UYELER/YK"}}),
		"nobody":     putClubPerson(t, m, ids, clubPerson{first: "Grupsuz", last: "Kişi"}),
		"erasing":    putClubPerson(t, m, ids, clubPerson{first: "Silinen", last: "Kişi", groups: []string{"/UYELER/YK"}}),
		"anonymized": putClubPerson(t, m, ids, clubPerson{first: "Silinmiş", last: "Kişi", groups: []string{"/UYELER/YK"}}),
		"service":    putClubPerson(t, m, ids, clubPerson{groups: []string{"/UYELER"}, service: true}),
		"unknown":    uuid.New(),
		"deletedSub": user.DeletedSubject,
	}
	for _, name := range []string{"erasing", "anonymized"} {
		if _, _, err := users.Upsert(context.Background(), user.User{ID: people[name], Email: name + "@example.test"}); err != nil {
			t.Fatal(err)
		}
		if _, err := users.RequestDeletion(context.Background(), people[name], nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := users.AnonymizeAccount(context.Background(), people["anonymized"], time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	c := identity.NewClubMembers(m, purgedAccounts{users, people["purged"]}, authz.DefaultPrivilegedRoots())
	want := map[string]string{
		"member":     `member=true yk=false enabled=true name="Ayşe Yılmaz"`,
		"root":       `member=true yk=false enabled=true name="Kök Üye"`,
		"ykMember":   `member=true yk=true enabled=true name="Kağan Kıvanç"`,
		"ykTop":      `member=false yk=true enabled=true name="Üst Kurul"`,
		"fakeYK":     `member=true yk=false enabled=true name="Takım Yk"`,
		"dk":         `member=true yk=false enabled=true name="Denetim Kurulu"`,
		"disabled":   `member=true yk=true enabled=false name="Kapalı Hesap"`,
		"outsider":   `member=false yk=false enabled=true name=""`,
		"lookalike":  `member=false yk=false enabled=true name=""`,
		"purged":     "unknown",
		"nobody":     `member=false yk=false enabled=true name=""`,
		"erasing":    `erasing member=false yk=false enabled=false name=""`,
		"anonymized": "unknown",
		"service":    "unknown",
		"unknown":    "unknown",
		"deletedSub": "unknown",
	}
	names := make([]string, 0, len(people))
	subs := make([]uuid.UUID, 0, len(people))
	for name, id := range people {
		names = append(names, name)
		subs = append(subs, id)
	}
	got, err := c.Resolve(context.Background(), subs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(subs) {
		t.Fatalf("%d answers for %d subjects", len(got), len(subs))
	}
	for i, name := range names {
		if got[i].Sub != subs[i] {
			t.Fatalf("%s: answer %d is for %s", name, i, got[i].Sub)
		}
		if rendered := renderStatus(got[i]); rendered != want[name] {
			t.Errorf("%s: %s, want %s", name, rendered, want[name])
		}
	}
	if !c.Enabled() {
		t.Fatal("a configured ClubMembers is off")
	}
}

// The question is checked before anything is read: 1 to MaxClubMemberSubs
// subjects, each once, none the nil id.
func TestClubMembersResolveRefusesABadQuestion(t *testing.T) {
	t.Parallel()
	m, _ := clubRealm(t)
	c := identity.NewClubMembers(m, user.NewMemoryStore(), authz.DefaultPrivilegedRoots())
	one := uuid.New()
	tooMany := make([]uuid.UUID, identity.MaxClubMemberSubs+1)
	for i := range tooMany {
		tooMany[i] = uuid.New()
	}
	for name, subs := range map[string][]uuid.UUID{
		"none":     {},
		"twice":    {one, one},
		"nil":      {uuid.Nil},
		"too many": tooMany,
	} {
		if _, err := c.Resolve(context.Background(), subs); !errors.Is(err, identity.ErrClubMembersInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := c.Resolve(context.Background(), tooMany[:identity.MaxClubMemberSubs]); err != nil {
		t.Fatalf("the most subjects: %v", err)
	}
	if len(m.Ops) == 0 {
		t.Fatal("nothing was read for a good question")
	}
}

// purgedAccounts is a store where purged was hard-purged: no row, only the
// deletion marker (Blocked, not Stored), as the Postgres store reads it.
type purgedAccounts struct {
	*user.MemoryStore
	purged uuid.UUID
}

func (p purgedAccounts) Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error) {
	out, err := p.MemoryStore.Accounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if id == p.purged {
			out[id] = user.Account{Blocked: true}
		}
	}
	return out, nil
}

// leakyPerson is a directory whose person read fails with an error that
// quotes the admin URL, subject and all, as gocloak's does.
type leakyPerson struct{ *identity.Memory }

func (leakyPerson) GetUser(_ context.Context, id uuid.UUID) (identity.Person, error) {
	return identity.Person{}, fmt.Errorf("502 Bad Gateway: GET https://kc.example.test/admin/realms/e-skylab/users/%s", id)
}

// groupsDown is a directory whose reads of a person's Groups fail.
type groupsDown struct{ *identity.Memory }

func (groupsDown) GroupsForUser(context.Context, uuid.UUID) ([]identity.Group, error) {
	return nil, errors.New("identity: keycloak user groups failed with status 502")
}

// accountsDown is a store whose account read fails.
type accountsDown struct{ *user.MemoryStore }

func (accountsDown) Accounts(context.Context, []uuid.UUID) (map[uuid.UUID]user.Account, error) {
	return nil, errors.New("database is down")
}

// A read failing is no answer at all, never a partial one: Keycloak or
// core's own rows. The error never names the person, even when Keycloak's
// does.
func TestClubMembersResolveFailsWhole(t *testing.T) {
	t.Parallel()
	m, ids := clubRealm(t)
	person := putClubPerson(t, m, ids, clubPerson{first: "A", last: "B", groups: []string{"/UYELER"}})
	for name, c := range map[string]*identity.ClubMembers{
		"keycloak": identity.NewClubMembers(groupsDown{m}, user.NewMemoryStore(), authz.DefaultPrivilegedRoots()),
		"person":   identity.NewClubMembers(leakyPerson{m}, user.NewMemoryStore(), authz.DefaultPrivilegedRoots()),
		"core":     identity.NewClubMembers(m, accountsDown{user.NewMemoryStore()}, authz.DefaultPrivilegedRoots()),
	} {
		other := uuid.New()
		got, err := c.Resolve(context.Background(), []uuid.UUID{person, other})
		if !errors.Is(err, identity.ErrClubMembersUnavailable) || got != nil {
			t.Errorf("%s: %v %v", name, got, err)
		}
		if err != nil && (strings.Contains(err.Error(), person.String()) || strings.Contains(err.Error(), other.String())) {
			t.Errorf("%s: the error names a person: %v", name, err)
		}
	}
	var off *identity.ClubMembers
	if off.Enabled() {
		t.Fatal("a nil ClubMembers is on")
	}
	if _, err := off.Resolve(context.Background(), []uuid.UUID{person}); !errors.Is(err, identity.ErrClubMembersUnavailable) {
		t.Fatalf("nil: %v", err)
	}
}

// personErr is a directory whose reads of a person fail with err.
type personErr struct {
	*identity.Memory
	err error
}

func (p personErr) GetUser(context.Context, uuid.UUID) (identity.Person, error) {
	return identity.Person{}, p.err
}

// hangingPerson is a directory whose reads of a person wait until their
// context ends (a Keycloak that keeps the connection and never answers).
type hangingPerson struct{ *identity.Memory }

func (hangingPerson) GetUser(ctx context.Context, _ uuid.UUID) (identity.Person, error) {
	<-ctx.Done()
	return identity.Person{}, &gocloak.APIError{Code: 0, Message: "could not get user: " + ctx.Err().Error()}
}

// A read Keycloak gave no answer to (a timeout, a failed connection, 5xx)
// is ErrClubMembersUnreachable: every other person's would fail the same
// way. An answer about the person (403, 400) is not.
func TestClubMembersResolveUnreachable(t *testing.T) {
	t.Parallel()
	m, ids := clubRealm(t)
	person := putClubPerson(t, m, ids, clubPerson{first: "A", last: "B", groups: []string{"/UYELER"}})
	for name, c := range map[string]struct {
		dir         identity.ClubMemberDirectory
		unreachable bool
	}{
		"connection": {personErr{m, &gocloak.APIError{Code: 0, Message: "dial tcp: connection refused"}}, true},
		"503":        {personErr{m, &gocloak.APIError{Code: 503, Message: "503 Service Unavailable"}}, true},
		"timeout":    {personErr{m, fmt.Errorf("get user: %w", context.DeadlineExceeded)}, true},
		"403":        {personErr{m, &gocloak.APIError{Code: 403, Message: "403 Forbidden"}}, false},
		"other":      {groupsDown{m}, false},
	} {
		members := identity.NewClubMembers(c.dir, user.NewMemoryStore(), authz.DefaultPrivilegedRoots())
		_, err := members.Resolve(context.Background(), []uuid.UUID{person})
		if !errors.Is(err, identity.ErrClubMembersUnavailable) || errors.Is(err, identity.ErrClubMembersUnreachable) != c.unreachable {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), person.String()) {
			t.Errorf("%s: the error names the person: %v", name, err)
		}
	}
	// A Keycloak that never answers ends with the question's context.
	members := identity.NewClubMembers(hangingPerson{m}, user.NewMemoryStore(), authz.DefaultPrivilegedRoots())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := members.Resolve(ctx, []uuid.UUID{person, uuid.New()}); !errors.Is(err, identity.ErrClubMembersUnreachable) {
		t.Fatalf("hanging: %v", err)
	}
}

// YK is everyone in either YK root or a Group under one, each once, by
// subject; a disabled account is listed with enabled false; a person core
// is erasing, a service account and a Group merely named YK are not. Pages
// follow the subject: after the last one of a page, until next is empty.
func TestClubMembersYK(t *testing.T) {
	t.Parallel()
	m, ids := clubRealm(t)
	users := user.NewMemoryStore()
	in := map[uuid.UUID]string{}
	for _, p := range []clubPerson{
		{first: "Kağan", last: "Kıvanç", groups: []string{"/UYELER/YK"}},
		{first: "İki", last: "Kök", groups: []string{"/UYELER/YK/LIDERLER", "/YK"}},
		{first: "Üst", last: "Kurul", groups: []string{"/YK/BASKAN"}},
		{first: "Kapalı", last: "Hesap", groups: []string{"/UYELER/YK"}, disabled: true},
	} {
		id := putClubPerson(t, m, ids, p)
		in[id] = fmt.Sprintf("%s %s enabled=%t", p.first, p.last, !p.disabled)
	}
	erasing := putClubPerson(t, m, ids, clubPerson{first: "Silinen", last: "Kişi", groups: []string{"/UYELER/YK"}})
	if _, _, err := users.Upsert(context.Background(), user.User{ID: erasing, Email: "silinen@example.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(context.Background(), erasing, nil); err != nil {
		t.Fatal(err)
	}
	putClubPerson(t, m, ids, clubPerson{groups: []string{"/YK"}, service: true})
	putClubPerson(t, m, ids, clubPerson{first: "Takım", last: "Yk", groups: []string{"/UYELER/ARGE/WEBLAB/YK", "/YKX", "/UYELER/DK"}})
	c := identity.NewClubMembers(m, users, authz.DefaultPrivilegedRoots())

	all, next, err := c.YK(context.Background(), uuid.Nil, identity.MaxClubMembersPage)
	if err != nil || next != uuid.Nil {
		t.Fatalf("%v next=%s", err, next)
	}
	if len(all) != len(in) {
		t.Fatalf("%d listed, want %d: %+v", len(all), len(in), all)
	}
	for i, row := range all {
		if i > 0 && all[i-1].Sub.String() >= row.Sub.String() {
			t.Fatalf("not in subject order at %d", i)
		}
		if got := fmt.Sprintf("%s %s enabled=%t", row.FirstName, row.LastName, row.Enabled); got != in[row.Sub] {
			t.Fatalf("%s: %q, want %q", row.Sub, got, in[row.Sub])
		}
	}

	var paged []identity.ClubMemberStatus
	after := uuid.Nil
	for pages := 0; ; pages++ {
		if pages > len(in) {
			t.Fatal("pages never end")
		}
		page, n, err := c.YK(context.Background(), after, 3)
		if err != nil {
			t.Fatal(err)
		}
		paged = append(paged, page...)
		if n == uuid.Nil {
			break
		}
		if n != page[len(page)-1].Sub {
			t.Fatalf("next %s is not the page's last %s", n, page[len(page)-1].Sub)
		}
		after = n
	}
	if len(paged) != len(all) {
		t.Fatalf("%d paged, %d at once", len(paged), len(all))
	}
	for i := range paged {
		if paged[i].Sub != all[i].Sub {
			t.Fatalf("page order differs at %d", i)
		}
	}

	for _, limit := range []int{0, -1, identity.MaxClubMembersPage + 1} {
		if _, _, err := c.YK(context.Background(), uuid.Nil, limit); !errors.Is(err, identity.ErrClubMembersInvalid) {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

// membersDown is a directory whose Group member reads fail.
type membersDown struct{ *identity.Memory }

func (membersDown) Members(context.Context, string) ([]identity.Person, error) {
	return nil, errors.New("identity: keycloak group members failed with status 503")
}

// A YK root Keycloak does not have lists nobody through it; a read failing
// is no list at all.
func TestClubMembersYKRootsAndFailures(t *testing.T) {
	t.Parallel()
	m := identity.NewMemory()
	m.PutGroup(identity.Group{ID: "g-yk", Name: "YK", Path: "/UYELER/YK"})
	m.PutGroup(identity.Group{ID: "g-uyeler", Name: "UYELER", Path: "/UYELER"})
	person := uuid.New()
	m.PutUser(identity.Person{ID: person, FirstName: "Tek", LastName: "Kişi"})
	if err := m.AddMember(context.Background(), "g-yk", person); err != nil {
		t.Fatal(err)
	}
	c := identity.NewClubMembers(m, user.NewMemoryStore(), authz.DefaultPrivilegedRoots())
	got, next, err := c.YK(context.Background(), uuid.Nil, 10)
	if err != nil || next != uuid.Nil || len(got) != 1 || got[0].Sub != person {
		t.Fatalf("%+v %s %v", got, next, err)
	}
	down := identity.NewClubMembers(membersDown{m}, user.NewMemoryStore(), authz.DefaultPrivilegedRoots())
	if got, _, err := down.YK(context.Background(), uuid.Nil, 10); !errors.Is(err, identity.ErrClubMembersUnavailable) || got != nil {
		t.Fatalf("down: %+v %v", got, err)
	}
	// Roots configured without YK list nobody.
	none := identity.NewClubMembers(m, user.NewMemoryStore(), []string{"/ADMIN", "/DK"})
	if got, _, err := none.YK(context.Background(), uuid.Nil, 10); err != nil || len(got) != 0 {
		t.Fatalf("no YK root: %+v %v", got, err)
	}
}

// members:read is a service account's role: protected, never mapped to a
// Group by the app assignments.
func TestClubMembersRoleIsAdmin(t *testing.T) {
	t.Parallel()
	if got := authz.ClassifyRole("core", identity.ClubMembersRole); got != authz.RoleClassAdmin {
		t.Fatalf("%s is %v", identity.ClubMembersRole, got)
	}
}

// namesDown is a store whose name search fails with an error that quotes
// the search.
type namesDown struct{ *user.MemoryStore }

func (namesDown) SearchNames(_ context.Context, prefix string, _ int) ([]user.User, error) {
	return nil, fmt.Errorf("query failed near %q", prefix)
}

// searchFailsDown is a directory whose user search fails with an error that
// quotes the search.
type searchFailsDown struct{ *identity.Memory }

func (searchFailsDown) SearchUsers(_ context.Context, query string, _ int) ([]identity.Person, error) {
	return nil, fmt.Errorf("502 Bad Gateway: GET https://kc.example.test/admin/realms/e-skylab/users?search=%s", query)
}

// literalSearch searches people as Keycloak does: the text anywhere in the
// names, the e-mail or the username, lower-cased but not folded ("kivanc"
// does not find "Kıvanç"), with "*" for any run of characters.
type literalSearch struct{ *identity.Memory }

func (l literalSearch) SearchUsers(ctx context.Context, query string, limit int) ([]identity.Person, error) {
	all, err := l.Memory.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.ToLower(query), "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	pattern := regexp.MustCompile("^" + strings.Join(parts, ".*"))
	var out []identity.Person
	for _, p := range all {
		for _, field := range []string{p.FirstName, p.LastName, p.Email, p.Username} {
			if pattern.MatchString(strings.ToLower(field)) {
				out = append(out, p)
				break
			}
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// A search answers the enabled Members whose names hold every word, by
// family name, given name and subject, with YK and the school e-mail
// masked. Typed with or without the Turkish letters: Keycloak finds the
// name as written, core's rows find it folded ("kivanc" finds "Kıvanç"); a
// person core has no row for is found only as written. Never a person
// outside /UYELER (a lookalike root, a YK at the top alone, nobody's
// Groups), a disabled account (core's row does not outweigh Keycloak's
// flag), a service account, a person core is erasing or has erased, one
// core's row names otherwise than Keycloak does now, or one found by
// e-mail alone. A limit cuts the list.
func TestClubMembersSearch(t *testing.T) {
	t.Parallel()
	m, ids := clubRealm(t)
	users := user.NewMemoryStore()
	people := map[string]uuid.UUID{
		"member":    putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Işık", groups: []string{"/UYELER/ARGE/WEBLAB"}}),
		"yk":        putClubPerson(t, m, ids, clubPerson{first: "Ayşe Nur", last: "Kıvanç", groups: []string{"/UYELER/YK/LIDERLER"}}),
		"root":      putClubPerson(t, m, ids, clubPerson{first: "Ayşegül", last: "Acar", groups: []string{"/UYELER"}}),
		"noRow":     putClubPerson(t, m, ids, clubPerson{first: "Mehmet", last: "Öz", groups: []string{"/UYELER"}}),
		"topYK":     putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Üst", groups: []string{"/YK/BASKAN"}}),
		"lookalike": putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Benzer", groups: []string{"/UYELERX"}}),
		"outsider":  putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Dış", groups: []string{"/MISAFIR"}}),
		"nobody":    putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Grupsuz"}),
		"disabled":  putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Kapalı", groups: []string{"/UYELER"}, disabled: true}),
		"service":   putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Servis", groups: []string{"/UYELER"}, service: true}),
		"erasing":   putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Silinen", groups: []string{"/UYELER"}}),
		"purged":    putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Kazınmış", groups: []string{"/UYELER"}}),
		"renamed":   putClubPerson(t, m, ids, clubPerson{first: "Zeynep", last: "Yeni", groups: []string{"/UYELER"}}),
		"other":     putClubPerson(t, m, ids, clubPerson{first: "Mehmet", last: "Can", groups: []string{"/UYELER"}}),
	}
	// core's rows: names as core last stored them, the school e-mail.
	for name, row := range map[string]user.User{
		"member":   {FirstName: "Ayşe", LastName: "Işık", SchoolEmail: "ayse.isik@std.yildiz.edu.tr"},
		"yk":       {FirstName: "Ayşe Nur", LastName: "Kıvanç"},
		"root":     {FirstName: "Ayşegül", LastName: "Acar", SchoolEmail: "l1122334@std.yildiz.edu.tr"},
		"disabled": {FirstName: "Ayşe", LastName: "Kapalı"},
		"erasing":  {FirstName: "Ayşe", LastName: "Silinen"},
		"renamed":  {FirstName: "Ayşe", LastName: "Eski"},
		"other":    {FirstName: "Mehmet", LastName: "Can"},
	} {
		row.ID, row.Email = people[name], name+"@example.test"
		if _, _, err := users.Upsert(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := users.RequestDeletion(context.Background(), people["erasing"], nil); err != nil {
		t.Fatal(err)
	}
	c := identity.NewClubMembers(literalSearch{m}, purgedAccounts{users, people["purged"]}, authz.DefaultPrivilegedRoots())
	render := func(list []identity.ClubMemberStatus) string {
		var out []string
		for _, s := range list {
			if !s.Found || !s.Member || !s.Enabled || s.Erasing {
				t.Fatalf("a search row that is not an enabled Member: %+v", s)
			}
			out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s yk=%t %s", s.FirstName, s.LastName, s.YK, s.SchoolEmail)))
		}
		return strings.Join(out, ", ")
	}
	const ayse = "Ayşegül Acar yk=false l***@std.yildiz.edu.tr, Ayşe Işık yk=false a***@std.yildiz.edu.tr, Ayşe Nur Kıvanç yk=true"
	for q, want := range map[string]string{
		// As written and folded: the same people.
		"Ayşe":      ayse,
		"ayse":      ayse,
		"AYŞE":      ayse,
		"Kıvanç":    "Ayşe Nur Kıvanç yk=true",
		"kivanc":    "Ayşe Nur Kıvanç yk=true",
		"KIVANC":    "Ayşe Nur Kıvanç yk=true",
		"ayşe ışık": "Ayşe Işık yk=false a***@std.yildiz.edu.tr",
		"isik ayse": "Ayşe Işık yk=false a***@std.yildiz.edu.tr",
		"Ayşe nur":  "Ayşe Nur Kıvanç yk=true",
		"*Kıvanç*":  "Ayşe Nur Kıvanç yk=true",
		"Mehmet":    "Mehmet Can yk=false, Mehmet Öz yk=false",
		"Öz":        "Mehmet Öz yk=false",
		// No core row: only Keycloak finds them, as written.
		"oz":          "",
		"Ayşe Mehmet": "",
		"example":     "",
		"eski":        "",
		"Zeynep":      "Zeynep Yeni yk=false",
	} {
		got, err := c.Search(context.Background(), q, identity.MaxClubMemberSearch)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if rendered := render(got); rendered != want {
			t.Errorf("%q: %q, want %q", q, rendered, want)
		}
	}
	got, err := c.Search(context.Background(), "ayse", 2)
	if err != nil || render(got) != "Ayşegül Acar yk=false l***@std.yildiz.edu.tr, Ayşe Işık yk=false a***@std.yildiz.edu.tr" {
		t.Fatalf("limit 2: %q %v", render(got), err)
	}
	if got, err := c.Search(context.Background(), "Zeynepx", 5); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("none: %#v %v", got, err)
	}
}

// A search is checked before anything is read: a word of at least
// MinClubMemberQuery characters, at most MaxClubMemberQuery in all, a size
// from 1 to MaxClubMemberSearch. A read failing is no answer, and never
// carries the search.
func TestClubMembersSearchRefusesAndFails(t *testing.T) {
	t.Parallel()
	m, ids := clubRealm(t)
	putClubPerson(t, m, ids, clubPerson{first: "Ayşe", last: "Işık", groups: []string{"/UYELER"}})
	c := identity.NewClubMembers(m, user.NewMemoryStore(), authz.DefaultPrivilegedRoots())
	before := len(m.Ops)
	for name, call := range map[string]struct {
		q     string
		limit int
	}{
		"empty":       {"", 5},
		"one letter":  {"a", 5},
		"one each":    {"a b c", 5},
		"stars":       {"**", 5},
		"too long":    {strings.Repeat("ab ", 22), 5},
		"limit 0":     {"Ayşe", 0},
		"limit above": {"Ayşe", identity.MaxClubMemberSearch + 1},
	} {
		if _, err := c.Search(context.Background(), call.q, call.limit); !errors.Is(err, identity.ErrClubMembersInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(m.Ops) != before {
		t.Fatalf("a bad search read Keycloak: %v", m.Ops[before:])
	}
	for name, down := range map[string]*identity.ClubMembers{
		"names":  identity.NewClubMembers(m, namesDown{user.NewMemoryStore()}, authz.DefaultPrivilegedRoots()),
		"search": identity.NewClubMembers(searchFailsDown{m}, user.NewMemoryStore(), authz.DefaultPrivilegedRoots()),
		"groups": identity.NewClubMembers(groupsDown{m}, user.NewMemoryStore(), authz.DefaultPrivilegedRoots()),
		"core":   identity.NewClubMembers(m, accountsDown{user.NewMemoryStore()}, authz.DefaultPrivilegedRoots()),
	} {
		got, err := down.Search(context.Background(), "Işık", 5)
		if !errors.Is(err, identity.ErrClubMembersUnavailable) || got != nil {
			t.Errorf("%s: %v %v", name, got, err)
		}
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "ışık") {
			t.Errorf("%s: the error carries the search: %v", name, err)
		}
	}
	var off *identity.ClubMembers
	if _, err := off.Search(context.Background(), "Ayşe", 5); !errors.Is(err, identity.ErrClubMembersUnavailable) {
		t.Fatalf("nil: %v", err)
	}
}

// The club's trees for core's member events (docs/core-events.md): everyone
// in /UYELER's tree is a Member, everyone in a YK root's tree YK, each once
// with both flags and the account's (Keycloak's enabled off: Disabled); a
// person core is erasing is Erasing; a person core has
// erased, a service account and the deleted-user placeholder are left out,
// as is a Group merely named YK and everyone outside the trees.
func TestClubMembersTree(t *testing.T) {
	t.Parallel()
	m, ids := clubRealm(t)
	users := user.NewMemoryStore()
	people := map[string]uuid.UUID{
		"member":     putClubPerson(t, m, ids, clubPerson{groups: []string{"/UYELER/ARGE/WEBLAB"}}),
		"off":        putClubPerson(t, m, ids, clubPerson{groups: []string{"/UYELER/ARGE/WEBLAB", "/YK/BASKAN"}, disabled: true}),
		"ykMember":   putClubPerson(t, m, ids, clubPerson{groups: []string{"/UYELER/YK/LIDERLER", "/UYELER"}}),
		"ykTop":      putClubPerson(t, m, ids, clubPerson{groups: []string{"/YK/BASKAN"}}),
		"fakeYK":     putClubPerson(t, m, ids, clubPerson{groups: []string{"/UYELER/ARGE/WEBLAB/YK", "/YKX"}}),
		"outsider":   putClubPerson(t, m, ids, clubPerson{groups: []string{"/MISAFIR"}}),
		"erasing":    putClubPerson(t, m, ids, clubPerson{groups: []string{"/UYELER/YK"}}),
		"anonymized": putClubPerson(t, m, ids, clubPerson{groups: []string{"/UYELER/YK"}}),
		"service":    putClubPerson(t, m, ids, clubPerson{groups: []string{"/UYELER"}, service: true}),
	}
	for _, name := range []string{"erasing", "anonymized"} {
		if _, _, err := users.Upsert(context.Background(), user.User{ID: people[name], Email: name + "@example.test"}); err != nil {
			t.Fatal(err)
		}
		if _, err := users.RequestDeletion(context.Background(), people[name], nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := users.AnonymizeAccount(context.Background(), people["anonymized"], time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	c := identity.NewClubMembers(m, users, authz.DefaultPrivilegedRoots())
	got, err := c.Tree(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byName := map[uuid.UUID]string{}
	for name, id := range people {
		byName[id] = name
	}
	rendered := map[string]string{}
	for i, row := range got {
		if i > 0 && got[i-1].Sub.String() >= row.Sub.String() {
			t.Fatalf("not in subject order at %d", i)
		}
		rendered[byName[row.Sub]] = fmt.Sprintf("member=%t yk=%t erasing=%t", row.Member, row.YK, row.Erasing)
		if row.Disabled {
			rendered[byName[row.Sub]] += " off"
		}
	}
	want := map[string]string{
		"member":   "member=true yk=false erasing=false",
		"off":      "member=true yk=true erasing=false off",
		"ykMember": "member=true yk=true erasing=false",
		"ykTop":    "member=false yk=true erasing=false",
		"fakeYK":   "member=true yk=false erasing=false",
		"erasing":  "member=true yk=true erasing=true",
	}
	if len(rendered) != len(want) {
		t.Fatalf("tree %v, want %v", rendered, want)
	}
	for name, w := range want {
		if rendered[name] != w {
			t.Errorf("%s: %s, want %s", name, rendered[name], w)
		}
	}
	// A read that fails is no answer; a missing /UYELER is no answer.
	down := identity.NewClubMembers(membersDown{m}, users, authz.DefaultPrivilegedRoots())
	if got, err := down.Tree(context.Background()); !errors.Is(err, identity.ErrClubMembersUnavailable) || got != nil {
		t.Fatalf("down: %+v %v", got, err)
	}
	bare := identity.NewMemory()
	bare.PutGroup(identity.Group{ID: "g-yk", Name: "YK", Path: "/YK"})
	if got, err := identity.NewClubMembers(bare, users, authz.DefaultPrivilegedRoots()).Tree(context.Background()); !errors.Is(err, identity.ErrClubMembersUnavailable) || got != nil {
		t.Fatalf("no /UYELER: %+v %v", got, err)
	}
}
