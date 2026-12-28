package identity_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// noticeDirectory counts the readings of roles in effect, those made while
// the Team code lock is held apart.
type noticeDirectory struct {
	*identity.Memory
	unread              error
	locked              bool
	reads, readsInALock int
}

func (d *noticeDirectory) EffectiveClientRoles(ctx context.Context, id uuid.UUID, client string) ([]string, error) {
	d.reads++
	if d.locked {
		d.readsInALock++
	}
	if d.unread != nil {
		return nil, d.unread
	}
	return d.Memory.EffectiveClientRoles(ctx, id, client)
}

type noticeLedger struct {
	*teamcode.MemoryLedger
	dir *noticeDirectory
}

func (l noticeLedger) Locked(ctx context.Context, write func(context.Context, teamcode.Records) error) error {
	return l.MemoryLedger.Locked(ctx, func(ctx context.Context, records teamcode.Records) error {
		l.dir.locked = true
		defer func() { l.dir.locked = false }()
		return write(ctx, records)
	})
}

// noticeAudit keeps, of every finished row, whether it may tell its person.
type noticeAudit struct {
	teamaudit.Writer
	told []bool
}

func (a *noticeAudit) Finish(
	ctx context.Context, id uuid.UUID, outcome teamaudit.Outcome, code string, after *teamaudit.State,
) error {
	a.told = append(a.told, teamaudit.NoticeFrom(ctx))
	return a.Writer.Finish(ctx, id, outcome, code, after)
}

// The roles in effect are read once, before a role is given and outside the
// Team code lock; never when it is taken, and never with the notices off.
// Unreadable, the person is told.
func TestRoleNoticeReadsBeforeARoleIsGiven(t *testing.T) {
	t.Parallel()
	role := identity.ClientRole{ClientID: "forms", Role: "skyforms:access"}
	apps, err := authz.LoadApps()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		on, viaGroup bool
		unread       error
		reads        int
		told         []bool // Given, then taken.
	}{
		"off":                 {viaGroup: true, told: []bool{true, true}},
		"on":                  {on: true, reads: 1, told: []bool{true, true}},
		"held through a Team": {on: true, viaGroup: true, reads: 1, told: []bool{false, true}},
		"unreadable":          {on: true, viaGroup: true, unread: errors.New("down"), reads: 1, told: []bool{true, true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := &noticeDirectory{Memory: identity.NewMemory(), unread: tc.unread}
			audit := &noticeAudit{Writer: teamaudit.NewMemory()}
			ada, team := uuid.New(), identity.Group{ID: uuid.NewString(), Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"}
			dir.PutUser(identity.Person{ID: ada, Username: "ada"})
			dir.PutGroup(team)
			if err := dir.AddMember(t.Context(), team.ID, ada); err != nil {
				t.Fatal(err)
			}
			if tc.viaGroup {
				if err := dir.AddGroupClientRole(t.Context(), team.ID, role); err != nil {
					t.Fatal(err)
				}
			}
			policy := authz.DefaultPolicy()
			policy.AppAssignments = true
			svc := identity.NewServiceWithOptions(dir, user.NewMemoryStore(), authz.NewAuthorizer(policy), identity.Options{
				TeamCodes: noticeLedger{teamcode.NewMemoryLedger(), dir}, TeamAudit: audit, Apps: apps,
				DirectUserRoles: true, RoleNotices: tc.on, AppAssignments: true,
			})
			yk := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}}
			ctx := actorContext(uuid.MustParse(yk.ID))
			target := identity.AppAssignmentInput{Type: identity.AppTargetUser, ID: ada.String(), Role: role.Role}
			for way, change := range map[string][2]func() error{
				"directly": {
					func() error { return svc.AddUserExtraRole(ctx, yk, ada, role) },
					func() error { return svc.RemoveUserExtraRole(ctx, yk, ada, role) },
				},
				"as an app assignment": {
					func() error { _, _, err := svc.AssignApp(ctx, yk, role.ClientID, target); return err },
					func() error { return svc.UnassignApp(ctx, yk, role.ClientID, target) },
				},
			} {
				dir.reads, dir.readsInALock, audit.told = 0, 0, nil
				for _, step := range change {
					if err := step(); err != nil {
						t.Fatalf("%s: %v", way, err)
					}
				}
				if dir.reads != tc.reads || dir.readsInALock != 0 {
					t.Errorf("%s: %d reads, %d in the lock; want %d and none", way, dir.reads, dir.readsInALock, tc.reads)
				}
				if !slices.Equal(audit.told, tc.told) {
					t.Errorf("%s: told %v, want %v", way, audit.told, tc.told)
				}
			}
		})
	}
}
