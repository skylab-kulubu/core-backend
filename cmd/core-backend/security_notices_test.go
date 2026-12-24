package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/skykit-go/events"
)

func TestSecurityNotificationOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " on ": true, "on": true} {
		got, err := securityNotificationOn(func(name string) string {
			if name != "SECURITY_NOTIFICATION" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := securityNotificationOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

// accountsOf is a Keycloak whose every person has an old, open account.
type accountsOf struct{ now time.Time }

func (a accountsOf) AccountUser(_ context.Context, id uuid.UUID) (identity.AccountUser, error) {
	opened := a.now.AddDate(-1, 0, 0)
	return identity.AccountUser{ID: id, Email: "ada@example.test", EmailVerified: true, Enabled: true, CreatedAt: &opened}, nil
}

func (accountsOf) AddressHoldersPage(context.Context, int, int) (identity.AddressHolderPage, error) {
	return identity.AddressHolderPage{}, nil
}

// From Keycloak's message to SkyNotify, wired as main wires it: one notice
// for an event however often it comes, none for the events that say nothing
// of a credential, and none with SECURITY_NOTIFICATION off, though what was
// queued before still goes.
func TestCredentialEventReachesSkyNotify(t *testing.T) {
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	type notification struct {
		Type       string            `json:"type"`
		Variables  map[string]string `json:"variables"`
		Recipients []struct {
			Sub string `json:"sub"`
		} `json:"recipients"`
	}
	var got []notification
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var n notification
		if err := json.Unmarshal(body, &n); err != nil || r.URL.Path != "/v1/notifications" {
			t.Errorf("%s %s: %v", r.URL.Path, body, err)
		}
		got = append(got, n)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	now := time.Now()
	sky := &mail.SkyNotify{BaseURL: srv.URL, Tokens: mail.StaticToken("test"), HTTP: srv.Client()}
	var logs []string
	notices, on := prepareSecurityNotices(true, pool, accountsOf{now}, sky, func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	if notices == nil || !on || len(logs) != 1 || !strings.HasPrefix(logs[0], "account security notices: on ") ||
		!strings.Contains(notices.Prometheus(), "\nskylab_security_notices_enabled 1\n") {
		t.Fatalf("on %v, logs %q", on, logs)
	}
	deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{}
	registerSecurityNotices(notices, deliverers)
	worker := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(pool), deliverers, nil)
	store := events.NewPostgres(pool)
	wakes := 0
	handling := &keycloakHandling{realm: "e-skylab", credentials: notices, wakeUserSync: func() { wakes++ }, logf: t.Logf}
	handle := func(id, realm, typ, credential string) (duplicate bool, err error) {
		t.Helper()
		s := keycloakEvents(handling)
		e, err := s.Decode(events.Message{ContentType: "application/json", RoutingKey: "KK.EVENT.CLIENT." + realm + ".SUCCESS.account." + typ,
			Body: fmt.Appendf(nil, `{"id":%q,"time":%d,"type":%q,"userId":%q,"credentialType":%q}`, id, now.UnixMilli(), typ, gonePerson, credential)})
		if err != nil {
			t.Fatal(err)
		}
		e.Queue = s.Queue
		return store.Consume(t.Context(), s.Queue, e.Source, e.ID, func(tx pgx.Tx) error { return s.Handle(t.Context(), tx, e) })
	}
	pass := func() {
		t.Helper()
		if _, err := worker.Pass(t.Context(), 100); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2 {
		if duplicate, err := handle("e-1", "e-skylab", "UPDATE_CREDENTIAL", "password"); err != nil || duplicate != (i == 1) {
			t.Fatalf("time %d: duplicate %v, %v", i, duplicate, err)
		}
	}
	if _, err := handle("e-2", "e-skylab", "REMOVE_CREDENTIAL", "webauthn-passwordless"); err != nil {
		t.Fatal(err)
	}
	pass()
	if len(got) != 2 {
		t.Fatalf("told %+v", got)
	}
	titles := map[string]bool{}
	for _, n := range got {
		if n.Type != "account.security-alert" || len(n.Recipients) != 1 || n.Recipients[0].Sub != gonePerson {
			t.Fatalf("told %+v", n)
		}
		titles[n.Variables["EventTitle"]] = true
	}
	if !titles["Yeni parola belirlendi"] || !titles["Geçiş anahtarı kaldırıldı"] {
		t.Fatalf("told %+v", got)
	}

	// A sign-in account linked and removed, each told once; a sign-up is a
	// REGISTER alone, and says nothing.
	for i, typ := range []string{"FEDERATED_IDENTITY_LINK", "FEDERATED_IDENTITY_LINK", "REMOVE_FEDERATED_IDENTITY"} {
		if duplicate, err := handle("link-"+typ, "e-skylab", typ, ""); err != nil || duplicate != (i == 1) {
			t.Fatalf("%s: duplicate %v, %v", typ, duplicate, err)
		}
	}
	if _, err := handle("sign-up", "e-skylab", "REGISTER", ""); err != nil || wakes != 1 {
		t.Fatalf("a sign-up: %v, %d wakes", err, wakes)
	}
	pass()
	if len(got) != 4 {
		t.Fatalf("told %+v", got[2:])
	}
	titles = map[string]bool{got[2].Variables["EventTitle"]: true, got[3].Variables["EventTitle"]: true}
	if !titles["Giriş hesabı bağlandı"] || !titles["Giriş hesabı kaldırıldı"] {
		t.Fatalf("told %+v", got[2:])
	}
	got, wakes = got[:2], 0

	// Another realm's, and a change of e-mail: that one the user sync finds.
	if _, err := handle("e-3", "e-skylab-sandbox", "UPDATE_CREDENTIAL", "password"); !errors.Is(err, events.ErrUnrelated) {
		t.Fatalf("another realm's: %v", err)
	}
	if _, err := handle("e-3l", "e-skylab-sandbox", "FEDERATED_IDENTITY_LINK", ""); !errors.Is(err, events.ErrUnrelated) {
		t.Fatalf("another realm's link: %v", err)
	}
	if _, err := handle("e-4", "e-skylab", "UPDATE_EMAIL", ""); err != nil || wakes != 1 {
		t.Fatalf("a change of e-mail: %v, %d wakes", err, wakes)
	}
	pass()
	if len(got) != 2 {
		t.Fatalf("told %+v", got[2:])
	}

	if _, err := handle("e-5", "e-skylab", "UPDATE_CREDENTIAL", "otp"); err != nil {
		t.Fatal(err)
	}
	logs = nil
	notices, on = prepareSecurityNotices(false, pool, accountsOf{now}, sky, func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	if on || len(logs) != 1 || !strings.HasPrefix(logs[0], "account security notices: off ") ||
		!strings.Contains(notices.Prometheus(), "\nskylab_security_notices_enabled 0\n") {
		t.Fatalf("on %v, logs %q", on, logs)
	}
	registerSecurityNotices(notices, deliverers)
	worker = mailoutbox.NewWorker(mailoutbox.NewPostgresStore(pool), deliverers, nil)
	handling.credentials = nil
	if _, err := handle("e-6", "e-skylab", "UPDATE_CREDENTIAL", "password"); !errors.Is(err, events.ErrUnrelated) {
		t.Fatalf("off: %v", err)
	}
	if _, err := handle("e-7", "e-skylab", "FEDERATED_IDENTITY_LINK", ""); !errors.Is(err, events.ErrUnrelated) {
		t.Fatalf("a link while off: %v", err)
	}
	pass()
	if len(got) != 3 || got[2].Variables["EventTitle"] != "Doğrulama uygulaması eklendi" {
		t.Fatalf("told %+v", got[2:])
	}
}

// Without Keycloak or SkyNotify nothing is told, and the log says why.
func TestSecurityNoticesWithoutSkyNotify(t *testing.T) {
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	notices, on := prepareSecurityNotices(true, nil, nil, nil, logf)
	if notices != nil || on || len(logs) != 1 || !strings.Contains(logs[0], "OFF") {
		t.Fatalf("notices %v, on %v, logs %q", notices, on, logs)
	}
	deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{}
	registerSecurityNotices(notices, deliverers)
	if len(deliverers) != 0 || (joinedMetrics{notices}).Prometheus() != "" {
		t.Fatal("notices without SkyNotify")
	}
	if notices, on := prepareSecurityNotices(false, nil, nil, nil, logf); notices != nil || on || len(logs) != 1 {
		t.Fatalf("off: %v %v %q", notices, on, logs)
	}
}
