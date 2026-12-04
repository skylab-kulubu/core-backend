package mail

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// WelcomeOutcome is what became of one Welcome mail. The user sync
// (docs/user-sync.md) marks the person welcomed once SkyNotify took the mail
// or refused it for good, and sends again under the same Idempotency-Key
// otherwise.
type WelcomeOutcome string

const (
	// WelcomeSent: SkyNotify took the mail task (2xx), now or on an earlier
	// try under the same Idempotency-Key (its first answer again, or 422
	// mail_task.idempotency_key_reused when the variables changed since).
	WelcomeSent WelcomeOutcome = "sent"
	// WelcomeRefused: SkyNotify refused the mail itself for good (400, 413,
	// any other 422: an address or body it will not take). No mail task was written,
	// and sending the same mail again would be refused again.
	WelcomeRefused WelcomeOutcome = "refused"
	// WelcomeDeferred: SkyNotify refused the mail for now: any other status,
	// which is about core's setup or SkyNotify's state rather than the mail
	// (401, 403: token, role or audience; 404: template not seeded; 409:
	// template not publishable; 408, 429, 5xx). No mail task was written; a
	// later try may succeed.
	WelcomeDeferred WelcomeOutcome = "deferred"
	// WelcomeNotSent: nothing left core: no template is configured, no token
	// came, or SkyNotify could not be connected to.
	WelcomeNotSent WelcomeOutcome = "not_sent"
	// WelcomeUnknown: the request went out and no answer came back, so
	// SkyNotify may have taken it. The next try goes under the same
	// Idempotency-Key: SkyNotify answers it with the first answer if it did.
	WelcomeUnknown WelcomeOutcome = "unknown"
	// WelcomeExpired: the user sync's, never a send's: the person's first
	// try is older than SkyNotify keeps a key (WelcomeKeyLimit), so another
	// try could mail twice; the person is marked without one.
	WelcomeExpired WelcomeOutcome = "expired"
)

// WelcomeOutcomes lists every outcome, in the order metrics print them.
var WelcomeOutcomes = []WelcomeOutcome{WelcomeSent, WelcomeRefused, WelcomeDeferred, WelcomeNotSent, WelcomeUnknown, WelcomeExpired}

// WelcomeIdempotencyKeyPrefix names a person's Welcome mail at SkyNotify:
// the prefix and the person's id (their Keycloak sub), the same on every
// try. SkyNotify keeps a key 72 hours.
const WelcomeIdempotencyKeyPrefix = "core-welcome:"

// WelcomeKeyLimit is how long after a person's first try the user sync
// tries again under the same key: well inside SkyNotify's 72 hours, as the
// certificate mail's MailKeyLimit.
const WelcomeKeyLimit = 48 * time.Hour

// welcomeKey is u's Welcome mail's Idempotency-Key; none for a user without
// an id.
func welcomeKey(u user.User) string {
	if u.ID == uuid.Nil {
		return ""
	}
	return WelcomeIdempotencyKeyPrefix + u.ID.String()
}

// Diagnostic reasons only the Welcome mail logs (the other kinds stay silent
// about them, as they always have).
const (
	reasonTokenUnavailable = "token_unavailable"
	reasonUnreachable      = "unreachable"
	reasonNoAnswer         = "no_answer"
)

// WelcomeConfigured reports whether the Welcome mail can be addressed (a
// template key or id) and sent (a SkyNotify address).
func (s *SkyNotify) WelcomeConfigured() bool {
	return s != nil && strings.TrimSpace(s.BaseURL) != "" && s.welcomeTemplate().configured()
}

// Welcome posts u's Welcome mail by its template key, falling back to the
// template id when SkyNotify does not know the key, and says what became of it.
// Both its posts (the template key's and the id's) go under u's one
// Idempotency-Key (welcomeKey), so a try after one that got no answer cannot
// mail twice, whichever template it reached SkyNotify by: the key is the
// first try's. SkyNotify stores a key only with a mail it took, so the id's
// post after the key's 404 is the key's first; a later try with the other
// template is another body under a key that went, 422
// mail_task.idempotency_key_reused, which is sent. Every outcome but sent is warned about in the log (event
// skynotify_call_failed, kind welcome) with no recipient, name or template.
func (s *SkyNotify) Welcome(ctx context.Context, u user.User) WelcomeOutcome {
	tpl := s.welcomeTemplate()
	if s.noBaseURL() || !s.WelcomeConfigured() {
		// Said once at startup (WarnUnconfiguredTemplates).
		return WelcomeNotSent
	}
	token, err := s.Tokens.Token(ctx)
	if err != nil || token == "" {
		warn(s.Logger, eventCallFailed, kindWelcome, 0, reasonTokenUnavailable, "")
		return WelcomeNotSent
	}
	fullName := strings.TrimSpace(u.FirstName + " " + u.LastName)
	vars := map[string]string{
		"FirstName":   u.FirstName,
		"LastName":    u.LastName,
		"Email":       u.Email,
		"Username":    u.Username,
		"SchoolEmail": u.SchoolEmail,
		"SkyNumber":   u.SkyNumber,
		"CreatedAt":   u.CreatedAt.UTC().Format(time.RFC3339),
	}
	key := welcomeKey(u)
	attempt := func(t template, key string) (int, WelcomeOutcome) {
		status, reached, code := s.postTask(ctx, kindWelcome, token, key, t.task(u.Email, fullName, vars))
		switch {
		case succeeded(status):
			return status, WelcomeSent
		case key != "" && status == http.StatusUnprocessableEntity && strings.HasSuffix(code, "idempotency_key_reused"):
			// An earlier try under this key went, with other variables
			// (a name changed since).
			return status, WelcomeSent
		case status != 0 && permanentRefusal(status):
			return status, WelcomeRefused
		case status != 0:
			return status, WelcomeDeferred
		case !reached:
			warn(s.Logger, eventCallFailed, kindWelcome, 0, reasonUnreachable, "")
			return 0, WelcomeNotSent
		default:
			warn(s.Logger, eventCallFailed, kindWelcome, 0, reasonNoAnswer, "")
			return 0, WelcomeUnknown
		}
	}
	if tpl.key != "" {
		status, outcome := attempt(template{key: tpl.key}, key)
		// A key SkyNotify does not know is the one refusal the id can still
		// answer, because the key may not be seeded yet.
		if status != http.StatusNotFound || tpl.id == uuid.Nil {
			return outcome
		}
		warn(s.Logger, eventCallFailed, kindWelcome, status, reasonKeyFallback, "")
	}
	_, outcome := attempt(template{id: tpl.id}, key)
	return outcome
}

// permanentRefusal reports a refusal of the mail itself, which sending it
// again cannot get past: a body SkyNotify will not take (400), one too large
// (413), or an address or variables it cannot use (422). Every other refusal
// is about core's setup or SkyNotify's state (a token, a role, a template) and
// may pass once that is fixed.
func permanentRefusal(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge || status == http.StatusUnprocessableEntity
}
