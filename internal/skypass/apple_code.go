package skypass

import (
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/skylab-kulubu/core-backend/internal/es256"
)

// The code of SkyPass in Apple Wallet (docs/skypass-apple-wallet.md): an
// ES256 JWT, header {"alg":"ES256","kid":"aw-e1","typ":"JWT"}, payload
// {"sub":<pass id>}. A pass cannot change its barcode on the phone, so the
// code has no expiry: core asks at each scan whether the pass still counts.
// It says nothing about the person.
//
// Its key is derived from the SkyPass signing key and is not in the JWKS:
// no door can check the code offline, which would miss a pass that ended.
const (
	// AppleCodeKid is the code's kid. The door sends every kid with the
	// aw- prefix to this path, and this path takes no other.
	AppleCodeKid    = "aw-e1"
	appleKidPrefix  = "aw-"
	appleKeyInfo    = "skylab skypass apple-wallet es256 v1"
	maxAppleCodeLen = 1024
)

// IsAppleWalletCode reports whether a scanned value's header names an Apple
// Wallet key.
func IsAppleWalletCode(raw string) bool {
	raw = strings.TrimSpace(raw)
	if len(raw) > maxAppleCodeLen {
		return false
	}
	first, _, ok := strings.Cut(raw, ".")
	if !ok {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(first)
	if err != nil {
		return false
	}
	var header struct {
		Kid string `json:"kid"`
	}
	return json.Unmarshal(decoded, &header) == nil && strings.HasPrefix(header.Kid, appleKidPrefix)
}

// mintAppleCode is the pass's code: the same one each time.
func mintAppleCode(key *ecdsa.PrivateKey, passID string) (string, error) {
	header, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}{"ES256", AppleCodeKid, "JWT"})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(struct {
		Sub string `json:"sub"`
	}{passID})
	if err != nil {
		return "", err
	}
	return es256.SignJWT(key, header, payload)
}

// readAppleCode checks a code's signature and answers its pass id.
func readAppleCode(key *ecdsa.PublicKey, raw string) (string, error) {
	var claims jwt.RegisteredClaims
	parser := jwt.NewParser(jwt.WithValidMethods([]string{jwt.SigningMethodES256.Alg()}))
	_, err := parser.ParseWithClaims(strings.TrimSpace(raw), &claims, func(t *jwt.Token) (any, error) {
		if t.Header["kid"] != AppleCodeKid {
			return nil, ErrInvalid
		}
		return key, nil
	})
	if err != nil || !validWalletPassID(claims.Subject) {
		return "", ErrInvalid
	}
	return claims.Subject, nil
}
