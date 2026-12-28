// Package testapplewallet makes the certificates of SkyPass in Apple Wallet
// for tests: an intermediate standing in for Apple's WWDR, and a Pass Type ID
// certificate it issued.
package testapplewallet

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"math/big"
	"sync"
	"testing"
	"time"
)

const (
	PassTypeID = "pass.com.example.skypass"
	TeamID     = "ABCDE12345"
)

// Certificates are one set, valid for a year from an hour ago unless Options
// say otherwise.
type Certificates struct {
	Certificate  *x509.Certificate
	PrivateKey   *rsa.PrivateKey
	Intermediate *x509.Certificate
}

type Options struct {
	PassTypeID string
	TeamID     string
	NotAfter   time.Time
}

// The keys are made once a process: RSA generation is slow under -race.
var keys = sync.OnceValues(func() ([2]*rsa.PrivateKey, error) {
	var out [2]*rsa.PrivateKey
	for i := range out {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return out, err
		}
		out[i] = key
	}
	return out, nil
})

// New issues a set. Every set of a process has the same two keys.
func New(t testing.TB, opts Options) Certificates {
	t.Helper()
	if opts.PassTypeID == "" {
		opts.PassTypeID = PassTypeID
	}
	if opts.TeamID == "" {
		opts.TeamID = TeamID
	}
	if opts.NotAfter.IsZero() {
		opts.NotAfter = time.Now().AddDate(1, 0, 0)
	}
	pair, err := keys()
	if err != nil {
		t.Fatal(err)
	}
	from := opts.NotAfter.AddDate(-1, 0, 0).Add(-time.Hour)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Developer Relations"},
		NotBefore: from, NotAfter: opts.NotAfter.AddDate(5, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	intermediate := issue(t, ca, ca, pair[0], pair[0])
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject: pkix.Name{
			CommonName: "Pass Type ID: " + opts.PassTypeID, OrganizationalUnit: []string{opts.TeamID},
			ExtraNames: []pkix.AttributeTypeAndValue{{Type: asn1.ObjectIdentifier{0, 9, 2342, 19200300, 100, 1, 1}, Value: opts.PassTypeID}},
		},
		NotBefore: from, NotAfter: opts.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature,
	}
	return Certificates{Certificate: issue(t, leaf, intermediate, pair[1], pair[0]), PrivateKey: pair[1], Intermediate: intermediate}
}

func issue(t testing.TB, template, parent *x509.Certificate, subject, signer *rsa.PrivateKey) *x509.Certificate {
	t.Helper()
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &subject.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// CertificateValue, PrivateKeyValue and IntermediateValue are the settings'
// values: the DER files in base64.
func (c Certificates) CertificateValue() string {
	return base64.StdEncoding.EncodeToString(c.Certificate.Raw)
}

func (c Certificates) IntermediateValue() string {
	return base64.StdEncoding.EncodeToString(c.Intermediate.Raw)
}

func (c Certificates) PrivateKeyValue(t testing.TB) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der)
}
