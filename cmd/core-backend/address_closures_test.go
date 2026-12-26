package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The screen's question goes with core's own service account, its token kept
// between two screens; without SkyNotify or credentials it is not asked.
func TestNewAddressClosures(t *testing.T) {
	var tokens, asked int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/realms/skylab/protocol/openid-connect/token":
			tokens++
			if r.FormValue("client_id") != "core" || r.FormValue("client_secret") != "test-value" {
				t.Errorf("credentials of %q", r.FormValue("client_id"))
			}
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":300}`))
		case "/v1/news_sends/address-closure":
			asked++
			if r.Header.Get("Authorization") != "Bearer tok" {
				t.Errorf("authorization %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"closed_at":null}`))
		default:
			t.Errorf("asked %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	env := map[string]string{"KEYCLOAK_CLIENT_ID": "core", "KEYCLOAK_CLIENT_SECRET": "test-value", "SKYNOTIFY_URL": srv.URL}
	getenv := func(name string) string { return env[name] }
	closures := newAddressClosures(getenv, srv.URL, "skylab")
	if closures == nil {
		t.Fatal("not asked")
	}
	for range 2 {
		if at, err := closures.NewsAddressClosure(context.Background(), "ada@example.test", nil); err != nil || !at.IsZero() {
			t.Fatalf("%s %v", at, err)
		}
	}
	if tokens != 1 || asked != 2 {
		t.Errorf("%d tokens for %d questions", tokens, asked)
	}
	if newAddressClosures(getenv, "", "") != nil {
		t.Error("asked without Keycloak")
	}
	env["KEYCLOAK_CLIENT_SECRET"] = ""
	if newAddressClosures(getenv, srv.URL, "skylab") != nil {
		t.Error("asked without a secret")
	}
}
