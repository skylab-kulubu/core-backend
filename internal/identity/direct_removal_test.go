package identity_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// RemoveDirectMember takes out of the Group itself only: someone who is just
// in a Group under it, whom RemoveMember would take out of that one, stays,
// for YK and for a Leader alike.
func TestRemoveDirectMember(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := identity.NewMemory()
	ids := map[string]string{}
	const weblab, leaders, ai = "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/LIDERLER", "/UYELER/ARGE/WEBLAB/AI"
	for _, path := range []string{"/UYELER", "/UYELER/YK", "/UYELER/ARGE", weblab, leaders, ai} {
		ids[path] = uuid.NewString()
		m.PutGroup(identity.Group{ID: ids[path], Name: lastSegment(path), Path: path})
	}
	if err := m.SetGroupClientRoles(ctx, ids["/UYELER/YK"], []identity.ClientRole{{ClientID: "core", Role: authz.RoleGroupsManage}}); err != nil {
		t.Fatal(err)
	}
	yk, leader, both, below, outside := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	users := user.NewMemoryStore()
	for _, id := range []uuid.UUID{yk, leader, both, below, outside} {
		m.PutUser(identity.Person{ID: id, Email: id.String() + "@example.test"})
		if _, _, err := users.Upsert(ctx, user.User{ID: id, Email: id.String() + "@example.test"}); err != nil {
			t.Fatal(err)
		}
	}
	audit := teamaudit.NewMemory()
	svc := identity.NewServiceWithOptions(identity.AuditedDirectory(m, audit, nil), users, authz.NewAuthorizer(onPolicy()), identity.Options{
		Delegation: identity.NewTeamDelegation(onPolicy(), m, m, identity.TeamDelegationOptions{}), TeamAudit: audit, AuditRecords: audit,
	})
	join := func(path string, people ...uuid.UUID) {
		t.Helper()
		for _, id := range people {
			if err := m.AddMember(ctx, ids[path], id); err != nil {
				t.Fatal(err)
			}
		}
	}
	join("/UYELER/YK", yk)
	join(leaders, leader)
	join(ai, both, below)
	for name, p := range map[string]authz.Principal{
		"YK": {ID: yk.String(), Groups: []string{"/UYELER/YK"}}, "a Leader": {ID: leader.String()},
	} {
		join(weblab, both)
		before := len(audit.Rows())
		as := teamaudit.WithActor(ctx, teamaudit.Actor{ID: uuid.MustParse(p.ID), Basis: teamaudit.BasisPrivileged, Client: "core"})
		for _, person := range []uuid.UUID{below, outside, leader} {
			if err := svc.RemoveDirectMember(as, p, ids[weblab], person); !errors.Is(err, identity.ErrNotFound) {
				t.Fatalf("%s, someone not in it: %v", name, err)
			}
		}
		if n := len(audit.Rows()); n != before {
			t.Fatalf("%s: %d rows for nobody", name, n-before)
		}
		if err := svc.RemoveDirectMember(as, p, ids[weblab], both); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := len(audit.Rows()); n != before+1 {
			t.Fatalf("%s: %d rows", name, n-before)
		}
		if in, err := m.Members(ctx, ids[ai]); err != nil || len(in) != 2 {
			t.Fatalf("%s: AI has %d members, %v", name, len(in), err)
		}
	}
	if err := svc.RemoveDirectMember(ctx, authz.Principal{ID: below.String()}, ids[weblab], both); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a member: %v", err)
	}
}
