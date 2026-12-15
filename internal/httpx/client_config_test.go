package httpx_test

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/clientconfig"
)

// GET /v1/client-config: the mobile app's configuration, the same to anyone
// and read with no token or an expired one; a platform it does not know is
// 400 invalid_query. Every answer is the document's.
func TestClientConfigIsPublic(t *testing.T) {
	t.Parallel()
	app := openAPIApp(t)
	want, err := clientconfig.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ platform, token string }{{"ios", ""}, {"android", ""}, {"ios", "Bearer süresi-dolmuş"}} {
		req := httptest.NewRequest(fiber.MethodGet, "/v1/client-config?platform="+tc.platform, nil)
		if tc.token != "" {
			req.Header.Set(fiber.HeaderAuthorization, tc.token)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Header.Get(fiber.HeaderCacheControl) != "public, max-age=300" || resp.Header.Get(fiber.HeaderETag) == "" {
			t.Errorf("%s: Cache-Control %q, ETag %q", tc.platform, resp.Header.Get(fiber.HeaderCacheControl), resp.Header.Get(fiber.HeaderETag))
		}
		body := documentedResponse(t, fiber.MethodGet, "/client-config", resp)
		if resp.StatusCode != 200 {
			t.Fatalf("%s %q: %d %s", tc.platform, tc.token, resp.StatusCode, body)
		}
		var got clientconfig.View
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		expected, _ := want.For(tc.platform)
		if got.Platform != tc.platform || got.MinVersion != expected.MinVersion || got.LatestVersion != expected.LatestVersion ||
			!reflect.DeepEqual(got.StoreURL, expected.StoreURL) || got.Flags == nil {
			t.Errorf("%s: %+v, want %+v", tc.platform, got, expected)
		}
	}
	for _, query := range []string{"", "?platform=web", "?platform=IOS"} {
		resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/client-config"+query, nil))
		if err != nil {
			t.Fatal(err)
		}
		body := documentedResponse(t, fiber.MethodGet, "/client-config", resp)
		var problem map[string]any
		_ = json.Unmarshal(body, &problem)
		if resp.StatusCode != 400 || problem["code"] != "invalid_query" || problem["param"] != "platform" {
			t.Errorf("%q: %d %s", query, resp.StatusCode, body)
		}
	}
}
