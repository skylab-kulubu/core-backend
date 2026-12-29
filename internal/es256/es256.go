// Package es256 is what core's static door codes share (the Ticket QR,
// docs/ticket-qr.md; SkyPass in Apple Wallet, docs/skypass-apple-wallet.md):
// a P-256 key derived from the SkyPass signing key for one purpose, and an
// ES256 JWT that comes out the same each time it is signed.
package es256

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"math/big"
)

var b64 = base64.RawURLEncoding

// DeriveKey derives the key for one purpose (info) from root: HKDF-SHA256
// over its private scalar, 40 bytes reduced to a P-256 scalar (FIPS 186-5
// A.2.1, the extra 64 bits make the bias negligible).
func DeriveKey(root *ecdsa.PrivateKey, info string) *ecdsa.PrivateKey {
	material, err := hkdf.Key(sha256.New, root.D.FillBytes(make([]byte, 32)), nil, info, 40)
	if err != nil {
		// Only a length beyond 255 hash blocks fails.
		panic(err)
	}
	curve := elliptic.P256()
	n1 := new(big.Int).Sub(curve.Params().N, big.NewInt(1))
	d := new(big.Int).SetBytes(material)
	d.Mod(d, n1)
	d.Add(d, big.NewInt(1))
	x, y := curve.ScalarBaseMult(d.FillBytes(make([]byte, 32)))
	return &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: curve, X: x, Y: y}, D: d}
}

// SignJWT is the compact JWS of the two JSON documents. The signature is
// deterministic (RFC 6979): the same key and documents always give the same
// token.
func SignJWT(key *ecdsa.PrivateKey, header, payload []byte) (string, error) {
	if key == nil {
		return "", errors.New("es256: no key")
	}
	signing := b64.EncodeToString(header) + "." + b64.EncodeToString(payload)
	digest := sha256.Sum256([]byte(signing))
	// A nil random source makes the signature deterministic (RFC 6979).
	der, err := key.Sign(nil, digest[:], crypto.SHA256)
	if err != nil {
		return "", err
	}
	var sig struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(der, &sig); err != nil {
		return "", err
	}
	raw := make([]byte, 64)
	sig.R.FillBytes(raw[:32])
	sig.S.FillBytes(raw[32:])
	return signing + "." + b64.EncodeToString(raw), nil
}
