package mail

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// Every variable goes every time, and nothing else.
func TestSkyNotifyAccessRequest(t *testing.T) {
	t.Parallel()
	var payload map[string]any
	var path, key string
	status := http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key, payload = r.URL.Path, r.Header.Get("Idempotency-Key"), nil
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"code":"template.render"}`)
	}))
	t.Cleanup(srv.Close)
	var logs bytes.Buffer
	sky := &SkyNotify{BaseURL: srv.URL, AccessRequestTemplateKey: DefaultAccessRequestTemplateKey, Tokens: StaticToken("tok"), HTTP: srv.Client(), Logger: log.New(&logs, "", 0)}
	in := AccessRequest{Notice: "denied", TeamName: "WEBLAB", RequestsURL: "https://my.test/permissions"}
	if err := sky.AccessRequest(t.Context(), "core:key", "ada@example.test", "Ada Yılmaz", in); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(payload, map[string]any{
		"template_key": "club.access-request", "recipient_email": "ada@example.test", "recipient_full_name": "Ada Yılmaz",
		"body_variables": map[string]any{"Notice": "denied", "RequesterName": "", "TeamName": "WEBLAB", "RequestsUrl": "https://my.test/permissions", "ExpiresAt": ""},
	}) || path != "/v1/mail_tasks/single" || key != "core:key" {
		t.Fatalf("%s %s %v", path, key, payload)
	}

	// The count goes only when there is more than one.
	for waiting, want := range map[int]any{1: nil, 3: 3.0} {
		if err := sky.AccessRequest(t.Context(), "core:key", "ada@example.test", "Ada Yılmaz", AccessRequest{Notice: "new", Waiting: waiting}); err != nil {
			t.Fatal(err)
		}
		if got := payload["body_variables"].(map[string]any)["WaitingCount"]; got != want {
			t.Errorf("%d waiting: %v", waiting, got)
		}
	}

	status = http.StatusUnprocessableEntity
	var refused *SendError
	if err := sky.AccessRequest(t.Context(), "core:key", "ada@example.test", "Ada Yılmaz", in); !errors.As(err, &refused) || !refused.Permanent() {
		t.Fatalf("a refusal: %v", err)
	}
	if line := logs.String(); !strings.Contains(line, `"kind":"access_request"`) || strings.Contains(line, "ada@") || strings.Contains(line, "Ada") {
		t.Fatalf("log %q", line)
	}

	sky.AccessRequestTemplateKey = " "
	var nilSky *SkyNotify
	if sky.AccessRequestConfigured() || nilSky.AccessRequestConfigured() {
		t.Fatal("an empty key or no SkyNotify is on")
	}
	if err := sky.AccessRequest(t.Context(), "core:key", "ada@example.test", "", in); !errors.Is(err, ErrTemplateUnconfigured) {
		t.Fatalf("off: %v", err)
	}
}
