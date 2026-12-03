package news

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Inscribed is inscribed's news collection as the publisher uses it
// (inscribed 2.1.0, docs/collections.md there): read one record (archived
// ones too: the publisher is an editor), write it whole with the version
// it expects, archive it, restore it, list them. Every failure is an
// *InscribedError.
type Inscribed interface {
	Get(ctx context.Context, slug string) (InscribedItem, error)
	// Put writes data whole (PUT replaces every field): version nil for a
	// record core never wrote, else the version core expects.
	Put(ctx context.Context, slug string, data []byte, version *int64) (InscribedItem, error)
	Archive(ctx context.Context, slug string, version int64) (InscribedItem, error)
	// Restore brings an archived record back, at the version it was
	// archived with (docs/collections.md asks for it; 2.1.0 reads none).
	Restore(ctx context.Context, slug string, version int64) (InscribedItem, error)
	// List reads a page of the live records, or of the archived ones.
	List(ctx context.Context, archived bool, offset, limit int) (InscribedPage, error)
}

// InscribedItem is a news record as inscribed answers it.
type InscribedItem struct {
	Slug       string          `json:"slug"`
	Data       json.RawMessage `json:"data"`
	Version    int64           `json:"version"`
	IsArchived bool            `json:"isArchived"`
}

// InscribedPage is a page of a listing.
type InscribedPage struct {
	Items []InscribedItem `json:"items"`
	Total int             `json:"total"`
}

// The classes of an inscribed failure (news_publications.last_error):
// never inscribed's text, which may quote the data.
const (
	FailTimeout      = "timeout"
	FailUnreachable  = "unreachable"
	FailServer       = "server"
	FailToken        = "token"
	FailUnauthorized = "unauthorized"
	FailForbidden    = "forbidden"
	FailInvalid      = "invalid"
	FailNotFound     = "not_found"
	FailConflict     = "conflict"
	FailArchived     = "archived"
	FailMoved        = "moved"
	FailAlias        = "alias"
	FailTaken        = "taken"
	FailAnswer       = "answer"
)

// InscribedError is a call inscribed did not answer as asked.
type InscribedError struct {
	// Status is inscribed's answer (0: none: a timeout, no connection, the
	// token endpoint).
	Status int
	// Class is one of the Fail* classes.
	Class string
	// Version is the record's version an archived 409 names.
	Version *int64
}

func (e *InscribedError) Error() string {
	if e.Status == 0 {
		return "inscribed: " + e.Class
	}
	return fmt.Sprintf("inscribed: %d %s", e.Status, e.Class)
}

// classOf is err's class (FailServer for one that is no InscribedError).
func classOf(err error) (string, int) {
	var ie *InscribedError
	if errors.As(err, &ie) {
		return ie.Class, ie.Status
	}
	return FailServer, 0
}

// TokenSource gives the publisher's client-credentials token (the
// core-news-publisher client, ADR 0099 "Keycloak"), kept until shortly
// before it expires; Invalidate drops it when inscribed refuses it.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
	Invalidate()
}

// CallTimeout is how long one call to inscribed may take (spec §9.1).
const CallTimeout = 5 * time.Second

// HTTPInscribed calls inscribed over HTTP with the publisher's token.
// BaseURL is inscribed's internal base with its /cms prefix, as
// ACCOUNT_ERASURE_CMS_URL (NEWS_INSCRIBED_URL): the collection is under
// /collections/news.
type HTTPInscribed struct {
	BaseURL string
	Tokens  TokenSource
	HTTP    *http.Client
	// Timeout bounds each call (CallTimeout when zero).
	Timeout time.Duration
}

const (
	maxItemAnswer = 4 << 20
	maxListAnswer = 16 << 20
	// ListPage is how many records a listing page asks for.
	ListPage = 20
)

func (h *HTTPInscribed) collection() string {
	return strings.TrimRight(h.BaseURL, "/") + "/collections/news"
}

func (h *HTTPInscribed) item(slug string) string { return h.collection() + "/" + url.PathEscape(slug) }

func (h *HTTPInscribed) Get(ctx context.Context, slug string) (InscribedItem, error) {
	var out InscribedItem
	return out, h.call(ctx, http.MethodGet, h.item(slug), nil, maxItemAnswer, &out)
}

func (h *HTTPInscribed) Put(ctx context.Context, slug string, data []byte, version *int64) (InscribedItem, error) {
	body, err := json.Marshal(struct {
		Data    json.RawMessage `json:"data"`
		Version *int64          `json:"version,omitempty"`
	}{json.RawMessage(data), version})
	if err != nil {
		return InscribedItem{}, err
	}
	var out InscribedItem
	return out, h.call(ctx, http.MethodPut, h.item(slug), body, maxItemAnswer, &out)
}

func (h *HTTPInscribed) Archive(ctx context.Context, slug string, version int64) (InscribedItem, error) {
	var out InscribedItem
	if err := h.call(ctx, http.MethodDelete, h.item(slug)+"?version="+strconv.FormatInt(version, 10), nil, maxItemAnswer, &out); err != nil {
		return InscribedItem{}, err
	}
	out.Slug, out.IsArchived = slug, true
	return out, nil
}

func (h *HTTPInscribed) Restore(ctx context.Context, slug string, version int64) (InscribedItem, error) {
	var out InscribedItem
	return out, h.call(ctx, http.MethodPost, h.item(slug)+"/restore?version="+strconv.FormatInt(version, 10), nil, maxItemAnswer, &out)
}

func (h *HTTPInscribed) List(ctx context.Context, archived bool, offset, limit int) (InscribedPage, error) {
	q := url.Values{}
	q.Set("offset", strconv.Itoa(offset))
	q.Set("limit", strconv.Itoa(limit))
	q.Set("sort", "slug")
	if archived {
		q.Set("archived", "true")
	}
	var out InscribedPage
	return out, h.call(ctx, http.MethodGet, h.collection()+"/?"+q.Encode(), nil, maxListAnswer, &out)
}

// call makes one call with the token; a 401 drops the token and tries once
// more with a new one (the secret rotates, ADR-0050).
func (h *HTTPInscribed) call(ctx context.Context, method, address string, body []byte, limit int64, out any) error {
	for try := 0; ; try++ {
		err := h.once(ctx, method, address, body, limit, out)
		var ie *InscribedError
		if try == 0 && errors.As(err, &ie) && ie.Class == FailUnauthorized {
			h.Tokens.Invalidate()
			continue
		}
		return err
	}
}

func (h *HTTPInscribed) once(ctx context.Context, method, address string, body []byte, limit int64, out any) error {
	timeout := h.Timeout
	if timeout <= 0 {
		timeout = CallTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	token, err := h.Tokens.Token(ctx)
	if err != nil {
		// The token source's error names no secret; it is not kept.
		return &InscribedError{Class: FailToken}
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, reader)
	if err != nil {
		return &InscribedError{Class: FailUnreachable}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := h.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() {
			return &InscribedError{Class: FailTimeout}
		}
		return &InscribedError{Class: FailUnreachable}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &InscribedError{Status: resp.StatusCode, Class: FailTimeout}
		}
		return &InscribedError{Status: resp.StatusCode, Class: FailUnreachable}
	}
	if int64(len(raw)) > limit {
		return &InscribedError{Status: resp.StatusCode, Class: FailAnswer}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out != nil && len(raw) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				return &InscribedError{Status: resp.StatusCode, Class: FailAnswer}
			}
		}
		return nil
	}
	return refusal(resp.StatusCode, raw)
}

// refusal reads inscribed's problem answer: its status and, for a 409, the
// reason (archived with the version, moved, alias, taken) or a version
// conflict.
func refusal(status int, raw []byte) *InscribedError {
	e := &InscribedError{Status: status}
	switch {
	case status == http.StatusUnauthorized:
		e.Class = FailUnauthorized
	case status == http.StatusForbidden:
		e.Class = FailForbidden
	case status == http.StatusNotFound:
		e.Class = FailNotFound
	case status == http.StatusBadRequest:
		e.Class = FailInvalid
	case status == http.StatusConflict:
		var p struct {
			Reason  string `json:"reason"`
			Version *int64 `json:"version"`
		}
		_ = json.Unmarshal(raw, &p)
		switch p.Reason {
		case "archived":
			e.Class, e.Version = FailArchived, p.Version
		case "moved":
			e.Class = FailMoved
		case "alias":
			e.Class = FailAlias
		case "taken":
			e.Class = FailTaken
		default:
			e.Class = FailConflict
		}
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		e.Class = FailTimeout
	default:
		e.Class = FailServer
	}
	return e
}
