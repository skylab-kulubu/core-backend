package identity

import "slices"

// ProvenAddresses are the addresses u has shown to be theirs, normalised:
// the Primary e-mail with Keycloak's emailVerified, and the School e-mail of
// a Verified YTÜ account (users.ytu_linked), which comes from the YTÜ sign-in
// alone.
//
// The Personal e-mail is left out unless it is the Primary one. Its stamp
// (personalEmailVerifiedAt) does not say how it was proven: sky-account
// writes it after a code, but core's own console writes the same stamp on an
// administrator's word (UserAccounts.ChangeEmail, VerifyEmail), and so did
// the adoption of the addresses from before the two e-mails.
func ProvenAddresses(u AccountUser, ytuLinked bool) []string {
	if !u.Enabled || u.ServiceAccount {
		return nil
	}
	var out []string
	add := func(raw string) {
		if address := NormalizeAddress(raw); address != "" && !slices.Contains(out, address) {
			out = append(out, address)
		}
	}
	if u.EmailVerified {
		add(u.Email)
	}
	if ytuLinked {
		add(u.attribute(schoolEmailAttribute))
	}
	return out
}
