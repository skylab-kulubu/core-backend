package clientconfig_test

import (
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/clientconfig"
)

// The file carried in the binary reads, and names the App Store and Play
// addresses of the club's app.
func TestEmbeddedClientConfigLoads(t *testing.T) {
	c, err := clientconfig.Load()
	if err != nil {
		t.Fatal(err)
	}
	ios, ok := c.For(clientconfig.IOS)
	if !ok {
		t.Fatal("no ios")
	}
	if ios.StoreURL.IOS != "https://apps.apple.com/tr/app/skyapp/id6814198138" ||
		ios.StoreURL.Android != "https://play.google.com/store/apps/details?id=com.yildizskylab.app" {
		t.Errorf("store addresses %+v", ios.StoreURL)
	}
	if _, ok := c.For("web"); ok {
		t.Error("a platform the file does not have")
	}
}

func TestParseRefusesABadFile(t *testing.T) {
	good := `{"platforms":{"ios":{"minVersion":"1.0.0","latestVersion":"1.2.0","storeUrl":"https://apps.apple.com/x"},
		"android":{"minVersion":"1.0.0","latestVersion":"1.0.0","storeUrl":"https://play.google.com/x"}},"flags":{"pushOn":true}}`
	c, err := clientconfig.Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := c.For(clientconfig.Android); v.MinVersion != "1.0.0" || !v.Flags["pushOn"] || v.Platform != "android" {
		t.Errorf("android %+v", v)
	}
	for name, bad := range map[string]string{
		"min above latest":  strings.Replace(good, `"minVersion":"1.0.0","latestVersion":"1.2.0"`, `"minVersion":"1.3.0","latestVersion":"1.2.0"`, 1),
		"two-part version":  strings.Replace(good, `"latestVersion":"1.2.0"`, `"latestVersion":"1.2"`, 1),
		"build number":      strings.Replace(good, `"latestVersion":"1.2.0"`, `"latestVersion":"1.2.0+3"`, 1),
		"http store":        strings.Replace(good, `https://play.google.com/x`, `http://play.google.com/x`, 1),
		"no android":        `{"platforms":{"ios":{"minVersion":"1.0.0","latestVersion":"1.0.0","storeUrl":"https://a/x"}}}`,
		"extra platform":    strings.Replace(good, `"android":`, `"web":{"minVersion":"1.0.0","latestVersion":"1.0.0","storeUrl":"https://w/x"},"android":`, 1),
		"unknown field":     strings.Replace(good, `"flags"`, `"flagz"`, 1),
		"flag name":         strings.Replace(good, `"pushOn"`, `"push-on"`, 1),
		"two values":        good + good,
		"not a json object": `[]`,
	} {
		if _, err := clientconfig.Parse([]byte(bad)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

func TestCompareOrdersByNumber(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{{"0.1.0", "0.1.0", 0}, {"0.9.0", "0.10.0", -1}, {"2.0.0", "1.99.99", 1}, {"1.0.1", "1.0.0", 1}} {
		if got := clientconfig.Compare(tc.a, tc.b); got != tc.want {
			t.Errorf("Compare(%s, %s) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
