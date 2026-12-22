package identity

import (
	"slices"
	"strings"
	"time"
)

// ProvenAddresses are the addresses u has shown to be theirs, normalised:
// the Primary e-mail with Keycloak's emailVerified, the School e-mail while
// links has the YTÜ identity provider ytuProvider, and the proven Personal
// e-mail. Each of them signs the person in.
func ProvenAddresses(u AccountUser, links []LinkedIdentity, ytuProvider string) []string {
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
	if slices.ContainsFunc(links, func(l LinkedIdentity) bool { return l.Provider == ytuProvider }) {
		add(u.attribute(schoolEmailAttribute))
	}
	if PersonalEmailProven(u.attribute(personalEmailVerifiedAtAttribute)) {
		add(u.attribute(personalEmailAttribute))
	}
	return out
}

// PersonalEmailProven reports whether the proof stamp of a Personal e-mail
// (personalEmailVerifiedAt) reads as a moment, as sky-account reads it
// (IdentityResource.isPersonalEmailVerified). It is enough to sign in with
// the address and to make it the Primary one.
func PersonalEmailProven(stamp string) bool {
	_, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(stamp))
	return err == nil
}
