package news

import (
	"encoding/base64"
	"strings"
	"testing"
)

// The published test vector of Standard Webhooks: a site's library reads
// core's signature.
func TestRevalidationSignatureIsStandardWebhooks(t *testing.T) {
	t.Parallel()
	secret, err := base64.StdEncoding.DecodeString("MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	got := signRevalidation(secret, "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", []byte(`{"test": 2432232314}`))
	if got != "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=" {
		t.Errorf("signature %s", got)
	}
}

func TestRevalidateHooksFromEnv(t *testing.T) {
	t.Parallel()
	site := func(key string) Surface {
		return Surface{Key: key, Name: key, URL: "https://" + key + ".test", Everyone: true, RevalidateURL: "https://" + key + ".test/api/revalidate"}
	}
	surfaces := Surfaces{site("ana-site"), site("artlab"), {Key: "uygulama", Name: "SkyApp", Everyone: true}}
	good := "whsec_" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	env := map[string]string{"NEWS_REVALIDATE_SECRET_ANA_SITE": good, "NEWS_REVALIDATE_SECRET_UYGULAMA": good}
	hooks, missing, err := surfaces.RevalidateHooksFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if h := hooks["ana-site"]; len(hooks) != 1 || h.URL != "https://ana-site.test/api/revalidate" || string(h.Secret) != strings.Repeat("k", 32) {
		t.Errorf("hooks %v", hooks)
	}
	if strings.Join(missing, ",") != "NEWS_REVALIDATE_SECRET_ARTLAB" {
		t.Errorf("missing %v", missing)
	}
	for name, value := range map[string]string{"not base64": "whsec_kisa sir!", "too short": "whsec_a2lzYQ==",
		"too long": "whsec_" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 65)))} {
		_, _, err := surfaces.RevalidateHooksFromEnv(func(string) string { return value })
		if err == nil || !strings.Contains(err.Error(), "NEWS_REVALIDATE_SECRET_ANA_SITE") || strings.Contains(err.Error(), value) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A sandbox that moves a site moves its hook too: it never tells
// production's site.
func TestSurfaceRootsMoveTheHook(t *testing.T) {
	t.Parallel()
	surfaces := Surfaces{{Key: "ana-site", Name: "Ana site", URL: "https://x.test", Everyone: true, RevalidateURL: "https://x.test/api/revalidate"}}
	moved, err := surfaces.WithRoots("ana-site=https://sandbox.x.test")
	if err != nil || moved[0].RevalidateURL != "https://sandbox.x.test/api/revalidate" || surfaces[0].RevalidateURL != "https://x.test/api/revalidate" {
		t.Fatalf("moved %+v, register %+v: %v", moved[0], surfaces[0], err)
	}
}
