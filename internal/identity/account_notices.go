package identity

import (
	"context"

	"github.com/google/uuid"
)

// AccountChange is what an administrator changed on a person's account, as
// the person is told it (docs/account-security-notices.md).
type AccountChange string

const (
	AccountChangePassword             AccountChange = "admin_password"
	AccountChangePersonalEmail        AccountChange = "admin_personal_email"
	AccountChangePrimaryEmail         AccountChange = "admin_primary_email"
	AccountChangeBothEmails           AccountChange = "admin_both_emails"
	AccountChangeEmailVerified        AccountChange = "admin_email_verified"
	AccountChangePasswordRemoved      AccountChange = "admin_password_removed"
	AccountChangeAuthenticatorRemoved AccountChange = "admin_authenticator_removed"
	AccountChangePasskeyRemoved       AccountChange = "admin_passkey_removed"
	AccountChangeSecurityKeyRemoved   AccountChange = "admin_security_key_removed"
	AccountChangeCredentialRemoved    AccountChange = "admin_credential_removed"
	AccountChangeIdentityLinked       AccountChange = "admin_identity_linked"
	AccountChangeIdentityRemoved      AccountChange = "admin_identity_removed"
	AccountChangeClosed               AccountChange = "admin_account_closed"
	AccountChangeOpened               AccountChange = "admin_account_opened"
)

// removedCredentialChanges are what the removal of a credential type is
// told as (removableCredentialTypes).
var removedCredentialChanges = map[string]AccountChange{
	"password":              AccountChangePasswordRemoved,
	"otp":                   AccountChangeAuthenticatorRemoved,
	"webauthn":              AccountChangeSecurityKeyRemoved,
	"webauthn-passwordless": AccountChangePasskeyRemoved,
}

// RemovedCredentialChange is what the removal of a credential of Keycloak's
// type is told as: AccountChangeCredentialRemoved, which names none, for a
// type core has no word for or does not know.
func RemovedCredentialChange(credentialType string) AccountChange {
	if change, ok := removedCredentialChanges[credentialType]; ok {
		return change
	}
	return AccountChangeCredentialRemoved
}

// AccountAddresses are an account's Primary and Personal e-mail.
type AccountAddresses struct {
	Primary, Personal string
}

// addresses are the account's, as Keycloak holds them.
func (u AccountUser) addresses() AccountAddresses {
	return AccountAddresses{Primary: u.Email, Personal: u.attribute(personalEmailAttribute)}
}

// addresses are account's before the write and after it.
func (u AccountUpdate) addresses(account AccountUser) AddressChange {
	change := AddressChange{Before: account.addresses(), After: account.addresses()}
	if u.Email != nil {
		change.After.Primary = *u.Email
	}
	if personal, ok := u.Attributes[personalEmailAttribute]; ok {
		change.After.Personal = personal
	}
	return change
}

// AccountNotices tells a person what an administrator changed on their
// account (securitynotice.Notices). Its methods return no error: a change
// that is made stays made, and a notice that cannot be queued is counted
// there.
type AccountNotices interface {
	// HoldAddresses comes before a write of the person's addresses, which
	// are held until AccountChanged: the user sync would otherwise tell the
	// same change a second time.
	HoldAddresses(ctx context.Context, person uuid.UUID, held AccountAddresses)
	// AccountChanged comes after a write that succeeded. addresses are the
	// person's from before the write and after it, nil when it wrote none.
	AccountChanged(ctx context.Context, person uuid.UUID, change AccountChange, addresses *AddressChange)
}

// AddressChange are the account's addresses before a write and after it.
type AddressChange struct {
	Before, After AccountAddresses
}

// tell tells the person of change.
func (s *UserAccounts) tell(ctx context.Context, person uuid.UUID, change AccountChange) {
	if s.o.Notices != nil {
		s.o.Notices.AccountChanged(ctx, person, change, nil)
	}
}

// writeAddresses makes do, a write that leaves the person with addresses.After,
// and tells them of change. An empty change is not told.
func (s *UserAccounts) writeAddresses(ctx context.Context, person uuid.UUID, change AccountChange, addresses AddressChange, do func() error) error {
	if s.o.Notices == nil {
		return do()
	}
	s.o.Notices.HoldAddresses(ctx, person, addresses.Before)
	if err := do(); err != nil {
		return err
	}
	if change != "" {
		s.o.Notices.AccountChanged(ctx, person, change, &addresses)
	}
	return nil
}

// addressChange names a write of the addresses: which of them it changed,
// or, when it changed neither, that it vouched for one; empty when it did
// not do that either.
func addressChange(a AddressChange, verified bool) AccountChange {
	primary := NormalizeAddress(a.Before.Primary) != NormalizeAddress(a.After.Primary)
	personal := NormalizeAddress(a.Before.Personal) != NormalizeAddress(a.After.Personal)
	switch {
	case primary && personal:
		return AccountChangeBothEmails
	case primary:
		return AccountChangePrimaryEmail
	case personal:
		return AccountChangePersonalEmail
	case verified:
		return AccountChangeEmailVerified
	}
	return ""
}
