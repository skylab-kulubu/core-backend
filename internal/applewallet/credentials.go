package applewallet

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"time"
)

// Credentials sign passes: the Pass Type ID certificate Apple issued, its
// private key, and the Apple intermediate (WWDR) that issued it.
type Credentials struct {
	Certificate  *x509.Certificate
	PrivateKey   *rsa.PrivateKey
	Intermediate *x509.Certificate
}

// ErrNotDER is a value that is not a DER file in base64.
var ErrNotDER = errors.New("must be the DER file, base64-encoded on one line")

func decodeDER(raw string) ([]byte, error) {
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil || len(der) == 0 {
		return nil, ErrNotDER
	}
	return der, nil
}

// ParseCertificate reads a certificate as Apple hands it out: the .cer file
// (DER), base64-encoded. Errors never quote the input.
func ParseCertificate(raw string) (*x509.Certificate, error) {
	der, err := decodeDER(raw)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, ErrNotDER
	}
	return cert, nil
}

// ParsePrivateKey reads the certificate's private key: PKCS #8 DER,
// base64-encoded, RSA of at least 2048 bits. Errors never quote the input.
func ParsePrivateKey(raw string) (*rsa.PrivateKey, error) {
	der, err := decodeDER(raw)
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, errors.New("must be an unencrypted PKCS #8 private key in DER, base64-encoded on one line")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok || key.N.BitLen() < 2048 {
		return nil, errors.New("must be an RSA key of at least 2048 bits")
	}
	return key, nil
}

// oidUserID is the subject attribute Apple puts the Pass Type ID in.
var oidUserID = asn1.ObjectIdentifier{0, 9, 2342, 19200300, 100, 1, 1}

// IssuedFor reports whether Apple issued cert for this Pass Type ID.
func IssuedFor(cert *x509.Certificate, passTypeID string) bool {
	for _, name := range cert.Subject.Names {
		if value, ok := name.Value.(string); ok && name.Type.Equal(oidUserID) && value == passTypeID {
			return true
		}
	}
	return false
}

// IssuedToTeam reports whether Apple issued cert to this developer team.
func IssuedToTeam(cert *x509.Certificate, teamID string) bool {
	return slices.Contains(cert.Subject.OrganizationalUnit, teamID)
}

// ValidUntil is when the first of the two certificates expires.
func (c Credentials) ValidUntil() time.Time {
	if c.Intermediate.NotAfter.Before(c.Certificate.NotAfter) {
		return c.Intermediate.NotAfter
	}
	return c.Certificate.NotAfter
}

// ValidAt reports whether both certificates are valid at t: iOS refuses to
// add a pass signed outside that time.
func (c Credentials) ValidAt(t time.Time) bool {
	return !t.Before(c.Certificate.NotBefore) && !t.Before(c.Intermediate.NotBefore) && !t.After(c.ValidUntil())
}
