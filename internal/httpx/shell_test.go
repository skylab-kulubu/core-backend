package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/shell"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// shellKeycloak is Keycloak's answer for the launcher: everyone known holds
// skymail:use and skynotify:access, nobody is in a Group.
type shellKeycloak struct{}

func (shellKeycloak) EffectiveClientRoles(_ context.Context, _ uuid.UUID, clientID string) ([]string, error) {
	switch clientID {
	case "skymail":
		return []string{"skymail:use"}, nil
	case "skynotify":
		return []string{"skynotify:access"}, nil
	}
	return []string{}, nil
}

func (shellKeycloak) GroupsForUser(context.Context, uuid.UUID) ([]identity.Group, error) {
	return []identity.Group{}, nil
}

func (shellKeycloak) ClubEmail(context.Context, uuid.UUID) (string, error) { return "", nil }

// A person's token of SkyMail or Notify whose audience has core is
// accepted (core reads no azp), answers the launcher, and neither opens nor
// syncs the person's core record; a token without core in its audience is
// 401, a service account's 403.
func TestShellRouteTakesAnyProductsPersonToken(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	catalogue, err := shell.LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	store := user.NewMemoryStore()
	deps := memoryDepsDecidedBy(identity.NewMemory(), identity.Options{}, authz.NewAuthorizer(authz.DefaultPolicy()))
	deps.ParseToken = keys.Parse()
	deps.Users = user.NewService(store)
	deps.ShellProfiles = store
	deps.Shell = shell.New(catalogue, shell.Production, shellKeycloak{}, nil, shell.Options{})
	app := httpx.New(deps)

	get := func(token string) (int, []byte) {
		t.Helper()
		req := httptest.NewRequest(fiber.MethodGet, handlers.ShellPath, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}
	for _, client := range []string{"skymail", "skynotify", "admin"} {
		id := uuid.New()
		status, raw := get(keys.Token(t, jwt.MapClaims{
			"sub": id.String(), "azp": client, "aud": []string{client, "core"},
			"email": "ada@example.test", "given_name": "Ada", "family_name": "Lovelace",
		}))
		if status != fiber.StatusOK {
			t.Fatalf("%s: %d %s", client, status, raw)
		}
		var body struct {
			Apps           []shell.App     `json:"apps"`
			ProfilePicture json.RawMessage `json:"profilePicture"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Apps) != 3 || body.Apps[0].ID != "notify" || body.Apps[1].ID != "mail" || body.Apps[2].ID != "account" || string(body.ProfilePicture) != "null" {
			t.Errorf("%s: %s", client, raw)
		}
		if _, err := store.Get(context.Background(), id); !errors.Is(err, user.ErrNotFound) {
			t.Errorf("%s: the route opened a record: %v", client, err)
		}
	}
	if status, raw := get(keys.Token(t, jwt.MapClaims{"sub": uuid.NewString(), "azp": "skymail", "aud": "skymail"})); status != fiber.StatusUnauthorized {
		t.Errorf("without core in aud: %d %s", status, raw)
	}
	if status, raw := get(keys.Token(t, jwt.MapClaims{"sub": uuid.NewString(), "azp": "skymail", "client_id": "skymail"})); status != fiber.StatusForbidden {
		t.Errorf("service account: %d %s", status, raw)
	}
}
