package skypass

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/applewallet"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/es256"
	"github.com/skylab-kulubu/core-backend/internal/googlewallet"
	"github.com/skylab-kulubu/core-backend/internal/testapplewallet"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// appleFixture is the Google fixture's service with Apple Wallet next to it.
type appleFixture struct {
	*walletFixture
	passKey *ecdsa.PrivateKey
	cards   *MemoryAppleWalletStore
	apple   *AppleWallet
}

func newAppleFixture(t *testing.T, config AppleWalletConfig) *appleFixture {
	t.Helper()
	f := &appleFixture{walletFixture: newWalletFixture(t, testWalletConfig(), newFakeWalletAPI()), passKey: testECKey(t), cards: NewMemoryAppleWalletStore()}
	f.clock.now = time.Now()
	f.apple = NewAppleWallet(config, f.passKey, f.cards, f.users, AppleWalletOptions{Now: f.clock.Now})
	f.svc = NewServiceWithWallets(f.users, authz.NewAuthorizer(authz.DefaultPolicy()), NewSigner(f.passKey, time.Minute), f.wallet, f.apple)
	return f
}

func testAppleConfig(t *testing.T, opts testapplewallet.Options) AppleWalletConfig {
	c := testapplewallet.New(t, opts)
	return AppleWalletConfig{
		Enabled: true, PassTypeID: testapplewallet.PassTypeID, TeamID: testapplewallet.TeamID,
		Credentials: applewallet.Credentials{Certificate: c.Certificate, PrivateKey: c.PrivateKey, Intermediate: c.Intermediate},
	}
}

// appleFace issues the person's pass and reads its pass.json.
func (f *appleFixture) appleFace(p authz.Principal) (applewallet.Pass, string) {
	f.t.Helper()
	file, err := f.svc.AppleWalletPass(context.Background(), p)
	if err != nil {
		f.t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		f.t.Fatal(err)
	}
	r, err := archive.Open("pass.json")
	if err != nil {
		f.t.Fatal(err)
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		f.t.Fatal(err)
	}
	var face applewallet.Pass
	if err := json.Unmarshal(raw, &face); err != nil {
		f.t.Fatal(err)
	}
	return face, string(raw)
}

func tokenPart(t *testing.T, token string, i int) string {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[i])
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAppleWalletPassShowsNameAndNumberAndASignedCode(t *testing.T) {
	t.Parallel()
	f := newAppleFixture(t, testAppleConfig(t, testapplewallet.Options{}))
	ctx := context.Background()
	ada := f.member("Ada", "Lovelace", "SKY-0000042")

	if status, err := f.svc.WalletStatus(ctx, ada); err != nil || status.Apple != (AppleWalletStatus{Available: true}) {
		t.Fatalf("status before %+v %v", status, err)
	}
	face, raw := f.appleFace(ada)
	if status, err := f.svc.WalletStatus(ctx, ada); err != nil || status.Apple != (AppleWalletStatus{Available: true, Issued: true}) || status.Google.Issued {
		t.Fatalf("status after %+v %v", status, err)
	}
	if face.PassTypeIdentifier != testapplewallet.PassTypeID || face.TeamIdentifier != testapplewallet.TeamID || !validWalletPassID(face.SerialNumber) || !face.SharingProhibited {
		t.Fatalf("face %+v", face)
	}
	if face.Generic.PrimaryFields[0].Value != "Ada Lovelace" || face.Generic.SecondaryFields[0].Value != "SKY-0000042" {
		t.Fatalf("fields %+v", face.Generic)
	}
	if len(face.Barcodes) != 1 || face.Barcodes[0].Format != applewallet.BarcodeQR {
		t.Fatalf("barcodes %+v", face.Barcodes)
	}
	for _, never := range []string{"webServiceURL", "authenticationToken", "@example.com", ada.ID} {
		if strings.Contains(raw, never) {
			t.Fatalf("pass.json has %q: %s", never, raw)
		}
	}

	// The code: what the released scanner looks for (alg, a sub), core's own
	// kid, and nothing else. No expiry, nothing of the person.
	code := face.Barcodes[0].Message
	if got := tokenPart(t, code, 0); got != `{"alg":"ES256","kid":"aw-e1","typ":"JWT"}` {
		t.Fatalf("header %s", got)
	}
	if got := tokenPart(t, code, 1); got != `{"sub":"`+face.SerialNumber+`"}` {
		t.Fatalf("payload %s", got)
	}

	// Asked again after a new name: the same pass and code, the new name.
	row, err := f.users.Get(ctx, uuid.MustParse(ada.ID))
	if err != nil {
		t.Fatal(err)
	}
	row.FirstName = "Augusta"
	if _, err := f.users.UpdateProfile(ctx, row); err != nil {
		t.Fatal(err)
	}
	again, _ := f.appleFace(ada)
	if again.SerialNumber != face.SerialNumber || again.Barcodes[0].Message != code || again.Generic.PrimaryFields[0].Value != "Augusta Lovelace" {
		t.Fatalf("again %+v", again)
	}
}

// A code already on a phone keeps opening the door: the derived key, the kid
// and the signed bytes of one fixed SkyPass key never change.
func TestAppleWalletKeyAndCodeStayTheSame(t *testing.T) {
	t.Parallel()
	d := big.NewInt(424242)
	x, y := elliptic.P256().ScalarBaseMult(d.FillBytes(make([]byte, 32)))
	pass := &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, D: d}
	apple := NewAppleWallet(AppleWalletConfig{}, pass, nil, nil, AppleWalletOptions{})
	if got := apple.key.D.Text(16); got != "9b017c1b7a3c57ad0e511fea0f7916901bfd263b663185039c827c908fc53297" {
		t.Fatalf("derived key %s", got)
	}
	code, err := mintAppleCode(apple.key, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	if err != nil {
		t.Fatal(err)
	}
	const want = "eyJhbGciOiJFUzI1NiIsImtpZCI6ImF3LWUxIiwidHlwIjoiSldUIn0." +
		"eyJzdWIiOiJBQkNERUZHSElKS0xNTk9QUVJTVFVWV1hZWiJ9." +
		"-PfBshRZumfqofxZyZprWdHncN0x3hKcUOPfhHILsOuWGdBBlMFkJe1ObX7WrdN-weafZ0CSrXhIK7LLv3PuPQ"
	if code != want {
		t.Fatalf("code %s", code)
	}
}

func TestAppleWalletPassWithoutASkyNumberLeavesTheFieldOut(t *testing.T) {
	t.Parallel()
	f := newAppleFixture(t, testAppleConfig(t, testapplewallet.Options{}))
	face := f.apple.passFace(ApplePass{}, "code", user.User{})
	if len(face.Generic.SecondaryFields) != 0 || face.Generic.PrimaryFields[0].Value != "SKY LAB" {
		t.Fatalf("fields %+v", face.Generic)
	}
}

func TestAppleWalletCodeOpensTheDoorUntilThePassEnds(t *testing.T) {
	t.Parallel()
	f := newAppleFixture(t, testAppleConfig(t, testapplewallet.Options{}))
	ctx := context.Background()
	ada := f.member("Ada", "Lovelace", "SKY-0000042")
	face, _ := f.appleFace(ada)
	code := face.Barcodes[0].Message

	// It does not wear out: a year later, twice.
	f.clock.advance(365 * 24 * time.Hour)
	for range 2 {
		if got, err := f.svc.HolderFrom(ctx, walletStaff, " "+code+"\n", ""); err != nil || got.ID.String() != ada.ID {
			t.Fatalf("holder %+v %v", got, err)
		}
	}
	if got, err := f.svc.Verify(ctx, walletStaff, code); err != nil || got.ID.String() != ada.ID {
		t.Fatalf("verify %+v %v", got, err)
	}
	if _, err := f.svc.Verify(ctx, ada, code); !errors.Is(err, ErrForbidden) {
		t.Fatalf("verify by a member %v", err)
	}

	// Revoked: refused at once, also for a scan an offline door took before.
	f.clock.now = time.Now()
	if err := f.svc.RevokeAppleWallet(ctx, ada); err != nil {
		t.Fatal(err)
	}
	for name, at := range map[string]context.Context{"now": ctx, "scanned earlier": WithScannedAt(ctx, time.Now().Add(-time.Hour))} {
		if _, err := f.svc.HolderFrom(at, walletStaff, code, ""); !errors.Is(err, ErrApplePassRevoked) {
			t.Fatalf("revoked pass, %s: %v", name, err)
		}
	}
	if _, err := f.svc.Verify(ctx, walletStaff, code); !errors.Is(err, ErrApplePassRevoked) {
		t.Fatalf("verify a revoked pass: %v", err)
	}
	if err := f.svc.RevokeAppleWallet(ctx, ada); err != nil {
		t.Fatalf("revoke without a pass %v", err)
	}
	next, _ := f.appleFace(ada)
	if next.SerialNumber == face.SerialNumber || next.Barcodes[0].Message == code {
		t.Fatal("the next pass is the revoked one")
	}

	// A person waiting to be erased, or erased.
	if _, err := f.users.RequestDeletion(ctx, uuid.MustParse(ada.ID), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.HolderFrom(ctx, walletStaff, next.Barcodes[0].Message, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("inactive account %v", err)
	}
	if _, err := f.svc.AppleWalletPass(ctx, ada); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pass of an inactive account %v", err)
	}
	if _, err := f.apple.EraseSubject(ctx, uuid.MustParse(ada.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.HolderFrom(ctx, walletStaff, next.Barcodes[0].Message, ""); !errors.Is(err, ErrApplePassRevoked) {
		t.Fatalf("erased account %v", err)
	}
	text := f.apple.Prometheus()
	for _, line := range []string{
		`skylab_skypass_apple_wallet_codes_total{outcome="accepted"} 3`, `skylab_skypass_apple_wallet_codes_total{outcome="revoked"} 4`,
		`skylab_skypass_apple_wallet_codes_total{outcome="inactive_account"} 1`, `skylab_skypass_apple_wallet_ended_total{reason="member"} 1`,
		`skylab_skypass_apple_wallet_passes_total{outcome="issued"} 2`, "skylab_skypass_apple_wallet_enabled 1",
	} {
		if !strings.Contains(text, line+"\n") {
			t.Errorf("no %s in\n%s", line, text)
		}
	}
}

// Only core's Apple Wallet key under its own kid makes a code: the SkyPass
// key, the Ticket QR's, another club's, another algorithm, another kid and an
// in-app token renamed do not. None of them hears whether a pass was revoked:
// that needs core's signature.
func TestAppleWalletCodeForgeries(t *testing.T) {
	t.Parallel()
	f := newAppleFixture(t, testAppleConfig(t, testapplewallet.Options{}))
	ada := f.member("Ada", "Lovelace", "SKY-0000042")
	face, _ := f.appleFace(ada)
	code, own := face.Barcodes[0].Message, es256.DeriveKey(f.passKey, appleKeyInfo)
	parts := strings.Split(code, ".")
	sign := func(key *ecdsa.PrivateKey, header, payload string) string {
		token, err := es256.SignJWT(key, []byte(header), []byte(payload))
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	header, payload := tokenPart(t, code, 0), tokenPart(t, code, 1)
	if sign(own, header, payload) != code {
		t.Fatal("the forgeries below do not differ from a real code in one thing alone")
	}
	for name, token := range map[string]string{
		"the SkyPass key":    sign(f.passKey, header, payload),
		"the Ticket QR key":  sign(es256.DeriveKey(f.passKey, "skylab ticket-qr es256 v1"), header, payload),
		"another key":        sign(testECKey(t), header, payload),
		"another aw- kid":    sign(own, `{"alg":"ES256","kid":"aw-e2","typ":"JWT"}`, payload),
		"the in-app kid":     sign(own, `{"alg":"ES256","kid":"sp-e1","typ":"JWT"}`, payload),
		"no kid":             sign(own, `{"alg":"ES256","typ":"JWT"}`, payload),
		"no algorithm":       base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","kid":"aw-e1"}`)) + "." + parts[1] + ".",
		"a person's id":      sign(own, header, `{"sub":"`+ada.ID+`"}`),
		"no subject":         sign(own, header, `{}`),
		"another pass's sub": parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}`)) + "." + parts[2],
		"cut":                parts[0] + "." + parts[1],
		"long":               code + strings.Repeat("A", maxAppleCodeLen),
	} {
		if _, err := f.svc.HolderFrom(context.Background(), walletStaff, token, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := f.svc.Verify(context.Background(), walletStaff, token); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s, verify: %v", name, err)
		}
	}
	// The key is not published: a door cannot check the code on its own.
	if keys := f.svc.JWKS().Keys; len(keys) != 1 || keys[0].Kid != Kid {
		t.Fatalf("JWKS %+v", keys)
	}
}

func TestAppleWalletOffIssuesNothingReadsNoCodeAndStillErases(t *testing.T) {
	t.Parallel()
	on := newAppleFixture(t, testAppleConfig(t, testapplewallet.Options{}))
	f := newAppleFixture(t, AppleWalletConfig{})
	ctx := context.Background()
	ada := f.member("Ada", "Lovelace", "SKY-0000042")
	adaID := uuid.MustParse(ada.ID)
	// A pass from when it was on, with this core's key.
	pass, err := f.cards.CreatePass(ctx, adaID, "ABCDEFGHIJKLMNOPQRSTUVWXYZ", f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	code, err := mintAppleCode(f.apple.key, pass.PassID)
	if err != nil {
		t.Fatal(err)
	}
	nobody := NewService(f.users, authz.NewAuthorizer(authz.DefaultPolicy()), NewSigner(f.passKey, time.Minute))
	for name, svc := range map[string]Service{"off": f.svc, "not built": nobody} {
		if status, err := svc.WalletStatus(ctx, ada); err != nil || status.Apple != (AppleWalletStatus{}) {
			t.Errorf("%s: status %+v %v", name, status, err)
		}
		if _, err := svc.AppleWalletPass(ctx, ada); !errors.Is(err, ErrAppleWalletOff) {
			t.Errorf("%s: pass %v", name, err)
		}
		if err := svc.RevokeAppleWallet(ctx, ada); !errors.Is(err, ErrAppleWalletOff) {
			t.Errorf("%s: revoke %v", name, err)
		}
		if _, err := svc.HolderFrom(ctx, walletStaff, code, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: code %v", name, err)
		}
	}
	if text := f.apple.Prometheus(); !strings.Contains(text, "skylab_skypass_apple_wallet_enabled 0\n") || strings.Contains(text, "remaining_seconds") {
		t.Fatalf("metrics\n%s", text)
	}
	if n, err := f.apple.EraseSubject(ctx, adaID); n != 1 || err != nil {
		t.Fatalf("erase while off %d %v", n, err)
	}
	if n, err := on.apple.EraseSubject(ctx, adaID); n != 0 || err != nil {
		t.Fatalf("erase without a pass %d %v", n, err)
	}
	var missing *AppleWallet
	if _, err := missing.EraseSubject(ctx, adaID); err == nil {
		t.Fatal("a missing store passed as erased")
	}
}

// An expired certificate stops new passes; the ones on phones keep opening
// the door and can be ended.
func TestAppleWalletWithAnExpiredCertificate(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	f := newAppleFixture(t, testAppleConfig(t, testapplewallet.Options{NotAfter: until}))
	ctx := context.Background()
	ada := f.member("Ada", "Lovelace", "SKY-0000042")
	face, _ := f.appleFace(ada)
	f.clock.now = until.Add(time.Minute)

	if status, err := f.svc.WalletStatus(ctx, ada); err != nil || status.Apple != (AppleWalletStatus{Available: false, Issued: true}) {
		t.Fatalf("status %+v %v", status, err)
	}
	if _, err := f.svc.AppleWalletPass(ctx, ada); !errors.Is(err, ErrAppleWalletOff) {
		t.Fatalf("pass %v", err)
	}
	if _, err := f.svc.HolderFrom(ctx, walletStaff, face.Barcodes[0].Message, ""); err != nil {
		t.Fatalf("code %v", err)
	}
	if text := f.apple.Prometheus(); !strings.Contains(text, `skylab_skypass_apple_wallet_certificate_remaining_seconds{certificate="pass"} -60`+"\n") {
		t.Fatalf("metrics\n%s", text)
	}
	if err := f.svc.RevokeAppleWallet(ctx, ada); err != nil {
		t.Fatalf("revoke %v", err)
	}
}

// Erasure ends both Wallets' passes. Apple's does not wait for Google, and
// the worker reads from Google's error when to come back.
func TestWalletEraserEndsBothWallets(t *testing.T) {
	t.Parallel()
	f := newAppleFixture(t, testAppleConfig(t, testapplewallet.Options{}))
	ctx := context.Background()
	ada := f.member("Ada", "Lovelace", "SKY-0000042")
	adaID := uuid.MustParse(ada.ID)
	if _, err := f.svc.GoogleWalletLink(ctx, ada); err != nil {
		t.Fatal(err)
	}
	f.appleFace(ada)
	eraser := WalletEraser{Apple: f.apple, Google: f.wallet}

	f.api.setUpdateErr(&googlewallet.APIError{Op: "update object", Status: http.StatusServiceUnavailable})
	n, err := eraser.EraseSubject(ctx, adaID)
	var later interface{ RetryAt() time.Time }
	if n != 1 || !errors.As(err, &later) {
		t.Fatalf("erase while Google is down %d %v", n, err)
	}
	if _, ok, _ := f.cards.PassOf(ctx, adaID); ok {
		t.Fatal("the Apple Wallet pass waits for Google")
	}
	f.api.setUpdateErr(nil)
	if n, err := eraser.EraseSubject(ctx, adaID); n != 1 || err != nil {
		t.Fatalf("erase %d %v", n, err)
	}
}

func TestAppleWalletConfigFromEnv(t *testing.T) {
	t.Parallel()
	certs := testapplewallet.New(t, testapplewallet.Options{})
	valid := func() map[string]string {
		return map[string]string{
			AppleWalletEnabledEnv: "true", AppleWalletPassTypeIDEnv: testapplewallet.PassTypeID, AppleWalletTeamIDEnv: testapplewallet.TeamID,
			AppleWalletCertificateEnv: certs.CertificateValue(), AppleWalletPrivateKeyEnv: certs.PrivateKeyValue(t), AppleWalletWWDREnv: certs.IntermediateValue(),
		}
	}
	read := func(env map[string]string) (AppleWalletConfig, error) {
		return AppleWalletConfigFromEnv(func(name string) string { return env[name] })
	}
	config, err := read(valid())
	if err != nil || !config.Enabled || !config.Credentials.ValidAt(time.Now()) {
		t.Fatalf("valid: %v", err)
	}
	for _, value := range []string{"", "false"} {
		if config, err := read(map[string]string{AppleWalletEnabledEnv: value, AppleWalletCertificateEnv: "junk"}); err != nil || config.Enabled {
			t.Fatalf("off %q: %+v %v", value, config, err)
		}
	}
	// Expired: core starts.
	expired := testapplewallet.New(t, testapplewallet.Options{NotAfter: time.Now().Add(-time.Hour)})
	env := valid()
	env[AppleWalletCertificateEnv], env[AppleWalletWWDREnv] = expired.CertificateValue(), expired.IntermediateValue()
	if config, err := read(env); err != nil || config.Credentials.ValidAt(time.Now()) {
		t.Fatalf("expired: %v", err)
	}

	otherTeam := testapplewallet.New(t, testapplewallet.Options{TeamID: "ZZZZZ99999"})
	otherPass := testapplewallet.New(t, testapplewallet.Options{PassTypeID: "pass.com.example.other"})
	pem := base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"))
	for name, tc := range map[string]struct {
		change map[string]string
		names  []string
	}{
		"the switch":            {map[string]string{AppleWalletEnabledEnv: "yes"}, []string{AppleWalletEnabledEnv}},
		"nothing else set":      {map[string]string{AppleWalletPassTypeIDEnv: "", AppleWalletTeamIDEnv: " ", AppleWalletCertificateEnv: "", AppleWalletPrivateKeyEnv: "", AppleWalletWWDREnv: ""}, []string{AppleWalletPassTypeIDEnv, AppleWalletTeamIDEnv, AppleWalletCertificateEnv, AppleWalletPrivateKeyEnv, AppleWalletWWDREnv}},
		"the pass type id":      {map[string]string{AppleWalletPassTypeIDEnv: "com.example.skypass"}, []string{AppleWalletPassTypeIDEnv}},
		"the team id":           {map[string]string{AppleWalletTeamIDEnv: "abc"}, []string{AppleWalletTeamIDEnv}},
		"a PEM certificate":     {map[string]string{AppleWalletCertificateEnv: pem}, []string{AppleWalletCertificateEnv}},
		"a garbled key":         {map[string]string{AppleWalletPrivateKeyEnv: "%%%"}, []string{AppleWalletPrivateKeyEnv}},
		"a certificate as key":  {map[string]string{AppleWalletPrivateKeyEnv: certs.CertificateValue()}, []string{AppleWalletPrivateKeyEnv}},
		"a garbled WWDR":        {map[string]string{AppleWalletWWDREnv: "AAAA"}, []string{AppleWalletWWDREnv}},
		"another team's":        {map[string]string{AppleWalletCertificateEnv: otherTeam.CertificateValue()}, []string{AppleWalletCertificateEnv, AppleWalletTeamIDEnv}},
		"another pass type's":   {map[string]string{AppleWalletCertificateEnv: otherPass.CertificateValue()}, []string{AppleWalletCertificateEnv, AppleWalletPassTypeIDEnv}},
		"not the key's":         {map[string]string{AppleWalletCertificateEnv: certs.IntermediateValue()}, []string{AppleWalletPrivateKeyEnv, AppleWalletCertificateEnv}},
		"not the issuer (leaf)": {map[string]string{AppleWalletWWDREnv: certs.CertificateValue()}, []string{AppleWalletWWDREnv, AppleWalletCertificateEnv}},
	} {
		env := valid()
		for key, value := range tc.change {
			env[key] = value
		}
		_, err := read(env)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		for _, variable := range tc.names {
			if !strings.Contains(err.Error(), variable) {
				t.Errorf("%s: %v does not name %s", name, err, variable)
			}
		}
		for key, value := range env {
			if len(value) > 8 && !slices.Contains([]string{AppleWalletEnabledEnv}, key) && strings.Contains(err.Error(), value) {
				t.Errorf("%s: the error quotes %s", name, key)
			}
		}
	}
}
