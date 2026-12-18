package identity_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// writeWhileReading is a directory whose first Group read starts another
// core write and gives it a moment to land before the read answers: the
// write a Group read outside the Team code lock would put the old
// attributes back over.
type writeWhileReading struct {
	*identity.Memory
	// started lets only the first read start the other write; the other
	// write's own reads pass straight through.
	started atomic.Bool
	other   func()
	done    chan struct{}
}

func (d *writeWhileReading) GetGroup(ctx context.Context, ref string) (identity.Group, error) {
	g, err := d.Memory.GetGroup(ctx, ref)
	if d.started.CompareAndSwap(false, true) {
		go func() {
			defer close(d.done)
			d.other()
		}()
		// Unlocked, the other write lands now; under the lock it waits
		// for this one, and the moment passes.
		select {
		case <-d.done:
		case <-time.After(200 * time.Millisecond):
		}
	}
	return g, err
}

// A Privileged attribute write (the Group's PATCH with its own name, a
// Team's settings) reads the Group inside the Team code lock: another
// core write of its attributes that ran meanwhile stays, rather than being
// written back over with what was read before it.
func TestService_AttributeWritesKeepAnotherWriteThatRanMeanwhile(t *testing.T) {
	t.Parallel()
	members := identity.CompetitionManagersMembers
	news := identity.NewsAuthoringMembers
	ctx := context.Background()
	for name, tc := range map[string]struct {
		write func(identity.Service) error
		want  map[string]string
	}{
		"PATCH with its own name": {
			write: func(svc identity.Service) error {
				_, err := svc.UpdateGroup(ctx, privileged(), "g-skysec", "SKYSEC", nil)
				return err
			},
			want: map[string]string{"public_listing": "true", identity.TeamAttrNewsMemberAuthoring: news},
		},
		"Team settings": {
			write: func(svc identity.Service) error {
				_, err := svc.SetTeamSettings(ctx, privileged(), "g-skysec", identity.TeamSettingsChange{CompetitionManagers: &members})
				return err
			},
			want: map[string]string{"public_listing": "true", identity.TeamAttrNewsMemberAuthoring: news, authz.TeamAttrCompetitionManage: "true"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mem, _, _ := namesTree(t)
			mem.PutGroup(identity.Group{ID: "g-skysec", Name: "SKYSEC", Path: "/UYELER/ARGE/SKYSEC", Attributes: map[string]string{"public_listing": "true"}})
			dir := &writeWhileReading{Memory: mem, done: make(chan struct{})}
			svc := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{TeamCodes: teamcode.NewMemoryLedger(), NewsWorkflow: true})
			var otherErr error
			dir.other = func() {
				_, otherErr = svc.SetTeamSettings(ctx, privileged(), "g-skysec", identity.TeamSettingsChange{NewsMemberAuthoring: &news})
			}
			if err := tc.write(svc); err != nil {
				t.Fatal(err)
			}
			<-dir.done
			if otherErr != nil {
				t.Fatalf("the other write: %v", otherErr)
			}
			after, _ := mem.GetGroup(ctx, "g-skysec")
			for k, v := range tc.want {
				if after.Attributes[k] != v {
					t.Fatalf("%s = %q, want %q: %v", k, after.Attributes[k], v, after.Attributes)
				}
			}
		})
	}
}

// noLock is a Ledger whose database cannot give the lock.
type noLock struct{}

func (noLock) Locked(context.Context, func(context.Context, teamcode.Records) error) error {
	return teamcode.ErrUnavailable
}

// Without the Team code lock an attribute write is not made (503
// audit_unavailable), as a rename is: Keycloak is not asked.
func TestService_AttributeWritesNeedTheLock(t *testing.T) {
	t.Parallel()
	members := identity.CompetitionManagersMembers
	ctx := context.Background()
	for name, write := range map[string]func(identity.Service) error{
		"PATCH with its own name": func(svc identity.Service) error {
			_, err := svc.UpdateGroup(ctx, privileged(), "g-skysec", "SKYSEC", map[string]string{"public_listing": "false"})
			return err
		},
		"PATCH without a name": func(svc identity.Service) error {
			_, err := svc.UpdateGroup(ctx, privileged(), "g-skysec", "", map[string]string{"public_listing": "false"})
			return err
		},
		"Team settings": func(svc identity.Service) error {
			_, err := svc.SetTeamSettings(ctx, privileged(), "g-skysec", identity.TeamSettingsChange{CompetitionManagers: &members})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mem, _, _ := namesTree(t)
			svc := identity.NewServiceWithOptions(mem, user.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{TeamCodes: noLock{}})
			if err := write(svc); !errors.Is(err, teamcode.ErrUnavailable) {
				t.Fatalf("%v, want teamcode.ErrUnavailable", err)
			}
			if after, _ := mem.GetGroup(ctx, "g-skysec"); len(after.Attributes) != 0 {
				t.Fatalf("Keycloak was written: %v", after.Attributes)
			}
		})
	}
}
