package mail

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type keptToken struct{ forgotten int }

func (*keptToken) Token(context.Context) (string, error) { return "tok", nil }
func (k *keptToken) Invalidate()                         { k.forgotten++ }

// The question and what is read of each answer, as SkyNotify's contract for a
// closed address says.
func TestSkyNotifyNewsAddressClosure(t *testing.T) {
	t.Parallel()
	var status int
	var answer, asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked = r.Method + " " + r.URL.String() + " " + string(body)
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("authorization %q", r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	var logs bytes.Buffer
	tokens := &keptToken{}
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: tokens, HTTP: srv.Client(), Logger: log.New(&logs, "", 0)}
	ask := func() (time.Time, error) {
		return sky.NewsAddressClosure(context.Background(), "ada@example.test", []string{"ada@std.example.test"})
	}

	closed := time.Date(2026, 12, 20, 9, 0, 0, 512e6, time.UTC)
	status, answer = 200, `{"closed_at":"2026-12-20T09:00:00.512Z"}`
	if at, err := ask(); err != nil || !at.Equal(closed) {
		t.Errorf("closed: %s %v", at, err)
	}
	if want := `POST /v1/news_sends/address-closure {"email":"ada@example.test","other_emails":["ada@std.example.test"]}`; asked != want {
		t.Errorf("asked %s", asked)
	}
	answer = `{"closed_at":null}`
	if at, err := ask(); err != nil || !at.IsZero() {
		t.Errorf("open: %s %v", at, err)
	}
	for _, c := range []struct {
		status int
		answer string
		want   int
	}{
		// A SkyNotify from before the route, one that is down, an answer that is
		// not one.
		{404, `{"code":"server.not_found"}`, 404},
		{503, `<html>`, 503},
		{200, `<html>`, 0},
		{200, `{}`, 0},
		{200, `{"closed_at":"dün"}`, 0},
		{401, `{"code":"auth.unauthorized"}`, 401},
	} {
		if tokens.forgotten != 0 {
			t.Error("the token is forgotten before it was refused")
		}
		status, answer = c.status, c.answer
		_, err := ask()
		var refused *NewsSendError
		if !errors.As(err, &refused) || refused.Status != c.want {
			t.Errorf("%d %s: %v", c.status, c.answer, err)
		}
	}
	if tokens.forgotten != 1 {
		t.Errorf("a refused token is kept: %d", tokens.forgotten)
	}
	if logs.Len() != 0 {
		t.Errorf("logged, which is the reader's: %s", &logs)
	}
}
