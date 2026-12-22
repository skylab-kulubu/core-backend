package identity_test

import (
	"slices"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/identity"
)

func TestProvenAddresses(t *testing.T) {
	t.Parallel()
	attributes := map[string][]string{
		"schoolEmail":   {" Ada@Std.Yildiz.edu.tr "},
		"personalEmail": {"ada@example.test"}, "personalEmailVerifiedAt": {"2026-09-21T14:13:20Z"},
		"clubEmail": {"ada@yildizskylab.com"},
	}
	for name, tc := range map[string]struct {
		user   identity.AccountUser
		linked bool
		want   []string
	}{
		"verified primary":           {identity.AccountUser{Enabled: true, Email: "Ada@Example.test", EmailVerified: true}, false, []string{"ada@example.test"}},
		"unverified primary":         {identity.AccountUser{Enabled: true, Email: "ada@example.test"}, false, nil},
		"school of a YTÜ account":    {identity.AccountUser{Enabled: true, Email: "ada@example.test", Attributes: attributes}, true, []string{"ada@std.yildiz.edu.tr"}},
		"school of no YTÜ account":   {identity.AccountUser{Enabled: true, Email: "ada@example.test", Attributes: attributes}, false, nil},
		"primary is the school one":  {identity.AccountUser{Enabled: true, Email: "ada@std.yildiz.edu.tr", EmailVerified: true, Attributes: attributes}, true, []string{"ada@std.yildiz.edu.tr"}},
		"the personal one's stamp":   {identity.AccountUser{Enabled: true, Attributes: attributes}, false, nil},
		"a disabled account":         {identity.AccountUser{Email: "ada@example.test", EmailVerified: true, Attributes: attributes}, true, nil},
		"a client's service account": {identity.AccountUser{Enabled: true, ServiceAccount: true, Email: "ada@example.test", EmailVerified: true}, true, nil},
	} {
		if got := identity.ProvenAddresses(tc.user, tc.linked); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
