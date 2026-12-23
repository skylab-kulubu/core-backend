package identity_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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
	}
	run := func(name string, takes time.Duration, f func(*testing.T, setup)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base, stop := context.WithCancel(context.Background())
				defer stop()
				realm := &slowRealm{Memory: m, takes: takes}
				f(t, setup{realm, identity.NewTeamDelegation(onPolicy(), realm, realm, identity.TeamDelegationOptions{Base: base}), stop})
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
	})
	run("it ends with core", time.Hour, func(t *testing.T, s setup) {
		time.AfterFunc(5*time.Second, s.stop)
		start := time.Now()
		if _, err := find(s.d, 2*time.Hour); !errors.Is(err, context.Canceled) || time.Since(start) != 5*time.Second {
			t.Errorf("%v after %s", err, time.Since(start))
		}
	})
}
