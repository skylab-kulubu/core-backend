package mail

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSkyNotifyConsentConfirmationPostsByKey(t *testing.T) {
	t.Parallel()
	var gotPath, gotKey string
	var payload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotKey = r.URL.Path, r.Header.Get("Idempotency-Key")
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	mailer := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	err := mailer.ConsentConfirmationMail(t.Context(), "core-mail-outbox:consent_confirmation:1", "core.contact-consent-confirm", "ada@example.com", map[string]string{
		"confirmUrl": "https://api.example.test/v1/consents/confirm?token=x",
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/mail_tasks/single" || gotKey != "core-mail-outbox:consent_confirmation:1" {
		t.Fatalf("path %q key %q", gotPath, gotKey)
	}
	if payload["template_key"] != "core.contact-consent-confirm" || payload["recipient_email"] != "ada@example.com" || payload["template_id"] != nil {
		t.Fatalf("payload %v", payload)
	}
	// Whoever typed the address may have typed any name: none is sent.
	if name, _ := payload["recipient_full_name"].(string); name != "" {
		t.Fatalf("the confirmation mail carries a name: %q", name)
	}
	vars, _ := payload["body_variables"].(map[string]any)
	if vars["confirmUrl"] != "https://api.example.test/v1/consents/confirm?token=x" {
		t.Fatalf("vars %v", vars)
	}
}

// What SkyNotify answered comes back: the outbox retries or settles by it.
func TestSkyNotifyConsentConfirmationReportsTheAnswer(t *testing.T) {
	t.Parallel()
	status := http.StatusServiceUnavailable
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	t.Cleanup(srv.Close)
	mailer := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	var refused *SendError
	if err := mailer.ConsentConfirmationMail(t.Context(), "k", "core.contact-consent-confirm", "ada@example.com", nil); !errors.As(err, &refused) || refused.Status != 503 || refused.Permanent() {
		t.Fatalf("503: %v", err)
	}
	status = http.StatusBadRequest
	if err := mailer.ConsentConfirmationMail(t.Context(), "k", "core.contact-consent-confirm", "ada@example.com", nil); !errors.As(err, &refused) || !refused.Permanent() {
		t.Fatalf("400: %v", err)
	}
	srv.Close()
	if err := mailer.ConsentConfirmationMail(t.Context(), "k", "core.contact-consent-confirm", "ada@example.com", nil); !errors.As(err, &refused) || refused.Status != 0 {
		t.Fatalf("unreachable: %v", err)
	}
}

func TestSkyNotifyConsentConfirmationWithoutKeyIsUnconfigured(t *testing.T) {
	t.Parallel()
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	t.Cleanup(srv.Close)
	mailer := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	if err := mailer.ConsentConfirmationMail(t.Context(), "k", " ", "ada@example.com", nil); !errors.Is(err, ErrTemplateUnconfigured) {
		t.Fatalf("err %v", err)
	}
	if called {
		t.Fatal("posted without a template key")
	}
}
