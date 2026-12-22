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
	ytu := []identity.LinkedIdentity{{Provider: "OBS"}}
	for name, tc := range map[string]struct {
		user  identity.AccountUser
		links []identity.LinkedIdentity
		want  []string
	}{
		"verified primary":           {identity.AccountUser{Enabled: true, Email: "Ada@Example.test", EmailVerified: true}, nil, []string{"ada@example.test"}},
		"unverified primary":         {identity.AccountUser{Enabled: true, Email: "ada@example.test"}, nil, nil},
		"a linked YTÜ account":       {identity.AccountUser{Enabled: true, Attributes: attributes}, ytu, []string{"ada@std.yildiz.edu.tr", "ada@example.test"}},
		"the link taken off":         {identity.AccountUser{Enabled: true, Attributes: attributes}, nil, []string{"ada@example.test"}},
		"linked to another provider": {identity.AccountUser{Enabled: true, Attributes: attributes}, []identity.LinkedIdentity{{Provider: "github"}}, []string{"ada@example.test"}},
		"primary is the school one":  {identity.AccountUser{Enabled: true, Email: "ada@std.yildiz.edu.tr", EmailVerified: true, Attributes: attributes}, ytu, []string{"ada@std.yildiz.edu.tr", "ada@example.test"}},
		"a personal one unproven":    {identity.AccountUser{Enabled: true, Attributes: map[string][]string{"personalEmail": {"ada@example.test"}, "personalEmailVerifiedAt": {"yes"}}}, nil, nil},
		"a disabled account":         {identity.AccountUser{Email: "ada@example.test", EmailVerified: true, Attributes: attributes}, ytu, nil},
		"a client's service account": {identity.AccountUser{Enabled: true, ServiceAccount: true, Email: "ada@example.test", EmailVerified: true}, ytu, nil},
	} {
		if got := identity.ProvenAddresses(tc.user, tc.links, "OBS"); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
