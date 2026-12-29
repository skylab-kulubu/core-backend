// Package applewallet builds a signed Apple Wallet pass (.pkpass): a ZIP of
// pass.json, its images, manifest.json with each file's SHA-1, and signature,
// a detached PKCS #7 signature of the manifest
// (https://developer.apple.com/documentation/walletpasses/building-a-pass).
//
// It knows the file format only. Who gets a pass, what it says and what its
// barcode opens are internal/skypass's (docs/skypass-apple-wallet.md).
package applewallet

import (
	"archive/zip"
	"bytes"
	"crypto/sha1" // #nosec G505 -- manifest.json holds SHA-1 digests by Apple's format; the signature over the manifest is SHA-256.
	"encoding/asn1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/smallstep/pkcs7"
)

const (
	// MIMEType is a pass's media type.
	MIMEType = "application/vnd.apple.pkpass"

	passFile      = "pass.json"
	manifestFile  = "manifest.json"
	signatureFile = "signature"

	// BarcodeQR is the QR code barcode format.
	BarcodeQR = "PKBarcodeFormatQR"
	// EncodingLatin1 is the barcode message encoding Apple recommends.
	EncodingLatin1 = "iso-8859-1"
)

// Pass is pass.json, the keys core uses
// (https://developer.apple.com/documentation/walletpasses/pass).
type Pass struct {
	FormatVersion      int    `json:"formatVersion"`
	PassTypeIdentifier string `json:"passTypeIdentifier"`
	SerialNumber       string `json:"serialNumber"`
	TeamIdentifier     string `json:"teamIdentifier"`
	OrganizationName   string `json:"organizationName"`
	// Description is what VoiceOver reads for the pass.
	Description string `json:"description"`
	LogoText    string `json:"logoText,omitempty"`
	// SharingProhibited removes the pass's share button.
	SharingProhibited bool      `json:"sharingProhibited,omitempty"`
	ForegroundColor   string    `json:"foregroundColor,omitempty"`
	BackgroundColor   string    `json:"backgroundColor,omitempty"`
	LabelColor        string    `json:"labelColor,omitempty"`
	Barcodes          []Barcode `json:"barcodes,omitempty"`
	Generic           *Fields   `json:"generic,omitempty"`
}

type Barcode struct {
	Format          string `json:"format"`
	Message         string `json:"message"`
	MessageEncoding string `json:"messageEncoding"`
}

// Fields are the fields on a pass's front.
type Fields struct {
	PrimaryFields   []Field `json:"primaryFields,omitempty"`
	SecondaryFields []Field `json:"secondaryFields,omitempty"`
}

type Field struct {
	Key   string `json:"key"`
	Label string `json:"label,omitempty"`
	Value string `json:"value"`
}

// Build signs pass with its images (by file name; icon.png is required) and
// returns the .pkpass file.
func (c Credentials) Build(pass Pass, images map[string][]byte, now time.Time) ([]byte, error) {
	if len(images["icon.png"]) == 0 {
		return nil, errors.New("applewallet: no icon.png")
	}
	pass.FormatVersion = 1
	body, err := json.Marshal(pass)
	if err != nil {
		return nil, err
	}
	files := maps.Clone(images)
	files[passFile] = body
	manifest := make(map[string]string, len(files))
	for name, content := range files {
		sum := sha1.Sum(content) // #nosec G401 -- Apple's manifest format, see the import.
		manifest[name] = hex.EncodeToString(sum[:])
	}
	if files[manifestFile], err = json.Marshal(manifest); err != nil {
		return nil, err
	}
	if files[signatureFile], err = c.sign(files[manifestFile]); err != nil {
		return nil, fmt.Errorf("applewallet: sign: %w", err)
	}
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		w, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: now.UTC()})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(files[name]); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// sign is the detached PKCS #7 (CMS) signature of the manifest: SHA-256 with
// RSA, the signing time in the signed attributes, and both certificates.
func (c Credentials) sign(manifest []byte) ([]byte, error) {
	signed, err := pkcs7.NewSignedData(manifest)
	if err != nil {
		return nil, err
	}
	signed.SetDigestAlgorithm(pkcs7.OIDDigestAlgorithmSHA256)
	if err := signed.AddSigner(c.Certificate, c.PrivateKey, pkcs7.SignerInfoConfig{}); err != nil {
		return nil, err
	}
	signed.AddCertificate(c.Intermediate)
	// rsaEncryption with NULL parameters is the identifier every CMS reader
	// must know (RFC 3370 section 3.2) and what openssl writes; the library
	// writes sha256WithRSAEncryption.
	for i := range signed.GetSignedData().SignerInfos {
		algorithm := &signed.GetSignedData().SignerInfos[i].DigestEncryptionAlgorithm
		algorithm.Algorithm = pkcs7.OIDEncryptionAlgorithmRSA
		algorithm.Parameters = asn1.NullRawValue
	}
	signed.Detach()
	return signed.Finish()
}
