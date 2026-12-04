package authn

import "time"

// SetJWKSClock replaces j's clock, for tests.
func SetJWKSClock(j *JWKS, now func() time.Time) { j.now = now }
