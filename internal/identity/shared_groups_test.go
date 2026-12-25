package identity_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// slowRealm lists the realm's Groups after takes, or as answer says.
type slowRealm struct {
	*identity.Memory
	n      atomic.Int32
	takes  time.Duration
	answer func() error
}

func (r *slowRealm) ListGroups(ctx context.Context) ([]identity.Group, error) {
	r.n.Add(1)
	groups, err := r.Memory.ListGroups(ctx)
	select {
	case <-time.After(r.takes):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if r.answer != nil {
		err = r.answer()
	}
	return groups, err
}

// The read of the realm's Groups is nobody's: a caller's limit ends its wait
// alone, callers share one read, and only a good answer is kept.
func TestSharedGroupsRead(t *testing.T) {
	t.Parallel()
	m, ids := teamsRealm(t)
	web := ids["/UYELER/ARGE/WEBLAB"]
	type setup struct {
		realm *slowRealm
		d     *identity.TeamDelegation
		stop  context.CancelFunc
		log   *logLines
	}
	run := func(name string, takes time.Duration, f func(*testing.T, setup)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base, stop := context.WithCancel(context.Background())
				defer stop()
				realm := &slowRealm{Memory: m, takes: takes}
				log := &logLines{}
				f(t, setup{realm, identity.NewTeamDelegation(onPolicy(), realm, realm,
					identity.TeamDelegationOptions{Base: base, Logf: log.add}), stop, log})
			})
		})
	}
	find := func(d *identity.TeamDelegation, wait time.Duration) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		return d.TeamWithCode(ctx, "weblab")
	}
	reads := func(t *testing.T, s setup, want int32) {
		t.Helper()
		if n := s.realm.n.Load(); n != want {
			t.Errorf("%d reads, want %d", n, want)
		}
	}

	run("a wait that ends leaves the read to the next", 10*time.Second, func(t *testing.T, s setup) {
		start := time.Now()
		if _, err := find(s.d, 3*time.Second); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 3*time.Second {
			t.Fatalf("%v after %s", err, time.Since(start))
		}
		if id, err := find(s.d, 8*time.Second); err != nil || id != web || time.Since(start) != 10*time.Second {
			t.Errorf("joining it: %q, %v after %s", id, err, time.Since(start))
		}
		if id, err := find(s.d, time.Second); err != nil || id != web {
			t.Errorf("after it: %q, %v", id, err)
		}
		reads(t, s, 1)
		// Kept a minute from the read's start, not its end.
		time.Sleep(50*time.Second + time.Millisecond)
		if _, err := find(s.d, time.Second); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a minute later: %v", err)
		}
		reads(t, s, 2)
	})
	run("twenty at once read once", time.Second, func(t *testing.T, s setup) {
		var all sync.WaitGroup
		for range 20 {
			all.Go(func() {
				if id, err := find(s.d, 3*time.Second); err != nil || id != web {
					t.Errorf("%q, %v", id, err)
				}
			})
		}
		all.Wait()
		reads(t, s, 1)
	})
	run("an error is its callers' and not kept", time.Second, func(t *testing.T, s setup) {
		down := errors.New("keycloak is down")
		s.realm.answer = func() error { return down }
		if _, err := find(s.d, 3*time.Second); !errors.Is(err, down) {
			t.Errorf("%v", err)
		}
		s.realm.answer = func() error { panic("broken") }
		if _, err := find(s.d, 3*time.Second); err == nil {
			t.Error("a panic has no error")
		}
		s.realm.answer = nil
		if id, err := find(s.d, 3*time.Second); err != nil || id != web {
			t.Errorf("up again: %q, %v", id, err)
		}
		reads(t, s, 3)
	})
	for name, forget := range map[string]func(*identity.TeamDelegation){
		"ForgetAll": (*identity.TeamDelegation).ForgetAll,
		"Forget":    func(d *identity.TeamDelegation) { d.Forget(uuid.New()) },
	} {
		run("after "+name+" a read of before serves nobody new", 10*time.Second, func(t *testing.T, s setup) {
			_, _ = find(s.d, 3*time.Second)
			forget(s.d)
			start := time.Now()
			if id, err := find(s.d, 11*time.Second); err != nil || id != web || time.Since(start) != 10*time.Second {
				t.Errorf("%q, %v after %s", id, err, time.Since(start))
			}
			reads(t, s, 2)
		})
	}
	run("it ends by itself", time.Hour, func(t *testing.T, s setup) {
		start := time.Now()
		if _, err := find(s.d, 2*time.Hour); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Minute {
			t.Errorf("%v after %s", err, time.Since(start))
		}
		s.log.want(t, "WARN identity: reading the realm's groups failed after 1m0s: context deadline exceeded")
	})
	run("a failure nobody waits for is logged, once a minute for one cause", 10*time.Second, func(t *testing.T, s setup) {
		fail := func(err error) {
			t.Helper()
			s.realm.answer = func() error { return err }
			if _, got := find(s.d, 3*time.Second); !errors.Is(got, context.DeadlineExceeded) {
				t.Errorf("%v", got)
			}
			time.Sleep(8 * time.Second)
			// The read is through with answer before it changes.
			synctest.Wait()
		}
		answered := func(code int) error {
			return &gocloak.APIError{Code: code, Message: "500: ada@example.test"}
		}
		line := "WARN identity: reading the realm's groups failed after 10s: "
		fail(answered(500))
		fail(answered(500))
		s.log.want(t, line+"keycloak answered 500")
		fail(answered(403))
		s.log.want(t, line+"keycloak answered 500", line+"keycloak answered 403")
		fail(&gocloak.APIError{Message: `could not get groups: Get "https://kc.example.test/admin?q=ada": connection refused`})
		s.log.want(t, line+"keycloak answered 500", line+"keycloak answered 403",
			line+`could not get groups: Get "<address>": connection refused`)
		time.Sleep(time.Minute)
		fail(&gocloak.APIError{Message: `could not get groups: Get "https://kc.example.test/admin?q=ada": connection refused`})
		if n := len(s.log.all()); n != 4 {
			t.Errorf("a minute later: %d lines", n)
		}
	})
	run("a panic is logged with its stack", time.Second, func(t *testing.T, s setup) {
		s.realm.answer = func() error { panic("ada@example.test") }
		_, _ = find(s.d, 3*time.Second)
		lines := s.log.all()
		if len(lines) != 1 || !strings.Contains(lines[0], "a panic (string)\n") || !strings.Contains(lines[0], "shared_groups_test.go") ||
			strings.Contains(lines[0], "ada@") {
			t.Errorf("%q", lines)
		}
	})
	run("it ends with core", time.Hour, func(t *testing.T, s setup) {
		time.AfterFunc(5*time.Second, s.stop)
		start := time.Now()
		if _, err := find(s.d, 2*time.Hour); !errors.Is(err, context.Canceled) || time.Since(start) != 5*time.Second {
			t.Errorf("%v after %s", err, time.Since(start))
		}
		s.log.want(t)
	})
}

type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

func (l *logLines) want(t *testing.T, want ...string) {
	t.Helper()
	if got := l.all(); !slices.Equal(got, want) {
		t.Errorf("logged %q, want %q", got, want)
	}
}
