package accessreview_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The season of these tests ends on 30 June 2027.
var (
	seasonEnd  = time.Date(2027, 6, 30, 0, 0, 0, 0, time.UTC)
	firstDay   = time.Date(2027, 5, 30, 21, 0, 0, 0, time.UTC)
	lastMoment = time.Date(2027, 6, 30, 20, 59, 59, 0, time.UTC)
)

// realm is the memory directory, with a Keycloak that fails on demand:
// broken names a Group whose members cannot be read, lost a branch missing
// from the Group list, noRoles an app whose roles cannot be read, noClient
// one whose client is not shown, absent a client the realm does not have,
// noGroup a path that answers 404 and hangs one that answers nothing.
type realm struct {
	*identity.Memory
	mu       sync.Mutex
	broken   string
	lost     bool
	noRoles  bool
	noClient bool
	absent   string
	noGroup  string
	hangs    string
	// removing, when set, is asked before a member is taken out.
	removing func(person uuid.UUID) error
}

func (r *realm) RemoveMember(ctx context.Context, groupID string, person uuid.UUID) error {
	r.mu.Lock()
	removing := r.removing
	r.mu.Unlock()
	if removing != nil {
		if err := removing(person); err != nil {
			return err
		}
	}
	return r.Memory.RemoveMember(ctx, groupID, person)
}

// postbox is a SkyNotify that keeps what it is sent, by key, and hears of
// the membership changes core tells people of. down makes it take no mail.
type postbox struct {
	mu      sync.Mutex
	sent    map[string]mail.AccessReview
	down    error
	changes []identity.MembershipChange
}

func (p *postbox) AccessReviewConfigured() bool { return true }

func (p *postbox) AccessReview(_ context.Context, key string, m mail.AccessReview) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down != nil {
		return p.down
	}
	if _, again := p.sent[key]; again {
		return errors.New("the same mail again")
	}
	p.sent[key] = m
	return nil
}

func (p *postbox) Notifies(identity.Group) bool { return true }
func (p *postbox) PrecheckFailed()              {}
func (p *postbox) MembershipChanged(_ context.Context, change identity.MembershipChange) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.changes = append(p.changes, change)
}

func (r *realm) fail(update func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	update()
}

func (r *realm) ListGroupsComplete(ctx context.Context) ([]identity.Group, error) {
	r.mu.Lock()
	lost := r.lost
	r.mu.Unlock()
	if lost {
		return nil, identity.ErrIncompleteGroups
	}
	return r.ListGroups(ctx)
}

func (r *realm) Members(ctx context.Context, groupID string) ([]identity.Person, error) {
	r.mu.Lock()
	broken := r.broken
	r.mu.Unlock()
	if broken == groupID {
		return nil, errors.New("keycloak is down")
	}
	return r.Memory.Members(ctx, groupID)
}

func (r *realm) GetGroup(ctx context.Context, ref string) (identity.Group, error) {
	r.mu.Lock()
	missing, hangs := r.noGroup == ref, r.hangs == ref
	r.mu.Unlock()
	if hangs {
		<-ctx.Done()
		return identity.Group{}, ctx.Err()
	}
	if missing {
		return identity.Group{}, identity.ErrNotFound
	}
	return r.Memory.GetGroup(ctx, ref)
}

func (r *realm) ClientRolePeople(ctx context.Context, clientID string, roles []string) (map[string][]identity.Person, error) {
	r.mu.Lock()
	hidden, absent := r.noClient, r.absent == clientID
	r.mu.Unlock()
	if hidden {
		return nil, identity.ErrIncompleteRoles
	}
	if absent {
		return nil, identity.ErrNoClient
	}
	out := map[string][]identity.Person{}
	for _, role := range roles {
		_, people, err := r.ClientRoleMappings(ctx, clientID, role)
		if err != nil {
			return nil, err
		}
		out[role] = people
	}
	return out, nil
}

func (r *realm) ClientRoleMappings(ctx context.Context, clientID, role string) ([]identity.Group, []identity.Person, error) {
	r.mu.Lock()
	down := r.noRoles
	r.mu.Unlock()
	if down {
		return nil, nil, errors.New("keycloak is down")
	}
	return r.Memory.ClientRoleMappings(ctx, clientID, role)
}

type fixture struct {
	pool    *pgxpool.Pool
	dir     *realm
	seasons *season.MemoryStore
	season  uuid.UUID
	audit   *teamaudit.Postgres
	users   *user.PostgresStore
	config  accessreview.Config
	members identity.Service
	svc     *accessreview.Service
	post    *postbox
	groups  map[string]uuid.UUID
	people  map[string]uuid.UUID
	mu      sync.Mutex
	now     time.Time
}

func (f *fixture) setNow(at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = at.UTC()
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// newFixture is a club on the yearly review's first day, before the job ran:
//
//	ADMIN           ada, ali
//	YK, DK          yekta; deniz (who also leads GAMELAB)
//	WEBLAB          leyla (its Leader and a member), mert, can
//	WEBLAB/AI       mert; its Leader sena
//	GAMELAB         gül
//	/ROLLER/HABER   can
//	skyforms:access given to can, and to WEBLAB
func newFixture(t *testing.T, mode accessreview.Mode) *fixture {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	f := &fixture{pool: pool, dir: &realm{Memory: identity.NewMemory()}, seasons: season.NewMemoryStore(), season: uuid.New(),
		audit: teamaudit.NewPostgres(pool), users: user.NewPostgresStore(pool), groups: map[string]uuid.UUID{}, people: map[string]uuid.UUID{},
		post: &postbox{sent: map[string]mail.AccessReview{}}, now: firstDay.Add(9 * time.Hour)}
	f.audit.SetClock(f.clock)
	for _, path := range []string{"/ADMIN", "/ROLLER", "/ROLLER/HABER", "/UYELER", "/UYELER/YK", "/UYELER/DK", "/UYELER/ARGE",
		"/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/LIDERLER", "/UYELER/ARGE/WEBLAB/AI", "/UYELER/ARGE/WEBLAB/AI/LIDERLER",
		"/UYELER/ARGE/GAMELAB", "/UYELER/ARGE/GAMELAB/LIDERLER"} {
		f.groups[path] = uuid.New()
		f.dir.PutGroup(identity.Group{ID: f.groups[path].String(), Name: path[strings.LastIndex(path, "/")+1:], Path: path})
	}
	for name, paths := range map[string][]string{
		"ada": {"/ADMIN"}, "ali": {"/ADMIN"}, "yekta": {"/UYELER/YK"}, "deniz": {"/UYELER/DK", "/UYELER/ARGE/GAMELAB/LIDERLER"},
		"leyla": {"/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/LIDERLER"}, "sena": {"/UYELER/ARGE/WEBLAB/AI/LIDERLER"},
		"mert": {"/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/AI"}, "can": {"/UYELER/ARGE/WEBLAB", "/ROLLER/HABER"},
		"gul": {"/UYELER/ARGE/GAMELAB"}, "nur": nil,
	} {
		f.addPerson(t, name, paths...)
	}
	robot := uuid.New()
	f.dir.PutUser(identity.Person{ID: robot, Username: "service-account-news", Enabled: true})
	f.join(t, robot, "/ROLLER/HABER")
	access := identity.ClientRole{ClientID: "forms", Role: "skyforms:access"}
	f.dir.PutClientRole(access)
	if err := f.dir.AddUserExtraRole(t.Context(), f.people["can"], access); err != nil {
		t.Fatal(err)
	}
	if err := f.dir.AddGroupClientRole(t.Context(), f.groups["/UYELER/ARGE/WEBLAB"].String(), access); err != nil {
		t.Fatal(err)
	}
	// Delegated writes wait until YK holds core's groups:manage.
	if err := f.dir.SetGroupClientRoles(t.Context(), f.groups["/UYELER/YK"].String(), []identity.ClientRole{{ClientID: "core", Role: authz.RoleGroupsManage}}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	if _, err := f.seasons.Create(t.Context(), season.Season{ID: f.season, Name: "2026-2027", StartDate: &start, EndDate: &seasonEnd, Active: true}); err != nil {
		t.Fatal(err)
	}
	policy := authz.DefaultPolicy()
	policy.TeamDelegation, policy.AppAssignments = true, true
	az := authz.NewAuthorizer(policy)
	// The clock never moves the delegation's caches on: they are kept for no
	// longer than this.
	delegation := identity.NewTeamDelegation(policy, f.dir, f.dir.Memory, identity.TeamDelegationOptions{TTL: time.Nanosecond})
	apps := []authz.App{{Client: "forms", Name: "SkyForms", Roles: []string{"skyforms:access", "skyforms:form:manage"}}}
	f.members = identity.NewServiceWithOptions(identity.AuditedDirectory(f.dir, f.audit, t.Logf), f.users, az,
		identity.Options{Delegation: delegation, TeamAudit: f.audit, Membership: f.post, Apps: apps, PrivilegedRoots: policy.PrivilegedRoots})
	f.config = accessreview.Config{
		Mode: mode, Rules: accessreview.Rules{PrivilegedRoots: policy.PrivilegedRoots, LeaderSubgroups: policy.LeaderSubgroups},
		Apps: apps, Mail: f.post, PanelURL: "https://panel.example.test",
		Store: accessreview.NewPostgresStore(pool), Directory: f.dir, Seasons: f.seasons, Accounts: f.users, Teams: delegation,
		Rosters: teammail.DirectoryRosters{Directory: f.dir}, History: f.audit, Authz: az, Now: f.clock, Logf: t.Logf,
	}
	f.svc = f.replica(t, mode)
	return f
}

// replica is another core on the same database and Keycloak.
func (f *fixture) replica(t *testing.T, mode accessreview.Mode) *accessreview.Service {
	t.Helper()
	config := f.config
	config.Mode = mode
	svc, err := accessreview.NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	svc.UseMemberships(f.members)
	return svc
}

func (f *fixture) addPerson(t *testing.T, name string, paths ...string) {
	t.Helper()
	id := uuid.New()
	f.people[name] = id
	f.dir.PutUser(identity.Person{ID: id, Enabled: true, Username: name, Email: name + "@example.test", FirstName: name, LastName: "Test"})
	if _, _, err := f.users.Upsert(t.Context(), user.User{ID: id, Email: name + "@example.test", FirstName: name, LastName: "Test"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		f.join(t, id, path)
	}
}

func (f *fixture) join(t *testing.T, person uuid.UUID, path string) {
	t.Helper()
	if err := f.dir.AddMember(t.Context(), f.groups[path].String(), person); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) leave(t *testing.T, person uuid.UUID, path string) {
	t.Helper()
	if err := f.dir.RemoveMember(t.Context(), f.groups[path].String(), person); err != nil {
		t.Fatal(err)
	}
}

// as is name's token: the Groups they are in.
func (f *fixture) as(t *testing.T, name string) authz.Principal {
	t.Helper()
	p := authz.Principal{ID: f.people[name].String()}
	groups, err := f.dir.GroupsForUser(t.Context(), f.people[name])
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		p.Groups = append(p.Groups, g.Path)
	}
	return p
}

func (f *fixture) run(t *testing.T) {
	t.Helper()
	if err := f.svc.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// opened runs the job on the yearly review's first day and is that review.
func (f *fixture) opened(t *testing.T) accessreview.Review {
	t.Helper()
	f.run(t)
	r := f.running(t)
	if r.Status != accessreview.StatusOpen {
		t.Fatalf("review %+v", r)
	}
	return r
}

func (f *fixture) running(t *testing.T) accessreview.Review {
	t.Helper()
	r, err := f.config.Store.Running(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// items are what name sees, as "path or client person", with their ids.
func (f *fixture) items(t *testing.T, name string, review uuid.UUID, filter accessreview.ItemFilter) map[string]accessreview.ItemView {
	t.Helper()
	page, err := f.svc.Items(t.Context(), f.as(t, name), review, filter)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]accessreview.ItemView{}
	for _, item := range page.Items {
		out[f.label(item)] = item
	}
	return out
}

func (f *fixture) label(item accessreview.ItemView) string {
	of := item.GroupPath
	if item.Scope == accessreview.ScopeAppAssignment {
		of = item.Role
	}
	for name, id := range f.people {
		if id == item.UserID {
			return of + " " + name
		}
	}
	return of + " ?"
}

func labels(items map[string]accessreview.ItemView) []string {
	out := make([]string, 0, len(items))
	for label := range items {
		out = append(out, label)
	}
	slices.Sort(out)
	return out
}

func answer(d accessreview.Decision, items ...accessreview.ItemView) []accessreview.Answer {
	out := make([]accessreview.Answer, len(items))
	for i, item := range items {
		out[i] = accessreview.Answer{ItemID: item.ID, Decision: d}
	}
	return out
}

func refusal(t *testing.T, err error, status int, code string) *accessreview.RefusalError {
	t.Helper()
	var refused *accessreview.RefusalError
	if !errors.As(err, &refused) || refused.Status != status || refused.Code != code {
		t.Fatalf("error %v, want %d %s", err, status, code)
	}
	return refused
}

func (f *fixture) scalar(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
