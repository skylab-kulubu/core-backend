package consoleaudit_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/consoleaudit"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

const (
	clubRealm   = "realm-uuid"
	masterRealm = "master-uuid"
	formsUUID   = "11111111-1111-1111-1111-111111111111"
)

var (
	self   = uuid.MustParse("00000000-0000-0000-0000-00000000c0de")
	admin  = uuid.MustParse("aaaaaaaa-0000-0000-0000-000000000001")
	person = uuid.MustParse("bbbbbbbb-0000-0000-0000-000000000002")
	ykID   = "cccccccc-0000-0000-0000-000000000003"
	weblab = "dddddddd-0000-0000-0000-000000000004"
	start  = time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
)

// source is Keycloak's admin event store in memory.
type source struct {
	mu      sync.Mutex
	events  []identity.AdminEvent
	reads   int
	failAll bool
	groups  map[string]identity.Group

	// passwords is when each person's password was set, own the ones they set
	// themselves. checked is whose credentials were read, in order; checkErr
	// fails those reads, for the people of unread only when it has any.
	passwords map[uuid.UUID]time.Time
	own       map[uuid.UUID]time.Time
	checked   []uuid.UUID
	checkErr  error
	unread    []uuid.UUID
	ownErr    error
}

func (s *source) AccountCredentials(_ context.Context, id uuid.UUID) ([]identity.AccountCredential, error) {
	s.checked = append(s.checked, id)
	if s.checkErr != nil && (len(s.unread) == 0 || slices.Contains(s.unread, id)) {
		return nil, s.checkErr
	}
	added := start
	out := []identity.AccountCredential{{Type: "webauthn-passwordless", CreatedAt: &added}}
	if at, ok := s.passwords[id]; ok {
		out = append(out, identity.AccountCredential{Type: "password", CreatedAt: &at})
	}
	return out, nil
}

func (s *source) PasswordSetByPerson(_ context.Context, id uuid.UUID, from, to time.Time) (bool, error) {
	at, ok := s.own[id]
	return ok && !at.Before(from) && !at.After(to), s.ownErr
}

func (s *source) AdminEvents(_ context.Context, from int64, max int, types []string) ([]identity.AdminEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.failAll {
		return nil, errors.New("keycloak down")
	}
	var out []identity.AdminEvent
	for _, e := range s.events {
		if e.Time >= from && slices.Contains(types, e.ResourceType) {
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b identity.AdminEvent) int { return int(a.Time - b.Time) })
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

func (s *source) ServiceAccountSubject(context.Context) (uuid.UUID, error) { return self, nil }

func (s *source) ClientIDOf(_ context.Context, id string) (string, error) {
	if id == formsUUID {
		return "forms", nil
	}
	return "", identity.ErrNotFound
}

func (s *source) ClientInfoOf(_ context.Context, clientID string) (identity.ClientInfo, error) {
	switch clientID {
	case "account-center-config":
		return identity.ClientInfo{ID: configClient, ServiceAccounts: true}, nil
	case "admin-cli":
		return identity.ClientInfo{ID: "a0000000-0000-0000-0000-00000000a0a0", Public: true}, nil
	case "login-only":
		return identity.ClientInfo{ID: "b0000000-0000-0000-0000-00000000b0b0"}, nil
	}
	return identity.ClientInfo{}, identity.ErrNotFound
}

func (s *source) GetGroup(_ context.Context, id string) (identity.Group, error) {
	if g, ok := s.groups[id]; ok {
		return g, nil
	}
	return identity.Group{}, identity.ErrNotFound
}

func (s *source) add(e identity.AdminEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

// notifier records what the reader told.
type notifier struct {
	mu      sync.Mutex
	members []identity.MembershipChange
	roles   []identity.GroupRolesChange
}

func (n *notifier) Notifies(identity.Group) bool { return true }
func (n *notifier) PrecheckFailed()              {}
func (n *notifier) RolesPrecheckFailed()         {}
func (n *notifier) MembershipChanged(_ context.Context, c identity.MembershipChange) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.members = append(n.members, c)
}
func (n *notifier) GroupRolesChanged(_ context.Context, c identity.GroupRolesChange) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.roles = append(n.roles, c)
}

// accounts records what a person would be told, once an event. It fails
// while err is set, or for the events of stuck.
type accounts struct {
	told  []string
	err   error
	stuck []string
	// asked, when set, is called for each event of stuck.
	asked func()
}

func (a *accounts) ConsoleChanged(_ context.Context, event string, person uuid.UUID, change identity.AccountChange, at time.Time) (bool, error) {
	if a.err != nil {
		return false, a.err
	}
	if slices.Contains(a.stuck, event) {
		if a.asked != nil {
			a.asked()
		}
		return false, errors.New("keycloak does not answer for this account")
	}
	if slices.ContainsFunc(a.told, func(told string) bool { return strings.HasPrefix(told, event+" ") }) {
		return true, nil
	}
	a.told = append(a.told, fmt.Sprint(event, " ", person, " ", change, " ", at.Format(time.RFC3339)))
	return false, nil
}

type fixture struct {
	src   *source
	store *consoleaudit.MemoryStore
	audit *teamaudit.Memory
	note  *notifier
	terms *notifier
	// automation and accounts are the settings the service is made with;
	// accounts nil is off.
	automation []string
	accounts   *accounts
	svc        *consoleaudit.Service
	now        time.Time
	logs       []string
}

// configClient is account-center-config's internal id: the confidential
// client whose service account reconciles the realm.
const configClient = "5b0e3c1a-1111-4222-8333-944455556666"

// restart is a new process over the same store and record: it remembers
// no event.
func (f *fixture) restart(t *testing.T) {
	t.Helper()
	cfg := consoleaudit.Config{
		Source: f.src, Store: f.store, Audit: f.audit, Membership: f.note, Terms: f.terms, Roles: f.note,
		AutomationClients: f.automation,
		Now:               func() time.Time { return f.now },
		Logf:              func(format string, args ...any) { f.logs = append(f.logs, fmt.Sprintf(format, args...)) },
	}
	if f.accounts != nil {
		cfg.Accounts = f.accounts
	}
	svc, err := consoleaudit.NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		src: &source{groups: map[string]identity.Group{
			ykID:   {ID: ykID, Name: "YK", Path: "/UYELER/YK"},
			weblab: {ID: weblab, Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"},
		}},
		store:      &consoleaudit.MemoryStore{},
		audit:      teamaudit.NewMemory(),
		note:       &notifier{},
		terms:      &notifier{},
		automation: []string{"account-center-config"},
		now:        start,
	}
	f.restart(t)
	// The first pass only sets the cursor.
	if err := f.svc.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.src.reads != 0 {
		t.Fatalf("the first pass read %d pages", f.src.reads)
	}
	return f
}

func (f *fixture) pass(t *testing.T) {
	t.Helper()
	f.now = f.now.Add(time.Minute)
	if err := f.svc.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func event(id string, at time.Time, resourceType, op, path, rep string, author uuid.UUID, authRealm string) identity.AdminEvent {
	return identity.AdminEvent{
		ID: id, Time: at.UnixMilli(), RealmID: clubRealm, AuthRealmID: authRealm, AuthUserID: author.String(),
		ResourceType: resourceType, OperationType: op, ResourcePath: path, Representation: rep,
	}
}

func TestFirstPassStartsFromNow(t *testing.T) {
	f := newFixture(t)
	// An event before the first pass is not read.
	f.src.add(event("old", start.Add(-time.Hour), "GROUP_MEMBERSHIP", "CREATE", "users/"+person.String()+"/groups/"+ykID, "", admin, masterRealm))
	f.pass(t)
	if rows := f.audit.Rows(); len(rows) != 0 {
		t.Fatalf("rows %d", len(rows))
	}
}

func TestPrivilegedMembershipFromTheMasterConsole(t *testing.T) {
	f := newFixture(t)
	at := start.Add(30 * time.Second)
	rep := `{"id":"` + ykID + `","name":"YK","path":"/UYELER/YK"}`
	f.src.add(event("e1", at, "GROUP_MEMBERSHIP", "CREATE", "users/"+person.String()+"/groups/"+ykID, rep, admin, masterRealm))
	f.pass(t)

	rows := f.audit.Rows()
	if len(rows) != 1 {
		t.Fatalf("rows %d", len(rows))
	}
	r := rows[0]
	if r.Action != teamaudit.ActionMemberAdd || r.Via != teamaudit.ViaConsole || r.Actor.Basis != teamaudit.BasisConsole ||
		r.Actor.ID != admin || r.Actor.Client != "keycloak:master" || r.GroupID != ykID || r.GroupPath != "/UYELER/YK" ||
		r.TargetUserID != person || r.Outcome != teamaudit.OutcomeOK || !r.OccurredAt.Equal(at.Truncate(time.Millisecond)) {
		t.Fatalf("row %+v", r)
	}
	if len(f.note.members) != 1 {
		t.Fatalf("membership notices %d", len(f.note.members))
	}
	m := f.note.members[0]
	if !m.Added || !m.Console || m.UserID != person || m.Group.Path != "/UYELER/YK" || m.ActorID != admin.String() || !m.At.Equal(r.OccurredAt) {
		t.Fatalf("notice %+v", m)
	}

	// The management terms hear of it too.
	if len(f.terms.members) != 1 || !f.terms.members[0].Added {
		t.Fatalf("terms %+v", f.terms.members)
	}
	// Read again from the start by a new process (a cursor lost, a
	// restart): the record knows the event; no second row, no second
	// notice.
	if err := f.store.Save(context.Background(), consoleaudit.Cursor{Time: start.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	f.pass(t)
	if len(f.audit.Rows()) != 1 || len(f.note.members) != 1 {
		t.Fatalf("read twice: rows %d, notices %d", len(f.audit.Rows()), len(f.note.members))
	}
	if !strings.Contains(f.svc.Prometheus(), `skylab_console_audit_events_total{outcome="duplicate"} 1`) {
		t.Fatal(f.svc.Prometheus())
	}
}

func TestCoresOwnWritesAndFailedEventsAreSkipped(t *testing.T) {
	f := newFixture(t)
	at := start.Add(time.Second)
	f.src.add(event("own", at, "GROUP_MEMBERSHIP", "CREATE", "users/"+person.String()+"/groups/"+weblab, "", self, clubRealm))
	failed := event("bad", at, "GROUP_MEMBERSHIP", "CREATE", "users/"+person.String()+"/groups/"+weblab, "", admin, clubRealm)
	failed.Error = "unknown_error"
	f.src.add(failed)
	f.pass(t)
	if len(f.audit.Rows()) != 0 || len(f.note.members) != 0 {
		t.Fatalf("rows %d, notices %d", len(f.audit.Rows()), len(f.note.members))
	}
	metrics := f.svc.Prometheus()
	for _, want := range []string{`outcome="skipped_self"} 1`, `outcome="skipped_error"} 1`} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("missing %s in\n%s", want, metrics)
		}
	}
}

// setAccounts turns the notice of a person's password and credentials on or
// off, as a restart with another setting does.
func (f *fixture) setAccounts(t *testing.T, a *accounts) {
	t.Helper()
	f.accounts = a
	f.restart(t)
	f.pass(t)
}

// passwordReset is an administrator's reset of person's password, now.
func (f *fixture) passwordReset(id string) {
	f.src.add(event(id, f.now, "USER", "ACTION", "users/"+person.String()+"/reset-password", "", admin, masterRealm))
}

func (f *fixture) wantTold(t *testing.T, a *accounts, want ...string) {
	t.Helper()
	var ids []string
	for _, told := range a.told {
		ids = append(ids, strings.Fields(told)[0])
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("told %q, want %q", a.told, want)
	}
}

func TestAPersonIsToldOfTheirPasswordAndCredentials(t *testing.T) {
	f := newFixture(t)
	a := &accounts{}
	f.setAccounts(t, a)
	at, who := f.now.Add(time.Second), "users/"+person.String()
	credential := "/credentials/99999999-0000-0000-0000-000000000009"
	add := func(id, op, path, credentialType string, author uuid.UUID) {
		e := event(id, at, "USER", op, path, "", author, clubRealm)
		e.CredentialType = credentialType
		f.src.add(e)
	}
	add("password", "ACTION", who+"/reset-password", "", admin)
	add("passkey", "ACTION", who+credential, "webauthn-passwordless", admin)
	add("codes", "ACTION", who+credential, "recovery-authn-codes", admin)
	add("unsaid", "ACTION", who+credential, "", admin)
	add("linked", "CREATE", who+"/federated-identity/OBS", "", admin)
	add("unlinked", "DELETE", who+"/federated-identity/OBS", "", admin)
	// The rest of an account's events are not of its credentials.
	add("opened", "CREATE", who, "", admin)
	add("deleted", "DELETE", who, "", admin)
	add("consent", "DELETE", who+"/consents/OBS", "", admin)
	add("mail", "ACTION", who+"/execute-actions-email", "", admin)
	add("logout", "ACTION", who+"/logout", "", admin)
	add("name", "UPDATE", who, "", admin)
	add("label", "ACTION", who+credential+"/userLabel", "", admin)
	add("changed", "UPDATE", who+credential, "", admin)
	add("nobody", "ACTION", "users/profile/reset-password", "", admin)
	// core's own write told the person already.
	add("own", "ACTION", who+"/reset-password", "", self)
	add("own-linked", "CREATE", who+"/federated-identity/OBS", "", self)
	add("own-unlinked", "DELETE", who+"/federated-identity/OBS", "", self)
	failed := event("failed", at, "USER", "ACTION", who+"/reset-password", "", admin, clubRealm)
	failed.Error = "unknown_error"
	f.src.add(failed)
	// A reconciler never changes a password: one that does is told.
	reconciler := event("reconciler", at, "USER", "ACTION", who+"/reset-password", "", admin, clubRealm)
	reconciler.AuthClientID = configClient
	f.src.add(reconciler)
	f.pass(t)
	f.pass(t)

	want := map[string]identity.AccountChange{
		"password": identity.AccountChangePassword, "passkey": identity.AccountChangePasskeyRemoved,
		"codes": identity.AccountChangeCredentialRemoved, "unsaid": identity.AccountChangeCredentialRemoved,
		"reconciler": identity.AccountChangePassword,
		"linked":     identity.AccountChangeIdentityLinked, "unlinked": identity.AccountChangeIdentityRemoved,
	}
	if len(a.told) != len(want) {
		t.Fatalf("told %q", a.told)
	}
	for _, told := range a.told {
		id := strings.Fields(told)[0]
		if told != fmt.Sprint(id, " ", person, " ", want[id], " ", at.Format(time.RFC3339)) {
			t.Errorf("told %q", told)
		}
	}
	if rows := f.audit.Rows(); len(rows) != 0 {
		t.Errorf("rows %+v", rows)
	}
	if metrics := f.svc.Prometheus(); !strings.Contains(metrics, `outcome="account_notice"} 7`) || !strings.Contains(metrics, `outcome="unsupported"} 9`) || !strings.Contains(metrics, `outcome="skipped_self"} 3`) {
		t.Error(metrics)
	}
	// The next process reads them again.
	f.restart(t)
	f.pass(t)
	if len(a.told) != len(want) {
		t.Fatalf("told again: %q", a.told)
	}
	for _, line := range f.logs {
		if strings.Contains(line, person.String()) || strings.Contains(line, "OBS") {
			t.Errorf("a log line names the person or the provider: %q", line)
		}
	}
}

// What happened before the notice was turned on is not told, however long
// the reader has stood still, nor what happened while it was off.
func TestOldAccountChangesAreNotTold(t *testing.T) {
	f := newFixture(t)
	f.passwordReset("never-on")
	f.now = f.now.Add(6 * time.Hour)
	f.passwordReset("just-before")
	f.pass(t)
	if types := f.svc.ResourceTypes(); slices.Contains(types, "USER") {
		t.Fatalf("off, it reads %v", types)
	}

	a := &accounts{}
	f.setAccounts(t, a)
	f.wantTold(t, a)
	// A restart does not move the moment it was turned on.
	f.passwordReset("on")
	f.restart(t)
	f.pass(t)
	f.wantTold(t, a, "on")

	f.setAccounts(t, nil)
	f.passwordReset("off")
	f.pass(t)
	f.setAccounts(t, a)
	f.passwordReset("on-again")
	f.pass(t)
	f.wantTold(t, a, "on", "on-again")
}

// The moment it is turned on is kept before Keycloak is read.
func TestTurnedOnWhileKeycloakIsDown(t *testing.T) {
	f := newFixture(t)
	f.accounts = &accounts{}
	f.restart(t)
	f.src.failAll = true
	f.now = f.now.Add(time.Minute)
	if err := f.svc.Pass(context.Background()); err == nil {
		t.Fatal("a pass without Keycloak")
	}
	f.now = f.now.Add(time.Minute)
	f.passwordReset("meanwhile")
	f.src.failAll = false
	f.pass(t)
	f.wantTold(t, f.accounts, "meanwhile")
}

func TestAPersonWhoCannotBeToldIsReadAgain(t *testing.T) {
	f := newFixture(t)
	a := &accounts{}
	f.setAccounts(t, a)
	f.passwordReset("e1")
	a.err = errors.New("no database")
	f.now = f.now.Add(time.Minute)
	if err := f.svc.Pass(context.Background()); err == nil {
		t.Fatal("the pass went on")
	}
	a.err = nil
	f.restart(t)
	f.pass(t)
	f.wantTold(t, a, "e1")
	// The next process reads it once more.
	f.restart(t)
	f.pass(t)
	f.wantTold(t, a, "e1")
	if metrics := f.svc.Prometheus(); !strings.Contains(metrics, `outcome="account_notice"} 0`) || !strings.Contains(metrics, `outcome="duplicate"} 1`) {
		t.Error(metrics)
	}
}

// ykMember is an administrator's addition of person to YK, now.
func (f *fixture) ykMember(id string) {
	f.src.add(event(id, f.now, "GROUP_MEMBERSHIP", "CREATE", "users/"+person.String()+"/groups/"+ykID, `{"id":"`+ykID+`","name":"YK","path":"/UYELER/YK"}`, admin, masterRealm))
}

// failingPass is a pass a minute later that must fail.
func (f *fixture) failingPass(t *testing.T) {
	t.Helper()
	f.now = f.now.Add(time.Minute)
	if err := f.svc.Pass(context.Background()); err == nil {
		t.Fatal("the pass did not say that a person waits")
	}
}

func (f *fixture) wantRecorded(t *testing.T, n int) {
	t.Helper()
	if rows := f.audit.Rows(); len(rows) != n || len(f.note.members) != n {
		t.Fatalf("rows %d, notices %d, want %d", len(rows), len(f.note.members), n)
	}
}

// A person who cannot be told holds back nothing but themselves: not the
// record, not the privilege notice, not the next person. They are told when
// they can be, by another process too.
func TestAPersonWhoCannotBeToldDoesNotStopTheRecord(t *testing.T) {
	f := newFixture(t)
	a := &accounts{stuck: []string{"stuck"}}
	f.setAccounts(t, a)
	f.passwordReset("stuck")
	f.ykMember("yk-1")
	f.passwordReset("next")
	f.failingPass(t)
	f.wantRecorded(t, 1)
	f.wantTold(t, a, "next")
	for range 60 {
		f.failingPass(t)
	}
	f.ykMember("yk-2")
	f.failingPass(t)
	f.restart(t)
	f.failingPass(t)
	f.wantRecorded(t, 2)
	f.wantTold(t, a, "next")

	a.stuck = nil
	f.restart(t)
	f.pass(t)
	f.wantTold(t, a, "next", "stuck")
	f.wantRecorded(t, 2)
	// Nobody waits: the cursor is at the last event again.
	if c, _, err := f.store.Load(t.Context()); err != nil || c.Time != f.src.events[len(f.src.events)-1].Time {
		t.Fatalf("cursor %+v, %v", c, err)
	}
}

// Whoever waits is told though the admin events cannot be read.
func TestAPersonWhoWaitsIsToldWhileTheEventsCannotBeRead(t *testing.T) {
	f := newFixture(t)
	a := &accounts{stuck: []string{"stuck"}}
	f.setAccounts(t, a)
	f.passwordReset("stuck")
	f.failingPass(t)
	a.stuck, f.src.failAll = nil, true
	f.failingPass(t)
	f.wantTold(t, a, "stuck")
}

// People whose accounts take up the whole pass do not come first in every
// pass: the ones behind them are told in the next.
func TestAPassUsedUpGoesOnWithWhoeverWasNotReached(t *testing.T) {
	f := newFixture(t)
	a := &accounts{stuck: []string{"s1", "s2", "s3", "s4"}}
	f.setAccounts(t, a)
	for _, id := range append(slices.Clone(a.stuck), "next") {
		f.passwordReset(id)
	}
	for range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		asked := 0
		a.asked = func() {
			if asked++; asked == len(a.stuck) {
				cancel()
			}
		}
		f.now = f.now.Add(time.Minute)
		if err := f.svc.Pass(ctx); err == nil {
			t.Fatal("the pass did not say that people wait")
		}
		cancel()
	}
	f.wantTold(t, a, "next")
}

// More account events than a pass reads, after a person who waits or within
// the overlap, do not keep the reader from what comes after them.
func TestMoreAccountEventsThanAPassReads(t *testing.T) {
	const many = 2*consoleaudit.MaxPages*consoleaudit.PageSize + 50
	for name, tc := range map[string]struct {
		apart time.Duration
		stuck bool
	}{
		"within the overlap":   {apart: time.Millisecond},
		"while a person waits": {apart: 10 * time.Second, stuck: true},
		"both":                 {apart: time.Millisecond, stuck: true},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restart %t", name, restart), func(t *testing.T) {
				f := newFixture(t)
				a := &accounts{}
				f.setAccounts(t, a)
				if tc.stuck {
					a.stuck = []string{"stuck"}
					f.passwordReset("stuck")
				}
				for i := range many {
					f.now = f.now.Add(tc.apart)
					f.src.add(event(fmt.Sprint("login-", i), f.now, "USER", "UPDATE", "users/"+person.String(), "", admin, clubRealm))
				}
				f.ykMember("yk")
				pass := f.pass
				if tc.stuck {
					pass = f.failingPass
				}
				pass(t)
				if restart {
					f.restart(t)
				}
				for range 3 {
					pass(t)
				}
				f.wantRecorded(t, 1)
				reads := f.src.reads
				pass(t)
				if tc.apart > time.Second && f.src.reads != reads+1 {
					t.Fatalf("a quiet pass read %d pages", f.src.reads-reads)
				}
			})
		}
	}
}

func TestGroupRoleMappingFromTheClubRealm(t *testing.T) {
	f := newFixture(t)
	rep := `[{"id":"r1","name":"admin","clientRole":true,"containerId":"` + formsUUID + `"}]`
	f.src.add(event("e1", start.Add(time.Second), "CLIENT_ROLE_MAPPING", "CREATE", "groups/"+weblab+"/role-mappings/clients/"+formsUUID, rep, admin, clubRealm))
	f.src.add(event("e2", start.Add(2*time.Second), "REALM_ROLE_MAPPING", "DELETE", "groups/"+weblab+"/role-mappings/realm", `[{"name":"USER","clientRole":false}]`, admin, clubRealm))
	f.pass(t)

	rows := f.audit.Rows()
	if len(rows) != 2 {
		t.Fatalf("rows %d", len(rows))
	}
	if r := rows[0]; r.Action != teamaudit.ActionGroupRoles || r.Actor.Client != "keycloak:realm" || r.After == nil ||
		!slices.Equal(r.After.Roles, []string{"forms:admin"}) || r.After.Operation != "CREATE" || r.Before != nil {
		t.Fatalf("added %+v %+v", r, r.After)
	}
	if r := rows[1]; r.Before == nil || !slices.Equal(r.Before.Roles, []string{":USER"}) || r.After != nil {
		t.Fatalf("removed %+v", r)
	}
	if len(f.note.roles) != 2 || !f.note.roles[0].Console || f.note.roles[0].Added[0] != (identity.ClientRole{ClientID: "forms", Role: "admin"}) ||
		f.note.roles[1].Removed[0] != (identity.ClientRole{Role: "USER"}) {
		t.Fatalf("notices %+v", f.note.roles)
	}
}

func TestDirectUserRoleIsRecordedAndWarned(t *testing.T) {
	f := newFixture(t)
	rep := `[{"name":"realm-admin","clientRole":true}]`
	f.src.add(event("e1", start.Add(time.Second), "CLIENT_ROLE_MAPPING", "CREATE", "users/"+person.String()+"/role-mappings/clients/"+formsUUID, rep, admin, masterRealm))
	f.pass(t)
	rows := f.audit.Rows()
	if len(rows) != 1 || rows[0].Action != teamaudit.ActionUserRoles || rows[0].TargetUserID != person || rows[0].GroupPath != "" ||
		!slices.Equal(rows[0].After.Roles, []string{"forms:realm-admin"}) {
		t.Fatalf("rows %+v", rows)
	}
	if len(f.note.roles) != 0 || len(f.note.members) != 0 {
		t.Fatal("a direct role went to the Group notice")
	}
	if !slices.ContainsFunc(f.logs, func(l string) bool { return strings.Contains(l, "WARN a role was mapped to a person directly") }) {
		t.Fatalf("logs %q", f.logs)
	}
	for _, l := range f.logs {
		if strings.Contains(l, person.String()) {
			t.Fatalf("a log line names the person: %q", l)
		}
	}
}

func TestKeycloakConfigurationChanges(t *testing.T) {
	f := newFixture(t)
	f.src.add(event("c1", start.Add(time.Second), "CLIENT", "UPDATE", "clients/"+formsUUID, `{"clientId":"forms","secret":"**********"}`, admin, masterRealm))
	f.src.add(event("c2", start.Add(2*time.Second), "CLIENT_ROLE", "CREATE", "clients/"+formsUUID+"/roles/form:manage/composites",
		`[{"name":"manage-users","clientRole":true,"containerId":"unknown"},{"name":"ADMIN","clientRole":false}]`, admin, masterRealm))
	f.src.add(event("c3", start.Add(3*time.Second), "GROUP", "CREATE", "groups/"+weblab+"/children", `{"id":"eeeeeeee-0000-0000-0000-000000000005","name":"YENI","path":"/UYELER/ARGE/WEBLAB/YENI"}`, admin, masterRealm))
	f.src.add(event("c4", start.Add(4*time.Second), "GROUP", "DELETE", "groups/ffffffff-0000-0000-0000-000000000006", "", admin, masterRealm))
	f.pass(t)
	rows := f.audit.Rows()
	if len(rows) != 4 {
		t.Fatalf("rows %d", len(rows))
	}
	if r := rows[0]; r.Action != teamaudit.ActionKeycloakClient || r.After.Client != "forms" || r.After.ID != formsUUID || r.GroupPath != "" {
		t.Fatalf("client %+v", r.After)
	}
	if r := rows[1]; r.Action != teamaudit.ActionKeycloakRole || r.After.Client != "forms" || r.After.Role != "form:manage" ||
		!slices.Equal(r.After.Composites, []string{":ADMIN", "?:manage-users"}) {
		t.Fatalf("role %+v", r.After)
	}
	if r := rows[2]; r.Action != teamaudit.ActionTeamCreate || r.GroupID != "eeeeeeee-0000-0000-0000-000000000005" || r.GroupPath != "/UYELER/ARGE/WEBLAB/YENI" {
		t.Fatalf("group create %+v", r)
	}
	if r := rows[3]; r.Action != teamaudit.ActionTeamDelete || r.GroupPath != "/" {
		t.Fatalf("group delete %+v", r)
	}
	if len(f.note.members)+len(f.note.roles) != 0 {
		t.Fatal("a configuration change was told")
	}
}

func TestAWriteThatFailsIsReadAgain(t *testing.T) {
	f := newFixture(t)
	rep := `{"id":"` + weblab + `","path":"/UYELER/ARGE/WEBLAB"}`
	f.src.add(event("e1", start.Add(time.Second), "GROUP_MEMBERSHIP", "DELETE", "users/"+person.String()+"/groups/"+weblab, rep, admin, clubRealm))
	f.audit.SetUnavailable(true)
	f.now = f.now.Add(time.Minute)
	if err := f.svc.Pass(context.Background()); err == nil {
		t.Fatal("a pass whose row could not be written succeeded")
	}
	f.audit.SetUnavailable(false)
	f.pass(t)
	rows := f.audit.Rows()
	if len(rows) != 1 || rows[0].Action != teamaudit.ActionMemberRemove || len(f.note.members) != 1 || f.note.members[0].Added {
		t.Fatalf("rows %+v, notices %+v", rows, f.note.members)
	}
}

func TestKeycloakDownKeepsTheCursor(t *testing.T) {
	f := newFixture(t)
	before, _, _ := f.store.Load(context.Background())
	f.src.failAll = true
	f.now = f.now.Add(time.Minute)
	if err := f.svc.Pass(context.Background()); err == nil {
		t.Fatal("no error")
	}
	after, _, _ := f.store.Load(context.Background())
	if after.Time != before.Time {
		t.Fatalf("cursor moved %d → %d", before.Time, after.Time)
	}
	if !strings.Contains(f.svc.Prometheus(), `skylab_console_audit_pass_total{outcome="failed"} 1`) {
		t.Fatal(f.svc.Prometheus())
	}
}

func TestAnOldCursorIsAGap(t *testing.T) {
	f := newFixture(t)
	f.now = f.now.Add(31 * 24 * time.Hour)
	if err := f.svc.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.svc.Prometheus(), "skylab_console_audit_gap_total 1") {
		t.Fatal(f.svc.Prometheus())
	}
}

func TestManyEventsAreReadPageByPage(t *testing.T) {
	f := newFixture(t)
	n := consoleaudit.PageSize + 50
	for i := range n {
		// Two events a millisecond: the cursor keeps the ids of its last one.
		at := start.Add(time.Duration(i/2) * time.Millisecond).Add(time.Second)
		f.src.add(event(fmt.Sprintf("e%03d", i), at, "CLIENT", "UPDATE", "clients/"+formsUUID, "", admin, clubRealm))
	}
	f.pass(t)
	if got := len(f.audit.Rows()); got != n {
		t.Fatalf("rows %d, want %d", got, n)
	}
	f.pass(t)
	if got := len(f.audit.Rows()); got != n {
		t.Fatalf("second pass wrote again: rows %d", got)
	}
}

func TestAnotherCoreHoldsTheLock(t *testing.T) {
	f := newFixture(t)
	f.src.add(event("e1", start.Add(time.Second), "CLIENT", "UPDATE", "clients/"+formsUUID, "", admin, clubRealm))
	err := f.store.Locked(context.Background(), func(ctx context.Context) error {
		f.pass(t)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.audit.Rows()) != 0 {
		t.Fatal("a locked pass read")
	}
	if !strings.Contains(f.svc.Prometheus(), `skylab_console_audit_pass_total{outcome="locked"} 1`) {
		t.Fatal(f.svc.Prometheus())
	}
}

// Keycloak stamps an event before its transaction commits: one that
// commits after a later event was read appears behind the cursor. Each
// pass reads the last two minutes again; the event is recorded and told
// once, however often it is read.
func TestAnEventCommittedLateIsRead(t *testing.T) {
	f := newFixture(t)
	f.src.add(event("later", start.Add(50*time.Second), "CLIENT", "UPDATE", "clients/"+formsUUID, "", admin, clubRealm))
	f.pass(t)
	rep := `{"id":"` + ykID + `","path":"/UYELER/YK"}`
	f.src.add(event("earlier", start.Add(10*time.Second), "GROUP_MEMBERSHIP", "CREATE", "users/"+person.String()+"/groups/"+ykID, rep, admin, masterRealm))
	f.pass(t)
	f.pass(t)
	if len(f.audit.Rows()) != 2 || len(f.note.members) != 1 {
		t.Fatalf("rows %d, notices %d", len(f.audit.Rows()), len(f.note.members))
	}
	// A new process reads the window again: the record says duplicate.
	f.restart(t)
	f.pass(t)
	if len(f.audit.Rows()) != 2 || len(f.note.members) != 1 {
		t.Fatalf("after a restart: rows %d, notices %d", len(f.audit.Rows()), len(f.note.members))
	}
	if !strings.Contains(f.svc.Prometheus(), `skylab_console_audit_events_total{outcome="duplicate"} 2`) {
		t.Fatal(f.svc.Prometheus())
	}
}

// The realm's reconciler (account-center-config's service account) is
// recorded apart and sends no mail; the management terms still hear of a
// membership. admin-cli (people sign in through it) stays the console's.
func TestReconcilerChangesAreRecordedWithoutMail(t *testing.T) {
	f := newFixture(t)
	membership := event("r1", start.Add(time.Second), "GROUP_MEMBERSHIP", "CREATE", "users/"+person.String()+"/groups/"+ykID, `{"id":"`+ykID+`","path":"/UYELER/YK"}`, admin, masterRealm)
	membership.AuthClientID = configClient
	roles := event("r2", start.Add(2*time.Second), "CLIENT_ROLE_MAPPING", "CREATE", "groups/"+weblab+"/role-mappings/clients/"+formsUUID, `[{"name":"admin","clientRole":true,"containerId":"`+formsUUID+`"}]`, admin, masterRealm)
	roles.AuthClientID = configClient
	direct := event("r3", start.Add(3*time.Second), "CLIENT_ROLE_MAPPING", "CREATE", "users/"+self.String()+"/role-mappings/clients/"+formsUUID, `[{"name":"admin","clientRole":true,"containerId":"`+formsUUID+`"}]`, admin, masterRealm)
	direct.AuthClientID = configClient
	console := event("c1", start.Add(4*time.Second), "CLIENT_ROLE_MAPPING", "CREATE", "groups/"+weblab+"/role-mappings/clients/"+formsUUID, `[{"name":"admin","clientRole":true,"containerId":"`+formsUUID+`"}]`, admin, masterRealm)
	console.AuthClientID = "77777777-0000-0000-0000-00000000c0c0"
	for _, e := range []identity.AdminEvent{membership, roles, direct, console} {
		f.src.add(e)
	}
	f.pass(t)
	rows := f.audit.Rows()
	if len(rows) != 4 {
		t.Fatalf("rows %d", len(rows))
	}
	for _, r := range rows[:3] {
		if r.Actor.Client != "keycloak:reconcile" || r.Via != teamaudit.ViaConsole {
			t.Fatalf("reconciler row %+v", r)
		}
	}
	if rows[3].Actor.Client != "keycloak:master" {
		t.Fatalf("console row %+v", rows[3])
	}
	if len(f.note.members) != 0 || len(f.note.roles) != 1 {
		t.Fatalf("mail notices: members %d, roles %d", len(f.note.members), len(f.note.roles))
	}
	if len(f.terms.members) != 1 {
		t.Fatalf("terms %+v", f.terms.members)
	}
	if slices.ContainsFunc(f.logs, func(l string) bool { return strings.Contains(l, "directly") }) {
		t.Fatalf("a reconciler's service account role was warned: %q", f.logs)
	}
}

// An automation client Keycloak does not know stops the reader before it
// reads anything: a reconciler's changes are never mailed by mistake.
func TestAnUnknownAutomationClientReadsNothing(t *testing.T) {
	f := newFixture(t)
	f.automation = []string{"no-such-client"}
	f.restart(t)
	f.src.add(event("e1", start.Add(time.Second), "CLIENT", "UPDATE", "clients/"+formsUUID, "", admin, clubRealm))
	f.now = f.now.Add(time.Minute)
	if err := f.svc.Pass(context.Background()); err == nil || !strings.Contains(err.Error(), "no-such-client") {
		t.Fatalf("pass: %v", err)
	}
	if len(f.audit.Rows()) != 0 {
		t.Fatal("rows written")
	}
}

// Only a confidential client with a service account may be a reconciler:
// a public one (people sign in through it) or one without a service
// account stops the reader before it reads.
func TestAutomationClientMustBeAConfidentialServiceAccount(t *testing.T) {
	for _, client := range []string{"admin-cli", "login-only"} {
		f := newFixture(t)
		f.automation = []string{client}
		f.restart(t)
		f.src.add(event("e1", start.Add(time.Second), "CLIENT", "UPDATE", "clients/"+formsUUID, "", admin, clubRealm))
		f.now = f.now.Add(time.Minute)
		if err := f.svc.Pass(context.Background()); err == nil || !strings.Contains(err.Error(), "not a confidential client") {
			t.Fatalf("%s: %v", client, err)
		}
		if len(f.audit.Rows()) != 0 {
			t.Fatalf("%s: rows written", client)
		}
	}
}
