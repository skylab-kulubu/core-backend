package mail

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

type tokenFailure struct{}

func (tokenFailure) Token(context.Context) (string, error) { return "", errors.New("keycloak down") }

// welcomeServer answers every Welcome post with status and counts the posts.
func welcomeServer(t *testing.T, status func(n int) int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	posts := new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(status(int(posts.Add(1))))
		_, _ = w.Write([]byte(`{"error":"template_not_found"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, posts
}

// The Welcome mail says what became of it, and every outcome but sent leaves
// one log line that names no person.
func TestWelcomeOutcomes(t *testing.T) {
	t.Parallel()
	u := testUser()
	tests := []struct {
		name      string
		mailer    func(t *testing.T) (*SkyNotify, *atomic.Int32)
		want      WelcomeOutcome
		wantPosts int
		wantLog   string
	}{
		{name: "sent", want: WelcomeSent, wantPosts: 1, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusCreated })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "refused", want: WelcomeRefused, wantPosts: 1, wantLog: `"status":422,"reason":"upstream_error"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusUnprocessableEntity })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "refused 400", want: WelcomeRefused, wantPosts: 1, wantLog: `"status":400,"reason":"upstream_error"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusBadRequest })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "deferred 401", want: WelcomeDeferred, wantPosts: 1, wantLog: `"status":401,"reason":"upstream_error"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusUnauthorized })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "deferred 403", want: WelcomeDeferred, wantPosts: 1, wantLog: `"status":403,"reason":"upstream_error"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusForbidden })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "deferred 409", want: WelcomeDeferred, wantPosts: 1, wantLog: `"status":409,"reason":"upstream_error"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusConflict })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "refused 413", want: WelcomeRefused, wantPosts: 1, wantLog: `"status":413,"reason":"upstream_error"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusRequestEntityTooLarge })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "deferred 503", want: WelcomeDeferred, wantPosts: 1, wantLog: `"status":503,"reason":"upstream_error"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusServiceUnavailable })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "deferred 429", want: WelcomeDeferred, wantPosts: 1, wantLog: `"status":429,"reason":"upstream_error"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusTooManyRequests })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "template not seeded", want: WelcomeDeferred, wantPosts: 1, wantLog: `"status":404,"reason":"template_missing"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusNotFound })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "unknown key falls back to the id", want: WelcomeSent, wantPosts: 2, wantLog: `"reason":"template_key_missing_fallback_to_id"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(n int) int {
				if n == 1 {
					return http.StatusNotFound
				}
				return http.StatusCreated
			})
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", TemplateID: uuid.New(), Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "no token", want: WelcomeNotSent, wantLog: `"reason":"token_unavailable"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusCreated })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: tokenFailure{}, HTTP: srv.Client()}, posts
		}},
		{name: "no template", want: WelcomeNotSent, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusCreated })
			return &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}, posts
		}},
		{name: "unreachable", want: WelcomeNotSent, wantLog: `"reason":"unreachable"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			srv, posts := welcomeServer(t, func(int) int { return http.StatusCreated })
			base := srv.URL
			srv.Close()
			return &SkyNotify{BaseURL: base, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: &http.Client{Timeout: 2 * time.Second}}, posts
		}},
		{name: "no answer", want: WelcomeUnknown, wantPosts: 1, wantLog: `"reason":"no_answer"`, mailer: func(t *testing.T) (*SkyNotify, *atomic.Int32) {
			posts := new(atomic.Int32)
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(func() { close(release); srv.CloseClientConnections(); srv.Close() })
			return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", Tokens: StaticToken("tok"), HTTP: &http.Client{Timeout: 200 * time.Millisecond}}, posts
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mailer, posts := tc.mailer(t)
			var logs bytes.Buffer
			mailer.Logger = log.New(&logs, "", 0)
			if got := mailer.Welcome(t.Context(), "", u); got != tc.want {
				t.Fatalf("outcome %q, want %q", got, tc.want)
			}
			if int(posts.Load()) != tc.wantPosts {
				t.Fatalf("%d posts, want %d", posts.Load(), tc.wantPosts)
			}
			text := logs.String()
			if tc.wantLog == "" && text != "" {
				t.Fatalf("log %q, want none", text)
			}
			if tc.wantLog != "" && !strings.Contains(text, `"kind":"welcome"`) {
				t.Fatalf("log %q has no kind welcome", text)
			}
			if tc.wantLog != "" && !strings.Contains(text, tc.wantLog) {
				t.Fatalf("log %q, want %s", text, tc.wantLog)
			}
			for _, personal := range []string{u.Email, u.FirstName, u.LastName, u.SkyNumber} {
				if personal != "" && strings.Contains(text, personal) {
					t.Fatalf("log names the person: %q", text)
				}
			}
		})
	}
}

// The Welcome mail goes under its try's Idempotency-Key, the same on every
// try and for both template paths; the key names no person. A key SkyNotify
// knows for another body (the name changed since the try that went) means an
// earlier try went: sent. No key sends no header.
func TestWelcomeIdempotencyKey(t *testing.T) {
	t.Parallel()
	try := uuid.MustParse("0b8e7f4e-5c1d-4a57-9d3c-2f6a1b0c9d8e")
	want := WelcomeIdempotencyKey(try)
	if want != "core:welcome:0b8e7f4e-5c1d-4a57-9d3c-2f6a1b0c9d8e:v1" {
		t.Fatalf("key %q", want)
	}
	keys := func(t *testing.T, answer func(n int) (int, string)) (*SkyNotify, func() []string) {
		t.Helper()
		var mu sync.Mutex
		var got []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			mu.Lock()
			got = append(got, r.Header.Get("Idempotency-Key"))
			n := len(got)
			mu.Unlock()
			status, body := answer(n)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		read := func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), got...)
		}
		return &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", TemplateID: uuid.New(), Tokens: StaticToken("tok"), HTTP: srv.Client(), Logger: log.New(io.Discard, "", 0)}, read
	}
	u := testUser()
	u.ID = uuid.New()

	mailer, got := keys(t, func(int) (int, string) { return http.StatusCreated, `{"id":"t1"}` })
	for range 2 {
		if outcome := mailer.Welcome(t.Context(), want, u); outcome != WelcomeSent {
			t.Fatalf("outcome %q", outcome)
		}
	}
	if strings.Join(got(), " ") != want+" "+want {
		t.Fatalf("keys %q", got())
	}

	mailer, got = keys(t, func(n int) (int, string) {
		if n == 1 {
			return http.StatusNotFound, `{"code":"template_not_found"}`
		}
		return http.StatusCreated, `{"id":"t1"}`
	})
	if outcome := mailer.Welcome(t.Context(), want, u); outcome != WelcomeSent || strings.Join(got(), " ") != want+" "+want {
		t.Fatalf("fallback to the id: %q, keys %q", outcome, got())
	}

	mailer, _ = keys(t, func(int) (int, string) {
		return http.StatusUnprocessableEntity, `{"code":"mail_task.idempotency_key_reused","message":"This Idempotency-Key was already used for a different mail."}`
	})
	if outcome := mailer.Welcome(t.Context(), want, u); outcome != WelcomeSent {
		t.Fatalf("key reused: %q", outcome)
	}
	mailer, _ = keys(t, func(int) (int, string) { return http.StatusUnprocessableEntity, `{"code":"validation.error"}` })
	if outcome := mailer.Welcome(t.Context(), want, u); outcome != WelcomeRefused {
		t.Fatalf("another 422: %q", outcome)
	}

	mailer, got = keys(t, func(int) (int, string) { return http.StatusCreated, `{"id":"t1"}` })
	if outcome := mailer.Welcome(t.Context(), "", testUser()); outcome != WelcomeSent || got()[0] != "" {
		t.Fatalf("no key: %q, key %q", outcome, got())
	}
	if strings.Contains(want, u.ID.String()) {
		t.Fatal("the key names the person")
	}
}

// The key is the first try's whichever template it went by: a try that went
// by the template id (the key not seeded yet) and a later one by the key,
// seeded in between, are one mail. SkyNotify as it keeps keys: only a mail
// it took, its first answer again for the same body, 422
// mail_task.idempotency_key_reused for another.
func TestWelcomeKeyIsTheFirstTrysAcrossTemplates(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	seeded := false
	taken := map[string]string{}
	mails := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		defer mu.Unlock()
		if earlier, ok := taken[key]; ok {
			if earlier != string(body) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"code":"mail_task.idempotency_key_reused"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"t1"}`))
			return
		}
		if strings.Contains(string(body), `"template_key"`) && !seeded {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"template_not_found"}`))
			return
		}
		taken[key] = string(body)
		mails++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"t1"}`))
	}))
	t.Cleanup(srv.Close)
	mailer := &SkyNotify{BaseURL: srv.URL, TemplateKey: "core.welcome", TemplateID: uuid.New(), Tokens: StaticToken("tok"), HTTP: srv.Client(), Logger: log.New(io.Discard, "", 0)}
	u := testUser()
	key := WelcomeIdempotencyKey(uuid.New())

	if outcome := mailer.Welcome(t.Context(), key, u); outcome != WelcomeSent {
		t.Fatalf("first try: %q", outcome)
	}
	mu.Lock()
	seeded = true
	mu.Unlock()
	if outcome := mailer.Welcome(t.Context(), key, u); outcome != WelcomeSent {
		t.Fatalf("second try, by the key now: %q", outcome)
	}
	mu.Lock()
	defer mu.Unlock()
	if mails != 1 {
		t.Fatalf("%d mails", mails)
	}
}
