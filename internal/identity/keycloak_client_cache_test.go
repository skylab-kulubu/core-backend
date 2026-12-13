package identity_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The client id of DELETE /v1/users/{id}/client-roles is a query parameter,
// whose bytes Fiber reuses for the next request. The client UUID cache keeps
// it by its own bytes: a key that shared them would turn into the next
// request's client id and answer it with the first client's UUID.
func TestKeycloakClientCacheKeepsNoRequestBytes(t *testing.T) {
	t.Parallel()
	user := uuid.New()
	clients := map[string]string{"forms": "forms-uuid", "panel": "panel-uuid"}
	var mu sync.Mutex
	lookups := map[string]int{}
	var deletes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		base := "/admin/realms/e-skylab"
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token"):
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":300,"token_type":"Bearer"}`))
		case r.URL.Path == base+"/clients":
			id := r.URL.Query().Get("clientId")
			mu.Lock()
			lookups[id]++
			mu.Unlock()
			if u, ok := clients[id]; ok {
				_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": u, "clientId": id}})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})
		case strings.HasSuffix(r.URL.Path, "/roles") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": "role-id", "name": "extra"}})
		case strings.HasPrefix(r.URL.Path, base+"/users/"+user.String()+"/role-mappings/clients/") && r.Method == http.MethodDelete:
			mu.Lock()
			deletes = append(deletes, strings.TrimPrefix(r.URL.Path, base+"/users/"+user.String()+"/role-mappings/clients/"))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	dir := identity.NewKeycloak(identity.KeycloakConfig{URL: srv.URL, Realm: "e-skylab", ClientID: "core", ClientSecret: "secret"})
	ctx := context.Background()
	// The request's bytes: forms, then the next request's panel.
	request := []byte("forms")
	if err := dir.RemoveUserExtraRole(ctx, user, identity.ClientRole{ClientID: unsafe.String(&request[0], len(request)), Role: "extra"}); err != nil {
		t.Fatal(err)
	}
	copy(request, "panel")
	if err := dir.RemoveUserExtraRole(ctx, user, identity.ClientRole{ClientID: "forms", Role: "extra"}); err != nil {
		t.Fatal(err)
	}
	if err := dir.RemoveUserExtraRole(ctx, user, identity.ClientRole{ClientID: "panel", Role: "extra"}); err != nil {
		t.Fatal(err)
	}
	// forms stays cached under its own name: one lookup, not one per call.
	if lookups["forms"] != 1 || lookups["panel"] != 1 {
		t.Errorf("client lookups %v, want forms and panel once each", lookups)
	}
	if strings.Join(deletes, ",") != "forms-uuid,forms-uuid,panel-uuid" {
		t.Errorf("deletes %v", deletes)
	}
}
