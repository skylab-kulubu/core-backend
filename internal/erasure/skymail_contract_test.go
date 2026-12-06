package erasure_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// skyMailCounts are the counts SkyMail's receipt carries
// (skymail-backend internal/erasure, docs/account-erasure-command.md §11).
var skyMailCounts = []string{
	"addresses_released", "addresses_cancelled", "addresses_anonymized", "address_periods_cleared",
	"access_rows_deleted", "messages_given_to_team", "assignments_deleted", "reassignments_deleted",
	"signatures_deleted", "drafts_deleted_from_mailbox", "drafts_forgotten", "sends_cleared",
	"actor_columns_replaced", "audit_lines_changed",
}

// skyMailAccepts reads the command as SkyMail's route does
// (skymail-backend internal/handlers/account_erasure.go parseErasureCommand):
// a JSON object of at most 4 KB with exactly request_id, subject_id and
// emails, request_id the path's, subject_id a canonical lower-case UUID, at
// most three plain addresses.
func skyMailAccepts(r *http.Request, body []byte) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || len(body) > 4096 {
		return false
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return false
	}
	var fields map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&fields) != nil || len(fields) != 3 {
		return false
	}
	var requestID, subject string
	var emails []string
	if json.Unmarshal(fields["request_id"], &requestID) != nil ||
		json.Unmarshal(fields["subject_id"], &subject) != nil ||
		json.Unmarshal(fields["emails"], &emails) != nil || emails == nil {
		return false
	}
	id, err := uuid.Parse(requestID)
	if err != nil || len(requestID) != 36 || r.URL.Path != "/v1/account-erasures/"+id.String() {
		return false
	}
	if parsed, err := uuid.Parse(subject); err != nil || parsed.String() != subject {
		return false
	}
	if len(emails) > 3 {
		return false
	}
	for _, email := range emails {
		at := strings.LastIndex(email, "@")
		if email == "" || len(email) > 254 || strings.ContainsAny(email, " \t\r\n") || at <= 0 || at == len(email)-1 {
			return false
		}
	}
	return true
}

// skyMailProblem is SkyMail's problem body for code (application/problem+json).
func skyMailProblem(w http.ResponseWriter, status int, code string, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"code":"` + code + `","message":"m","type":"about:blank","title":"` + http.StatusText(status) +
		`","status":` + strconv.Itoa(status) + `,"detail":"m"}`))
}

func skyMailClient(t *testing.T, service *fakeService, tokens erasure.TokenSource) *erasure.Client {
	t.Helper()
	entry, ok := erasure.ServiceNamed("skymail")
	if !ok {
		t.Fatal("skymail is not in the registry")
	}
	return &erasure.Client{
		Service: entry,
		BaseURL: service.server.URL,
		Tokens:  tokens,
		Now:     func() time.Time { return testNow },
	}
}

// TestSkyMailContract sends core's command to a stand-in for SkyMail's route
// that reads it with SkyMail's own rules and answers each of SkyMail's
// outcomes, and checks how core classifies them (§4).
func TestSkyMailContract(t *testing.T) {
	t.Parallel()

	receipt := func(w http.ResponseWriter) {
		counts := map[string]int64{}
		for i, key := range skyMailCounts {
			counts[key] = int64(i)
		}
		raw, _ := json.Marshal(struct {
			RequestID   string           `json:"request_id"`
			Status      string           `json:"status"`
			CompletedAt time.Time        `json:"completed_at"`
			Counts      map[string]int64 `json:"counts"`
		}{testRequestID.String(), "completed", testNow, counts})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}

	cases := []struct {
		name    string
		respond func(w http.ResponseWriter)
		check   func(t *testing.T, result erasure.Result, err error, tokens *staticTokens)
	}{
		{"completed, first answer and every repeat", receipt, func(t *testing.T, result erasure.Result, err error, _ *staticTokens) {
			if err != nil {
				t.Fatalf("Erase: %v", err)
			}
			if len(result.Counts) != len(skyMailCounts) {
				t.Fatalf("counts = %d keys, want %d", len(result.Counts), len(skyMailCounts))
			}
			for i, key := range skyMailCounts {
				if result.Counts[key] != int64(i) {
					t.Fatalf("counts[%s] = %d, want %d", key, result.Counts[key], i)
				}
			}
		}},
		{"drafts left in info@", func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "30")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"request_id":"` + testRequestID.String() + `","status":"in_progress"}`))
		}, deferredAfter(http.StatusAccepted, 30*time.Second)},
		{"core could not be asked", func(w http.ResponseWriter) {
			skyMailProblem(w, http.StatusServiceUnavailable, "subject_block_unverifiable", "30")
		}, deferredAfter(http.StatusServiceUnavailable, 30*time.Second)},
		{"SkyMail without CORE_URL", func(w http.ResponseWriter) {
			skyMailProblem(w, http.StatusServiceUnavailable, "subject_block_unverifiable", "300")
		}, deferredAfter(http.StatusServiceUnavailable, 300*time.Second)},
		{"Graph down", func(w http.ResponseWriter) {
			skyMailProblem(w, http.StatusServiceUnavailable, "mailbox_unavailable", "30")
		}, deferredAfter(http.StatusServiceUnavailable, 30*time.Second)},
		{"realm keys unreadable", func(w http.ResponseWriter) {
			skyMailProblem(w, http.StatusServiceUnavailable, "token_keys_unavailable", "30")
		}, deferredAfter(http.StatusServiceUnavailable, 30*time.Second)},
		{"store rolled back", func(w http.ResponseWriter) {
			skyMailProblem(w, http.StatusServiceUnavailable, "erasure_store_unavailable", "30")
		}, deferredAfter(http.StatusServiceUnavailable, 30*time.Second)},
		{"caller budget", func(w http.ResponseWriter) {
			skyMailProblem(w, http.StatusTooManyRequests, "erasure_rate_limited", "60")
		}, deferredAfter(http.StatusTooManyRequests, 60*time.Second)},
		{"core says it is not erasing the person", func(w http.ResponseWriter) {
			skyMailProblem(w, http.StatusConflict, "subject_not_blocked", "")
		}, rejectedWith("erase_skymail_rejected_409", false)},
		{"no erase grant", func(w http.ResponseWriter) {
			skyMailProblem(w, http.StatusForbidden, "erasure_forbidden", "")
		}, rejectedWith("erase_skymail_rejected_403", true)},
		{"command refused", func(w http.ResponseWriter) {
			skyMailProblem(w, http.StatusBadRequest, "invalid_erasure_command", "")
		}, rejectedWith("erase_skymail_rejected_400", false)},
		{"token not proven", func(w http.ResponseWriter) {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			skyMailProblem(w, http.StatusUnauthorized, "erasure_unauthorized", "")
		}, func(t *testing.T, _ erasure.Result, err error, tokens *staticTokens) {
			var ordinary *erasure.Error
			if !errors.As(err, &ordinary) || ordinary.Step != user.DeletionStepEraseSkyMail {
				t.Fatalf("err = %#v, want an ordinary erase_skymail failure", err)
			}
			if tokens.invalidated != 1 {
				t.Fatalf("token invalidated %d times, want 1", tokens.invalidated)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var refused atomic.Bool
			service := newFakeService(t, func(w http.ResponseWriter, r *http.Request) {})
			service.respond = func(w http.ResponseWriter, r *http.Request) {
				service.mu.Lock()
				body := service.calls[len(service.calls)-1].body
				service.mu.Unlock()
				if r.Method != http.MethodPut || !skyMailAccepts(r, body) {
					refused.Store(true)
					skyMailProblem(w, http.StatusBadRequest, "invalid_erasure_command", "")
					return
				}
				c.respond(w)
			}
			tokens := &staticTokens{token: "core-erasure-token"}
			result, err := skyMailClient(t, service, tokens).Erase(t.Context(), command())
			if refused.Load() {
				t.Fatal("SkyMail's rules refuse core's command")
			}
			if err != nil {
				assertNoPII(t, err.Error())
			}
			c.check(t, result, err, tokens)
		})
	}
}

func deferredAfter(status int, wait time.Duration) func(*testing.T, erasure.Result, error, *staticTokens) {
	return func(t *testing.T, _ erasure.Result, err error, _ *staticTokens) {
		t.Helper()
		var deferred *erasure.DeferredError
		if !errors.As(err, &deferred) || deferred.Step != user.DeletionStepEraseSkyMail || deferred.Status != status {
			t.Fatalf("err = %#v, want erase_skymail deferred with status %d", err, status)
		}
		if got := deferred.RetryAt().Sub(testNow); got != wait {
			t.Fatalf("retry after %s, want %s", got, wait)
		}
	}
}

func rejectedWith(code string, invalidates bool) func(*testing.T, erasure.Result, error, *staticTokens) {
	return func(t *testing.T, _ erasure.Result, err error, tokens *staticTokens) {
		t.Helper()
		var rejected *erasure.RejectedError
		if !errors.As(err, &rejected) || rejected.PermanentCode() != code {
			t.Fatalf("err = %#v, want %s", err, code)
		}
		if got := tokens.invalidated > 0; got != invalidates {
			t.Fatalf("token invalidated = %v, want %v", got, invalidates)
		}
	}
}
