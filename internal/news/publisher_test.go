package news

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The digest of a record is the same whoever wrote its JSON: keys in
// another order, non-ASCII escaped, a null field (inscribed drops them),
// spaces; another value is another digest.
func TestDataDigestReadsAnyWriter(t *testing.T) {
	t.Parallel()
	ours, err := canonicalJSON(map[string]any{"title": "Çağrı <b>&</b>", "coreVersion": 3, "featured": false,
		"gallery": []map[string]any{{"url": "https://cdn.test/a.jpg", "alt": "ışık"}}, "surfaces": []string{"ana-site", "uygulama"}})
	if err != nil {
		t.Fatal(err)
	}
	theirs := `{ "surfaces" : ["ana-site","uygulama"], "gallery":[{"alt":"ışık","url":"https://cdn.test/a.jpg"}],
		"featured": false, "cta": null, "coreVersion": 3, "title": "Çağrı <b>&</b>" }`
	if digestOf(ours) != dataDigest([]byte(theirs)) {
		t.Errorf("%s\n%s", ours, theirs)
	}
	if dataDigest([]byte(strings.Replace(theirs, `"coreVersion": 3`, `"coreVersion": 4`, 1))) == digestOf(ours) {
		t.Error("another value, the same digest")
	}
	if dataDigest([]byte(`not json`)) != "" {
		t.Error("a digest of nothing")
	}
}

func TestRetryAfter(t *testing.T) {
	t.Parallel()
	for attempts, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 3: 5 * time.Minute, 4: 10 * time.Minute,
		5: 30 * time.Minute, 6: time.Hour, 20: time.Hour} {
		if got := retryAfter(attempts); got != want {
			t.Errorf("%d: %s, want %s", attempts, got, want)
		}
	}
	if mediaFollowUpAfter(0) != 2*time.Minute || mediaFollowUpAfter(10) != time.Hour {
		t.Errorf("follow-ups %s %s", mediaFollowUpAfter(0), mediaFollowUpAfter(10))
	}
}

type staticTokens struct {
	mu          sync.Mutex
	tokens      []string
	invalidated int
	err         error
}

func (s *staticTokens) Token(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return "", s.err
	}
	return s.tokens[0], nil
}

func (s *staticTokens) Invalidate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidated++
	if len(s.tokens) > 1 {
		s.tokens = s.tokens[1:]
	}
}

// inscribed's answers read as their classes: the archived 409 with its
// version, moved, alias, a version conflict, 400, 403, 404, 5xx, a
// timeout; a 401 renews the token once; the path keeps the base's /cms
// prefix; a PUT for a record core never wrote names no version.
func TestHTTPInscribed(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization")+" "+string(body))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(401)
			return
		}
		slug := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		switch slug {
		case "slow":
			time.Sleep(300 * time.Millisecond)
		case "archived":
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"status":409,"reason":"archived","version":7}`)
		case "moved":
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"status":409,"reason":"moved","conflictingSlug":"x"}`)
		case "alias":
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"status":409,"reason":"alias"}`)
		case "stale":
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"status":409,"conflicts":[{"expected":3,"actual":2}]}`)
		case "bad":
			w.WriteHeader(400)
		case "denied":
			w.WriteHeader(403)
		case "none":
			w.WriteHeader(404)
		case "broken":
			w.WriteHeader(500)
		case "restore":
			_, _ = io.WriteString(w, `{"slug":"a","data":{"title":"T"},"version":4,"isArchived":false}`)
		default:
			_, _ = io.WriteString(w, `{"id":"`+uuid.NewString()+`","slug":"`+slug+`","data":{"title":"T"},"version":2,"isArchived":false}`)
		}
	}))
	t.Cleanup(srv.Close)
	tokens := &staticTokens{tokens: []string{"old", "good"}}
	c := &HTTPInscribed{BaseURL: srv.URL + "/cms/", Tokens: tokens, HTTP: srv.Client(), Timeout: 100 * time.Millisecond}
	ctx := context.Background()
	item, err := c.Put(ctx, "yeni", []byte(`{"title":"T"}`), nil)
	if err != nil || item.Version != 2 || tokens.invalidated != 1 {
		t.Fatalf("put %+v %v (invalidated %d)", item, err, tokens.invalidated)
	}
	if len(seen) != 2 || seen[1] != `PUT /cms/collections/news/yeni Bearer good {"data":{"title":"T"}}` {
		t.Errorf("calls %q", seen)
	}
	v := int64(2)
	if _, err := c.Put(ctx, "a", []byte(`{"title":"T"}`), &v); err != nil || !strings.HasSuffix(seen[len(seen)-1], `{"data":{"title":"T"},"version":2}`) {
		t.Errorf("put with a version %v %q", err, seen[len(seen)-1])
	}
	if item, err := c.Archive(ctx, "a", 2); err != nil || !item.IsArchived || !strings.Contains(seen[len(seen)-1], "DELETE /cms/collections/news/a?version=2") {
		t.Errorf("archive %+v %v %q", item, err, seen[len(seen)-1])
	}
	if item, err := c.Restore(ctx, "a", 2); err != nil || item.Version != 4 || !strings.Contains(seen[len(seen)-1], "POST /cms/collections/news/a/restore?version=2") {
		t.Errorf("restore %+v %v", item, err)
	}
	if _, err := c.List(ctx, true, 20, ListPage); err != nil || !strings.Contains(seen[len(seen)-1], "GET /cms/collections/news/?archived=true&limit=20&offset=20&sort=slug") {
		t.Errorf("list %v %q", err, seen[len(seen)-1])
	}
	for slug, want := range map[string]string{"archived": FailArchived, "moved": FailMoved, "alias": FailAlias, "stale": FailConflict,
		"bad": FailInvalid, "denied": FailForbidden, "none": FailNotFound, "broken": FailServer, "slow": FailTimeout} {
		_, err := c.Get(ctx, slug)
		class, _ := classOf(err)
		if class != want {
			t.Errorf("%s: %v, want %s", slug, err, want)
		}
		var ie *InscribedError
		if slug == "archived" && (!errors.As(err, &ie) || ie.Version == nil || *ie.Version != 7) {
			t.Errorf("the archived version %v", err)
		}
	}
	// A token inscribed refuses twice: unauthorized, renewed once.
	tokens.mu.Lock()
	tokens.tokens, tokens.invalidated = []string{"old", "older"}, 0
	tokens.mu.Unlock()
	if _, err := c.Get(ctx, "a"); err == nil || !strings.Contains(err.Error(), FailUnauthorized) || tokens.invalidated != 1 {
		t.Errorf("refused twice %v %d", err, tokens.invalidated)
	}
	tokens.mu.Lock()
	tokens.err = errors.New("token endpoint status 401")
	tokens.mu.Unlock()
	if _, err := c.Get(ctx, "a"); err == nil || err.Error() != "inscribed: token" {
		t.Errorf("no token %v", err)
	}
}

// The publisher's variables: unset is no publisher; set, the URL reads and
// the secret is there, the client id defaults; an error names the
// variable, never a value.
func TestPublisherConfigFromEnv(t *testing.T) {
	t.Parallel()
	env := func(values map[string]string) func(string) string { return func(k string) string { return values[k] } }
	if c, err := PublisherConfigFromEnv(env(nil)); c != nil || err != nil {
		t.Errorf("unset %+v %v", c, err)
	}
	c, err := PublisherConfigFromEnv(env(map[string]string{InscribedURLEnv: "http://inscribed:5000/cms/", PublisherClientSecretEnv: "s3cret"}))
	if err != nil || c.BaseURL != "http://inscribed:5000/cms" || c.ClientID != DefaultPublisherClientID {
		t.Fatalf("%+v %v", c, err)
	}
	if secret, err := c.Secret(); secret != "s3cret" || err != nil {
		t.Errorf("secret %v", err)
	}
	for name, values := range map[string]map[string]string{
		"no secret":   {InscribedURLEnv: "http://inscribed:5000/cms"},
		"not a URL":   {InscribedURLEnv: "inscribed", PublisherClientSecretEnv: "s3cret"},
		"credentials": {InscribedURLEnv: "http://u:p@inscribed/cms", PublisherClientSecretEnv: "s3cret"},
	} {
		_, err := PublisherConfigFromEnv(env(values))
		if err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "u:p") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// NEWS_SURFACE_ROOTS moves the roots of the surfaces with News pages (the
// sandbox's sites); a key that is no such surface, or a root that is not
// an https root, is an error.
func TestSurfacesWithRoots(t *testing.T) {
	t.Parallel()
	surfaces, err := LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	moved, err := surfaces.WithRoots(" ana-site=https://sandbox.yildizskylab.com ")
	if err != nil {
		t.Fatal(err)
	}
	if x, _ := moved.Get("ana-site"); x.URL != "https://sandbox.yildizskylab.com" {
		t.Errorf("moved %+v", x)
	}
	if x, _ := surfaces.Get("ana-site"); x.URL != "https://yildizskylab.com" {
		t.Errorf("the register changed: %+v", x)
	}
	for _, raw := range []string{"yok=https://x.test", "uygulama=https://x.test", "ana-site=http://x.test", "ana-site=https://x.test/",
		"ana-site"} {
		if _, err := surfaces.WithRoots(raw); err == nil || !strings.Contains(err.Error(), SurfaceRootsEnv) {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

// The note of Media left out of a draft names them within a note's
// length.
func TestMediaLeftOutNote(t *testing.T) {
	t.Parallel()
	var many []uuid.UUID
	for range 90 {
		many = append(many, uuid.New())
	}
	note := mediaLeftOutNote(3, many)
	if len(note) > MaxNote || !strings.HasPrefix(note, "90 Media of version 3") || !strings.Contains(note, many[0].String()) ||
		!strings.HasSuffix(note, "…") {
		t.Errorf("%d %q", len(note), note)
	}
	if one := mediaLeftOutNote(1, many[:1]); one != "1 Media of version 1 could no longer be linked and were left out: "+many[0].String() {
		t.Errorf("%q", one)
	}
}

// The report's log line is counts only.
func TestConsistencySummary(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	r := ConsistencyReport{Trigger: CheckNightly, Counts: map[string]int{"live": 3, DiffData: 1},
		Differences: []Difference{{Kind: DiffData, NewsID: &id, Slug: "a"}}}
	if got := r.Summary(); strings.Contains(got, id.String()) || !strings.Contains(got, "data 1") || !r.differs() {
		t.Errorf("%q", got)
	}
	r.Differences = []Difference{{Kind: DiffStale, NewsID: &id, Slug: "a"}, {Kind: DiffNotWritten, NewsID: &id, Slug: "b"}}
	if r.differs() {
		t.Error("what the check mends itself is an alarm")
	}
	raw, _ := json.Marshal(r)
	if !strings.Contains(string(raw), `"differences"`) {
		t.Errorf("%s", raw)
	}
}
