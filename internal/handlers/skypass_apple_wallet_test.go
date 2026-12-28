package handlers

import (
	"archive/zip"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/applewallet"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/skypass"
	"github.com/skylab-kulubu/core-backend/internal/testapplewallet"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketqr"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// appleDoor is an Event's door with every credential core signs: the in-app
// SkyPass QR, the Ticket QR and the Apple Wallet code, from one SkyPass key.
type appleDoor struct {
	t       *testing.T
	users   user.Store
	pass    skypass.Service
	tickets ticket.Service
	events  event.Store
	signer  *ticketqr.Signer
	holder  authn.Identity
	staff   authn.Identity
	admin   authn.Identity
	ev      event.Event
	ticket  ticket.Ticket
}

func newAppleDoor(t *testing.T, on bool) *appleDoor {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	d := &appleDoor{
		t: t, users: user.NewMemoryStore(), events: event.NewMemoryStore(), signer: ticketqr.NewSigner(ticketqr.DeriveKey(key), ticketqr.Config{}),
		holder: authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER"}},
		staff:  authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/WEBLAB"}},
		admin:  authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/YK"}},
	}
	config := skypass.AppleWalletConfig{}
	if on {
		certs := testapplewallet.New(t, testapplewallet.Options{})
		config = skypass.AppleWalletConfig{
			Enabled: true, PassTypeID: testapplewallet.PassTypeID, TeamID: testapplewallet.TeamID,
			Credentials: applewallet.Credentials{Certificate: certs.Certificate, PrivateKey: certs.PrivateKey, Intermediate: certs.Intermediate},
		}
	}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	apple := skypass.NewAppleWallet(config, key, skypass.NewMemoryAppleWalletStore(), d.users, skypass.AppleWalletOptions{})
	d.pass = skypass.NewServiceWithWallets(d.users, az, skypass.NewSigner(key, time.Minute), nil, apple)
	if _, _, err := user.NewService(d.users).Ensure(t.Context(), d.holder.ID, user.Profile{Email: "ada@example.com", FirstName: "Ada", LastName: "Lovelace"}); err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(48 * time.Hour)
	if d.ev, err = d.events.Create(t.Context(), event.Event{Name: "ARTLAB", Location: "YTÜ", OwnerTeam: "AILAB", EndDate: &end, DoorStaffIDs: []uuid.UUID{d.staff.ID}}); err != nil {
		t.Fatal(err)
	}
	store := ticket.NewMemoryStore()
	d.tickets = ticket.NewService(store, d.events, az, d.users, d.signer)
	applied, err := d.tickets.Apply(t.Context(), authz.Principal{ID: d.holder.ID.String()}, d.ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.ticket, err = store.Get(t.Context(), applied.ID); err != nil {
		t.Fatal(err)
	}
	return d
}

// session is a new Session of the Event, for one more Check-in.
func (d *appleDoor) session() string {
	d.t.Helper()
	day, err := d.events.CreateDay(d.t.Context(), event.Day{EventID: d.ev.ID, Name: "Gün 1"})
	if err != nil {
		d.t.Fatal(err)
	}
	s, err := d.events.CreateSession(d.t.Context(), event.Session{EventDayID: day.ID, Title: "Açılış", SpeakerName: "Ada", SessionType: "PRESENTATION"})
	if err != nil {
		d.t.Fatal(err)
	}
	return s.ID.String()
}

func (d *appleDoor) app(ident authn.Identity) *fiber.App {
	h := NewSkyPassHandler(d.pass, d.tickets).WithTicketQRKeys(d.signer)
	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Use(func(c fiber.Ctx) error {
		c.Locals(authn.LocalsIdentity, ident)
		return c.Next()
	})
	limit := SkyPassWalletLimit()
	app.Get("/v1/skypass/wallet", h.WalletStatus)
	app.Post("/v1/skypass/wallet/apple", limit, h.AppleWalletPass)
	app.Delete("/v1/skypass/wallet/apple", limit, h.RevokeAppleWallet)
	app.Post("/v1/skypass/verify", h.Verify)
	app.Post("/v1/sessions/:sessionId/check-in/scan", h.CheckInSession)
	app.Post("/v1/sessions/:sessionId/check-in/skypass", h.CheckInSessionSkyPass)
	app.Post("/v1/events/:eventId/entries/scan", h.EnterEvent)
	return app
}

func (d *appleDoor) do(app *fiber.App, method, path, body string) (int, http.Header, []byte) {
	d.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 10 * time.Second})
	if err != nil {
		d.t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		d.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, raw
}

func appleProblem(raw []byte) string {
	var problem struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &problem)
	return problem.Code
}

// code is the holder's Apple Wallet code, out of the file they download.
func (d *appleDoor) code() string {
	d.t.Helper()
	status, _, file := d.do(d.app(d.holder), fiber.MethodPost, "/v1/skypass/wallet/apple", "")
	if status != fiber.StatusOK {
		d.t.Fatalf("pass %d %s", status, file)
	}
	archive, err := zip.NewReader(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		d.t.Fatal(err)
	}
	r, err := archive.Open("pass.json")
	if err != nil {
		d.t.Fatal(err)
	}
	var face applewallet.Pass
	if err := json.NewDecoder(r).Decode(&face); err != nil {
		d.t.Fatal(err)
	}
	return face.Barcodes[0].Message
}

func appleScan(token string) string { return `{"token":` + jsonString(token) + `}` }

func TestAppleWalletHTTP(t *testing.T) {
	t.Parallel()
	d := newAppleDoor(t, true)
	app := d.app(d.holder)

	status, header, raw := d.do(app, fiber.MethodGet, "/v1/skypass/wallet", "")
	if status != fiber.StatusOK || string(raw) != `{"google":{"available":false,"issued":false},"apple":{"available":true,"issued":false}}` || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d %s", status, raw)
	}
	status, header, raw = d.do(app, fiber.MethodPost, "/v1/skypass/wallet/apple", "")
	if status != fiber.StatusOK || header.Get("Content-Type") != "application/vnd.apple.pkpass" || header.Get("Cache-Control") != "no-store" ||
		header.Get("Content-Disposition") != `attachment; filename="skypass.pkpass"` || !bytes.HasPrefix(raw, []byte("PK")) {
		t.Fatalf("pass %d %v", status, header)
	}
	if status, _, raw = d.do(app, fiber.MethodGet, "/v1/skypass/wallet", ""); !strings.Contains(string(raw), `"apple":{"available":true,"issued":true}`) {
		t.Fatalf("status %d %s", status, raw)
	}

	// Every door takes the code: a Check-in once per Session, today's entry
	// once, and who it is without either.
	code := d.code()
	door, first, second := d.app(d.staff), d.session(), d.session()
	for _, step := range []struct {
		path string
		want int
		app  *fiber.App
	}{
		{"/v1/sessions/" + first + "/check-in/scan", fiber.StatusCreated, door},
		{"/v1/sessions/" + first + "/check-in/scan", fiber.StatusConflict, door},
		{"/v1/sessions/" + second + "/check-in/skypass", fiber.StatusCreated, door},
		{"/v1/skypass/verify", fiber.StatusOK, d.app(d.admin)},
	} {
		if status, _, raw := d.do(step.app, fiber.MethodPost, step.path, appleScan(code)); status != step.want {
			t.Errorf("%s: %d %s", step.path, status, raw)
		}
	}

	// Revoked: 204, also twice, and every door says so at once, also for a
	// scan taken earlier. A code core did not sign does not hear it.
	for range 2 {
		if status, _, raw := d.do(app, fiber.MethodDelete, "/v1/skypass/wallet/apple", ""); status != fiber.StatusNoContent {
			t.Fatalf("revoke %d %s", status, raw)
		}
	}
	for path, app := range d.scanners() {
		scannedAt := `{"token":` + jsonString(code) + `,"scannedAt":` + jsonString(time.Now().Add(-time.Minute).Format(time.RFC3339)) + `}`
		for name, body := range map[string]string{"now": appleScan(code), "earlier": scannedAt} {
			if status, _, raw := d.do(app, fiber.MethodPost, path, body); status != fiber.StatusGone || appleProblem(raw) != "skypass_apple_pass_revoked" || !strings.Contains(string(raw), "Bu kart iptal edilmiş; kişiden SkyApp'teki QR'ı açmasını iste.") {
				t.Errorf("%s with a revoked pass, scanned %s: %d %s", path, name, status, raw)
			}
		}
		cut := strings.LastIndex(code, ".") + 1
		forged := code[:cut] + base64.RawURLEncoding.EncodeToString(make([]byte, 64))
		if status, _, raw := d.do(app, fiber.MethodPost, path, appleScan(forged)); status != fiber.StatusBadRequest || appleProblem(raw) != "skypass_invalid" {
			t.Errorf("%s with a revoked pass's id and no signature: %d %s", path, status, raw)
		}
	}
}

func TestAppleWalletCodeEntersTheEvent(t *testing.T) {
	t.Parallel()
	d := newAppleDoor(t, true)
	path := "/v1/events/" + d.ev.ID.String() + "/entries/scan"
	code := d.code()
	if status, _, raw := d.do(d.app(d.staff), fiber.MethodPost, path, appleScan(code)); status != fiber.StatusCreated {
		t.Fatalf("entry %d %s", status, raw)
	}
	if status, _, raw := d.do(d.app(d.staff), fiber.MethodPost, path, appleScan(code)); status != fiber.StatusConflict || appleProblem(raw) != "already_entered" {
		t.Fatalf("again %d %s", status, raw)
	}
}

// scanners are the four routes that read a scanned value, each with a
// Session of its own and someone who may use it.
func (d *appleDoor) scanners() map[string]*fiber.App {
	door := d.app(d.staff)
	return map[string]*fiber.App{
		"/v1/sessions/" + d.session() + "/check-in/scan":    door,
		"/v1/sessions/" + d.session() + "/check-in/skypass": door,
		"/v1/events/" + d.ev.ID.String() + "/entries/scan":  door,
		"/v1/skypass/verify":                                d.app(d.admin),
	}
}

// The three codes core signs never stand in for one another: each one's
// claims under another one's kid are refused on every route.
func TestSignedCodesAreNotInterchangeable(t *testing.T) {
	t.Parallel()
	d := newAppleDoor(t, true)
	inApp, err := d.pass.Mint(t.Context(), authz.Principal{ID: d.holder.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	ticketCode, err := d.tickets.TicketQR(d.ticket, d.ev)
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]string{"sp-e1": inApp.Value, "tk-e1": ticketCode, "aw-e1": d.code()}
	for from, code := range codes {
		header, rest, _ := strings.Cut(code, ".")
		decoded, err := base64.RawURLEncoding.DecodeString(header)
		if err != nil || !strings.Contains(string(decoded), `"kid":"`+from+`"`) {
			t.Fatalf("%s: header %s %v", from, decoded, err)
		}
		for to := range codes {
			if to == from {
				continue
			}
			renamed := base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(decoded), from, to, 1))) + "." + rest
			for path, app := range d.scanners() {
				status, _, raw := d.do(app, fiber.MethodPost, path, appleScan(renamed))
				if status != fiber.StatusBadRequest && status != fiber.StatusUnauthorized {
					t.Errorf("a %s code as %s at %s: %d %s", from, to, path, status, raw)
				}
			}
		}
	}
	// As they are, each opens the door it is for.
	for kid, code := range codes {
		path := "/v1/sessions/" + d.session() + "/check-in/scan"
		if status, _, raw := d.do(d.app(d.staff), fiber.MethodPost, path, appleScan(code)); status != fiber.StatusCreated {
			t.Errorf("%s: %d %s", kid, status, raw)
		}
	}
	// A Ticket's code is not a person's.
	if status, _, raw := d.do(d.app(d.admin), fiber.MethodPost, "/v1/skypass/verify", appleScan(ticketCode)); status != fiber.StatusBadRequest {
		t.Errorf("a Ticket QR at verify: %d %s", status, raw)
	}
}

// Someone who may not scan here hears the same whatever the code: the door's
// rule comes before the code is read.
func TestAppleWalletCodeNeedsTheDoor(t *testing.T) {
	t.Parallel()
	d := newAppleDoor(t, true)
	revoked := d.code()
	if status, _, raw := d.do(d.app(d.holder), fiber.MethodDelete, "/v1/skypass/wallet/apple", ""); status != fiber.StatusNoContent {
		t.Fatalf("revoke %d %s", status, raw)
	}
	code := d.code()
	stranger := d.app(authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/ARGE/WEBLAB"}})
	for path := range d.scanners() {
		for name, token := range map[string]string{"good": code, "revoked": revoked, "junk": "junk"} {
			if status, _, raw := d.do(stranger, fiber.MethodPost, path, appleScan(token)); status != fiber.StatusForbidden {
				t.Errorf("%s with a %s code: %d %s", path, name, status, raw)
			}
		}
	}
}

func TestAppleWalletRefusalsHTTP(t *testing.T) {
	t.Parallel()
	off := newAppleDoor(t, false)
	app := off.app(off.holder)
	for _, method := range []string{fiber.MethodPost, fiber.MethodDelete} {
		if status, _, raw := off.do(app, method, "/v1/skypass/wallet/apple", ""); status != fiber.StatusServiceUnavailable || appleProblem(raw) != "skypass_apple_wallet_off" {
			t.Errorf("%s while off: %d %s", method, status, raw)
		}
	}
	if status, _, raw := off.do(app, fiber.MethodGet, "/v1/skypass/wallet", ""); status != fiber.StatusOK || !strings.Contains(string(raw), `"apple":{"available":false,"issued":false}`) {
		t.Errorf("status while off: %d %s", status, raw)
	}

	d := newAppleDoor(t, true)
	if status, _, _ := d.do(d.app(authn.Identity{ID: uuid.New()}), fiber.MethodPost, "/v1/skypass/wallet/apple", ""); status != fiber.StatusNotFound {
		t.Errorf("someone core has no row of: %d", status)
	}
	app = d.app(d.holder)
	for i := range SkyPassWalletLinksPerMinute {
		if status, _, raw := d.do(app, fiber.MethodPost, "/v1/skypass/wallet/apple", ""); status != fiber.StatusOK {
			t.Fatalf("request %d: %d %s", i, status, raw)
		}
	}
	status, header, raw := d.do(app, fiber.MethodDelete, "/v1/skypass/wallet/apple", "")
	if status != fiber.StatusTooManyRequests || appleProblem(raw) != "skypass_wallet_link_rate_limited" || header.Get("Retry-After") == "" {
		t.Errorf("over the budget: %d %s", status, raw)
	}
}
