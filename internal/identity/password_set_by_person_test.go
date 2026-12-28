package identity_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/identity"
)

func TestKeycloakPasswordSetByPerson(t *testing.T) {
	const from, to = 1760000000000, 1760000010000
	row := func(at, credential string) string {
		return `{"time":` + at + `,"type":"UPDATE_CREDENTIAL","ipAddress":"203.0.113.9","details":{"credential_type":"` + credential + `","username":"ada"}}`
	}
	f := newAccountKeycloak()
	k := f.serve(t)
	for name, tc := range map[string]struct {
		answer accountAnswer
		want   bool
		err    error
	}{
		"at the start":      {answer: accountAnswer{200, "[" + row("1760000000000", "password") + "]"}, want: true},
		"at the end":        {answer: accountAnswer{200, "[" + row("1760000010000", "password") + "]"}, want: true},
		"before it":         {answer: accountAnswer{200, "[" + row("1759999999999", "password") + "]"}},
		"after it":          {answer: accountAnswer{200, "[" + row("1760000010001", "password") + "]"}},
		"a passkey":         {answer: accountAnswer{200, "[" + row("1760000000001", "webauthn-passwordless") + "]"}},
		"after a passkey":   {answer: accountAnswer{200, "[" + row("1760000000001", "otp") + "," + row("1760000000002", "password") + "]"}, want: true},
		"no details":        {answer: accountAnswer{200, `[{"time":1760000000001,"type":"UPDATE_CREDENTIAL"}]`}},
		"nothing":           {answer: accountAnswer{200, `[]`}},
		"no view-events":    {answer: accountAnswer{403, `{"error":"unknown_error"}`}, err: identity.ErrEventsUnavailable},
		"keycloak is stuck": {answer: accountAnswer{503, `ada`}, err: errAny},
	} {
		t.Run(name, func(t *testing.T) {
			f.mu.Lock()
			f.answers["GET /events"] = tc.answer
			f.mu.Unlock()
			got, err := k.PasswordSetByPerson(t.Context(), f.id, time.UnixMilli(from), time.UnixMilli(to))
			if got != tc.want || (err != nil) != (tc.err != nil) || (tc.err != nil && tc.err != errAny && !errors.Is(err, tc.err)) {
				t.Fatalf("got %t, %v", got, err)
			}
			if err != nil && (strings.Contains(err.Error(), "ada") || strings.Contains(err.Error(), f.id.String())) {
				t.Fatalf("the error names the person: %v", err)
			}
		})
	}
	for _, want := range []string{"user=" + f.id.String(), "type=UPDATE_CREDENTIAL", "dateFrom=1760000000000", "direction=asc", "max=20"} {
		if q := f.last().path; !strings.Contains(q, want) {
			t.Errorf("query %s has no %s", q, want)
		}
	}
}

// errAny is any error.
var errAny = errors.New("any")
