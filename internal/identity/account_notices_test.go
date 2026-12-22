package identity_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

type toldChange struct {
	person    uuid.UUID
	change    identity.AccountChange
	addresses *identity.AddressChange
}

type recordedNotices struct {
	held []identity.AccountAddresses
	told []toldChange
}

func (r *recordedNotices) HoldAddresses(_ context.Context, _ uuid.UUID, held identity.AccountAddresses) {
	r.held = append(r.held, held)
}

func (r *recordedNotices) AccountChanged(_ context.Context, person uuid.UUID, change identity.AccountChange, addresses *identity.AddressChange) {
	r.told = append(r.told, toldChange{person, change, addresses})
}

// failingAccounts is a Keycloak that refuses every write.
type failingAccounts struct{ *identity.MemoryAccounts }

var errWrite = errors.New("keycloak 503")

func (failingAccounts) SetEnabled(context.Context, uuid.UUID, bool) error { return errWrite }
func (failingAccounts) SetTemporaryPassword(context.Context, uuid.UUID, string) error {
	return errWrite
}
func (failingAccounts) UpdateAccount(context.Context, uuid.UUID, identity.AccountUpdate) error {
	return errWrite
}
func (failingAccounts) DeleteCredential(context.Context, uuid.UUID, string) error { return errWrite }
func (failingAccounts) UnlinkIdentity(context.Context, uuid.UUID, string) error   { return errWrite }

func tellingAccounts(f *accountsFixture, accounts identity.AccountDirectory, notices identity.AccountNotices) *identity.UserAccounts {
	return identity.NewUserAccounts(identity.UserAccountOptions{
		Accounts: accounts, People: f.people, Users: f.users,
		Authz: authz.NewAuthorizer(authz.DefaultPolicy()), Audit: f.audit, Notices: notices,
	})
}

// administratorOperations are the writes the person is told of, in an order
// that lets each change something.
func administratorOperations(svc *identity.UserAccounts, p authz.Principal, member uuid.UUID, credentials map[string]string) []struct {
	name string
	want identity.AccountChange
	do   func() error
} {
	ctx := accountActor(p)
	remove := func(kind string) func() error {
		return func() error { return svc.DeleteCredential(ctx, p, member, credentials[kind]) }
	}
	return []struct {
		name string
		want identity.AccountChange
		do   func() error
	}{
		{"temporary password", identity.AccountChangePassword, func() error {
			_, err := svc.SetTemporaryPassword(ctx, p, member, "")
			return err
		}},
		{"both addresses", identity.AccountChangeBothEmails, func() error {
			return svc.ChangeEmail(ctx, p, member, identity.EmailChange{Address: "yeni@example.com"})
		}},
		{"address verified", identity.AccountChangeEmailVerified, func() error { return svc.VerifyEmail(ctx, p, member, "") }},
		{"primary changed", identity.AccountChangePrimaryEmail, func() error { return svc.SetPrimary(ctx, p, member, identity.PrimarySchool) }},
		{"Personal e-mail", identity.AccountChangePersonalEmail, func() error {
			return svc.ChangeEmail(ctx, p, member, identity.EmailChange{Address: "ikinci@example.com"})
		}},
		{"Personal e-mail verified", identity.AccountChangeEmailVerified, func() error { return svc.VerifyEmail(ctx, p, member, "personal") }},
		{"password removed", identity.AccountChangePasswordRemoved, remove("password")},
		{"authenticator removed", identity.AccountChangeAuthenticatorRemoved, remove("otp")},
		{"passkey removed", identity.AccountChangePasskeyRemoved, remove("webauthn-passwordless")},
		{"security key removed", identity.AccountChangeSecurityKeyRemoved, remove("webauthn")},
		{"identity unlinked", identity.AccountChangeIdentityRemoved, func() error { return svc.UnlinkIdentity(ctx, p, member, "OBS") }},
		{"closed", identity.AccountChangeClosed, func() error { return svc.SetEnabled(ctx, p, member, false) }},
		{"opened", identity.AccountChangeOpened, func() error { return svc.SetEnabled(ctx, p, member, true) }},
	}
}

func putCredentials(f *accountsFixture) map[string]string {
	ids := map[string]string{}
	var all []identity.AccountCredential
	for _, kind := range []string{"password", "otp", "webauthn-passwordless", "webauthn"} {
		ids[kind] = uuid.NewString()
		all = append(all, identity.AccountCredential{ID: ids[kind], Type: kind})
	}
	f.accounts.PutCredentials(f.member, all...)
	f.accounts.PutLinks(f.member, identity.LinkedIdentity{Provider: "OBS"})
	return ids
}

func TestEachAdministratorChangeIsToldOnce(t *testing.T) {
	f := newAccountsFixture(t)
	notices := &recordedNotices{}
	svc := tellingAccounts(f, f.accounts, notices)
	for _, op := range administratorOperations(svc, asYK(f), f.member, putCredentials(f)) {
		account, _ := f.accounts.Get(f.member)
		before := identity.AccountAddresses{Primary: account.Email, Personal: account.Attributes["personalEmail"][0]}
		notices.told, notices.held = nil, nil
		if err := op.do(); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		if len(notices.told) != 1 || notices.told[0].person != f.member || notices.told[0].change != op.want {
			t.Fatalf("%s: told %+v, want %s once", op.name, notices.told, op.want)
		}
		// A write of the account holds its addresses first, and tells them
		// as Keycloak has them now.
		account, _ = f.accounts.Get(f.member)
		after := identity.AccountAddresses{Primary: account.Email, Personal: account.Attributes["personalEmail"][0]}
		told := notices.told[0].addresses
		if before != after && told == nil {
			t.Fatalf("%s: the addresses were not told", op.name)
		}
		if told != nil && (told.Before != before || told.After != after || len(notices.held) != 1 || notices.held[0] != before) {
			t.Fatalf("%s: held %+v, told %+v; want %+v to %+v", op.name, notices.held, *told, before, after)
		}
	}
}

func TestUnmadeAdministratorChangeIsNotTold(t *testing.T) {
	f := newAccountsFixture(t)
	notices := &recordedNotices{}
	account, _ := f.accounts.Get(f.member)
	account.EmailVerified = false
	f.accounts.PutAccount(account)
	credentials := putCredentials(f)
	for _, op := range administratorOperations(tellingAccounts(f, failingAccounts{f.accounts}, notices), asYK(f), f.member, credentials) {
		if op.name == "opened" || op.name == "Personal e-mail verified" {
			continue // Already so: nothing to write.
		}
		if err := op.do(); !errors.Is(err, errWrite) {
			t.Fatalf("%s: %v", op.name, err)
		}
	}
	f.audit.SetUnavailable(true)
	p := asYK(f)
	if _, err := tellingAccounts(f, f.accounts, notices).SetTemporaryPassword(accountActor(p), p, f.member, ""); !errors.Is(err, teamaudit.ErrUnavailable) {
		t.Fatal(err)
	}
	if len(notices.told) != 0 {
		t.Fatalf("told %+v", notices.told)
	}
}

// Mails the person asks for, the lockout and the name are not told, nor is a
// write that changes nothing.
func TestOtherAdministratorWritesAreNotTold(t *testing.T) {
	f := newAccountsFixture(t)
	account, _ := f.accounts.Get(f.member)
	account.Email = "tek@example.com"
	account.Attributes["personalEmail"] = []string{"tek@example.com"}
	f.accounts.PutAccount(account)
	notices := &recordedNotices{}
	svc := tellingAccounts(f, f.accounts, notices)
	p := asYK(f)
	ctx := accountActor(p)
	for name, err := range map[string]error{
		"password mail":     svc.SendPasswordMail(ctx, p, f.member),
		"verification mail": svc.SendVerificationMail(ctx, p, f.member),
		"lockout":           svc.ClearLockout(ctx, p, f.member),
		"already open":      svc.SetEnabled(ctx, p, f.member, true),
		"already primary":   svc.SetPrimary(ctx, p, f.member, identity.PrimaryPersonal),
		"same address":      svc.ChangeEmail(ctx, p, f.member, identity.EmailChange{Address: " Tek@example.com"}),
	} {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if len(notices.told) != 0 {
		t.Fatalf("told %+v", notices.told)
	}
}
