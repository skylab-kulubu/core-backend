package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/shell"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type shellApps struct {
	apps       []shell.App
	remembered bool
	err        error
	asked      int
}

func (s *shellApps) For(context.Context, uuid.UUID) ([]shell.App, bool, error) {
	s.asked++
	return s.apps, s.remembered, s.err
}

type shellProfiles struct {
	users map[uuid.UUID]user.User
	err   error
}

func (s shellProfiles) Get(_ context.Context, id uuid.UUID) (user.User, error) {
	if s.err != nil {
		return user.User{}, s.err
	}
	u, ok := s.users[id]
	if !ok {
		return user.User{}, user.ErrNotFound
	}
	return u, nil
}

func shellApp(t *testing.T, ident *authn.Identity, apps ShellAppsSource, profiles ShellProfileSource, logs *bytes.Buffer) *fiber.App {
	t.Helper()
	h := NewShellHandler(apps, profiles, func() media.Addresses { return media.Addresses{Base: "https://cdn.example.test"} })
	h.logger = log.New(logs, "", 0)
	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Use(func(c fiber.Ctx) error {
		if ident != nil {
			c.Locals(authn.LocalsIdentity, *ident)
		}
		return c.Next()
	})
	app.Get(ShellPath, h.Get)
	return app
}

func getShell(t *testing.T, app *fiber.App) (int, string, map[string]json.RawMessage, string) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, ShellPath, nil), fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var body map[string]json.RawMessage
	if resp.StatusCode == fiber.StatusOK {
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	return resp.StatusCode, resp.Header.Get(fiber.HeaderCacheControl), body, string(raw)
}

func cardPicture(key string) *media.LinkedImage {
	return media.LinkedImageOf(media.Media{
		Key: key, Kind: media.KindImage, Type: "image/jpeg", Purpose: media.PurposeProfilePicture,
		Visibility: media.VisibilityPublic, Width: 1600, Height: 1600,
		SizeObjects: map[string]media.SizeObject{
			media.SizeCard: {ImageSize: media.ImageSize{Width: 400, Height: 400}, Type: "image/jpeg"},
			media.SizePage: {ImageSize: media.ImageSize{Width: 1200, Height: 1200}, Type: "image/jpeg"},
		},
	})
}

// A person's token from another product gets the apps and the card size of
// the picture of their record, cacheable a minute for them alone.
func TestShellAnswersAppsAndPicture(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	apps := &shellApps{apps: []shell.App{
		{ID: "admin", Name: "Yönetim", Description: "Kişiler ve etkinlikler", Icon: "shield-check", URL: "https://admin.yildizskylab.com"},
		{ID: "account", Name: "Hesap merkezi", Description: "Profil, giriş ve güvenlik", Icon: "circle-user", URL: "https://my.yildizskylab.com"},
	}}
	profiles := shellProfiles{users: map[uuid.UUID]user.User{id: {
		ID: id, AccountState: user.AccountActive, ProfilePictureURL: "images/ada", ProfilePicture: cardPicture("images/ada"),
	}}}
	var logs bytes.Buffer
	ident := authn.Identity{ID: id, Client: "skymail"}
	status, cache, body, raw := getShell(t, shellApp(t, &ident, apps, profiles, &logs))
	if status != fiber.StatusOK || cache != "private, max-age=60" {
		t.Fatalf("status %d, Cache-Control %q: %s", status, cache, raw)
	}
	if _, ok := body["incomplete"]; ok {
		t.Errorf("a whole answer says it is incomplete: %s", raw)
	}
	var gotApps []shell.App
	if err := json.Unmarshal(body["apps"], &gotApps); err != nil || len(gotApps) != 2 || gotApps[0] != apps.apps[0] {
		t.Fatalf("apps %s", body["apps"])
	}
	var picture struct{ URL string }
	if err := json.Unmarshal(body["profilePicture"], &picture); err != nil || !strings.HasPrefix(picture.URL, "https://cdn.example.test/images/ada/card") {
		t.Fatalf("profilePicture %s", body["profilePicture"])
	}
	if !strings.Contains(raw, `"description":"Kişiler ve etkinlikler"`) || !strings.Contains(raw, `"icon":"shield-check"`) {
		t.Errorf("app fields: %s", raw)
	}
	if !strings.Contains(logs.String(), `"event":"shell_apps"`) || strings.Contains(logs.String(), id.String()) {
		t.Errorf("log %q", logs.String())
	}
}

// No picture, no record or a record that cannot be read answer null; the
// apps still answer. A picture with no sizes is the picture itself.
func TestShellPictureIsNullWithout(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	apps := &shellApps{apps: []shell.App{{ID: "account", Name: "Hesap merkezi", Description: "d", Icon: "circle-user", URL: "https://my.yildizskylab.com"}}, remembered: true}
	for name, tc := range map[string]struct {
		profiles ShellProfileSource
		want     string
	}{
		"no record":      {profiles: shellProfiles{}, want: "null"},
		"no picture":     {profiles: shellProfiles{users: map[uuid.UUID]user.User{id: {ID: id, AccountState: user.AccountActive}}}, want: "null"},
		"being deleted":  {profiles: shellProfiles{users: map[uuid.UUID]user.User{id: {ID: id, AccountState: user.AccountDeletionPending, ProfilePictureURL: "images/x", ProfilePicture: cardPicture("images/x")}}}, want: "null"},
		"store down":     {profiles: shellProfiles{err: errors.New("pg: connection refused")}, want: "null"},
		"no profiles":    {want: "null"},
		"legacy address": {profiles: shellProfiles{users: map[uuid.UUID]user.User{id: {ID: id, AccountState: user.AccountActive, ProfilePictureURL: "https://old.example/p.jpg"}}}, want: `{"url":"https://old.example/p.jpg"}`},
	} {
		var logs bytes.Buffer
		ident := authn.Identity{ID: id}
		status, _, body, raw := getShell(t, shellApp(t, &ident, apps, tc.profiles, &logs))
		if status != fiber.StatusOK || string(body["profilePicture"]) != tc.want || !strings.Contains(raw, `"apps":[{"id":"account"`) {
			t.Errorf("%s: %d %s", name, status, raw)
		}
		if name == "store down" && (!strings.Contains(logs.String(), `"event":"shell_profile_picture"`) || strings.Contains(logs.String(), "pg:")) {
			t.Errorf("%s: log %q", name, logs.String())
		}
	}
}

// Without a token 401; a service account is no person: 403.
func TestShellRefusesWithoutAPerson(t *testing.T) {
	t.Parallel()
	apps := &shellApps{}
	if status, _, _, raw := getShell(t, shellApp(t, nil, apps, shellProfiles{}, &bytes.Buffer{})); status != fiber.StatusUnauthorized {
		t.Errorf("no token: %d %s", status, raw)
	}
	service := authn.Identity{ID: uuid.New(), Client: "skymail", ServiceAccount: true}
	if status, _, _, raw := getShell(t, shellApp(t, &service, apps, shellProfiles{}, &bytes.Buffer{})); status != fiber.StatusForbidden {
		t.Errorf("service account: %d %s", status, raw)
	}
	if apps.asked != 0 {
		t.Errorf("apps asked %d times for no person", apps.asked)
	}
}

// Apps that could not be read are left out: the answer is still 200 with a
// list, says it is incomplete and is not to be kept, and the read is logged
// without the person. A remembered one says the same and is not logged again.
func TestShellAppsUnavailable(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	var logs bytes.Buffer
	ident := authn.Identity{ID: id}
	apps := &shellApps{err: errors.New("shell: apps unavailable: 1 of 5 apps: connection refused")}
	app := shellApp(t, &ident, apps, nil, &logs)
	for _, remembered := range []bool{false, true} {
		apps.remembered = remembered
		status, cache, body, raw := getShell(t, app)
		if status != fiber.StatusOK || string(body["apps"]) != "[]" || string(body["profilePicture"]) != "null" {
			t.Fatalf("remembered %t: %d %s", remembered, status, raw)
		}
		if string(body["incomplete"]) != "true" || cache != "private, no-store" {
			t.Errorf("remembered %t: Cache-Control %q: %s", remembered, cache, raw)
		}
	}
	if strings.Count(logs.String(), `"outcome":"unavailable"`) != 1 || strings.Contains(logs.String(), id.String()) {
		t.Errorf("log %q", logs.String())
	}
}
