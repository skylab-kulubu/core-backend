package httpx_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// The sample answers of api-belge 09 A: the News routes, each checked
// against the document (documentedResponse) on the News env (Postgres,
// newNewsEnv) with NEWS_WORKFLOW on and no publisher.

// newsSampleCall sends method target as the env's person as (none when
// empty) with a JSON body (none when empty) and headers as name, value
// pairs, and returns the response unread.
func newsSampleCall(t *testing.T, e *newsEnv, as, method, target, body string, headers ...string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	}
	if token := e.token(as); token != "" {
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// newsSampleCheck checks resp against the document's operation at path
// and that it answered want; it returns the body decoded and the ETag.
func newsSampleCheck(t *testing.T, method, path string, resp *http.Response, want int) (map[string]any, string) {
	t.Helper()
	etag := resp.Header.Get(fiber.HeaderETag)
	body := documentedResponse(t, method, path, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, body)
	}
	out := map[string]any{}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("%s %s: %s: %v", method, path, body, err)
	}
	return out, etag
}

// newsSamplePending is the id of the version waiting in the News doc.
func newsSamplePending(t *testing.T, doc map[string]any) string {
	t.Helper()
	p, ok := doc["pending"].(map[string]any)
	if !ok {
		t.Fatalf("no version waits: %v", doc)
	}
	return p["id"].(string)
}

// A Leader's News from its creation to its archive and back: every
// answer a News route gives on the way, and the consistency check's
// problems without a publisher.
func TestOpenAPISampleNewsLifecycle(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	post, get := fiber.MethodPost, fiber.MethodGet

	created, etag := newsSampleCheck(t, post, "/news", newsSampleCall(t, e, "leader", post, "/v1/news",
		`{"ownerTeamId":"`+e.ids[newsAirlab]+`","kind":"haber","title":"Yapay zekâ atölyesi","summary":"Kısa özet","body":"<p>Gövde</p>"}`), 201)
	id := created["id"].(string)
	base := "/v1/news/" + id

	newsSampleCheck(t, get, "/news", newsSampleCall(t, e, "leader", get, "/v1/news?view=mine&limit=10", ""), 200)
	newsSampleCheck(t, get, "/news/{id}", newsSampleCall(t, e, "leader", get, base, ""), 200)
	// An image the body may not show goes, with a warning.
	patched, etag := newsSampleCheck(t, fiber.MethodPatch, "/news/{id}/draft", newsSampleCall(t, e, "leader", fiber.MethodPatch, base+"/draft",
		`{"summary":"Yeni özet","body":"<p>Gövde</p><img src=\"https://example.com/a.png\" alt=\"a\">"}`, fiber.HeaderIfMatch, etag), 200)
	if w, _ := patched["warnings"].([]any); len(w) == 0 {
		t.Errorf("no warning: %v", patched["warnings"])
	}
	newsSampleCheck(t, get, "/news/{id}/preview", newsSampleCall(t, e, "leader", get, base+"/preview?version=draft", ""), 200)

	// The e-mail: how many it reaches, and a test to oneself.
	newsSampleCheck(t, get, "/news/{id}/email/count", newsSampleCall(t, e, "leader", get, base+"/email/count?teams="+e.ids[newsAirlab], ""), 200)
	newsSampleCheck(t, get, "/news/{id}/email/count", newsSampleCall(t, e, "leader", get, base+"/email/count?all=true", ""), 422)
	newsSampleCheck(t, post, "/news/{id}/email/test", newsSampleCall(t, e, "leader", post, base+"/email/test", ""), 202)

	// The Leader submits to YK, YK approves: live at once.
	submitted, _ := newsSampleCheck(t, post, "/news/{id}/submit", newsSampleCall(t, e, "leader", post, base+"/submit",
		`{"note":"hazır"}`, fiber.HeaderIfMatch, etag), 200)
	newsSampleCheck(t, get, "/news", newsSampleCall(t, e, "yk", get, "/v1/news?view=queue", ""), 200)
	live, _ := newsSampleCheck(t, post, "/news/{id}/approve", newsSampleCall(t, e, "yk", post, base+"/approve",
		`{"versionId":"`+newsSamplePending(t, submitted)+`","note":"tamam"}`), 200)
	if live["publication"] != news.PublicationLive {
		t.Fatalf("approved: %v", live["publication"])
	}
	// The Leader narrows it: a second version, live without approval.
	newsSampleCheck(t, post, "/news/{id}/restrict", newsSampleCall(t, e, "leader", post, base+"/restrict",
		`{"surfaces":["ana-site"],"note":"yalnız ana site"}`), 200)
	newsSampleCheck(t, get, "/news/{id}/versions", newsSampleCall(t, e, "leader", get, base+"/versions", ""), 200)
	newsSampleCheck(t, get, "/news/{id}/versions/{n}", newsSampleCall(t, e, "leader", get, base+"/versions/1", ""), 200)
	diff, _ := newsSampleCheck(t, get, "/news/{id}/diff", newsSampleCall(t, e, "leader", get, base+"/diff?from=1&to=2", ""), 200)
	if c, _ := diff["changes"].([]any); len(c) == 0 {
		t.Errorf("no change: %v", diff)
	}
	newsSampleCheck(t, get, "/news/{id}/events", newsSampleCall(t, e, "leader", get, base+"/events", ""), 200)

	newsSampleCheck(t, post, "/news/{id}/unpublish", newsSampleCall(t, e, "leader", post, base+"/unpublish", `{"note":"kaldır"}`), 200)
	newsSampleCheck(t, post, "/news/{id}/archive", newsSampleCall(t, e, "yk", post, base+"/archive", ""), 200)
	_, etag = newsSampleCheck(t, post, "/news/{id}/unarchive", newsSampleCall(t, e, "yk", post, base+"/unarchive", ""), 200)

	// Version 1 again as the draft; submitted and taken back.
	_, etag = newsSampleCheck(t, post, "/news/{id}/versions/{n}/restore", newsSampleCall(t, e, "leader", post, base+"/versions/1/restore",
		"", fiber.HeaderIfMatch, etag), 200)
	_, etag = newsSampleCheck(t, fiber.MethodPatch, "/news/{id}/draft", newsSampleCall(t, e, "leader", fiber.MethodPatch, base+"/draft",
		`{"changeNote":"ilk hâline dön"}`, fiber.HeaderIfMatch, etag), 200)
	newsSampleCheck(t, post, "/news/{id}/submit", newsSampleCall(t, e, "leader", post, base+"/submit", "", fiber.HeaderIfMatch, etag), 200)
	newsSampleCheck(t, post, "/news/{id}/withdraw", newsSampleCall(t, e, "leader", post, base+"/withdraw", `{"note":"bekle"}`), 200)

	// A write without If-Match: a documented problem.
	newsSampleCheck(t, fiber.MethodPatch, "/news/{id}/draft", newsSampleCall(t, e, "leader", fiber.MethodPatch, base+"/draft", `{"summary":"x"}`), 428)

	// A News never published goes to the trash.
	other, _ := newsSampleCheck(t, post, "/news", newsSampleCall(t, e, "leader", post, "/v1/news",
		`{"ownerTeamId":"`+e.ids[newsAirlab]+`","kind":"haber","title":"Taslak"}`), 201)
	newsSampleCheck(t, post, "/news/{id}/trash", newsSampleCall(t, e, "leader", post, "/v1/news/"+other["id"].(string)+"/trash", ""), 200)

	// No publisher: no report yet, and no check to run.
	newsSampleCheck(t, get, "/news/consistency-check", newsSampleCall(t, e, "yk", get, "/v1/news/consistency-check", ""), 404)
	newsSampleCheck(t, post, "/news/consistency-check", newsSampleCall(t, e, "yk", post, "/v1/news/consistency-check", `{"reapply":false}`), 503)
}

// A member's News through its Leader's review and YK's decisions: forward,
// return and reject by the Leader, return and reject by YK.
func TestOpenAPISampleNewsReview(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	post, get := fiber.MethodPost, fiber.MethodGet
	if r := e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`); r.status != 200 {
		t.Fatalf("setting: %d %s", r.status, r.body)
	}
	created, etag := newsSampleCheck(t, post, "/news", newsSampleCall(t, e, "member", post, "/v1/news",
		`{"ownerTeamId":"`+e.ids[newsAirlab]+`","kind":"haber","title":"Üyenin haberi","summary":"Özet","body":"<p>Gövde</p>"}`), 201)
	base := "/v1/news/" + created["id"].(string)

	// submit sends the member's draft to the Leader; it comes back as the
	// draft after each return and rejection.
	submit := func() string {
		t.Helper()
		doc, _ := newsSampleCheck(t, post, "/news/{id}/submit", newsSampleCall(t, e, "member", post, base+"/submit", "",
			fiber.HeaderIfMatch, etag), 200)
		return newsSamplePending(t, doc)
	}
	decide := func(as, action, path, version string) {
		t.Helper()
		_, etag = newsSampleCheck(t, post, path, newsSampleCall(t, e, as, post, base+"/"+action,
			`{"versionId":"`+version+`","note":"gerekçe"}`), 200)
	}

	v := submit()
	newsSampleCheck(t, get, "/news", newsSampleCall(t, e, "leader", get, "/v1/news?view=review", ""), 200)
	decide("leader", "review/return", "/news/{id}/review/return", v)
	v = submit()
	decide("leader", "review/reject", "/news/{id}/review/reject", v)
	v = submit()
	decide("leader", "review/forward", "/news/{id}/review/forward", v)
	decide("yk", "return", "/news/{id}/return", v)
	v = submit()
	decide("leader", "review/forward", "/news/{id}/review/forward", v)
	decide("yk", "reject", "/news/{id}/reject", v)
	// The decision's note is required: a documented problem.
	v = submit()
	newsSampleCheck(t, post, "/news/{id}/review/return", newsSampleCall(t, e, "leader", post, base+"/review/return",
		`{"versionId":"`+v+`"}`), 422)
}

// "Görseli kaldır", the featured News and the surfaces' register: each
// answer checked against the document.
func TestOpenAPISampleNewsMediaRemovalAndRegister(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	post, get := fiber.MethodPost, fiber.MethodGet
	photo := e.image("leader")
	created, _ := newsSampleCheck(t, post, "/news", newsSampleCall(t, e, "leader", post, "/v1/news",
		`{"ownerTeamId":"`+e.ids[newsAirlab]+`","kind":"haber","title":"Fotoğraflı","summary":"Özet","body":"<p>Gövde</p>",
		"gallery":[{"mediaId":"`+photo.ID+`","alt":"Salon"}]}`), 201)
	base := "/v1/news/" + created["id"].(string)
	removal := base + "/media/" + photo.ID + "/remove"
	newsSampleCheck(t, post, "/news/{id}/media/{mediaId}/remove", newsSampleCall(t, e, "leader", post, removal, ""), 403)
	newsSampleCheck(t, post, "/news/{id}/media/{mediaId}/remove", newsSampleCall(t, e, "yk", post, removal, `{"note":"izin yok"}`), 200)
	newsSampleCheck(t, post, "/news/{id}/media/{mediaId}/remove", newsSampleCall(t, e, "yk", post, removal, ""), 409)
	newsSampleCheck(t, post, "/news/{id}/media/{mediaId}/remove", newsSampleCall(t, e, "yk", post,
		base+"/media/"+uuid.NewString()+"/remove", ""), 404)

	newsSampleCheck(t, get, "/news/featured", newsSampleCall(t, e, "yk", get, "/v1/news/featured", ""), 200)
	newsSampleCheck(t, get, "/news/featured", newsSampleCall(t, e, "leader", get, "/v1/news/featured", ""), 403)
	newsSampleCheck(t, get, "/news/featured", newsSampleCall(t, e, "", get, "/v1/news/featured?surface=uygulama", ""), 200)
	newsSampleCheck(t, get, "/news/featured", newsSampleCall(t, e, "", get, "/v1/news/featured?surface=yok", ""), 400)
	newsSampleCheck(t, get, "/news/surfaces", newsSampleCall(t, e, "member", get, "/v1/news/surfaces", ""), 200)
}
