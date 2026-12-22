package httpx_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/news"
)

// newsSite is a site with a revalidation hook: it checks the signature as a
// site would and keeps what it was told.
type newsSite struct {
	mu     sync.Mutex
	hook   news.RevalidateHook
	status int
	told   []string
	ids    []string
	forged int
}

func newNewsSite(t *testing.T, secret string) *newsSite {
	t.Helper()
	s := &newsSite{status: http.StatusNoContent}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = fmt.Fprintf(mac, "%s.%s.%s", r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp"), body)
		if want := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)); r.Method != http.MethodPost ||
			!hmac.Equal([]byte(want), []byte(r.Header.Get("webhook-signature"))) {
			s.forged++
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var m struct{ Surface, Slug, Kind, Event, Path string }
		_ = json.Unmarshal(body, &m)
		s.told = append(s.told, strings.Join([]string{m.Surface, m.Event, m.Kind, m.Slug, m.Path}, " "))
		s.ids = append(s.ids, r.Header.Get("webhook-id"))
		w.WriteHeader(s.status)
	}))
	t.Cleanup(srv.Close)
	s.hook = news.RevalidateHook{URL: srv.URL + "/api/revalidate", Secret: []byte(secret)}
	return s
}

// take is what the site was told since the last take.
func (s *newsSite) take() (told, ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	told, ids = s.told, s.ids
	s.told, s.ids = nil, nil
	return told, ids
}

func (s *newsSite) answer(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

// revalidate runs one pass of the messages, the clock moved ahead by shift.
func (e *newsEnv) revalidate(shift time.Duration) news.RevalidateReport {
	e.t.Helper()
	e.clock.Lock()
	e.shift = shift
	e.clock.Unlock()
	report, err := e.pub.RevalidatePass(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return report
}

func wantTold(t *testing.T, name string, s *newsSite, want ...string) {
	t.Helper()
	if told, _ := s.take(); !slices.Equal(told, want) {
		t.Errorf("%s: told %q, want %q", name, told, want)
	}
}

// Once inscribed has a News's new state, the sites of its surfaces are told
// with a signature they can check: published, changed, narrowed off a
// surface, taken off. A write that changed nothing tells nobody, and no
// message waits after it was taken.
func TestNewsRevalidationTellsTheSurfacesSites(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	main, arge, other := newNewsSite(t, "ana site secret"), newNewsSite(t, "arge secret"), newNewsSite(t, "artlab secret")
	e.hooks = map[string]news.RevalidateHook{"ana-site": main.hook, "arge": arge.hook, "artlab": other.hook}

	id := e.livePublished(newsAirlab, fullHaber)
	slug := e.slugOf(id)
	page := " haber " + slug + " /haberler/" + slug
	e.publish(0)
	if r := e.revalidate(0); r.Sent != 2 {
		t.Fatalf("first pass %+v", r)
	}
	wantTold(t, "published", main, "ana-site published"+page)
	wantTold(t, "published, a site without pages", arge, "arge published haber "+slug+" ")

	e.mustAction("leader", id, "restrict", `{"surfaces":["ana-site"]}`)
	e.publish(0)
	e.revalidate(0)
	wantTold(t, "narrowed, still there", main, "ana-site published"+page)
	wantTold(t, "narrowed off", arge, "arge removed haber "+slug+" ")

	e.service(nil).TeamsChanged(context.Background())
	if r := e.publish(2 * time.Minute); r.Unchanged != 1 {
		t.Fatalf("unchanged pass %+v", r)
	}
	if r := e.revalidate(2 * time.Minute); r != (news.RevalidateReport{}) {
		t.Errorf("nothing changed, yet %+v", r)
	}

	e.mustAction("leader", id, "unpublish", `{"note":"geri çekildi"}`)
	e.publish(2 * time.Minute)
	e.revalidate(2 * time.Minute)
	wantTold(t, "taken off", main, "ana-site removed"+page)
	wantTold(t, "never on this one", other)
	if main.forged+arge.forged != 0 {
		t.Errorf("signatures refused: %d, %d", main.forged, arge.forged)
	}
	var waiting int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM news_revalidations`).Scan(&waiting); err != nil || waiting != 0 {
		t.Errorf("%d messages left: %v", waiting, err)
	}
}

// A removal is worth more tries than a change: five over an hour.
func TestNewsRevalidationInsistsOnARemoval(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	site := newNewsSite(t, "ana site secret")
	e.hooks = map[string]news.RevalidateHook{"ana-site": site.hook}
	id := e.livePublished(newsAirlab, fullHaber)
	e.publish(0)
	if r := e.revalidate(0); r.Sent != 1 {
		t.Fatalf("published %+v", r)
	}
	site.take()
	site.answer(http.StatusBadGateway)
	e.mustAction("leader", id, "unpublish", `{"note":"geri çekildi"}`)
	e.publish(0)

	retried, early := news.RevalidateReport{Retried: 1}, news.RevalidateReport{}
	for _, step := range []struct {
		at   time.Duration
		want news.RevalidateReport
	}{
		{0, retried},
		{30 * time.Second, early},
		{2 * time.Minute, retried},
		{6 * time.Minute, early},
		{8 * time.Minute, retried},
		{22 * time.Minute, early},
		{24 * time.Minute, retried},
		{63 * time.Minute, early},
		{65 * time.Minute, news.RevalidateReport{GaveUp: 1}},
		{3 * time.Hour, early},
	} {
		if r := e.revalidate(step.at); r != step.want {
			t.Errorf("after %s: %+v, want %+v", step.at, r, step.want)
		}
	}
	told, ids := site.take()
	if len(told) != 5 {
		t.Fatalf("told %q", told)
	}
	for i := range told {
		if !strings.HasPrefix(told[i], "ana-site removed ") || ids[i] != ids[0] {
			t.Errorf("attempt %d: %q, id %q, want id %q", i+1, told[i], ids[i], ids[0])
		}
	}
}

// A site that fails does not delay the publication nor the other sites; its
// message of a change goes three times under one id, then core gives up, says
// so and counts it, the secret in no line. A newer change starts over.
func TestNewsRevalidationGivesUpOnASite(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	dead, alive := newNewsSite(t, "dead site secret"), newNewsSite(t, "live site secret")
	dead.answer(http.StatusInternalServerError)
	e.hooks = map[string]news.RevalidateHook{"ana-site": dead.hook, "arge": alive.hook}
	var mu sync.Mutex
	var lines []string
	e.pub = e.serviceLogging(func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	})

	id := e.livePublished(newsAirlab, fullHaber)
	slug := e.slugOf(id)
	if r := e.publish(0); r.Written != 1 || fake.record(slug) == nil {
		t.Fatalf("publish %+v", r)
	}
	if r := e.revalidate(0); r != (news.RevalidateReport{Sent: 1, Retried: 1}) {
		t.Fatalf("first attempt %+v", r)
	}
	if r := e.revalidate(30 * time.Second); r != (news.RevalidateReport{}) {
		t.Errorf("tried again before its time: %+v", r)
	}
	if r := e.revalidate(2 * time.Minute); r.Retried != 1 {
		t.Errorf("second attempt %+v", r)
	}
	if r := e.revalidate(5 * time.Minute); r.GaveUp != 1 {
		t.Errorf("third attempt %+v", r)
	}
	if r := e.revalidate(time.Hour); r != (news.RevalidateReport{}) {
		t.Errorf("after giving up %+v", r)
	}
	if told, ids := dead.take(); len(told) != 3 || ids[0] == "" || ids[1] != ids[0] || ids[2] != ids[0] {
		t.Errorf("attempts %q, ids %q", told, ids)
	}
	wantTold(t, "the other site", alive, "arge published haber "+slug+" ")
	mu.Lock()
	log := strings.Join(lines, "\n")
	mu.Unlock()
	if !strings.Contains(log, "gave up on telling ana-site about "+slug+" after 3 attempts (status 500)") || strings.Contains(log, "secret") {
		t.Errorf("log:\n%s", log)
	}
	if m := e.pub.Prometheus(); !strings.Contains(m, `skylab_news_revalidations_total{outcome="given_up"} 1`) ||
		!strings.Contains(m, `skylab_news_revalidations_total{outcome="retried"} 2`) {
		t.Errorf("metrics %s", m)
	}

	// A change while a message waits: the site hears of the latest only.
	e.mustAction("leader", id, "restrict", `{"surfaces":["ana-site"]}`)
	e.publish(time.Hour)
	e.revalidate(time.Hour)
	_, before := dead.take()
	e.mustAction("leader", id, "unpublish", `{"note":"geri çekildi"}`)
	e.publish(time.Hour)
	dead.answer(http.StatusNoContent)
	if r := e.revalidate(time.Hour); r.Sent != 2 {
		t.Errorf("back %+v", r)
	}
	told, ids := dead.take()
	if len(told) != 1 || !strings.HasPrefix(told[0], "ana-site removed ") || len(before) != 1 || ids[0] == before[0] {
		t.Errorf("after the change told %q (id %q, before %q)", told, ids, before)
	}
}
