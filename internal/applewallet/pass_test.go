package applewallet_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha1" // #nosec G505 -- Apple's manifest format.
	"encoding/asn1"
	"encoding/hex"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/applewallet"
	"github.com/skylab-kulubu/core-backend/internal/testapplewallet"
	"github.com/smallstep/pkcs7"
)

func credentials(t *testing.T, opts testapplewallet.Options) applewallet.Credentials {
	c := testapplewallet.New(t, opts)
	return applewallet.Credentials{Certificate: c.Certificate, PrivateKey: c.PrivateKey, Intermediate: c.Intermediate}
}

func unzip(t *testing.T, file []byte) map[string][]byte {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range archive.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		if out[f.Name], err = io.ReadAll(r); err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
	}
	return out
}

// The file iOS reads: every file but the signature is in the manifest by its
// SHA-1, and the signature is a detached one over the manifest, with its
// time, by the certificate the intermediate issued.
func TestBuildSignsEveryFile(t *testing.T) {
	t.Parallel()
	c := credentials(t, testapplewallet.Options{})
	file, err := c.Build(applewallet.Pass{
		PassTypeIdentifier: testapplewallet.PassTypeID, TeamIdentifier: testapplewallet.TeamID, SerialNumber: "S1",
		OrganizationName: "SKY LAB", Description: "SkyPass",
		Generic: &applewallet.Fields{PrimaryFields: []applewallet.Field{{Key: "name", Value: "Ada & Grace"}}},
	}, map[string][]byte{"icon.png": []byte("icon"), "icon@2x.png": []byte("icon2")}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	files := unzip(t, file)
	if len(files) != 5 {
		t.Fatalf("%d files", len(files))
	}
	var manifest map[string]string
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest) != 3 {
		t.Fatalf("manifest %v", manifest)
	}
	for name, digest := range manifest {
		sum := sha1.Sum(files[name]) // #nosec G401 -- as above.
		if digest != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: %s", name, digest)
		}
	}
	var pass struct {
		FormatVersion int
		Generic       struct{ PrimaryFields []applewallet.Field }
	}
	if err := json.Unmarshal(files["pass.json"], &pass); err != nil || pass.FormatVersion != 1 || pass.Generic.PrimaryFields[0].Value != "Ada & Grace" {
		t.Fatalf("pass.json %+v %v", pass, err)
	}

	signature, err := pkcs7.Parse(files["signature"])
	if err != nil {
		t.Fatal(err)
	}
	if len(signature.Content) != 0 {
		t.Fatal("the signature carries the manifest")
	}
	if len(signature.Certificates) != 2 || !signature.Certificates[0].Equal(c.Certificate) || !signature.Certificates[1].Equal(c.Intermediate) {
		t.Fatalf("%d certificates", len(signature.Certificates))
	}
	signature.Content = files["manifest.json"]
	if err := signature.Verify(); err != nil {
		t.Fatalf("signature: %v", err)
	}
	signature.Content = []byte(`{}`)
	if signature.Verify() == nil {
		t.Fatal("another manifest verifies")
	}
	signer := signature.Signers[0]
	if !signer.DigestAlgorithm.Algorithm.Equal(pkcs7.OIDDigestAlgorithmSHA256) ||
		!signer.DigestEncryptionAlgorithm.Algorithm.Equal(pkcs7.OIDEncryptionAlgorithmRSA) ||
		!bytes.Equal(signer.DigestEncryptionAlgorithm.Parameters.FullBytes, asn1.NullBytes) {
		t.Fatalf("algorithms %v %v", signer.DigestAlgorithm, signer.DigestEncryptionAlgorithm)
	}
	var at time.Time
	if err := signature.UnmarshalSignedAttribute(pkcs7.OIDAttributeSigningTime, &at); err != nil || time.Since(at) > time.Minute {
		t.Fatalf("signing time %v %v", at, err)
	}
}

func TestBuildNeedsAnIcon(t *testing.T) {
	t.Parallel()
	if _, err := credentials(t, testapplewallet.Options{}).Build(applewallet.Pass{}, nil, time.Now()); err == nil {
		t.Fatal("a pass without icon.png: iOS refuses it")
	}
}

func TestCredentialsAreValidBetweenTheirDates(t *testing.T) {
	t.Parallel()
	until := time.Date(2027, 12, 28, 12, 0, 0, 0, time.UTC)
	c := credentials(t, testapplewallet.Options{NotAfter: until})
	if !c.ValidUntil().Equal(until) {
		t.Fatalf("valid until %v", c.ValidUntil())
	}
	for at, want := range map[time.Time]bool{
		until.AddDate(-2, 0, 0):    false,
		until.AddDate(0, 0, -1):    true,
		until.Add(2 * time.Second): false,
	} {
		if got := c.ValidAt(at); got != want {
			t.Errorf("%v: %v", at, got)
		}
	}
}
