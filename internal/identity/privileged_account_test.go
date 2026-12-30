package identity_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// accountService is the identity service over the fixture's people as main
// wires it: the directory behind the Team audit record, the people read
// from the directory itself. ADMIN and YK, who ask for deletions, have their
// row in core; the others are Keycloak's alone.
func accountService(t *testing.T, f *accountsFixture, projector identity.DeletionProjector) identity.Service {
	t.Helper()
	rowOfCallers(t, f)
	return identity.NewServiceWithOptions(identity.AuditedDirectory(f.people, f.audit, t.Logf), f.users,
		authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{
			AccountErasureEnabled: true, AccessProjector: projector, TeamAudit: f.audit, People: f.people,
			Now: func() time.Time { return f.now },
		})
}

func rowOfCallers(t *testing.T, f *accountsFixture) {
	t.Helper()
	for _, id := range []uuid.UUID{f.admin, f.yk} {
		if _, _, err := user.NewService(f.users).Ensure(context.Background(), id, user.Profile{Email: id.String()[:8] + "@example.com"}); err != nil {
			t.Fatal(err)
		}
	}
}

// logouts counts the times Keycloak was told to end a person's sessions.
func logouts(f *accountsFixture) (n int) {
	for _, op := range f.people.Ops {
		if op == "LogoutAllSessions" {
			n++
		}
	}
	return n
}

// The deletion and the end of every session follow the rule of the other
// account writes: a privileged person's are ADMIN's alone, a member's YK's
// too, and DK writes nothing.
func TestDeletionAndLogoutOfAPrivilegedPersonAreADMINsAlone(t *testing.T) {
	const allowed, forbidden = "", "forbidden"
	for name, test := range map[string]struct {
		caller func(*accountsFixture) authz.Principal
		target func(*accountsFixture) uuid.UUID
		want   string
	}{
		"YK on ADMIN":     {asYK, func(f *accountsFixture) uuid.UUID { return f.admin }, identity.AccountPrivilegedTarget},
		"YK on DK":        {asYK, func(f *accountsFixture) uuid.UUID { return f.dk }, identity.AccountPrivilegedTarget},
		"YK on a member":  {asYK, func(f *accountsFixture) uuid.UUID { return f.member }, allowed},
		"ADMIN on YK":     {asAdmin, func(f *accountsFixture) uuid.UUID { return f.yk }, allowed},
		"ADMIN on member": {asAdmin, func(f *accountsFixture) uuid.UUID { return f.member }, allowed},
		"DK on a member":  {asDK, func(f *accountsFixture) uuid.UUID { return f.member }, forbidden},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAccountsFixture(t)
			projector := &deletionProjector{}
			svc := accountService(t, f, projector)
			p, target := test.caller(f), test.target(f)
			check := func(what string, err error) {
				t.Helper()
				got := accountCode(err)
				if errors.Is(err, identity.ErrForbidden) {
					got = forbidden
				}
				if got != test.want || (err == nil) != (test.want == allowed) {
					t.Errorf("%s: %v, want %q", what, err, test.want)
				}
			}
			check("logout", svc.LogoutAllSessions(accountActor(p), p, target))
			if ended := logouts(f) == 1; ended != (test.want == allowed) {
				t.Errorf("sessions ended = %v", ended)
			}
			check("delete", svc.DeleteUser(accountActor(p), p, target))
			_, err := f.users.DeletionRequest(context.Background(), target)
			if asked := err == nil; asked != (test.want == allowed) || (len(projector.requests) == 1) != asked {
				t.Errorf("erasure asked for = %v (%v), %d projections", asked, err, len(projector.requests))
			}
		})
	}
}

// Who holds an admin role in effect is privileged as well, outside every
// Privileged root; an app role leaves the person to YK.
func TestDeletionAndLogoutCountRolesAsPrivilege(t *testing.T) {
	f := newAccountsFixture(t)
	forms := uuid.New()
	f.people.PutUser(identity.Person{ID: forms, Email: "forms@example.com"})
	joinGroup(t, f, forms, "/ROLLER/FORMS-ALL", identity.ClientRole{ClientID: "forms", Role: "skyforms:*"})
	joinGroup(t, f, f.member, "/ROLLER/FORMS-ACCESS", identity.ClientRole{ClientID: "forms", Role: "skyforms:access"})
	svc, yk := accountService(t, f, &deletionProjector{}), asYK(f)
	for what, call := range map[string]func(context.Context, authz.Principal, uuid.UUID) error{
		"logout": svc.LogoutAllSessions, "delete": svc.DeleteUser,
	} {
		if err := call(accountActor(yk), yk, forms); accountCode(err) != identity.AccountPrivilegedTarget {
			t.Errorf("%s of an admin role holder: %v", what, err)
		}
		if err := call(accountActor(yk), yk, f.member); err != nil {
			t.Errorf("%s of an app role holder: %v", what, err)
		}
	}
}

// One's own sessions one may always end; one's own account is deleted in
// the Account center.
func TestOwnLogoutStaysAndOwnDeletionDoesNot(t *testing.T) {
	f := newAccountsFixture(t)
	svc, yk := accountService(t, f, &deletionProjector{}), asYK(f)
	if err := svc.LogoutAllSessions(accountActor(yk), yk, f.yk); err != nil || logouts(f) != 1 {
		t.Fatalf("own sessions: %v", err)
	}
	if err := svc.DeleteUser(accountActor(yk), yk, f.yk); accountCode(err) != identity.AccountOwn {
		t.Fatalf("own account: %v", err)
	}
}

// An erasure asked for already is past the decision: whoever repeats it
// goes on with the same request, as when its projection had failed.
func TestARepeatedDeletionGoesOnWithItsRequest(t *testing.T) {
	f := newAccountsFixture(t)
	projector := &deletionProjector{err: errors.New("redis unavailable")}
	svc, admin, yk := accountService(t, f, projector), asAdmin(f), asYK(f)
	if err := svc.DeleteUser(accountActor(admin), admin, f.dk); !errors.Is(err, identity.ErrAccountAccessUnavailable) {
		t.Fatalf("first: %v", err)
	}
	projector.err = nil
	if err := svc.DeleteUser(accountActor(yk), yk, f.dk); err != nil {
		t.Fatalf("again: %v", err)
	}
	if len(projector.requests) != 2 || projector.requests[0].ID != projector.requests[1].ID {
		t.Fatalf("projections = %+v", projector.requests)
	}
}

// A person core has no row of is deleted from Keycloak's, and one Keycloak
// does not hold any more from core's row; nobody at all is not found.
func TestDeletionOfAPersonOnOneSideOnly(t *testing.T) {
	f := newAccountsFixture(t)
	svc, yk := accountService(t, f, &deletionProjector{}), asYK(f)
	left := uuid.New()
	if _, _, err := user.NewService(f.users).Ensure(context.Background(), left, user.Profile{Email: "left@example.com"}); err != nil {
		t.Fatal(err)
	}
	for what, id := range map[string]uuid.UUID{"Keycloak's": f.member, "core's": left} {
		if err := svc.DeleteUser(accountActor(yk), yk, id); err != nil {
			t.Errorf("%s alone: %v", what, err)
		}
		if _, err := f.users.DeletionRequest(context.Background(), id); err != nil {
			t.Errorf("%s alone: no request: %v", what, err)
		}
	}
	if err := svc.DeleteUser(accountActor(yk), yk, uuid.New()); !errors.Is(err, identity.ErrNotFound) {
		t.Errorf("nobody: %v", err)
	}
}

// unreadableGroups is a directory whose Groups of a person cannot be read.
type unreadableGroups struct{ *identity.Memory }

var errGroupsUnread = errors.New("keycloak unavailable")

func (unreadableGroups) GroupsForUser(context.Context, uuid.UUID) ([]identity.Group, error) {
	return nil, errGroupsUnread
}

// A person whose Groups cannot be read is not taken for an ordinary one:
// the write stops, and ADMIN's goes on without the read.
func TestDeletionAndLogoutStopWhenThePrivilegeIsUnread(t *testing.T) {
	f := newAccountsFixture(t)
	rowOfCallers(t, f)
	svc := identity.NewServiceWithOptions(f.people, f.users, authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{
		AccountErasureEnabled: true, AccessProjector: &deletionProjector{}, TeamAudit: f.audit, People: unreadableGroups{f.people},
	})
	yk, admin := asYK(f), asAdmin(f)
	if err := svc.LogoutAllSessions(accountActor(yk), yk, f.member); !errors.Is(err, errGroupsUnread) || logouts(f) != 0 {
		t.Errorf("logout: %v", err)
	}
	if err := svc.DeleteUser(accountActor(yk), yk, f.member); !errors.Is(err, errGroupsUnread) {
		t.Errorf("delete: %v", err)
	}
	if err := svc.DeleteUser(accountActor(admin), admin, f.member); err != nil {
		t.Errorf("ADMIN's delete: %v", err)
	}
}

// Each deletion and logout is one row naming the person, a refused one with
// its code; the row of a deletion is about its request, which stands when
// the projection after it fails.
func TestDeletionAndLogoutAreRecorded(t *testing.T) {
	f := newAccountsFixture(t)
	projector := &deletionProjector{}
	svc, yk, dk := accountService(t, f, projector), asYK(f), asDK(f)
	_ = svc.LogoutAllSessions(accountActor(yk), yk, f.member)
	_ = svc.LogoutAllSessions(accountActor(yk), yk, f.yk)
	_ = svc.LogoutAllSessions(accountActor(yk), yk, f.admin)
	_ = svc.LogoutAllSessions(accountActor(dk), dk, f.member)
	_ = svc.DeleteUser(accountActor(yk), yk, f.admin)
	_ = svc.DeleteUser(accountActor(yk), yk, f.admin)
	_ = svc.DeleteUser(accountActor(yk), yk, f.yk)
	_ = svc.DeleteUser(accountActor(dk), dk, f.member)
	projector.err = errors.New("redis unavailable")
	_ = svc.DeleteUser(accountActor(yk), yk, f.member)
	type row struct {
		action  teamaudit.Action
		target  uuid.UUID
		outcome teamaudit.Outcome
		code    string
	}
	var got []row
	for _, r := range f.audit.Rows() {
		got = append(got, row{r.Action, r.TargetUserID, r.Outcome, r.ErrorCode})
	}
	want := []row{
		{teamaudit.ActionUserLogout, f.member, teamaudit.OutcomeOK, ""},
		{teamaudit.ActionUserLogout, f.yk, teamaudit.OutcomeOK, ""},
		{teamaudit.ActionUserLogout, f.admin, teamaudit.OutcomeDenied, identity.AccountPrivilegedTarget},
		{teamaudit.ActionUserLogout, f.member, teamaudit.OutcomeDenied, "forbidden"},
		// The same refusal within a minute is one row.
		{teamaudit.ActionUserDelete, f.admin, teamaudit.OutcomeDenied, identity.AccountPrivilegedTarget},
		{teamaudit.ActionUserDelete, f.yk, teamaudit.OutcomeDenied, identity.AccountOwn},
		{teamaudit.ActionUserDelete, f.member, teamaudit.OutcomeDenied, "forbidden"},
		{teamaudit.ActionUserDelete, f.member, teamaudit.OutcomeOK, ""},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("rows = %+v\nwant   %+v", got, want)
	}
}

// No row, no change: without the record nobody is deleted or signed out.
func TestNoAuditRowNoDeletionOrLogout(t *testing.T) {
	f := newAccountsFixture(t)
	f.audit.SetUnavailable(true)
	svc, yk := accountService(t, f, &deletionProjector{}), asYK(f)
	if err := svc.LogoutAllSessions(accountActor(yk), yk, f.member); !errors.Is(err, teamaudit.ErrUnavailable) || logouts(f) != 0 {
		t.Errorf("logout: %v", err)
	}
	if err := svc.DeleteUser(accountActor(yk), yk, f.member); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Errorf("delete: %v", err)
	}
	if _, err := f.users.DeletionRequest(context.Background(), f.member); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("a deletion was asked for without a row: %v", err)
	}
}
