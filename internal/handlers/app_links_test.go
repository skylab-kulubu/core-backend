package handlers

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
)

func appLinksGet(t *testing.T, handler fiber.Handler, path string) (int, string, string) {
	t.Helper()
	app := fiber.New()
	app.Get(path, handler)
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get(fiber.HeaderContentType), string(body)
}

func TestAppLinksAppleOpensShortLinksInTheApp(t *testing.T) {
	status, contentType, body := appLinksGet(t, AppLinksApple, AppLinksApplePath)
	if status != fiber.StatusOK || !strings.HasPrefix(contentType, fiber.MIMEApplicationJSON) {
		t.Fatalf("status %d, type %q", status, contentType)
	}
	var doc struct {
		AppLinks struct {
			Details []struct {
				AppIDs     []string         `json:"appIDs"`
				Components []map[string]any `json:"components"`
			} `json:"details"`
		} `json:"applinks"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.AppLinks.Details) != 1 {
		t.Fatalf("details: %s", body)
	}
	d := doc.AppLinks.Details[0]
	if len(d.AppIDs) != 1 || d.AppIDs[0] != "4XC9R339XQ.com.yildizskylab.skyapp" {
		t.Fatalf("appIDs %v", d.AppIDs)
	}
	// iOS takes the first match: the exclusions come before /*.
	want := []struct {
		path    string
		exclude bool
	}{{"/", true}, {"/*/qr", true}, {"/*", false}}
	if len(d.Components) != len(want) {
		t.Fatalf("components %v", d.Components)
	}
	for i, w := range want {
		got := d.Components[i]
		excluded, _ := got["exclude"].(bool)
		if got["/"] != w.path || excluded != w.exclude {
			t.Errorf("component %d = %v, want %s exclude=%v", i, got, w.path, w.exclude)
		}
	}
	if strings.Contains(body, "webcredentials") {
		t.Error("skyl.app holds no passkeys: no webcredentials")
	}
}

func TestAppLinksAndroidWaitsForTheFingerprints(t *testing.T) {
	for _, fp := range appLinksAndroidFingerprints {
		if fp != "" && !appLinksFingerprint.MatchString(fp) {
			t.Errorf("not a SHA-256 fingerprint (AB:CD:… in capitals): %q", fp)
		}
	}
	if appLinksAndroid([]string{"", ""}) != nil {
		t.Fatal("no fingerprint must give no file")
	}
	if appLinksAndroid([]string{"ab:cd"}) != nil {
		t.Fatal("a malformed fingerprint must be left out")
	}
	fp := strings.TrimSuffix(strings.Repeat("AB:", 32), ":")
	got := appLinksAndroid([]string{"", fp})
	if len(got) != 1 || got[0].Target.PackageName != "com.yildizskylab.app" ||
		len(got[0].Target.Fingerprints) != 1 || got[0].Target.Fingerprints[0] != fp ||
		len(got[0].Relation) != 1 || got[0].Relation[0] != "delegate_permission/common.handle_all_urls" ||
		got[0].Target.Namespace != "android_app" {
		t.Fatalf("statement %+v", got)
	}

	status, _, _ := appLinksGet(t, AppLinksAndroid, AppLinksAndroidPath)
	filled := appLinksAndroid(appLinksAndroidFingerprints) != nil
	if (filled && status != fiber.StatusOK) || (!filled && status != fiber.StatusNotFound) {
		t.Fatalf("status %d with fingerprints filled=%v", status, filled)
	}
}
