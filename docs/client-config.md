# Mobile app configuration

`GET /v1/client-config?platform=ios|android`: what the club's mobile app
(SkyApp) reads when it opens. Whether the build must update before it goes
on, whether a newer one is in the store, where the stores are, and the
app's switches.

## Answer

```json
{
  "platform": "ios",
  "minVersion": "0.1.0",
  "latestVersion": "0.1.0",
  "storeUrl": {
    "ios": "https://apps.apple.com/tr/app/skyapp/id6814198138",
    "android": null
  },
  "flags": {}
}
```

- `minVersion`: a build older than it must update before it goes on (a
  blocking "Güncelle" screen that opens the platform's `storeUrl`).
- `latestVersion`: the newest build in the platform's store; an older
  build may offer the update without blocking.
- Versions are `MAJOR.MINOR.PATCH`, the app's `pubspec.yaml` version
  without its build number (`0.1.0+2` is `0.1.0`), compared number by
  number (`0.10.0` is newer than `0.9.0`). Core always answers three
  parts; a part the app's own version lacks counts as 0 (the App Store's
  `0.1` is `0.1.0`).
- `storeUrl`: both stores, whichever platform was asked; `null` for a store
  the app is not in. Without an address to open, the app blocks nobody,
  whatever `minVersion` says.
- `flags`: named switches, `true` or `false`; a flag not listed is off.
- `platform` missing, or other than `ios` and `android` (lower case):
  `400 invalid_query` (`param: platform`).

## When there is no answer

A `429`, a `5xx`, a network error or an answer the app cannot read never
stops it: the app goes on and asks again at its next start. It may keep the
last answer for its `flags` and to offer the update, but a kept answer never
blocks, even one whose `minVersion` is above the build: offline, the app
goes on with it. Only a fresh `200` (or a `304` to the kept answer's ETag)
whose `minVersion` is above the build blocks.

## Who

Anyone, signed in or out: the answer is the same to everyone. The route is
served ahead of Bearer, so a token is never read; an expired one does not
stand between an old build and its update screen. A budget per client
address (120 a minute, `429 rate_limited`), `Cache-Control: public,
max-age=300` and an ETag: a change reaches every app within five minutes.

## Where the values live

`config/client-config.json`, carried in the binary: the repository is the
source, a change is a pull request, and it goes live with core's release.
Core refuses to start on a file it cannot read: both platforms and no
other, versions as above with `minVersion` not above `latestVersion`, a
store address `https`, flag names camelCase. No environment variable.

A platform's `storeUrl` is left out until the app is in that store. Android
has none today; when the app is on Play it is
`https://play.google.com/store/apps/details?id=com.yildizskylab.app`.

Raise `minVersion` only after the store serves a build at least that new
on that platform; otherwise the app sends people to a store page that has
nothing newer to give them.
