# skyl.app and the mobile app

A `skyl.app` short link opens in the club's mobile app (SkyApp) when the
person has it installed. The app resolves the link as before and hands a
target that is not one of its screens to the browser. For that, the phone
fetches two files from `skyl.app` itself:

| File | For | Answer |
|---|---|---|
| `skyl.app/.well-known/apple-app-site-association` | iOS Universal Links | `200` JSON: app `4XC9R339XQ.com.yildizskylab.skyapp`, every path except the bare root (the club site) and a link's QR image (`/{alias}/qr`) |
| `skyl.app/.well-known/assetlinks.json` | Android App Links | `404` until the app's signing fingerprints are filled in; then `200` JSON for `com.yildizskylab.app` |

The proxy turns `skyl.app/{path}` into `/v1/go/{path}`, so the files are the
routes `GET /v1/go/.well-known/apple-app-site-association` and
`GET /v1/go/.well-known/assetlinks.json`, registered ahead of
`/v1/go/{alias}/{channel}` (which would otherwise take them for a link). No
proxy change is needed. They take no sign-in, never redirect (the phones do
not follow redirects), and are cached for an hour. They are not in the API
reference: only the phones read them.

The values are in `internal/handlers/app_links.go`. Android needs two SHA-256
fingerprints (`AB:CD:…`, 32 pairs in capitals): the upload key's and Google
Play's app signing key's (Play Console → Test and release → App integrity).
Fill them in `appLinksAndroidFingerprints`; a malformed one fails the unit
test.

The club site serves its own pair for `yildizskylab.com` (the door QR, the
ticket page and certificates, plus passkeys), from skylab-site.
