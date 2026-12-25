package mail

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestRecordNotice(t *testing.T) {
	t.Parallel()
	person := uuid.New()
	var body, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, key = r.URL.Path+" "+string(raw), r.Header.Get("Idempotency-Key")
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	s := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	if err := s.RecordNotice(t.Context(), GuestItemsLinkedType, "k-1", person, map[string]any{"Count": 3}); err != nil {
		t.Fatal(err)
	}
	want := `/v1/notifications {"type":"core.guest-items-linked","recipients":[{"sub":"` + person.String() + `"}],"variables":{"Count":3}}`
	if body != want || key != "k-1" {
		t.Fatalf("posted %s under %q", body, key)
	}
	if err := s.RecordMail(t.Context(), CertificateRevokedType, "k-2", "konuk@example.test", "Ada Konuk", map[string]string{"Serial": "S-1"}); err != nil {
		t.Fatal(err)
	}
	if want := `/v1/mail_tasks/single {"body_variables":{"Serial":"S-1"},"recipient_email":"konuk@example.test","recipient_full_name":"Ada Konuk","template_key":"core.certificate-revoked"}`; body != want || key != "k-2" {
		t.Fatalf("posted %s under %q", body, key)
	}
	var refused *SendError
	if err := s.RecordMail(t.Context(), CertificateRevokedType, "k", "", "", nil); !errors.As(err, &refused) || !refused.Permanent() {
		t.Fatalf("no address: %v", err)
	}
	if err := s.RecordNotice(t.Context(), GuestItemsLinkedType, "k", uuid.Nil, nil); !errors.As(err, &refused) || !refused.Permanent() {
		t.Fatalf("nobody: %v", err)
	}
	if err := (&SkyNotify{}).RecordNotice(t.Context(), GuestItemsLinkedType, "k", person, nil); !errors.Is(err, ErrTemplateUnconfigured) {
		t.Fatalf("no SkyNotify: %v", err)
	}
}
