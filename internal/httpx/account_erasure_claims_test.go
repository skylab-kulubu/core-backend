package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// The person of the claim check fixtures. None of it may reach an error
// body or a log line.
var claimTestAddresses = []string{"ada.claim@std.yildiz.edu.tr", "ada.claim@example.test"}

func accountErasurePath(id string) string { return "/v1/account-erasures/" + id }

// claimSource answers the claim check from its fields and records who asked.
type claimSource struct {
	mu      sync.Mutex
	subject uuid.UUID
	err     error
	asked   []string
}

func (s *claimSource) Claim(_ context.Context, requestID uuid.UUID, service erasure.Service) (account.ErasureClaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, service.Name)
	if s.err != nil {
		return account.ErasureClaim{}, s.err
	}
	return account.ErasureClaim{RequestID: requestID, SubjectID: s.subject, Emails: claimTestAddresses}, nil
}

type claimEnv struct {
	app    *fiber.App
	keys   *testauth.Bundle
	source *claimSource
}

func newClaimEnv(t *testing.T, source *claimSource) claimEnv {
	t.Helper()
	keys := testauth.New(t)
	deps := memoryDepsOver(identity.NewMemory(), identity.Options{})
	deps.ParseToken = keys.Parse()
	if source != nil {
		deps.AccountErasureClaims = source
	}
	return claimEnv{app: httpx.New(deps), keys: keys, source: source}
}

// serviceToken is a client-credentials token of client holding core's roles.
func (e claimEnv) serviceToken(t *testing.T, client string, roles ...string) string {
	t.Helper()
	return e.keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "azp": client, "client_id": client,
		"resource_access": map[string]any{"core": map[string]any{"roles": roles}},
	})
}

// SkyNotify's and Forms' service accounts with account-erasures:read read
// the person and the addresses of a live request back, each for its own
// registry step.
func TestAccountErasureClaimAnswersTheTwoServices(t *testing.T) {
	source := &claimSource{subject: uuid.New()}
	env := newClaimEnv(t, source)
	requestID := uuid.NewString()
	for _, client := range []string{"skynotify-backend", "forms"} {
		got := audienceCall(t, env.app, env.serviceToken(t, client, account.ErasureClaimRole), fiber.MethodGet, accountErasurePath(requestID), "")
		if got.status != fiber.StatusOK || got.header.Get(fiber.HeaderCacheControl) != "no-store" {
			t.Fatalf("%s: %d %v %s", client, got.status, got.header, got.raw)
		}
		var body struct {
			RequestID string   `json:"request_id"`
			SubjectID string   `json:"subject_id"`
			Emails    []string `json:"emails"`
		}
		if err := json.Unmarshal(got.raw, &body); err != nil {
			t.Fatal(err)
		}
		if body.RequestID != requestID || body.SubjectID != source.subject.String() || strings.Join(body.Emails, ",") != strings.Join(claimTestAddresses, ",") {
			t.Fatalf("%s: %s", client, got.raw)
		}
	}
	if strings.Join(source.asked, ",") != "skynotify,forms" {
		t.Fatalf("services asked for = %v", source.asked)
	}
}

// A person's token, a service account without the role and a service account
// of another client are refused alike (403 erasure_forbidden), before the
// request is looked up; no token is 401.
func TestAccountErasureClaimRefusesEveryoneElse(t *testing.T) {
	source := &claimSource{subject: uuid.New()}
	env := newClaimEnv(t, source)
	path := accountErasurePath(uuid.NewString())
	personWithRole := env.keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "azp": "skynotify-backend", "groups": []string{"/YK"},
		"resource_access": map[string]any{"core": map[string]any{"roles": []string{account.ErasureClaimRole}}},
	})
	for name, token := range map[string]string{
		"person with the role":         personWithRole,
		"person":                       groupToken(t, env.keys, uuid.NewString(), "/YK"),
		"skynotify without the role":   env.serviceToken(t, "skynotify-backend", "audience:read"),
		"forms without the role":       env.serviceToken(t, "forms", "users:read"),
		"skymail with the role":        env.serviceToken(t, "skymail", account.ErasureClaimRole),
		"core-erasure with the role":   env.serviceToken(t, "core-erasure", account.ErasureClaimRole),
		"another client with the role": env.serviceToken(t, "place", account.ErasureClaimRole),
	} {
		got := audienceCall(t, env.app, token, fiber.MethodGet, path, "")
		if got.status != fiber.StatusForbidden || !strings.Contains(string(got.raw), `"erasure_forbidden"`) {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
	}
	if got := audienceCall(t, env.app, "", fiber.MethodGet, path, ""); got.status != fiber.StatusUnauthorized {
		t.Fatalf("no token: %d %s", got.status, got.raw)
	}
	if len(source.asked) != 0 {
		t.Fatalf("a refused caller reached the source: %v", source.asked)
	}
}

// Unknown, not live, unreadable addresses and no source each answer their
// fixed code; the bodies and the log carry neither an address nor the
// subject.
func TestAccountErasureClaimAnswersEachStateWithItsCode(t *testing.T) {
	subject := uuid.New()
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)

	var answers []string
	for _, tc := range []struct {
		name       string
		err        error
		nilSource  bool
		path       string
		status     int
		code       string
		retryAfter string
	}{
		{name: "not found", err: account.ErrErasureNotFound, status: fiber.StatusNotFound, code: "erasure_not_found"},
		{name: "not a request id", path: accountErasurePath("not-a-uuid"), status: fiber.StatusNotFound, code: "erasure_not_found"},
		{name: "upper-case request id", path: accountErasurePath(strings.ToUpper(uuid.NewString())), status: fiber.StatusNotFound, code: "erasure_not_found"},
		{name: "not live", err: account.ErrErasureNotLive, status: fiber.StatusGone, code: "erasure_not_live"},
		{
			name: "addresses unavailable", err: errors.Join(account.ErrErasureAddressesUnavailable, errors.New("identity: user address lookup failed with status 503")),
			status: fiber.StatusServiceUnavailable, code: "erasure_addresses_unavailable", retryAfter: "30",
		},
		{name: "no source", nilSource: true, status: fiber.StatusServiceUnavailable, code: "erasure_addresses_unavailable", retryAfter: "30"},
		{name: "store failure", err: errors.New("account erasure: request could not be read"), status: fiber.StatusInternalServerError},
	} {
		source := &claimSource{subject: subject, err: tc.err}
		if tc.nilSource {
			source = nil
		}
		env := newClaimEnv(t, source)
		path := tc.path
		if path == "" {
			path = accountErasurePath(uuid.NewString())
		}
		got := audienceCall(t, env.app, env.serviceToken(t, "skynotify-backend", account.ErasureClaimRole), fiber.MethodGet, path, "")
		if got.status != tc.status || (tc.code != "" && !strings.Contains(string(got.raw), `"`+tc.code+`"`)) ||
			got.header.Get(fiber.HeaderRetryAfter) != tc.retryAfter {
			t.Fatalf("%s: %d %v %s", tc.name, got.status, got.header, got.raw)
		}
		answers = append(answers, string(got.raw))
	}
	if !strings.Contains(logged.String(), `"event":"account_erasure_claim_check"`) {
		t.Fatalf("no outcome line: %q", logged.String())
	}
	for what, text := range map[string]string{"answers": strings.Join(answers, "\n"), "log": logged.String()} {
		for _, value := range append([]string{subject.String()}, claimTestAddresses...) {
			if strings.Contains(text, value) {
				t.Fatalf("the %s carry personal data: %s", what, text)
			}
		}
	}
}

// Each service client has 60 claim checks a minute; past them 429
// erasure_rate_limited with Retry-After, while the other client keeps its
// own.
func TestAccountErasureClaimLimitsEachClient(t *testing.T) {
	env := newClaimEnv(t, &claimSource{err: account.ErrErasureNotLive})
	skynotify := env.serviceToken(t, "skynotify-backend", account.ErasureClaimRole)
	path := accountErasurePath(uuid.NewString())
	for i := range handlers.AccountErasureClaimsPerClientMinute {
		if got := audienceCall(t, env.app, skynotify, fiber.MethodGet, path, ""); got.status != fiber.StatusGone {
			t.Fatalf("request %d: %d %s", i, got.status, got.raw)
		}
	}
	got := audienceCall(t, env.app, skynotify, fiber.MethodGet, path, "")
	if got.status != fiber.StatusTooManyRequests || got.header.Get(fiber.HeaderRetryAfter) == "" || !strings.Contains(string(got.raw), `"erasure_rate_limited"`) {
		t.Fatalf("over budget: %d %v %s", got.status, got.header, got.raw)
	}
	if got := audienceCall(t, env.app, env.serviceToken(t, "forms", account.ErasureClaimRole), fiber.MethodGet, path, ""); got.status != fiber.StatusGone {
		t.Fatalf("forms: %d %s", got.status, got.raw)
	}
}

// The claim check's answers match the document (documentedResponse).
func TestOpenAPISampleAccountErasureClaim(t *testing.T) {
	path := "/account-erasures/{requestId}"
	live := newClaimEnv(t, &claimSource{subject: uuid.New()})
	skynotify := live.serviceToken(t, "skynotify-backend", account.ErasureClaimRole)
	linksSampleCall(t, live.app, fiber.MethodGet, accountErasurePath(uuid.NewString()), path, skynotify, "", fiber.StatusOK)
	linksSampleCall(t, live.app, fiber.MethodGet, accountErasurePath(uuid.NewString()), path, live.serviceToken(t, "skymail", account.ErasureClaimRole), "", fiber.StatusForbidden)
	linksSampleCall(t, live.app, fiber.MethodGet, accountErasurePath(uuid.NewString()), path, "", "", fiber.StatusUnauthorized)
	linksSampleCall(t, live.app, fiber.MethodGet, accountErasurePath("nope"), path, skynotify, "", fiber.StatusNotFound)

	gone := newClaimEnv(t, &claimSource{err: account.ErrErasureNotLive})
	linksSampleCall(t, gone.app, fiber.MethodGet, accountErasurePath(uuid.NewString()), path, gone.serviceToken(t, "forms", account.ErasureClaimRole), "", fiber.StatusGone)
	off := newClaimEnv(t, nil)
	linksSampleCall(t, off.app, fiber.MethodGet, accountErasurePath(uuid.NewString()), path, off.serviceToken(t, "forms", account.ErasureClaimRole), "", fiber.StatusServiceUnavailable)
}
