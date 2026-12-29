# SkyPass in Apple Wallet

A person adds their SkyPass to Apple Wallet and shows it at the door. The pass face is their name and skyNumber, no photo ([ADR 0024](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0024-skypass-face-name-skynumber-no-photo.md)), as in Google Wallet ([skypass-google-wallet.md](skypass-google-wallet.md)).

The code on it does not change: Apple Wallet has no barcode that changes on the phone. It is signed, like the [Ticket QR](ticket-qr.md), but has no expiry: core asks at every scan whether the pass still counts and its holder is active ([ADR 0023](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0023-wallet-skypass-qr-platform-rotation.md)).

Off until `SKYPASS_APPLE_WALLET_ENABLED=true` and its settings are in place ([Settings](#settings)). Off, the status route says `available: false`, the other two answer `503 skypass_apple_wallet_off`, and the door reads no Apple Wallet code.

## For apps

All three routes need the person's own token (any signed-in, active User, as for `POST /v1/skypass/qr`).

### `GET /v1/skypass/wallet`

Whether to show the "Add to Apple Wallet" button; `google` is Google Wallet's.

```json
{ "google": { "available": true, "issued": false }, "apple": { "available": true, "issued": false } }
```

- `available`: false while core issues no pass (off, or [its certificate expired](#the-certificate)). Hide the button.
- `issued`: the person has a pass that opens the door. It does not say whether a phone added it.

### `POST /v1/skypass/wallet/apple`

Answers the pass itself: a signed `.pkpass` file, `application/vnd.apple.pkpass`, `Cache-Control: no-store`. No body. In an app, hand the bytes to `PKAddPassesViewController`.

Every call gives the **same pass** (the same `serialNumber` and code) with the current name and skyNumber, until the pass is ended. iOS replaces a pass it already has, so asking again is how a changed name reaches the phone.

| Status | `code` | Meaning |
| --- | --- | --- |
| 200 | | the `.pkpass` file |
| 401 | | no token |
| 404 | | the person is not active (deletion pending or erased) |
| 409 | `skypass_conflict` | the pass was ended while it was being made; ask again |
| 429 | `skypass_wallet_link_rate_limited` | more than 10 calls (this one and the next) in a minute; `retryAfterSeconds`. Google Wallet's calls are counted apart |
| 503 | `skypass_apple_wallet_off` | Apple Wallet is off, or its certificate expired |

### `DELETE /v1/skypass/wallet/apple`

Ends the person's pass, for a lost or replaced phone: its code stops opening the door at once (`410 skypass_apple_pass_revoked`). The next `POST` makes a new pass with a new code. `204`, also when there was none. The ended pass stays on the phone until the person removes it there. `401`, `404`, `429` and `503` as above, except that an expired certificate does not stop it. While Apple Wallet is off it answers `503`, and the door reads no Apple Wallet code either.

## The code

```
header  {"alg":"ES256","kid":"aw-e1","typ":"JWT"}
payload {"sub":"<pass id>"}
```

- **Pass id:** 16 random bytes, Base32 without padding (26 characters); also the pass's `serialNumber`. It is not the person's id, and the code says nothing about the person.
- **Key:** P-256, derived from the SkyPass signing key (`SKYPASS_EC_PRIVATE_KEY`) with HKDF-SHA256, info `skylab skypass apple-wallet es256 v1`. No setting to add, and neither the SkyPass key nor the Ticket QR's signs a Wallet code.
- **Signature:** deterministic (RFC 6979), so the same pass always shows the same code.
- **Not in the JWKS:** `GET /v1/skypass/jwks` does not list `aw-e1`. A door that checked the signature alone would let an ended pass in.

## For the door scanner

**Online only.** The scanner sends the code to core and does not queue it while core is unreachable, as with a Google Wallet code. With `scannedAt` ([offline-door.md](offline-door.md)) core still reads the pass and its holder as they are now.

`POST /v1/sessions/{sessionId}/check-in/scan` (and its old name `/check-in/skypass`), `POST /v1/events/{eventId}/entries/scan` and `POST /v1/skypass/verify` take it as `{"token": "eyJ…"}`. Core picks the path by the header's `kid`: `aw-…` is an Apple Wallet code, `tk-…` a Ticket QR, any other token an in-app SkyPass QR. Each path takes only its own key, so none stands in for another.

The door comes first, for every credential: a caller who may not scan there gets `403` before the code is read.

| Status | `code` | Meaning |
| --- | --- | --- |
| 400 | `skypass_invalid` | not a code core signed, or Apple Wallet is off |
| 404 | | the holder is not active (deletion pending), as with the in-app SkyPass QR |
| 410 | `skypass_apple_pass_revoked` | core signed the code, but its pass is revoked: its person ended it or was erased (core keeps no row, so it does not tell which). `detail`: "Bu kart iptal edilmiş; kişiden SkyApp'teki QR'ı açmasını iste." |

**On `410 skypass_apple_pass_revoked` tell the staff:** the pass is revoked; ask the person to open the QR in SkyApp. It is said only once the signature is good, so a made-up code cannot ask which passes were revoked. The same on all four routes, and with `scannedAt`.

A code is not spent by a scan. A second scan is the Ticket's own `409` (`already_checked_in`, `already_entered`).

## The pass

- **File:** `pass.json`, the icon and logo in three sizes, `manifest.json` (each file's SHA-1, Apple's format) and `signature`: a detached PKCS #7 signature of the manifest, SHA-256 with RSA, with the signing time, the pass certificate and Apple's intermediate.
- **Style:** `generic`. Logo text `SKY LAB`; primary field the name, labelled `SkyPass`; secondary field the skyNumber (left out when the person has none); the QR code. No photo, no e-mail, no back fields.
- **Colours:** the brand's lilac `#E0C8E5`, text `#231A2B`. The images are the SKY LAB mark ([`skylab-mark.svg`](../internal/ticket/theme/skylab-mark.svg)) in the same ink, in [`internal/skypass/applepass`](../internal/skypass/applepass).
- **`sharingProhibited`:** the pass has no share button.
- **No update service:** no `webServiceURL`, no push. There is nothing to refresh in a code that does not change.

`skypass_apple_wallet_passes` keeps one row per person with a pass: `pass_id`, `user_id`, `created_at`. No name, no secret. Ending a pass deletes its row; a code that names no row opens nothing.

## Ending a pass

- **Lost phone, new phone:** the person ends the pass (`DELETE`) and adds it again.
- **Deletion pending:** the code is refused from the moment the person asked, and no pass is made for them.
- **Erasure:** the `erase_skypass_wallet` step ([account-lifecycle.md](account-lifecycle.md#durable-erasure-flow)) deletes the row, before Google's part and also while Apple Wallet is off. Apple holds no copy core would have to withdraw.
- **SkyPass key rotated:** every pass's code stops (`400 skypass_invalid`), because its key follows the SkyPass key. The person presses the button again: the same pass comes back with a code of the new key and replaces the old one. There is no window in which both keys count (the Ticket QR has one, [ticket-qr.md](ticket-qr.md#key-rotation)).
- **Rolling core back:** an older core reads no Apple Wallet code. Its erasure leaves the row, which holds no name and whose code is refused after coming back.

## Settings

| Variable | Value |
| --- | --- |
| `SKYPASS_APPLE_WALLET_ENABLED` | `true` or `false` (unset: `false`). `false` reads none of the others |
| `SKYPASS_APPLE_WALLET_PASS_TYPE_ID` | the Pass Type ID, `pass.…` |
| `SKYPASS_APPLE_WALLET_TEAM_ID` | the Apple developer team's 10 characters |
| `SKYPASS_APPLE_WALLET_CERTIFICATE` | the Pass Type ID certificate: Apple's `.cer` file (DER) in base64, one line (`base64 < pass.cer \| tr -d '\n'`) |
| `SKYPASS_APPLE_WALLET_PRIVATE_KEY` | its private key: RSA, at least 2048 bits, unencrypted PKCS #8 DER in base64, one line. An OpenBao reference in Dokploy ([ADR 0049](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0049-secrets-live-in-openbao-and-services-hold-references.md)) |
| `SKYPASS_APPLE_WALLET_WWDR_CERTIFICATE` | the Apple Worldwide Developer Relations intermediate that issued the certificate (its issuer's `OU` says which, for example `G4`): the `.cer` file from [Apple PKI](https://www.apple.com/certificateauthority/), same encoding |

With `true`, all are required. A missing or malformed one, a key that is not the certificate's, a certificate of another Pass Type ID or team, or one the intermediate did not issue stops core at startup; the error names the variable, never the value. Startup logs `skypass apple wallet: on (pass.…, certificates valid until …)` or `… off`.

### The certificate

It lasts a year. **An expired certificate does not stop core.** It stops new passes: `available` turns false and `POST` answers `503`. Passes already added [keep working on the phone](https://developer.apple.com/support/certificates/), and the door keeps taking them, since the code is signed with core's key and not with the certificate. Renew it for the same Pass Type ID and replace the certificate (and the key, if the request was made with a new one); nobody has to add their pass again. Do not revoke the old certificate: Apple says the passes on phones keep working when it expires, and stop working properly when it is revoked.

`skylab_skypass_apple_wallet_certificate_remaining_seconds` says how long is left.

## Metrics

On `/v1/metrics` (internal only), without any person, pass or code:

- `skylab_skypass_apple_wallet_enabled` (gauge)
- `skylab_skypass_apple_wallet_certificate_remaining_seconds{certificate}`: `pass`, `wwdr`; negative once expired; only while on
- `skylab_skypass_apple_wallet_codes_total{outcome}`: `accepted`, `invalid`, `revoked` (the `410`), `inactive_account`, `off`
- `skylab_skypass_apple_wallet_passes_total{outcome}`: `issued`, `failed`, `off`
- `skylab_skypass_apple_wallet_ended_total{reason}`: `member`, `erasure`

## Against the standards

What matches:

- Apple's [pass format](https://developer.apple.com/documentation/walletpasses/building-a-pass): the manifest, the detached signature with its signing time and the WWDR intermediate, a stable `serialNumber`, `barcodes` with `iso-8859-1`.
- JWS ES256 (RFC 7515, RFC 7518) with a `kid` per purpose, and a key per purpose by HKDF (RFC 5869).
- CMS (RFC 5652, RFC 3370): SHA-256 with `rsaEncryption`, as `openssl` writes it.

Deviations:

- **A code that does not change.** Google Wallet's rotates every minute and the in-app one is new each minute. Apple offers no such barcode; its answer is a pass read over NFC, which needs a separate Apple certificate and certified terminals. Boarding passes and event tickets in Wallet carry a static code too. A copied code (a screenshot) counts as its person's until they end the pass, within one Check-in a Session and one entry a day; `sharingProhibited` only removes the share button.
- **No `exp`.** The pass has no way to get a new one, so whether it counts is asked at each scan instead.
- **Online only, no Queued check-in**, as with a Google Wallet code ([ADR 0022](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0022-door-qr-on-device-verify-online-settle.md)).
- **No update service.** Apple's optional one would bring a changed name to the pass by itself; here it comes when the person asks for the pass again.
