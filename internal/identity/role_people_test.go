package identity_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// A role the client has whose people answer 404 is not a role nobody holds,
// and a client list that shows not even core's own client, or answers 404,
// says nothing of another client. One that shows core's is without it.
func TestKeycloakClientRolePeopleRefusesAMissingAnswer(t *testing.T) {
	t.Parallel()
	const uuidPath = "/admin/realms/e-skylab/clients/c-forms"
	ada, missing, hidden, listDown := uuid.New(), false, false, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch {
		case strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token"):
			answer(map[string]any{"access_token": "tok", "expires_in": 300, "token_type": "Bearer"})
		case r.URL.Path == "/admin/realms/e-skylab/clients" && listDown:
			http.NotFound(w, r)
		case r.URL.Path == "/admin/realms/e-skylab/clients" && r.URL.Query().Get("clientId") == "forms":
			answer([]any{map[string]any{"id": "c-forms", "clientId": "forms"}})
		case r.URL.Path == "/admin/realms/e-skylab/clients" && r.URL.Query().Get("clientId") == "core" && !hidden:
			answer([]any{map[string]any{"id": "c-core", "clientId": "core"}})
		case r.URL.Path == "/admin/realms/e-skylab/clients":
			answer([]any{})
		case r.URL.Path == uuidPath+"/roles":
			answer([]any{map[string]any{"name": "skyforms:access"}, map[string]any{"name": "other"}})
		case r.URL.Path == uuidPath+"/roles/skyforms:access/users" && !missing:
			answer([]any{map[string]any{"id": ada.String(), "username": "ada"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	dir := identity.NewKeycloak(identity.KeycloakConfig{URL: srv.URL, Realm: "e-skylab", ClientID: "core", ClientSecret: "secret"})
	roles := []string{"skyforms:access", "skyforms:form:manage"}

	got, err := dir.ClientRolePeople(t.Context(), "forms", roles)
	if err != nil || len(got) != 1 || len(got["skyforms:access"]) != 1 || got["skyforms:access"][0].ID != ada {
		t.Fatalf("people = %+v %v", got, err)
	}
	absent := func(name string, want error) {
		t.Helper()
		if got, err := dir.ClientRolePeople(t.Context(), "no-such-client", roles); !errors.Is(err, want) || got != nil {
			t.Fatalf("%s = %+v %v", name, got, err)
		}
	}
	absent("a client the realm does not have", identity.ErrNoClient)
	hidden = true
	absent("a list without core's own client", identity.ErrIncompleteRoles)
	hidden, listDown = false, true
	absent("a list that answers 404", identity.ErrIncompleteRoles)
	listDown = false
	missing = true
	if got, err := dir.ClientRolePeople(t.Context(), "forms", roles); !errors.Is(err, identity.ErrIncompleteRoles) || got != nil {
		t.Fatalf("a 404 = %+v %v", got, err)
	}
}
