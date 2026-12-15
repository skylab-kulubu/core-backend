package handlers

import (
	"regexp"

	"github.com/gofiber/fiber/v3"
)

// The files that tie skyl.app to the club's mobile app (docs/app-links.md).
// The proxy turns skyl.app/{path} into /v1/go/{path}, so the phones' requests
// for skyl.app/.well-known/… arrive here. No other host serves them: the
// club site answers its own (skylab-site src/lib/app-links.ts).
const (
	// AppLinksApplePath and AppLinksAndroidPath are the two routes.
	AppLinksApplePath   = "/v1/go/.well-known/apple-app-site-association"
	AppLinksAndroidPath = "/v1/go/.well-known/assetlinks.json"

	// appLinksAppleAppID is the Apple team that signs the App Store build,
	// then the bundle id.
	appLinksAppleAppID = "4XC9R339XQ.com.yildizskylab.skyapp"
	// appLinksAndroidPackage is the Android app's package name.
	appLinksAndroidPackage = "com.yildizskylab.app"
)

// appLinksAndroidFingerprints are the SHA-256 fingerprints of the
// certificates that sign the Android app, as "AB:CD:…" (32 pairs): the upload
// key's and Google Play's app signing key's. While both are empty,
// assetlinks.json answers 404.
var appLinksAndroidFingerprints = []string{
	"", // upload key
	"", // Play App Signing
}

var appLinksFingerprint = regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`)

// The phones' verifiers fetch again now and then; an hour keeps a change
// quick to reach them.
const appLinksCacheControl = "public, max-age=3600"

type appleComponent struct {
	Path    string `json:"/"`
	Exclude bool   `json:"exclude,omitempty"`
	Comment string `json:"comment,omitempty"`
}

type appleAppSiteAssociation struct {
	AppLinks struct {
		Details []struct {
			AppIDs     []string         `json:"appIDs"`
			Components []appleComponent `json:"components"`
		} `json:"details"`
	} `json:"applinks"`
}

// appLinksApple is skyl.app's apple-app-site-association: every short link
// opens in the app, which resolves it and hands a target that is not an app
// screen to the browser. The bare root (the club site) and a link's QR image
// stay in the browser. iOS takes the first match, so the exclusions come
// first.
func appLinksApple() appleAppSiteAssociation {
	var doc appleAppSiteAssociation
	doc.AppLinks.Details = []struct {
		AppIDs     []string         `json:"appIDs"`
		Components []appleComponent `json:"components"`
	}{{
		AppIDs: []string{appLinksAppleAppID},
		Components: []appleComponent{
			{Path: "/", Exclude: true, Comment: "The bare root is the club site."},
			{Path: "/*/qr", Exclude: true, Comment: "A link's QR image."},
			{Path: "/*"},
		},
	}}
	return doc
}

type assetLinkStatement struct {
	Relation []string `json:"relation"`
	Target   struct {
		Namespace    string   `json:"namespace"`
		PackageName  string   `json:"package_name"`
		Fingerprints []string `json:"sha256_cert_fingerprints"`
	} `json:"target"`
}

// appLinksAndroid is skyl.app's assetlinks.json for the fingerprints given,
// or nil while none is filled in. A malformed one is left out (the unit test
// fails on it first).
func appLinksAndroid(fingerprints []string) []assetLinkStatement {
	var filled []string
	for _, fp := range fingerprints {
		if appLinksFingerprint.MatchString(fp) {
			filled = append(filled, fp)
		}
	}
	if len(filled) == 0 {
		return nil
	}
	var s assetLinkStatement
	s.Relation = []string{"delegate_permission/common.handle_all_urls"}
	s.Target.Namespace = "android_app"
	s.Target.PackageName = appLinksAndroidPackage
	s.Target.Fingerprints = filled
	return []assetLinkStatement{s}
}

// AppLinksApple is GET skyl.app/.well-known/apple-app-site-association
// (as /v1/go/.well-known/apple-app-site-association): iOS Universal Links.
// 200 application/json, never a redirect; no sign-in.
func AppLinksApple(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, appLinksCacheControl)
	return c.JSON(appLinksApple())
}

// AppLinksAndroid is GET skyl.app/.well-known/assetlinks.json (as
// /v1/go/.well-known/assetlinks.json): Android App Links. 404 problem JSON
// until a signing fingerprint is filled in.
func AppLinksAndroid(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, appLinksCacheControl)
	statements := appLinksAndroid(appLinksAndroidFingerprints)
	if statements == nil {
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	return c.JSON(statements)
}
