package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// fakeInscribed is inscribed 2.1.0's news collection as the publisher uses
// it (docs/collections.md there): PUT upserts the whole data (a version is
// required on a record that exists, a stale one is 409, an archived
// record is 409 reason archived), DELETE ?version= archives, POST
// …/restore brings back, GET reads one (archived too, for an editor) or a
// page; a field the v3 definition does not have is 400. It answers the
// data with its keys in another order and non-ASCII escaped, as another
// JSON writer would. Knobs make it fail.
type fakeInscribed struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	items map[string]*fakeRecord
	calls []string
	// down: every call 503; hang: every call waits this long first; lose:
	// the next writes go through and answer 502; refuse: the next PUTs
	// answer 500 and write nothing; forbid: writes 403.
	down   bool
	hang   time.Duration
	lose   int
	refuse int
	forbid bool
	// accept is the token inscribed takes.
	accept string
}

type fakeRecord struct {
	id       uuid.UUID
	data     map[string]any
	version  int64
	archived bool
}

// The v3 definition's fields (spec §4.2, ticket 07).
var newsV3Fields = map[string]bool{"title": true, "summary": true, "body": true, "heroImage": true, "heroAlt": true,
	"gallery": true, "attachments": true, "links": true, "cta": true, "tags": true, "author": true, "featured": true,
	"featuredUntil": true, "kind": true, "publishedAt": true, "expiresAt": true, "ownerTeam": true, "ownerTeamName": true,
	"relatedTeams": true, "eventId": true, "seasonId": true, "seasonName": true, "formUrl": true, "surfaces": true,
	"audience": true, "canonicalUrl": true, "metaTitle": true, "metaDescription": true, "ogImage": true, "credits": true,
	"coreId": true, "coreVersion": true}

func newFakeInscribed(t *testing.T) *fakeInscribed {
	f := &fakeInscribed{t: t, items: map[string]*fakeRecord{}, accept: "fresh"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// fakeTokens is the publisher's token source: Invalidate moves to the
// next token.
type fakeTokens struct {
	mu          sync.Mutex
	current     string
	next        string
	invalidated int
}

func (k *fakeTokens) Token(context.Context) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.current, nil
}

func (k *fakeTokens) Invalidate() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.current = k.next
	k.invalidated++
}

// client is the publisher's inscribed on the fake, with a short call
// timeout.
func (f *fakeInscribed) client(tokens *fakeTokens) *news.HTTPInscribed {
	return &news.HTTPInscribed{BaseURL: f.srv.URL + "/cms", Tokens: tokens, HTTP: f.srv.Client(), Timeout: 2 * time.Second}
}

func (f *fakeInscribed) set(fn func(f *fakeInscribed)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// takeCalls are the calls since the last take.
func (f *fakeInscribed) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

// record is a copy of slug's record (nil: none).
func (f *fakeInscribed) record(slug string) *fakeRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.items[slug]
	if !ok {
		return nil
	}
	c := *r
	return &c
}

// write changes a record as someone else would (a foreign write).
func (f *fakeInscribed) write(slug string, change func(data map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.items[slug]
	change(r.data)
	r.version++
}

func (f *fakeInscribed) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	hang := f.hang
	f.mu.Unlock()
	if hang > 0 {
		select {
		case <-time.After(hang):
		case <-r.Context().Done():
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/cms/collections/news")
	slug := strings.Trim(path, "/")
	restore := strings.HasSuffix(slug, "/restore")
	slug = strings.TrimSuffix(slug, "/restore")
	call := r.Method + " " + slug
	switch {
	case r.Method == http.MethodPut:
		var body struct {
			Data    map[string]any `json:"data"`
			Version *int64         `json:"version"`
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("PUT body %s: %v", raw, err)
		}
		if body.Version == nil {
			call += " version=-"
			if strings.Contains(string(raw), `"version"`) {
				f.t.Errorf("a PUT without a version names one: %s", raw)
			}
		} else {
			call += " version=" + strconv.FormatInt(*body.Version, 10)
		}
		f.calls = append(f.calls, call)
		if !f.allowed(w, r, true) {
			return
		}
		if f.refuse > 0 {
			f.refuse--
			w.WriteHeader(500)
			return
		}
		for k := range body.Data {
			if !newsV3Fields[k] {
				problemAnswer(w, 400, "", nil)
				return
			}
		}
		rec, ok := f.items[slug]
		switch {
		case ok && rec.archived:
			problemAnswer(w, 409, "archived", &rec.version)
			return
		case ok && body.Version == nil:
			problemAnswer(w, 400, "", nil)
			return
		case ok && *body.Version != rec.version:
			problemAnswer(w, 409, "", nil)
			return
		case ok:
			rec.data, rec.version = body.Data, rec.version+1
		default:
			rec = &fakeRecord{id: uuid.New(), data: body.Data, version: 1}
			f.items[slug] = rec
		}
		if f.lose > 0 {
			f.lose--
			w.WriteHeader(502)
			return
		}
		f.answer(w, slug, rec)
	case r.Method == http.MethodDelete:
		version, _ := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
		f.calls = append(f.calls, call+" version="+strconv.FormatInt(version, 10))
		if !f.allowed(w, r, true) {
			return
		}
		rec, ok := f.items[slug]
		switch {
		case !ok:
			problemAnswer(w, 404, "", nil)
		case rec.archived:
			problemAnswer(w, 409, "archived", &rec.version)
		case version != rec.version:
			problemAnswer(w, 409, "", nil)
		default:
			rec.archived = true
			if f.lose > 0 {
				f.lose--
				w.WriteHeader(502)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"collectionKey": "news", "slug": slug, "version": rec.version, "references": 0})
		}
	case r.Method == http.MethodPost && restore:
		f.calls = append(f.calls, "POST "+slug+" restore version="+r.URL.Query().Get("version"))
		if !f.allowed(w, r, true) {
			return
		}
		rec, ok := f.items[slug]
		if !ok {
			problemAnswer(w, 404, "", nil)
			return
		}
		rec.archived = false
		f.answer(w, slug, rec)
	case r.Method == http.MethodGet && slug == "":
		f.calls = append(f.calls, "LIST archived="+r.URL.Query().Get("archived"))
		if !f.allowed(w, r, false) {
			return
		}
		archived := r.URL.Query().Get("archived") == "true"
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		var slugs []string
		for s, rec := range f.items {
			if rec.archived == archived {
				slugs = append(slugs, s)
			}
		}
		sort.Strings(slugs)
		var items []string
		for i := offset; i < len(slugs) && i < offset+limit; i++ {
			items = append(items, f.itemJSON(slugs[i], f.items[slugs[i]]))
		}
		fmt.Fprintf(w, `{"items":[%s],"total":%d,"offset":%d,"limit":%d}`, strings.Join(items, ","), len(slugs), offset, limit)
	case r.Method == http.MethodGet:
		f.calls = append(f.calls, call)
		if !f.allowed(w, r, false) {
			return
		}
		rec, ok := f.items[slug]
		if !ok {
			w.WriteHeader(404)
			return
		}
		f.answer(w, slug, rec)
	default:
		w.WriteHeader(405)
	}
}

func (f *fakeInscribed) allowed(w http.ResponseWriter, r *http.Request, write bool) bool {
	switch {
	case f.down:
		w.WriteHeader(503)
		return false
	case r.Header.Get("Authorization") != "Bearer "+f.accept:
		w.WriteHeader(401)
		return false
	case write && f.forbid:
		problemAnswer(w, 403, "", nil)
		return false
	}
	return true
}

func (f *fakeInscribed) answer(w http.ResponseWriter, slug string, rec *fakeRecord) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, f.itemJSON(slug, rec))
}

// itemJSON is the record as inscribed answers it, its data written by
// another hand: keys in reverse order, non-ASCII escaped.
func (f *fakeInscribed) itemJSON(slug string, rec *fakeRecord) string {
	return fmt.Sprintf(`{"id":%q,"collectionKey":"news","slug":%q,"data":%s,"version":%d,"isArchived":%t}`,
		rec.id, slug, scrambled(rec.data), rec.version, rec.archived)
}

func scrambled(v any) string {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Sort(sort.Reverse(sort.StringSlice(keys)))
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, asciiJSON(k)+" : "+scrambled(x[k]))
		}
		return "{ " + strings.Join(parts, " , ") + " }"
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			parts = append(parts, scrambled(item))
		}
		return "[" + strings.Join(parts, ",") + "]"
	case string:
		return asciiJSON(x)
	default:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
}

func asciiJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r > 0x7e:
			if r > 0xffff {
				raw, _ := json.Marshal(string(r))
				b.WriteString(strings.Trim(string(raw), `"`))
				continue
			}
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func problemAnswer(w http.ResponseWriter, status int, reason string, version *int64) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	body := map[string]any{"status": status, "title": http.StatusText(status), "detail": "refused"}
	if reason != "" {
		body["reason"] = reason
	}
	if version != nil {
		body["version"] = *version
	}
	_ = json.NewEncoder(w).Encode(body)
}
