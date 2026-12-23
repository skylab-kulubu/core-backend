package shell

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// fakeKeycloak answers a person's effective client roles, Groups and Club
// e-mail, counts every read, and can be down for one client or slow.
type fakeKeycloak struct {
	mu     sync.Mutex
	roles  map[uuid.UUID]map[string][]string
	groups map[uuid.UUID][]string
	club   map[uuid.UUID]string
	// unknown are clients the realm does not have.
	unknown map[string]bool
	// down are the clients whose reads fail; "groups" and "club" fail
	// those reads.
	down  map[string]bool
	panic map[string]bool
	delay time.Duration
	// slow are the clients whose reads take slowFor.
	slow    map[string]bool
	slowFor time.Duration
	calls   map[string]*atomic.Int64
}

func newFakeKeycloak() *fakeKeycloak {
	return &fakeKeycloak{
		roles: map[uuid.UUID]map[string][]string{}, groups: map[uuid.UUID][]string{}, club: map[uuid.UUID]string{},
		unknown: map[string]bool{}, down: map[string]bool{}, panic: map[string]bool{}, slow: map[string]bool{}, calls: map[string]*atomic.Int64{},
	}
}

func (f *fakeKeycloak) count(what string) {
	f.mu.Lock()
	c, ok := f.calls[what]
	if !ok {
		c = &atomic.Int64{}
		f.calls[what] = c
	}
	f.mu.Unlock()
	c.Add(1)
}

func (f *fakeKeycloak) called(what string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.calls[what]; ok {
		return c.Load()
	}
	return 0
}

func (f *fakeKeycloak) wait(ctx context.Context) error {
	if f.delay == 0 {
		return nil
	}
	select {
	case <-time.After(f.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeKeycloak) EffectiveClientRoles(ctx context.Context, userID uuid.UUID, clientID string) ([]string, error) {
	f.count(clientID)
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	slow := f.slow[clientID]
	f.mu.Unlock()
	if slow {
		select {
		case <-time.After(f.slowFor):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.panic[clientID]:
		panic("boom")
	case f.down[clientID]:
		return nil, errors.New("identity: keycloak effective client roles request failed: connection refused")
	case f.unknown[clientID]:
		return nil, identity.ErrClientNotFound
	}
	person, ok := f.roles[userID]
	if !ok {
		return nil, identity.ErrNotFound
	}
	return person[clientID], nil
}

func (f *fakeKeycloak) GroupsForUser(ctx context.Context, userID uuid.UUID) ([]identity.Group, error) {
	f.count("groups")
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down["groups"] {
		return nil, errors.New("identity: keycloak user groups failed with status 500")
	}
	paths, ok := f.groups[userID]
	if !ok {
		if _, known := f.roles[userID]; !known {
			return nil, identity.ErrNotFound
		}
	}
	out := []identity.Group{}
	for _, p := range paths {
		out = append(out, identity.Group{Path: p})
	}
	return out, nil
}

func (f *fakeKeycloak) ClubEmail(ctx context.Context, userID uuid.UUID) (string, error) {
	f.count("club")
	if err := f.wait(ctx); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down["club"] {
		return "", errors.New("identity: account read failed")
	}
	if _, known := f.roles[userID]; !known {
		return "", identity.ErrNotFound
	}
	return f.club[userID], nil
}

// person adds someone Keycloak knows, with roles by client and Groups.
func (f *fakeKeycloak) person(roles map[string][]string, groups ...string) uuid.UUID {
	id := uuid.New()
	f.mu.Lock()
	defer f.mu.Unlock()
	if roles == nil {
		roles = map[string][]string{}
	}
	f.roles[id] = roles
	f.groups[id] = groups
	return id
}

func launcher(t *testing.T, env Environment, dir Directory, options Options) *Launcher {
	t.Helper()
	c, err := LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	return New(c, env, dir, NewPanel(authz.DefaultPolicy(), authz.NewAuthorizer(authz.DefaultPolicy()), nil, nil), options)
}

func ids(apps []App) string {
	out := make([]string, 0, len(apps))
	for _, a := range apps {
		out = append(out, a.ID)
	}
	return strings.Join(out, ",")
}

// Each app's rule, in the catalogue's order: the panel for a YK member,
// Forms only with skyforms:access, Notify with skynotify:access or as a
// Team's Leader (the team seat), Mail with a SkyMail role or a Club e-mail
// alone, Hesap merkezi for everyone.
func TestLauncherAnswersEachAppsRule(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	yk := kc.person(map[string][]string{"forms": {"skyforms:access", "skyforms:form:manage"}, "skynotify": {"skynotify:access"}, "skymail": {"skymail:manage"}}, "/YK")
	formsManagerOnly := kc.person(map[string][]string{"forms": {"skyforms:form:manage"}}, "/UYELER/ARGE/WEBLAB")
	notifyTemplates := kc.person(map[string][]string{"skynotify": {"skynotify:templates:read"}})
	notifyAccess := kc.person(map[string][]string{"skynotify": {"skynotify:access"}})
	leader := kc.person(nil, "/UYELER/ARGE/WEBLAB/LIDERLER")
	mailAddresses := kc.person(map[string][]string{"skymail": {"skymail:addresses"}})
	clubAddress := kc.person(nil)
	kc.club[clubAddress] = "ada.lovelace@yildizskylab.com"
	mailReader := kc.person(map[string][]string{"skymail": {"skymail:read"}})
	plain := kc.person(map[string][]string{"skymail": {"uma_authorization"}}, "/UYELER/ARGE/WEBLAB")
	l := launcher(t, Production, kc, Options{})
	for name, tc := range map[string]struct {
		id   uuid.UUID
		want string
	}{
		"yk":                     {yk, "admin,forms,notify,mail,account"},
		"forms manager only":     {formsManagerOnly, "account"},
		"notify role, no access": {notifyTemplates, "account"},
		"notify access":          {notifyAccess, "notify,account"},
		"leader, team seat":      {leader, "admin,notify,account"},
		"mail addresses role":    {mailAddresses, "mail,account"},
		"club e-mail alone":      {clubAddress, "mail,account"},
		"mail role":              {mailReader, "mail,account"},
		"plain member":           {plain, "account"},
	} {
		got, remembered, err := l.For(context.Background(), tc.id)
		if err != nil || remembered {
			t.Fatalf("%s: remembered %v, err %v", name, remembered, err)
		}
		if ids(got) != tc.want {
			t.Errorf("%s: %s, want %s", name, ids(got), tc.want)
		}
	}
	// A SkyMail role is enough: the Club e-mail is not read for it.
	if n := kc.called("club"); n != 6 {
		t.Errorf("club e-mail read %d times, want 6 (the people without a SkyMail role)", n)
	}
	// The addresses are production's.
	got, _, _ := l.For(context.Background(), yk)
	if got[0].URL != "https://admin.yildizskylab.com" || got[len(got)-1].URL != "https://my.yildizskylab.com" {
		t.Errorf("addresses %+v", got)
	}
}

// On the sandbox the sandbox's addresses, and no Hesap merkezi.
func TestLauncherOnTheSandbox(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	yk := kc.person(map[string][]string{"forms": {"skyforms:access"}}, "/UYELER/YK")
	got, _, err := launcher(t, Sandbox, kc, Options{}).For(context.Background(), yk)
	if err != nil || ids(got) != "admin,forms" {
		t.Fatalf("%s %v", ids(got), err)
	}
	if got[0].URL != "https://sandbox-admin.yildizskylab.com" || got[1].URL != "https://sandbox-forms.yildizskylab.com/admin" {
		t.Errorf("addresses %+v", got)
	}
}

// A person or client Keycloak does not know holds nothing, and that is no
// failure; without Keycloak only everyone's apps answer.
func TestLauncherUnknownIsNothingHeld(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	kc.unknown["skynotify"] = true
	got, _, err := launcher(t, Production, kc, Options{}).For(context.Background(), uuid.New())
	if err != nil || ids(got) != "account" {
		t.Fatalf("unknown person: %s %v", ids(got), err)
	}
	notifier := kc.person(map[string][]string{"skynotify": {"skynotify:access"}})
	got, _, err = launcher(t, Production, kc, Options{}).For(context.Background(), notifier)
	if err != nil || ids(got) != "account" {
		t.Fatalf("unknown client: %s %v", ids(got), err)
	}
	got, _, err = launcher(t, Production, nil, Options{}).For(context.Background(), notifier)
	if err != nil || ids(got) != "account" {
		t.Fatalf("no Keycloak: %s %v", ids(got), err)
	}
}

// An app whose rule cannot be read is left out, the others answer, and the
// failure is kept ten seconds; an answer is kept a minute. core's roles are
// read once for the panel however many apps need them. The Leader sees
// Notify by the team seat.
func TestLauncherFailureAndCache(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	kc.down["skymail"] = true
	id := kc.person(map[string][]string{"forms": {"skyforms:access"}, "skymail": {"skymail:use"}}, "/UYELER/ARGE/WEBLAB/LIDERLER")
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	l := launcher(t, Production, kc, Options{Now: clock})

	got, remembered, err := l.For(context.Background(), id)
	if !errors.Is(err, ErrUnavailable) || remembered || ids(got) != "admin,forms,notify,account" {
		t.Fatalf("down: %s %v %v", ids(got), remembered, err)
	}
	if strings.Contains(err.Error(), id.String()) {
		t.Errorf("the error names the person: %v", err)
	}
	got, remembered, err = l.For(context.Background(), id)
	if !errors.Is(err, ErrUnavailable) || !remembered || ids(got) != "admin,forms,notify,account" {
		t.Fatalf("within ten seconds: %s %v %v", ids(got), remembered, err)
	}
	kc.mu.Lock()
	kc.down["skymail"] = false
	kc.mu.Unlock()
	advance(11 * time.Second)
	got, remembered, err = l.For(context.Background(), id)
	if err != nil || remembered || ids(got) != "admin,forms,notify,mail,account" {
		t.Fatalf("after ten seconds: %s %v %v", ids(got), remembered, err)
	}
	advance(59 * time.Second)
	if _, remembered, err := l.For(context.Background(), id); !remembered || err != nil {
		t.Error("a good answer is not kept a minute")
	}
	advance(2 * time.Second)
	if _, remembered, _ := l.For(context.Background(), id); remembered {
		t.Error("a good answer is kept past a minute")
	}
	if n := kc.called("core"); n != 3 {
		t.Errorf("core's roles read %d times, want once per read (3)", n)
	}
}

// The panel's reads failing leave Yönetim out, not the rest.
func TestLauncherPanelReadFails(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	kc.down["groups"] = true
	id := kc.person(map[string][]string{"skynotify": {"skynotify:access"}}, "/YK")
	got, _, err := launcher(t, Production, kc, Options{}).For(context.Background(), id)
	if !errors.Is(err, ErrUnavailable) || ids(got) != "notify,account" {
		t.Fatalf("%s %v", ids(got), err)
	}
}

// A read that panics is a failure of its apps, not of the process.
func TestLauncherSurvivesAPanic(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	kc.panic["forms"] = true
	id := kc.person(map[string][]string{"skynotify": {"skynotify:access"}})
	got, _, err := launcher(t, Production, kc, Options{}).For(context.Background(), id)
	if !errors.Is(err, ErrUnavailable) || ids(got) != "notify,account" {
		t.Fatalf("%s %v", ids(got), err)
	}
}

// A slow Keycloak answers what needs no read in time, and says so.
func TestLauncherTimesOut(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	kc.delay = time.Second
	id := kc.person(map[string][]string{"forms": {"skyforms:access"}}, "/YK")
	got, _, err := launcher(t, Production, kc, Options{Timeout: 50 * time.Millisecond}).For(context.Background(), id)
	if !errors.Is(err, ErrUnavailable) || ids(got) != "account" {
		t.Fatalf("%s %v", ids(got), err)
	}
}

// Requests of one person that arrive together share one read.
func TestLauncherSharesARead(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	kc.delay = 100 * time.Millisecond
	id := kc.person(map[string][]string{"forms": {"skyforms:access"}})
	l := launcher(t, Production, kc, Options{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, _, err := l.For(context.Background(), id); err != nil || ids(got) != "forms,account" {
				t.Errorf("%s %v", ids(got), err)
			}
		}()
	}
	wg.Wait()
	if n := kc.called("forms"); n != 1 {
		t.Errorf("forms read %d times, want 1", n)
	}
}

// The read stops before the wait does: the apps already decided are
// answered beside the failure of the slow one, not only everyone's.
func TestLauncherAnswersWhatItHasWhenARuleIsSlow(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	kc.slow["skymail"] = true
	kc.slowFor = 5 * time.Second
	id := kc.person(map[string][]string{"forms": {"skyforms:access"}, "skymail": {"skymail:use"}})
	got, _, err := launcher(t, Production, kc, Options{Timeout: 300 * time.Millisecond}).For(context.Background(), id)
	if !errors.Is(err, ErrUnavailable) || ids(got) != "forms,account" {
		t.Fatalf("%s %v", ids(got), err)
	}
	if l := launcher(t, Production, kc, Options{}); l.readFor != DefaultReadTimeout || l.timeout != DefaultTimeout || l.readFor >= l.timeout {
		t.Errorf("defaults: read %s, wait %s", l.readFor, l.timeout)
	}
}
