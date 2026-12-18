// Package clientconfig is the mobile app's configuration
// (config/client-config.json, docs/client-config.md): per platform the
// oldest build that may go on (minVersion) and the newest in the store
// (latestVersion), the store addresses and the app's flags. GET
// /v1/client-config answers it to anyone.
package clientconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/skylab-kulubu/core-backend/config"
)

// The platforms the app ships on.
const (
	IOS     = "ios"
	Android = "android"
)

// Platforms are the platforms a file names, each exactly once.
var Platforms = []string{IOS, Android}

// Platform is one platform's versions and store address.
type Platform struct {
	MinVersion    string `json:"minVersion"`
	LatestVersion string `json:"latestVersion"`
	// StoreURL is empty while the app is not in the platform's store.
	StoreURL string `json:"storeUrl"`
}

// Config is the file as core read it.
type Config struct {
	Comment   string              `json:"_comment"`
	Platforms map[string]Platform `json:"platforms"`
	Flags     map[string]bool     `json:"flags"`
}

// StoreURLs are the store addresses by platform, null for a store the app
// is not in.
type StoreURLs struct {
	IOS     *string `json:"ios"`
	Android *string `json:"android"`
} //	@name	ClientStoreURLs

// View is GET /v1/client-config's answer for a platform.
type View struct {
	// Platform is the one asked: ios or android.
	Platform string `json:"platform"`
	// MinVersion: a build older than it (MAJOR.MINOR.PATCH) must update
	// before it goes on.
	MinVersion string `json:"minVersion"`
	// LatestVersion: the newest in the platform's store; an older build
	// may offer the update.
	LatestVersion string `json:"latestVersion"`
	// StoreURL: both stores' addresses, the platform's to open; null for a
	// store the app is not in yet.
	StoreURL StoreURLs `json:"storeUrl"`
	// Flags: the app's named switches; a flag not listed is off.
	Flags map[string]bool `json:"flags"`
} //	@name	ClientConfig

// For answers the platform's view; false for a platform the file does not
// have.
func (c Config) For(platform string) (View, bool) {
	p, ok := c.Platforms[platform]
	if !ok {
		return View{}, false
	}
	flags := make(map[string]bool, len(c.Flags))
	for k, v := range c.Flags {
		flags[k] = v
	}
	return View{
		Platform: platform, MinVersion: p.MinVersion, LatestVersion: p.LatestVersion,
		StoreURL: StoreURLs{IOS: c.storeURL(IOS), Android: c.storeURL(Android)},
		Flags:    flags,
	}, true
}

// storeURL is the platform's store address, nil without one.
func (c Config) storeURL(platform string) *string {
	if u := c.Platforms[platform].StoreURL; u != "" {
		return &u
	}
	return nil
}

// Load reads the file carried in the binary. Core refuses to start on one
// it cannot read.
func Load() (Config, error) { return Parse(config.ClientConfig) }

var (
	version = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)
	flagKey = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{0,63}$`)
)

// Parse reads and checks raw: both platforms and no other, versions as
// MAJOR.MINOR.PATCH with minVersion not above latestVersion, each store
// address https when the platform has one, flag names camelCase. An unknown field is an error.
func Parse(raw []byte) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("client-config.json: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("client-config.json: more than one JSON value")
	}
	if len(c.Platforms) != len(Platforms) {
		return Config{}, fmt.Errorf("client-config.json: platforms are exactly %s", strings.Join(Platforms, " and "))
	}
	for _, name := range Platforms {
		p, ok := c.Platforms[name]
		if !ok {
			return Config{}, fmt.Errorf("client-config.json: platform %s missing", name)
		}
		if !version.MatchString(p.MinVersion) || !version.MatchString(p.LatestVersion) {
			return Config{}, fmt.Errorf("client-config.json: %s: versions are MAJOR.MINOR.PATCH", name)
		}
		if Compare(p.MinVersion, p.LatestVersion) > 0 {
			return Config{}, fmt.Errorf("client-config.json: %s: minVersion %s is above latestVersion %s", name, p.MinVersion, p.LatestVersion)
		}
		if p.StoreURL == "" {
			continue
		}
		u, err := url.Parse(p.StoreURL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return Config{}, fmt.Errorf("client-config.json: %s: storeUrl is an https address", name)
		}
	}
	if c.Flags == nil {
		c.Flags = map[string]bool{}
	}
	for k := range c.Flags {
		if !flagKey.MatchString(k) {
			return Config{}, fmt.Errorf("client-config.json: flag %q is not a camelCase name", k)
		}
	}
	return c, nil
}

// Compare orders two MAJOR.MINOR.PATCH versions: -1, 0 or 1. Both must
// have passed Parse's check.
func Compare(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range 3 {
		x, _ := strconv.Atoi(as[i])
		y, _ := strconv.Atoi(bs[i])
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
	}
	return 0
}
