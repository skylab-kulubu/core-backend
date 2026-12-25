package recordnotice

import "testing"

func TestResultURL(t *testing.T) {
	t.Parallel()
	const site = "https://site.example.test"
	for _, tc := range []struct{ site, slug, want string }{
		{site, "agc-hafta-7-1f9c2e", site + "/yarisma/agc-hafta-7-1f9c2e"},
		{site, "", ""},
		{"", "agc-hafta-7-1f9c2e", ""},
		{"", "", ""},
	} {
		if got := resultURL(tc.site, tc.slug); got != tc.want {
			t.Errorf("%q %q: %q, want %q", tc.site, tc.slug, got, tc.want)
		}
	}
}
