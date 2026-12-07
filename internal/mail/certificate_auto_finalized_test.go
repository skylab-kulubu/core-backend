package mail

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The publisher's mail goes by key to /single with its variables under the
// outbox row's Idempotency-Key; an empty key, a nil mailer and no address
// send nothing and say the mail is not configured.
func TestSkyNotifyCertificateAutoFinalized(t *testing.T) {
	t.Parallel()
	var gotPath, gotKey string
	var payload map[string]any
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++
		gotPath, gotKey = r.URL.Path, r.Header.Get("Idempotency-Key")
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	mailer := &SkyNotify{BaseURL: srv.URL, CertificateAutoFinalizedTemplateKey: DefaultCertificateAutoFinalizedTemplateKey, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	if err := mailer.CertificateAutoFinalizedMail(t.Context(), "key-1", "ada@example.com", "Ada Lovelace", map[string]string{"EventName": "ARTLAB", "CertificateCount": "12"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/mail_tasks/single" || gotKey != "key-1" || payload["template_key"] != "core.certificate-auto-finalized" || payload["recipient_email"] != "ada@example.com" {
		t.Fatalf("path %q key %q payload %v", gotPath, gotKey, payload)
	}
	if vars, _ := payload["body_variables"].(map[string]any); vars["CertificateCount"] != "12" || vars["EventName"] != "ARTLAB" {
		t.Fatalf("variables %v", payload["body_variables"])
	}

	off := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	var none *SkyNotify
	for _, err := range []error{
		off.CertificateAutoFinalizedMail(t.Context(), "k", "ada@example.com", "Ada", nil),
		mailer.CertificateAutoFinalizedMail(t.Context(), "k", " ", "Ada", nil),
		none.CertificateAutoFinalizedMail(t.Context(), "k", "ada@example.com", "Ada", nil),
	} {
		if !errors.Is(err, ErrTemplateUnconfigured) {
			t.Fatalf("err %v, want ErrTemplateUnconfigured", err)
		}
	}
	if posts != 1 {
		t.Fatalf("%d posts, want 1", posts)
	}
}
