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
)

// directRole is an app role: holding it makes nobody privileged.
var directRole = identity.ClientRole{ClientID: "forms", Role: "skyforms:access"}

// directRoleService is accountService with DIRECT_USER_ROLES on, so that a
// person can be given a role directly at all.
func directRoleService(t *testing.T, f *accountsFixture, people identity.Directory) identity.Service {
	t.Helper()
	rowOfCallers(t, f)
	return identity.NewServiceWithOptions(f.people, f.users, authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{
		TeamAudit: f.audit, People: people, DirectUserRoles: true,
	})
}

func holdsDirect(t *testing.T, f *accountsFixture, id uuid.UUID) bool {
	t.Helper()
	roles, err := f.people.UserExtraRoles(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(roles, directRole)
}

func putServiceAccount(f *accountsFixture) uuid.UUID {
	id := uuid.New()
	f.people.PutUser(identity.Person{ID: id, Username: "service-account-forms", ServiceAccount: true})
	return id
}

// A direct role follows the rule of the other account writes: a privileged
// person's is given and taken by ADMIN alone, and so is a client's service
// account's, whose product stops without it. One's own one may always give
// up.
func TestDirectRolesOfAPrivilegedPersonOrAServiceAccountAreADMINsAlone(t *testing.T) {
	const allowed = ""
	for name, test := range map[string]struct {
		caller     func(*accountsFixture) authz.Principal
		target     func(*accountsFixture) uuid.UUID
		give, take string
	}{
		"YK on ADMIN":                {asYK, func(f *accountsFixture) uuid.UUID { return f.admin }, identity.AccountPrivilegedTarget, identity.AccountPrivilegedTarget},
		"YK on DK":                   {asYK, func(f *accountsFixture) uuid.UUID { return f.dk }, identity.AccountPrivilegedTarget, identity.AccountPrivilegedTarget},
		"YK on itself":               {asYK, func(f *accountsFixture) uuid.UUID { return f.yk }, identity.AccountPrivilegedTarget, allowed},
		"YK on a member":             {asYK, func(f *accountsFixture) uuid.UUID { return f.member }, allowed, allowed},
		"YK on a service account":    {asYK, putServiceAccount, identity.AccountServiceAccount, identity.AccountServiceAccount},
		"ADMIN on YK":                {asAdmin, func(f *accountsFixture) uuid.UUID { return f.yk }, allowed, allowed},
		"ADMIN on a service account": {asAdmin, putServiceAccount, allowed, allowed},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAccountsFixture(t)
			svc := directRoleService(t, f, f.people)
			p, target := test.caller(f), test.target(f)
			rows := func(code string, state func(teamaudit.Record) *teamaudit.State) {
				t.Helper()
				all := f.audit.Rows()
				if len(all) == 0 {
					t.Fatal("no row")
				}
				last := all[len(all)-1]
				outcome := teamaudit.OutcomeOK
				if code != allowed {
					outcome = teamaudit.OutcomeDenied
				}
				if last.Action != teamaudit.ActionUserRoles || last.TargetUserID != target || last.Outcome != outcome || last.ErrorCode != code {
					t.Errorf("row = %+v, want %s %q", last, outcome, code)
				}
				if s := state(last.Record); s == nil || !slices.Equal(s.Roles, []string{"forms:skyforms:access"}) {
					t.Errorf("the row names no role: %+v", last)
				}
			}
			if err := svc.AddUserExtraRole(accountActor(p), p, target, directRole); accountCode(err) != test.give || (err == nil) != (test.give == allowed) {
				t.Errorf("give: %v, want %q", err, test.give)
			}
			if held := holdsDirect(t, f, target); held != (test.give == allowed) {
				t.Errorf("held after the give = %v", held)
			}
			rows(test.give, func(r teamaudit.Record) *teamaudit.State { return r.After })

			if err := f.people.AddUserExtraRole(context.Background(), target, directRole); err != nil {
				t.Fatal(err)
			}
			if err := svc.RemoveUserExtraRole(accountActor(p), p, target, directRole); accountCode(err) != test.take || (err == nil) != (test.take == allowed) {
				t.Errorf("take: %v, want %q", err, test.take)
			}
			if held := holdsDirect(t, f, target); held != (test.take != allowed) {
				t.Errorf("held after the take = %v", held)
			}
			rows(test.take, func(r teamaudit.Record) *teamaudit.State { return r.Before })
		})
	}
}

// A person whose Groups cannot be read is not taken for an ordinary one:
// the change stops, and ADMIN's goes on without the read.
func TestDirectRolesStopWhenThePrivilegeIsUnread(t *testing.T) {
	f := newAccountsFixture(t)
	svc, yk, admin := directRoleService(t, f, unreadableGroups{f.people}), asYK(f), asAdmin(f)
	if err := svc.AddUserExtraRole(accountActor(yk), yk, f.member, directRole); !errors.Is(err, errGroupsUnread) || holdsDirect(t, f, f.member) {
		t.Errorf("give: %v", err)
	}
	if err := svc.AddUserExtraRole(accountActor(admin), admin, f.member, directRole); err != nil {
		t.Errorf("ADMIN's give: %v", err)
	}
	if err := svc.RemoveUserExtraRole(accountActor(yk), yk, f.member, directRole); !errors.Is(err, errGroupsUnread) || !holdsDirect(t, f, f.member) {
		t.Errorf("take: %v", err)
	}
	if err := svc.RemoveUserExtraRole(accountActor(admin), admin, f.member, directRole); err != nil {
		t.Errorf("ADMIN's take: %v", err)
	}
}

// A client's service account is not a person to erase: nobody asks for it
// here, ADMIN neither, whether Keycloak links it to its client or only its
// name says so.
func TestAServiceAccountIsNotDeleted(t *testing.T) {
	f := newAccountsFixture(t)
	projector := &deletionProjector{}
	svc := accountService(t, f, projector)
	named := uuid.New()
	f.people.PutUser(identity.Person{ID: named, Username: "service-account-skymail"})
	for _, p := range []authz.Principal{asYK(f), asAdmin(f)} {
		for what, id := range map[string]uuid.UUID{"linked": putServiceAccount(f), "named": named} {
			var refused *identity.AccountError
			if err := svc.DeleteUser(accountActor(p), p, id); !errors.As(err, &refused) || refused.Status != 409 || refused.Code != identity.AccountServiceAccount {
				t.Errorf("%s: %v", what, err)
			}
			if _, err := f.users.DeletionRequest(context.Background(), id); err == nil {
				t.Errorf("%s: a deletion was asked for", what)
			}
		}
	}
	if len(projector.requests) != 0 || len(f.audit.Rows()) != 0 {
		t.Errorf("projections %d, rows %+v", len(projector.requests), f.audit.Rows())
	}
}
