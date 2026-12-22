package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// oneNotifier is Keycloak's answer where only notifier holds
// skynotify:access and nobody is in a Group.
type oneNotifier struct {
	shellKeycloak
	notifier uuid.UUID
}

func (k oneNotifier) EffectiveClientRoles(_ context.Context, userID uuid.UUID, clientID string) ([]string, error) {
	if clientID == "skynotify" && userID == k.notifier {
		return []string{"skynotify:access"}, nil
	}
	return []string{}, nil
}

// The whole answer, byte for byte: with no module pinned it is the one the
// products read before modules, and with one pinned only the app of a person
// who may open it gains the module.
func TestShellAnswerBytes(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	builtIn, err := shell.LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	withModule, err := shell.ParseCatalogue([]byte(`{"apps":[
		{"id":"notify","name":"Notify","description":"E-posta ve bildirim gönderimi","icon":"send","urls":{"production":"https://notify.yildizskylab.com","sandbox":null},"access":{"client":"skynotify","roles":["skynotify:access"]},"module":{"prefix":"/notify","contract":1}},
		{"id":"account","name":"Hesap merkezi","description":"Profil, giriş ve güvenlik","icon":"circle-user","urls":{"production":"https://my.yildizskylab.com","sandbox":null},"access":{"everyone":true}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	const integrity = "sha384-oqVuAfXRKap7fdgcCY5uykM6+R9GqQ8K/uxy9rx7HNQlGYl1kPzQho1wx4JwY8wC"
	dir := t.TempDir()
	pinned := filepath.Join(dir, "modules.json")
	if err := os.WriteFile(pinned, []byte(`{"modules":[{"id":"notify","version":"sha-1b2c3d4","entry":"/_mf/notify/sha-1b2c3d4/remoteEntry.js","integrity":"`+integrity+`"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const (
		notify  = `{"id":"notify","name":"Notify","description":"E-posta ve bildirim gönderimi","icon":"send","url":"https://notify.yildizskylab.com"`
		module  = `,"module":{"prefix":"/notify","contract":1,"version":"sha-1b2c3d4","entry":"/_mf/notify/sha-1b2c3d4/remoteEntry.js","integrity":"` + integrity + `"}`
		account = `{"id":"account","name":"Hesap merkezi","description":"Profil, giriş ve güvenlik","icon":"circle-user","url":"https://my.yildizskylab.com"}`
		before  = `{"apps":[` + notify + `},` + account + `],"profilePicture":null}`
		nobody  = `{"apps":[` + account + `],"profilePicture":null}`
	)
	notifier, other := uuid.New(), uuid.New()
	for name, tc := range map[string]struct {
		catalogue shell.Catalogue
		file      string
		person    uuid.UUID
		want      string
	}{
		"today's catalogue, no variable":   {builtIn, "", notifier, before},
		"today's catalogue, a file":        {builtIn, pinned, notifier, before},
		"a module, no variable":            {withModule, "", notifier, before},
		"a module, no file":                {withModule, filepath.Join(dir, "none.json"), notifier, before},
		"a module, pinned":                 {withModule, pinned, notifier, `{"apps":[` + notify + module + `},` + account + `],"profilePicture":null}`},
		"a module, pinned, not the person": {withModule, pinned, other, nobody},
	} {
		deps := memoryDepsDecidedBy(identity.NewMemory(), identity.Options{}, authz.NewAuthorizer(authz.DefaultPolicy()))
		deps.ParseToken = keys.Parse()
		deps.Shell = shell.New(tc.catalogue, shell.Production, oneNotifier{notifier: notifier}, nil,
			shell.Options{Modules: shell.NewModulePins(tc.file, tc.catalogue, shell.Production)})
		req := httptest.NewRequest(fiber.MethodGet, handlers.ShellPath, nil)
		req.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{"sub": tc.person.String(), "azp": "admin", "aud": "core"}))
		resp, err := httpx.New(deps).Test(req, fiber.TestConfig{Timeout: 0})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != fiber.StatusOK || string(raw) != tc.want {
			t.Errorf("%s: %d\n got %s\nwant %s", name, resp.StatusCode, raw, tc.want)
		}
		if got := resp.Header.Get(fiber.HeaderCacheControl); got != "private, max-age=60" {
			t.Errorf("%s: Cache-Control %q", name, got)
		}
	}
}
