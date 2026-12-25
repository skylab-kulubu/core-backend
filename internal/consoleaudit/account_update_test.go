package consoleaudit_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/consoleaudit"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// updateFixture is a reader that tells people of their accounts' changes.
func updateFixture(t *testing.T) (*fixture, *accounts) {
	t.Helper()
	f := newFixture(t)
	f.src.passwords, f.src.own = map[uuid.UUID]time.Time{}, map[uuid.UUID]time.Time{}
	a := &accounts{}
	f.setAccounts(t, a)
	return f, a
}

// updated is author's update of who's account at that time.
func (f *fixture) updated(id string, who uuid.UUID, at time.Time, author uuid.UUID) {
	f.src.add(event(id, at, "USER", "UPDATE", "users/"+who.String(), "", author, masterRealm))
}

func (f *fixture) reset(id string, at time.Time, author uuid.UUID) {
	f.src.add(event(id, at, "USER", "ACTION", "users/"+person.String()+"/reset-password", "", author, masterRealm))
}

func TestAnUpdateThatSetThePasswordIsTold(t *testing.T) {
	const window = consoleaudit.PasswordWindow
	for name, tc := range map[string]struct {
		// before is how long before the update the password was set.
		before time.Duration
		none   bool
		told   bool
	}{
		"at the same millisecond": {before: 0, told: true},
		"a moment before":         {before: 7 * time.Millisecond, told: true},
		"at the window's edge":    {before: window, told: true},
		"past the window":         {before: window + time.Millisecond},
		"long before":             {before: 90 * 24 * time.Hour},
		"after the update":        {before: -time.Millisecond},
		"an account without one":  {none: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := updateFixture(t)
			at := f.now.Add(time.Second)
			f.updated("update", person, at, admin)
			if !tc.none {
				f.src.passwords[person] = at.Add(-tc.before)
			}
			f.pass(t)
			f.pass(t)
			if !tc.told {
				f.wantTold(t, a)
				if m := f.svc.Prometheus(); !strings.Contains(m, `outcome="unsupported"} 1`) {
					t.Error(m)
				}
				return
			}
			want := fmt.Sprint("update ", person, " ", identity.AccountChangePassword, " ", at.Format(time.RFC3339))
			if len(a.told) != 1 || a.told[0] != want {
				t.Fatalf("told %q, want %q", a.told, want)
			}
			// Another process reads the event again.
			f.restart(t)
			f.pass(t)
			f.wantTold(t, a, "update")
			if rows := f.audit.Rows(); len(rows) != 0 {
				t.Errorf("rows %+v", rows)
			}
		})
	}
}

// One password is told once, whatever else happened to the account at that
// moment, and by a process that starts in between too.
func TestOnePasswordIsToldOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		make func(f *fixture, at time.Time)
		told []string
	}{
		"a reset, then an update": {func(f *fixture, at time.Time) {
			f.reset("reset", at.Add(5*time.Millisecond), admin)
			f.updated("update", person, at.Add(time.Second), admin)
		}, []string{"reset"}},
		"core's reset, then an update": {func(f *fixture, at time.Time) {
			f.reset("own", at.Add(5*time.Millisecond), self)
			f.updated("update", person, at.Add(time.Second), admin)
		}, nil},
		"two updates": {func(f *fixture, at time.Time) {
			f.updated("first", person, at.Add(5*time.Millisecond), admin)
			f.updated("second", person, at.Add(time.Second), admin)
		}, []string{"first"}},
		"two updates of one millisecond": {func(f *fixture, at time.Time) {
			f.updated("b", person, at, admin)
			f.updated("a", person, at, admin)
		}, []string{"a"}},
		"a reset and an update of one millisecond": {func(f *fixture, at time.Time) {
			f.updated("a-update", person, at, admin)
			f.reset("reset", at, admin)
		}, []string{"reset"}},
		"core's update before it": {func(f *fixture, at time.Time) {
			f.updated("own", person, at.Add(time.Millisecond), self)
			f.updated("update", person, at.Add(5*time.Millisecond), admin)
		}, []string{"update"}},
		"an update before the password": {func(f *fixture, at time.Time) {
			f.updated("before", person, at.Add(-time.Second), admin)
			f.updated("update", person, at.Add(5*time.Millisecond), admin)
		}, []string{"update"}},
		"another person's reset": {func(f *fixture, at time.Time) {
			f.src.add(event("reset", at, "USER", "ACTION", "users/"+admin.String()+"/reset-password", "", self, masterRealm))
			f.updated("update", person, at.Add(5*time.Millisecond), admin)
		}, []string{"update"}},
		"the person's own change": {func(f *fixture, at time.Time) {
			f.src.own[person] = at.Add(3 * time.Millisecond)
			f.updated("update", person, at.Add(time.Second), admin)
		}, nil},
		"the person's change of another day": {func(f *fixture, at time.Time) {
			f.src.own[person] = at.Add(-24 * time.Hour)
			f.updated("update", person, at.Add(time.Second), admin)
		}, []string{"update"}},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := updateFixture(t)
			at := f.now.Add(time.Second)
			f.src.passwords[person] = at
			tc.make(f, at)
			for range 2 {
				f.pass(t)
				f.wantTold(t, a, tc.told...)
				f.restart(t)
			}
		})
	}
}

// A process that starts while the overlap begins between what set the password
// and a later update knows both all the same.
func TestOnePasswordIsToldOnceWhereverTheOverlapBegins(t *testing.T) {
	const reach = consoleaudit.Overlap + consoleaudit.PasswordWindow
	for name, tc := range map[string]struct {
		set  func(f *fixture, at time.Time)
		told []string
	}{
		"a reset":      {func(f *fixture, at time.Time) { f.reset("set", at, admin) }, []string{"set"}},
		"core's reset": {func(f *fixture, at time.Time) { f.reset("set", at, self) }, nil},
		"an update":    {func(f *fixture, at time.Time) { f.updated("set", person, at, admin) }, []string{"set"}},
	} {
		t.Run(name, func(t *testing.T) {
			for since := consoleaudit.Overlap - time.Second; since <= reach+consoleaudit.PasswordWindow+time.Second; since += time.Second {
				f, a := updateFixture(t)
				at := f.now.Add(time.Second)
				f.src.passwords[person] = at
				tc.set(f, at)
				f.updated("near", person, at.Add(5*time.Second), admin)
				f.updated("edge", person, at.Add(consoleaudit.PasswordWindow), admin)
				f.pass(t)
				f.wantTold(t, a, tc.told...)
				// The last event read, which the overlap counts from.
				f.now = at.Add(since)
				f.ykMember("yk")
				f.pass(t)
				f.restart(t)
				f.pass(t)
				f.wantTold(t, a, tc.told...)
				f.wantRecorded(t, 1)
			}
		})
	}
}

// An account closed since then has nobody to tell, and keeps nothing waiting.
func TestAnUpdateOfAnAccountThatIsGoneIsLetGo(t *testing.T) {
	f, a := updateFixture(t)
	f.src.checkErr = fmt.Errorf("the account: %w", identity.ErrNotFound)
	f.updated("update", person, f.now, admin)
	f.pass(t)
	f.pass(t)
	f.wantTold(t, a)
	if len(f.src.checked) != 1 {
		t.Errorf("read %d times", len(f.src.checked))
	}
	if m := f.svc.Prometheus(); !strings.Contains(m, `outcome="unsupported"} 1`) || !strings.Contains(m, "updates_waiting 0\n") {
		t.Error(m)
	}
}

// An update is looked at once it is as old as the window, by core's clock,
// which may differ from Keycloak's.
func TestAnUpdateIsLookedAtOnceItHasSettled(t *testing.T) {
	for name, skew := range map[string]time.Duration{
		"one clock": 0, "keycloak ahead": 3 * time.Second, "keycloak behind": -3 * time.Second,
	} {
		t.Run(name, func(t *testing.T) {
			f, a := updateFixture(t)
			at := f.now.Add(59 * time.Second).Add(skew)
			f.updated("update", person, at, admin)
			f.src.passwords[person] = at.Add(-time.Millisecond)
			// The pass is no failed one.
			f.pass(t)
			f.wantTold(t, a)
			if len(f.src.checked) != 0 {
				t.Fatalf("read %v", f.src.checked)
			}
			// A process that starts now reads it as well.
			f.restart(t)
			f.pass(t)
			f.wantTold(t, a, "update")
		})
	}
}

// What cannot be read of one person waits and keeps nothing else back; it is
// told once it can be, by another process too.
func TestAnUpdateThatCannotBeLookedAtWaits(t *testing.T) {
	for name, fail := range map[string]func(*source, error){
		"the credentials":     func(s *source, err error) { s.checkErr, s.unread = err, []uuid.UUID{person} },
		"the person's events": func(s *source, err error) { s.ownErr = err },
	} {
		t.Run(name, func(t *testing.T) {
			f, a := updateFixture(t)
			fail(f.src, errors.New("keycloak answers 503"))
			f.updated("stuck", person, f.now, admin)
			f.src.passwords[person] = f.now
			f.ykMember("yk")
			f.src.add(event("reset", f.now, "USER", "ACTION", "users/"+admin.String()+"/reset-password", "", admin, masterRealm))
			f.pass(t)
			f.wantRecorded(t, 1)
			f.wantTold(t, a, "reset")
			// It is a measure of its own, and no failed pass.
			if m := f.svc.Prometheus(); !strings.Contains(m, "updates_waiting 1\n") || !strings.Contains(m, `outcome="write_failed"} 0`) {
				t.Error(m)
			}
			if !slices.ContainsFunc(f.logs, func(line string) bool {
				return strings.Contains(line, "WARN 1 update(s)") && strings.Contains(line, "503")
			}) {
				t.Errorf("logs %q", f.logs)
			}
			f.pass(t)
			f.restart(t)
			f.pass(t)
			fail(f.src, nil)
			f.pass(t)
			f.wantTold(t, a, "reset", "stuck")
			if m := f.svc.Prometheus(); !strings.Contains(m, "updates_waiting 0\n") {
				t.Error(m)
			}
			f.wantRecorded(t, 1)
			for _, line := range f.logs {
				if strings.Contains(line, person.String()) {
					t.Errorf("a log line names the person: %q", line)
				}
			}
		})
	}
}

// What else set the password is known however long an update waits.
func TestAnUpdateThatWaitedIsNotToldForAReset(t *testing.T) {
	f, a := updateFixture(t)
	f.src.checkErr = errors.New("timeout")
	f.src.passwords[person] = f.now
	f.reset("own", f.now, self)
	f.updated("update", person, f.now.Add(time.Second), admin)
	for i := range 10 {
		f.pass(t)
		f.updated(fmt.Sprint("other", i), admin, f.now, self)
	}
	f.src.checkErr = nil
	f.pass(t)
	f.wantTold(t, a)
}

// A Keycloak that answers nothing costs a pass MaxFailedChecks reads; whoever
// cannot be read does not come first in the next.
func TestFailedLooksArePutOffAfterAFew(t *testing.T) {
	f, a := updateFixture(t)
	f.src.checkErr = errors.New("timeout")
	for i := range 3 * consoleaudit.MaxFailedChecks {
		who := uuid.New()
		if i < consoleaudit.MaxFailedChecks {
			f.src.unread = append(f.src.unread, who)
		}
		f.src.passwords[who] = f.now
		f.updated(fmt.Sprint("u", i), who, f.now, admin)
	}
	f.pass(t)
	if len(f.src.checked) != consoleaudit.MaxFailedChecks {
		t.Fatalf("read %d people's credentials", len(f.src.checked))
	}
	f.wantTold(t, a)
	f.pass(t)
	if len(a.told) != 2*consoleaudit.MaxFailedChecks {
		t.Fatalf("told %q", a.told)
	}
}

// An update nobody could look at for a day is let go, counted and logged.
func TestAnUpdateNotLookedAtForADayIsLetGo(t *testing.T) {
	f, a := updateFixture(t)
	f.src.checkErr = errors.New("timeout")
	f.src.passwords[person] = f.now
	f.updated("update", person, f.now, admin)
	f.pass(t)
	f.now = f.now.Add(24 * time.Hour)
	f.src.checkErr = nil
	f.pass(t)
	f.wantTold(t, a)
	if m := f.svc.Prometheus(); !strings.Contains(m, `outcome="unchecked"} 1`) {
		t.Error(m)
	}
	if !slices.ContainsFunc(f.logs, func(line string) bool { return strings.Contains(line, "WARN 1 update(s)") }) {
		t.Errorf("logs %q", f.logs)
	}
}

// Work on many accounts at once reads each person once, and so many a pass.
func TestManyUpdatesAreLookedAtAFewAPass(t *testing.T) {
	f, a := updateFixture(t)
	const people = 2*consoleaudit.MaxPasswordChecks + 5
	for i := range people {
		who, at := uuid.New(), f.now.Add(time.Duration(i)*time.Millisecond)
		for n := range 3 {
			f.updated(fmt.Sprintf("u%d-%d", i, n), who, at.Add(time.Duration(n)*5*time.Second), admin)
		}
		// core's own updates are not looked at.
		f.updated(fmt.Sprint("own", i), uuid.New(), at, self)
	}
	f.src.passwords[person] = f.now.Add(12 * time.Second)
	f.updated("last", person, f.now.Add(12*time.Second), admin)
	f.reset("reset", f.now.Add(13*time.Second), admin)
	for pass, want := range []int{consoleaudit.MaxPasswordChecks, 2 * consoleaudit.MaxPasswordChecks, people + 1, people + 1} {
		f.pass(t)
		if len(f.src.checked) != want {
			t.Fatalf("pass %d: read %d people's credentials, want %d", pass, len(f.src.checked), want)
		}
		// What needs no look does not wait for the others.
		if len(a.told) == 0 || !strings.HasPrefix(a.told[0], "reset ") {
			t.Fatalf("pass %d: told %q", pass, a.told)
		}
	}
	f.wantTold(t, a, "reset", "last")
	if c, _, err := f.store.Load(t.Context()); err != nil || c.Time != f.now.Add(-4*time.Minute).Add(13*time.Second).UnixMilli() {
		t.Fatalf("cursor %+v, %v", c, err)
	}
}

func TestUpdatesAreNotLookedAtWhileNobodyIsTold(t *testing.T) {
	f, _ := updateFixture(t)
	f.setAccounts(t, nil)
	f.src.passwords[person] = f.now
	f.updated("update", person, f.now, admin)
	f.pass(t)
	if len(f.src.checked) != 0 {
		t.Fatalf("read %v", f.src.checked)
	}
}
