package httpx_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// A site's Leaders keep three News at most at the top of their own site, 30
// days at most, without approval and in the record; nobody else does. The
// site reads them without signing in, once inscribed has the record.
func TestNewsPinnedOnTheSite(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	e.withSites()
	live := func(surfaces string) string {
		id, _ := e.asks("yk", surfaces)
		wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
		return id
	}
	ids := []string{live(`["ana-site","artlab"]`), live(`["artlab"]`), live(`["artlab"]`), live(`["artlab"]`)}
	elsewhere := live(`["ana-site"]`)
	pin := func(as, id, surface string, end time.Duration) newsResponse {
		return e.send(as, fiber.MethodPut, "/v1/news/"+id+"/surfaces/"+surface+"/pin", `{"until":"`+at(newsNow.Add(end))+`"}`)
	}
	public := func() string {
		r := e.send("", fiber.MethodGet, "/v1/news/pinned?surface=artlab", "")
		wantStatus(t, "the public list", r.rawResponse, 200, "")
		var out []string
		for _, item := range newsDoc(t, r)["items"].([]any) {
			m := item.(map[string]any)
			for i, id := range ids {
				if m["id"] == id && m["slug"] == e.slugOf(id) {
					out = append(out, fmt.Sprint(i))
				}
			}
		}
		return strings.Join(out, " ")
	}
	day := 24 * time.Hour
	for _, as := range []string{"webLeader", "artSub", "artMember", "dkOnly"} {
		wantStatus(t, as+" pins", pin(as, ids[0], "artlab", day).rawResponse, 403, news.CodeSiteNotAllowed)
	}
	wantStatus(t, "no token", pin("", ids[0], "artlab", day).rawResponse, 401, "")
	wantStatus(t, "everyone's surface", pin("yk", ids[0], "ana-site", day).rawResponse, 404, "")
	wantStatus(t, "not on the site", pin("artLeader", elsewhere, "artlab", day).rawResponse, 404, "")
	wantStatus(t, "31 days", pin("artLeader", ids[0], "artlab", 31*day).rawResponse, 422, news.CodeScheduleInvalid)
	wantStatus(t, "in the past", pin("artLeader", ids[0], "artlab", -day).rawResponse, 422, news.CodeScheduleInvalid)
	wantStatus(t, "no end", e.send("artLeader", fiber.MethodPut, "/v1/news/"+ids[0]+"/surfaces/artlab/pin", `{}`).rawResponse,
		422, news.CodeScheduleInvalid)

	wantStatus(t, "pins", pin("artLeader", ids[0], "artlab", 30*day).rawResponse, 204, "")
	if got := public(); got != "" {
		t.Errorf("shown before inscribed has it: %q", got)
	}
	e.publish(0)
	wantStatus(t, "YK in their place", pin("yk", ids[1], "artlab", day).rawResponse, 204, "")
	wantStatus(t, "pins the third", pin("artLeader", ids[2], "artlab", 2*day).rawResponse, 204, "")
	wantStatus(t, "a fourth", pin("artLeader", ids[3], "artlab", day).rawResponse, 409, news.CodePinLimit)
	wantStatus(t, "moves an end", pin("artLeader", ids[2], "artlab", 3*day).rawResponse, 204, "")
	if got := strings.Fields(public()); len(got) != 3 {
		t.Errorf("pinned %v", got)
	}

	page := newsDoc(t, e.send("artLeader", fiber.MethodGet, "/v1/news/sites/artlab?limit=1", ""))
	if n := len(page["pinned"].(map[string]any)["items"].([]any)); n != 3 {
		t.Errorf("the panel's page shows %d pinned", n)
	}
	wantStatus(t, "unpins", e.send("artLeader", fiber.MethodDelete, "/v1/news/"+ids[1]+"/surfaces/artlab/pin", "").rawResponse, 204, "")
	wantStatus(t, "unpins again", e.send("artLeader", fiber.MethodDelete, "/v1/news/"+ids[1]+"/surfaces/artlab/pin", "").rawResponse, 404, "")
	wantStatus(t, "the fourth now", pin("artLeader", ids[3], "artlab", day).rawResponse, 204, "")
	// Off the site, off the top.
	wantStatus(t, "off the site", e.action("artLeader", ids[0], "surfaces/artlab/remove", "").rawResponse, 204, "")
	if got := strings.Fields(public()); len(got) != 2 || strings.Contains(strings.Join(got, ""), "0") {
		t.Errorf("after the removal %v", got)
	}
	// The fourth's day is over; the third's end was moved.
	e.pass(day + time.Hour)
	if got := public(); got != "2" {
		t.Errorf("after a day %q", got)
	}
	kinds := strings.Join(e.kinds(ids[1]), " ")
	if !strings.HasSuffix(kinds, news.EventSurfacePinned+" "+news.EventSurfaceUnpinned) {
		t.Errorf("audit rows %s", kinds)
	}
}

func TestOpenAPISampleNewsPins(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	e.withSites()
	id, _ := e.asks("yk", `["artlab"]`)
	wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
	e.publish(0)
	path, documented := "/v1/news/"+id+"/surfaces/artlab/pin", "/news/{id}/surfaces/{surface}/pin"
	resp := newsSampleCall(t, e, "artLeader", fiber.MethodPut, path, `{"until":"`+at(newsNow.Add(time.Hour))+`"}`)
	documentedResponse(t, fiber.MethodPut, documented, resp)
	if resp.StatusCode != 204 {
		t.Errorf("pin: %d", resp.StatusCode)
	}
	resp = newsSampleCall(t, e, "", fiber.MethodGet, "/v1/news/pinned?surface=artlab", "")
	if resp.Header.Get(fiber.HeaderCacheControl) != handlers.NewsPublicCacheControl || resp.Header.Get(fiber.HeaderETag) == "" {
		t.Errorf("the public list's headers %v", resp.Header)
	}
	newsSampleCheck(t, fiber.MethodGet, "/news/pinned", resp, 200)
	newsSampleCheck(t, fiber.MethodGet, "/news/pinned", newsSampleCall(t, e, "", fiber.MethodGet, "/v1/news/pinned?surface=ana-site", ""), 400)
	newsSampleCheck(t, fiber.MethodGet, "/news/sites/{surface}", newsSampleCall(t, e, "artLeader", fiber.MethodGet, "/v1/news/sites/artlab", ""), 200)
	resp = newsSampleCall(t, e, "artLeader", fiber.MethodDelete, path, "")
	documentedResponse(t, fiber.MethodDelete, documented, resp)
	if resp.StatusCode != 204 {
		t.Errorf("unpin: %d", resp.StatusCode)
	}
}
