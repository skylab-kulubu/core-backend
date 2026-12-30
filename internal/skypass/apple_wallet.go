package skypass

import (
	"context"
	"crypto/ecdsa"
	"embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/applewallet"
	"github.com/skylab-kulubu/core-backend/internal/es256"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// ErrAppleWalletOff: core issues no Apple Wallet pass
// (SKYPASS_APPLE_WALLET_ENABLED is not true, or its certificate expired).
var ErrAppleWalletOff = errors.New("skypass: apple wallet is off")

// ErrApplePassRevoked: core signed the code, but its pass opens nothing any
// more. Its person ended it, or was erased; the row is gone either way.
var ErrApplePassRevoked = errors.New("skypass: apple wallet pass revoked")

type AppleWalletStatus struct {
	// Available is false while core issues no pass (off, or its
	// certificate expired): hide the button.
	Available bool `json:"available"`
	// Issued is true when the person has a pass that opens the door. It
	// does not say whether a phone added it.
	Issued bool `json:"issued"`
}

type AppleWalletOptions struct {
	Now  func() time.Time
	Logf func(format string, args ...any)
}

// AppleWallet is SkyPass in Apple Wallet (docs/skypass-apple-wallet.md): it
// issues a person's signed pass, reads its code at the door, and ends it.
// Off, it issues nothing and takes no code, and still erases.
type AppleWallet struct {
	config  AppleWalletConfig
	key     *ecdsa.PrivateKey
	store   AppleWalletStore
	users   user.Store
	images  map[string][]byte
	now     func() time.Time
	logf    func(string, ...any)
	metrics *appleWalletMetrics
}

// NewAppleWallet derives the codes' key from skypassKey, the SkyPass signing
// key.
func NewAppleWallet(config AppleWalletConfig, skypassKey *ecdsa.PrivateKey, store AppleWalletStore, users user.Store, opts AppleWalletOptions) *AppleWallet {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	w := &AppleWallet{
		config: config, store: store, users: users, images: applePassImages(),
		now: opts.Now, logf: opts.Logf, metrics: newAppleWalletMetrics(),
	}
	if skypassKey != nil {
		w.key = es256.DeriveKey(skypassKey, appleKeyInfo)
	}
	return w
}

// Enabled reports whether the passes' codes are taken.
func (w *AppleWallet) Enabled() bool {
	return w != nil && w.config.Enabled && w.key != nil && w.store != nil
}

// canIssue also needs a certificate that is valid now. An expired one stops
// new passes alone: iOS keeps the passes already added, and their codes are
// core's own.
func (w *AppleWallet) canIssue() bool {
	return w.Enabled() && w.config.Credentials.ValidAt(w.now())
}

func (w *AppleWallet) status(ctx context.Context, userID uuid.UUID) (AppleWalletStatus, error) {
	if !w.Enabled() {
		return AppleWalletStatus{}, nil
	}
	_, issued, err := w.store.PassOf(ctx, userID)
	return AppleWalletStatus{Available: w.canIssue(), Issued: issued}, err
}

// issue is the person's pass, signed, with their current name and skyNumber.
// The same pass comes back until it ends: iOS replaces a pass of the same
// serial number.
func (w *AppleWallet) issue(ctx context.Context, u user.User) ([]byte, error) {
	if !w.canIssue() {
		if w != nil {
			w.metrics.passes.add("off")
		}
		return nil, ErrAppleWalletOff
	}
	passID, err := newWalletPassID()
	if err != nil {
		return nil, err
	}
	pass, err := w.store.CreatePass(ctx, u.ID, passID, w.now().UTC())
	if err != nil {
		return nil, err
	}
	code, err := mintAppleCode(w.key, pass.PassID)
	if err != nil {
		return nil, err
	}
	file, err := w.config.Credentials.Build(w.passFace(pass, code, u), w.images, w.now())
	if err != nil {
		w.metrics.passes.add("failed")
		w.logf("skypass apple wallet: building a pass: %v", err)
		return nil, err
	}
	w.metrics.passes.add("issued")
	return file, nil
}

// The pass's colours: the brand's lilac and the ink the app's SkyPass card
// uses on it.
const (
	appleGround = "rgb(224, 200, 229)" // #E0C8E5
	appleInk    = "rgb(35, 26, 43)"    // #231A2B
)

// passFace is what the pass shows, as in Google Wallet: name and skyNumber,
// no photo, and the code.
func (w *AppleWallet) passFace(pass ApplePass, code string, u user.User) applewallet.Pass {
	face := applewallet.Pass{
		PassTypeIdentifier: w.config.PassTypeID,
		TeamIdentifier:     w.config.TeamID,
		SerialNumber:       pass.PassID,
		OrganizationName:   "SKY LAB",
		Description:        "SkyPass",
		LogoText:           "SKY LAB",
		SharingProhibited:  true,
		BackgroundColor:    appleGround,
		ForegroundColor:    appleInk,
		LabelColor:         appleInk,
		Barcodes: []applewallet.Barcode{{
			Format: applewallet.BarcodeQR, Message: code, MessageEncoding: applewallet.EncodingLatin1,
		}},
		Generic: &applewallet.Fields{
			PrimaryFields: []applewallet.Field{{Key: "name", Label: "SkyPass", Value: walletName(u)}},
		},
	}
	if skyNumber := strings.TrimSpace(u.SkyNumber); skyNumber != "" {
		face.Generic.SecondaryFields = []applewallet.Field{{Key: "sky_number", Label: "Sky numarası", Value: skyNumber}}
	}
	return face
}

// revoke ends the person's pass (a lost phone, a reset). Apple keeps no copy
// to withdraw; the pass stays on the phone and opens nothing.
func (w *AppleWallet) revoke(ctx context.Context, userID uuid.UUID) error {
	if !w.Enabled() {
		return ErrAppleWalletOff
	}
	ended, err := w.store.DeleteOf(ctx, userID)
	if err == nil && ended > 0 {
		w.metrics.ended.add("member")
	}
	return err
}

// EraseSubject ends the pass of a person being erased, also while Apple
// Wallet is off, and reports how many it ended.
func (w *AppleWallet) EraseSubject(ctx context.Context, userID uuid.UUID) (int64, error) {
	if w == nil || w.store == nil {
		return 0, errors.New("skypass apple wallet store unavailable")
	}
	ended, err := w.store.DeleteOf(ctx, userID)
	if err == nil && ended > 0 {
		w.metrics.ended.add("erasure")
	}
	return ended, err
}

// holder is the active person whose pass showed the code. The signature says
// core issued it; the row says it still counts, and only a code with a good
// signature hears that it does not (ErrApplePassRevoked). The code is not
// spent: it is the same at every door, and a Ticket is checked in once.
func (w *AppleWallet) holder(ctx context.Context, raw string) (user.User, error) {
	if !w.Enabled() {
		if w != nil {
			w.metrics.codes.add("off")
		}
		return user.User{}, ErrInvalid
	}
	passID, err := readAppleCode(&w.key.PublicKey, raw)
	if err != nil {
		w.metrics.codes.add("invalid")
		return user.User{}, err
	}
	pass, found, err := w.store.PassByID(ctx, passID)
	if err != nil {
		return user.User{}, err
	}
	if !found {
		w.metrics.codes.add("revoked")
		return user.User{}, ErrApplePassRevoked
	}
	u, err := activeUser(w.users.Get(ctx, pass.UserID))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			w.metrics.codes.add("inactive_account")
		}
		return user.User{}, err
	}
	w.metrics.codes.add("accepted")
	return u, nil
}

type appleWalletMetrics struct {
	codes  *walletCounter
	passes *walletCounter
	ended  *walletCounter
}

func newAppleWalletMetrics() *appleWalletMetrics {
	return &appleWalletMetrics{
		codes: newWalletCounter("skylab_skypass_apple_wallet_codes_total", "outcome",
			"accepted", "invalid", "revoked", "inactive_account", "off"),
		passes: newWalletCounter("skylab_skypass_apple_wallet_passes_total", "outcome", "issued", "failed", "off"),
		ended:  newWalletCounter("skylab_skypass_apple_wallet_ended_total", "reason", "member", "erasure"),
	}
}

// Prometheus renders the counters and, while on, how long each certificate
// is still valid (negative once expired). No person, pass or code is named.
func (w *AppleWallet) Prometheus() string {
	if w == nil {
		return ""
	}
	var out strings.Builder
	enabled := 0
	if w.Enabled() {
		enabled = 1
	}
	fmt.Fprintf(&out, "# TYPE skylab_skypass_apple_wallet_enabled gauge\nskylab_skypass_apple_wallet_enabled %d\n", enabled)
	if w.Enabled() {
		credentials, now := w.config.Credentials, w.now()
		out.WriteString("# TYPE skylab_skypass_apple_wallet_certificate_remaining_seconds gauge\n")
		for _, c := range []struct {
			name  string
			until time.Time
		}{{"pass", credentials.Certificate.NotAfter}, {"wwdr", credentials.Intermediate.NotAfter}} {
			fmt.Fprintf(&out, "skylab_skypass_apple_wallet_certificate_remaining_seconds{certificate=%q} %d\n", c.name, int64(c.until.Sub(now)/time.Second))
		}
	}
	w.metrics.codes.render(&out)
	w.metrics.passes.render(&out)
	w.metrics.ended.render(&out)
	return out.String()
}

// WalletEraser ends a person's passes in both Wallets: the
// erase_skypass_wallet step. Apple's goes first, since it needs core alone
// while Google's may wait for Google; Google's error is returned as it is,
// because the worker reads when to try again from it.
type WalletEraser struct {
	Apple  *AppleWallet
	Google *Wallet
}

func (e WalletEraser) EraseSubject(ctx context.Context, userID uuid.UUID) (int64, error) {
	apple, err := e.Apple.EraseSubject(ctx, userID)
	if err != nil {
		return apple, err
	}
	google, err := e.Google.EraseSubject(ctx, userID)
	return apple + google, err
}

// applePassFiles are the pass's images in the sizes iOS asks for: the SKY
// LAB mark (internal/ticket/theme/skylab-mark.svg) in the ink above, the icon
// on the lilac ground.
//
//go:embed applepass/*.png
var applePassFiles embed.FS

func applePassImages() map[string][]byte {
	entries, err := applePassFiles.ReadDir("applepass")
	if err != nil {
		panic(err)
	}
	out := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		content, err := applePassFiles.ReadFile("applepass/" + entry.Name())
		if err != nil {
			panic(err)
		}
		out[entry.Name()] = content
	}
	return out
}
