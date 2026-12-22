package doorqr

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

var (
	sessionID = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	eventID   = uuid.MustParse("22222222-2222-2222-2222-222222222222")
	testKey   = []byte("0123456789abcdef0123456789abcdef")
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newGate(t *testing.T, cfg Config) (*Gate, *clock) {
	t.Helper()
	c := &clock{now: time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)}
	g := NewGate(testKey, cfg)
	g.Now = c.Now
	return g, c
}

func admit(g *Gate, raw string) error {
	_, err := g.Admit(raw, sessionID, eventID)
	return err
}

func TestConfigFromEnvDefaults(t *testing.T) {
	cfg, err := ConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Mode: ModeOpen, SessionMode: ModeOpen, TTL: 60 * time.Second, MaxUses: 20, DisplayMaxUses: 400,
		SessionGrace: 12 * time.Hour,
	}
	if cfg != want {
		t.Fatalf("defaults %+v", cfg)
	}
}

// The door opens 12 hours before a Session starts and closes 12 hours after
// it ends, unless the deployment narrows it; a cancelled Session never opens.
func TestSessionOpenDefaultWindowIsTwelveHoursEachSide(t *testing.T) {
	cfg, err := ConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	g, c := newGate(t, cfg)
	at := func(d time.Duration) *time.Time { v := c.now.Add(d); return &v }
	cases := []struct {
		name       string
		start, end *time.Time
		cancelled  bool
		want       bool
	}{
		{"starts in 11h59m", at(11*time.Hour + 59*time.Minute), at(14 * time.Hour), false, true},
		{"starts in exactly 12h", at(12 * time.Hour), at(14 * time.Hour), false, true},
		{"starts in 12h01m", at(12*time.Hour + time.Minute), at(14 * time.Hour), false, false},
		{"ended 11h59m ago", at(-14 * time.Hour), at(-11*time.Hour - 59*time.Minute), false, true},
		{"ended exactly 12h ago", at(-14 * time.Hour), at(-12 * time.Hour), false, true},
		{"ended 12h01m ago", at(-14 * time.Hour), at(-12*time.Hour - time.Minute), false, false},
		{"cancelled within the window", at(time.Hour), at(2 * time.Hour), true, false},
	}
	for _, tc := range cases {
		if got := g.SessionOpen(tc.start, tc.end, tc.cancelled); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// A deployment may narrow the window, never widen it past 12 hours.
func TestConfigFromEnvSessionGraceOnlyNarrows(t *testing.T) {
	for raw, want := range map[string]time.Duration{"30m": 30 * time.Minute, "12h": 12 * time.Hour} {
		cfg, err := ConfigFromEnv(func(k string) string {
			if k == SessionGraceEnv {
				return raw
			}
			return ""
		})
		if err != nil || cfg.SessionGrace != want {
			t.Fatalf("%s: %v %v", raw, cfg.SessionGrace, err)
		}
	}
	if _, err := ConfigFromEnv(func(k string) string {
		if k == SessionGraceEnv {
			return "12h1m"
		}
		return ""
	}); err == nil {
		t.Fatal("accepted a window wider than 12h")
	}
}

func TestConfigFromEnvReadsEverySetting(t *testing.T) {
	env := map[string]string{
		ModeEnv:           " qr ",
		TTLEnv:            "90s",
		MaxUsesEnv:        "30",
		GuestURLEnv:       "https://example.test/kapi/{sessionId}",
		SessionGraceEnv:   "0s",
		SessionModeEnv:    "qr",
		DisplayMaxUsesEnv: "250",
		StaticEnv:         "off",
	}
	cfg, err := ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Mode: ModeQR, SessionMode: ModeQR, TTL: 90 * time.Second, MaxUses: 30, DisplayMaxUses: 250,
		GuestURL: env[GuestURLEnv], SessionGrace: 0, StaticOff: true,
	}
	if cfg != want {
		t.Fatalf("config %+v", cfg)
	}
}

func TestConfigFromEnvRefusesTyposAndOutOfRangeValues(t *testing.T) {
	cases := map[string]map[string]string{
		"mode typo":        {ModeEnv: "qrr"},
		"mode upper":       {ModeEnv: "QR"},
		"ttl not duration": {TTLEnv: "120"},
		"ttl too short":    {TTLEnv: "5s"},
		"ttl too long":     {TTLEnv: "1h"},
		"uses not number":  {MaxUsesEnv: "many"},
		"uses zero":        {MaxUsesEnv: "0"},
		"url not https":    {GuestURLEnv: "http://example.test/{sessionId}"},
		"url no session":   {GuestURLEnv: "https://example.test/kapi"},
		"grace negative":   {SessionGraceEnv: "-1m"},
		"grace too long":   {SessionGraceEnv: "24h"},
		"session mode":     {SessionModeEnv: "closed"},
		"display uses":     {DisplayMaxUsesEnv: "0"},
		"static typo":      {StaticEnv: "yes"},
		"static upper":     {StaticEnv: "OFF"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ConfigFromEnv(func(k string) string { return env[k] }); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestMintThenAdmit(t *testing.T) {
	g, c := newGate(t, Config{Mode: ModeQR})
	pass, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if !pass.IssuedAt.Equal(c.now) || !pass.ExpiresAt.Equal(c.now.Add(DefaultTTL)) {
		t.Fatalf("times %+v", pass)
	}
	if pass.RefreshAfter != 15*time.Second {
		t.Fatalf("refresh %s", pass.RefreshAfter)
	}
	c.now = c.now.Add(DefaultTTL - time.Second)
	if err := admit(g, pass.Token); err != nil {
		t.Fatal(err)
	}
}

// The token is small enough for a QR of about 41 modules: v1, base-36
// expiry, 6-byte id and 12-byte MAC.
func TestTokenIsCompact(t *testing.T) {
	g, _ := newGate(t, Config{})
	pass, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pass.Token) > 40 || !strings.HasPrefix(pass.Token, "v1.") || strings.Count(pass.Token, ".") != 3 {
		t.Fatalf("token %q (%d)", pass.Token, len(pass.Token))
	}
	if strings.Contains(pass.Token, sessionID.String()) || strings.Contains(pass.Token, eventID.String()) {
		t.Fatal("ids sent in the token")
	}
}

func TestPassURLDefaultsToTheSessionAddress(t *testing.T) {
	t.Setenv("PUBLIC_API_ORIGIN", "https://api.example.test/")
	g, _ := newGate(t, Config{})
	pass, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(pass.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme+"://"+u.Host+u.Path != "https://api.example.test/v1/sessions/"+sessionID.String() {
		t.Fatalf("url %s", pass.URL)
	}
	if u.Query().Get(QueryParam) != pass.Token {
		t.Fatalf("token not in url %s", pass.URL)
	}
}

func TestPassURLUsesTheGuestPage(t *testing.T) {
	g, _ := newGate(t, Config{GuestURL: "https://panel.example.test/kapi/{sessionId}?lang=tr"})
	pass, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(pass.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "panel.example.test" || u.Path != "/kapi/"+sessionID.String() || u.Query().Get("lang") != "tr" {
		t.Fatalf("url %s", pass.URL)
	}
	if u.Query().Get(QueryParam) != pass.Token {
		t.Fatalf("token not in url %s", pass.URL)
	}
}

func TestAdmitRefusesExpiredToken(t *testing.T) {
	g, c := newGate(t, Config{})
	pass, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(DefaultTTL)
	if err := admit(g, pass.Token); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
}

func TestAdmitAllowsAFewSecondsOfClockSkew(t *testing.T) {
	g, c := newGate(t, Config{})
	ahead := NewGate(testKey, Config{})
	ahead.Now = func() time.Time { return c.now.Add(ClockLeeway) }
	pass, err := ahead.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if err := admit(g, pass.Token); err != nil {
		t.Fatalf("5 s ahead: %v", err)
	}
	farAhead := NewGate(testKey, Config{})
	farAhead.Now = func() time.Time { return c.now.Add(ClockLeeway + 2*time.Second) }
	pass, err = farAhead.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if err := admit(g, pass.Token); !errors.Is(err, ErrInvalid) {
		t.Fatalf("7 s ahead: %v", err)
	}
}

func TestAdmitBindsSessionAndEvent(t *testing.T) {
	g, _ := newGate(t, Config{})
	pass, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Admit(pass.Token, uuid.New(), eventID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("other session: %v", err)
	}
	if _, err := g.Admit(pass.Token, sessionID, uuid.New()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("other event: %v", err)
	}
}

func TestAdmitRefusesForgedAndForeignTokens(t *testing.T) {
	g, c := newGate(t, Config{})
	other := NewGate([]byte("another key, another key, 32 byt"), Config{})
	other.Now = c.Now
	foreign, err := other.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	pass, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(pass.Token, ".")
	exp, _ := strconv.ParseInt(parts[1], 36, 64)
	flip := func(s string) string {
		b := []byte(s)
		if b[0] == 'A' {
			b[0] = 'B'
		} else {
			b[0] = 'A'
		}
		return string(b)
	}
	forged := map[string]string{
		"empty":         "",
		"garbage":       "not-a-token",
		"foreign key":   foreign.Token,
		"other version": "v2." + parts[1] + "." + parts[2] + "." + parts[3],
		"later expiry":  parts[0] + "." + strconv.FormatInt(exp+1, 36) + "." + parts[2] + "." + parts[3],
		"padded expiry": parts[0] + ".0" + parts[1] + "." + parts[2] + "." + parts[3],
		"other id":      parts[0] + "." + parts[1] + "." + flip(parts[2]) + "." + parts[3],
		"other mac":     parts[0] + "." + parts[1] + "." + parts[2] + "." + flip(parts[3]),
		"short mac":     parts[0] + "." + parts[1] + "." + parts[2] + "." + parts[3][:8],
		"extra part":    pass.Token + ".x",
		"over 1 KB":     pass.Token + strings.Repeat(" ", MaxTokenBytes),
	}
	// JWTs of every kind are refused, whatever key or algorithm signs them
	// and whatever their header claims: the format has no algorithm to
	// choose.
	jwtClaims := jwt.MapClaims{"sid": sessionID.String(), "eid": eventID.String(), "jti": "x", "exp": c.now.Add(time.Minute).Unix()}
	sign := func(method jwt.SigningMethod, key any) string {
		t.Helper()
		tok := jwt.NewWithClaims(method, jwtClaims)
		tok.Header["kid"] = Version
		tok.Header["typ"] = "door-qr+jwt"
		raw, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	forged["jwt none"] = sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType)
	forged["jwt es256"] = sign(jwt.SigningMethodES256, ecKey)
	forged["jwt hs256 right key"] = sign(jwt.SigningMethodHS256, g.key)
	forged["jwt hs384 right key"] = sign(jwt.SigningMethodHS384, g.key)
	for name, raw := range forged {
		if err := admit(g, raw); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := admit(g, pass.Token); err != nil {
		t.Fatalf("the genuine token after the forgeries: %v", err)
	}
}

func TestAdmitCapsUsesPerTokenAndReleaseGivesThemBack(t *testing.T) {
	g, c := newGate(t, Config{MaxUses: 2})
	pass, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	first, err := g.Admit(pass.Token, sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if err := admit(g, pass.Token); err != nil {
		t.Fatal(err)
	}
	if err := admit(g, pass.Token); !errors.Is(err, ErrUsedUp) {
		t.Fatalf("third use: %v", err)
	}
	first.Release()
	if err := admit(g, pass.Token); err != nil {
		t.Fatalf("after release: %v", err)
	}
	// A fresh token from the screen has its own budget.
	fresh, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Token == pass.Token {
		t.Fatal("two mints gave the same token")
	}
	if err := admit(g, fresh.Token); err != nil {
		t.Fatalf("fresh: %v", err)
	}
	// Spent tokens are forgotten once they could no longer be used.
	c.now = c.now.Add(DefaultTTL + time.Second)
	if _, err := g.Mint(sessionID, eventID); err != nil {
		t.Fatal(err)
	}
	if n := g.trackedTokens(); n != 0 {
		t.Fatalf("tracked after expiry: %d", n)
	}
}

func TestUseCountsAreBounded(t *testing.T) {
	g, c := newGate(t, Config{})
	g.maxTrack = 3
	var passes []Pass
	for range 4 {
		p, err := g.Mint(sessionID, eventID)
		if err != nil {
			t.Fatal(err)
		}
		passes = append(passes, p)
	}
	for _, p := range passes[:3] {
		if err := admit(g, p.Token); err != nil {
			t.Fatal(err)
		}
	}
	if err := admit(g, passes[3].Token); !errors.Is(err, ErrUsedUp) {
		t.Fatalf("over the bound: %v", err)
	}
	if n := g.trackedTokens(); n != 3 {
		t.Fatalf("tracked %d", n)
	}
	// Once the old tokens expire, room is made for new ones.
	c.now = c.now.Add(DefaultTTL)
	fresh, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if err := admit(g, fresh.Token); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
}

func TestSessionOpen(t *testing.T) {
	g, c := newGate(t, Config{SessionGrace: 30 * time.Minute})
	at := func(d time.Duration) *time.Time { v := c.now.Add(d); return &v }
	cases := []struct {
		name       string
		start, end *time.Time
		cancelled  bool
		want       bool
	}{
		{"no schedule", nil, nil, false, true},
		{"running", at(-time.Hour), at(time.Hour), false, true},
		{"cancelled", at(-time.Hour), at(time.Hour), true, false},
		{"starts within grace", at(29 * time.Minute), at(2 * time.Hour), false, true},
		{"starts later", at(31 * time.Minute), at(2 * time.Hour), false, false},
		{"ended within grace", at(-2 * time.Hour), at(-29 * time.Minute), false, true},
		{"ended earlier", at(-2 * time.Hour), at(-31 * time.Minute), false, false},
		{"start only, started", at(-5 * time.Hour), nil, false, true},
		{"end only, ended", nil, at(-time.Hour), false, false},
	}
	for _, tc := range cases {
		if got := g.SessionOpen(tc.start, tc.end, tc.cancelled); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestDeriveKeyIsStableAndSeparate(t *testing.T) {
	a := DeriveKey([]byte("secret one"))
	b := DeriveKey([]byte("secret one"))
	c := DeriveKey([]byte("secret two"))
	if len(a) != 32 || string(a) != string(b) || string(a) == string(c) {
		t.Fatal("derivation")
	}
	if string(a) == "secret one" {
		t.Fatal("key is the secret itself")
	}
}

func TestMetricsCountOutcomes(t *testing.T) {
	g, _ := newGate(t, Config{})
	g.Record(true, OutcomeCheckedIn)
	g.Record(false, OutcomeCheckedIn)
	g.Record(false, OutcomeCheckedIn)
	g.Record(false, OutcomeRequired)
	g.Record(true, OutcomeSessionClosed)
	text := g.Prometheus()
	for _, want := range []string{
		`skylab_guest_self_checkin_total{door_qr="present",outcome="checked_in"} 1`,
		`skylab_guest_self_checkin_total{door_qr="absent",outcome="checked_in"} 2`,
		`skylab_guest_self_checkin_total{door_qr="absent",outcome="door_qr_required"} 1`,
		`skylab_guest_self_checkin_total{door_qr="present",outcome="session_closed"} 1`,
		`skylab_guest_self_checkin_mode{mode="open"} 1`,
		`skylab_guest_self_checkin_mode{mode="qr"} 0`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in\n%s", want, text)
		}
	}
	var nilGate *Gate
	nilGate.Record(true, OutcomeCheckedIn)
	if nilGate.Prometheus() != "" {
		t.Fatal("nil gate metrics")
	}
}

func TestParseClass(t *testing.T) {
	for raw, want := range map[string]Class{"": ClassDoor, "door": ClassDoor, " display ": ClassDisplay, "static": ClassStatic} {
		if got, ok := ParseClass(raw); !ok || got != want {
			t.Errorf("%q: %q %v", raw, got, ok)
		}
	}
	for _, raw := range []string{"Display", "screen", "obs"} {
		if _, ok := ParseClass(raw); ok {
			t.Errorf("%q accepted", raw)
		}
	}
}

// A projection screen's token says so in a field the MAC covers, and has its
// own, larger use cap; the door token keeps its original four fields.
func TestDisplayTokenHasItsOwnCap(t *testing.T) {
	g, _ := newGate(t, Config{MaxUses: 1, DisplayMaxUses: 3})
	door, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if door.Class != ClassDoor || door.MaxUses != 1 || strings.Count(door.Token, ".") != 3 {
		t.Fatalf("door %+v", door)
	}
	display, err := g.MintFor(ClassDisplay, sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if display.Class != ClassDisplay || display.MaxUses != 3 || strings.Count(display.Token, ".") != 4 ||
		!strings.Contains(display.Token, "."+DisplayField+".") || len(display.Token) > 42 {
		t.Fatalf("display %+v (%d)", display, len(display.Token))
	}
	if err := admit(g, door.Token); err != nil {
		t.Fatal(err)
	}
	if err := admit(g, door.Token); !errors.Is(err, ErrUsedUp) {
		t.Fatalf("door second use: %v", err)
	}
	for i := range 3 {
		if err := admit(g, display.Token); err != nil {
			t.Fatalf("display use %d: %v", i+1, err)
		}
	}
	if err := admit(g, display.Token); !errors.Is(err, ErrUsedUp) {
		t.Fatalf("display fourth use: %v", err)
	}
}

// The class cannot be changed on the way: a door token labelled display, or
// a display token stripped of its label, no longer carries a valid MAC.
func TestTokenClassCannotBeRelabelled(t *testing.T) {
	g, _ := newGate(t, Config{})
	door, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	display, err := g.MintFor(ClassDisplay, sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	d := strings.Split(door.Token, ".")
	relabelled := strings.Join([]string{d[0], d[1], d[2], DisplayField, d[3]}, ".")
	p := strings.Split(display.Token, ".")
	stripped := strings.Join([]string{p[0], p[1], p[2], p[4]}, ".")
	otherLabel := strings.Join([]string{p[0], p[1], p[2], "b", p[4]}, ".")
	for name, raw := range map[string]string{"door as display": relabelled, "display as door": stripped, "unknown label": otherLabel} {
		if err := admit(g, raw); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The genuine display token is bound to its Session and Event too.
	if _, err := g.Admit(display.Token, uuid.New(), eventID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("display, other session: %v", err)
	}
	if err := admit(g, display.Token); err != nil {
		t.Fatalf("genuine display: %v", err)
	}
}

func TestSelfCheckInMetricsAreSeparate(t *testing.T) {
	g, _ := newGate(t, Config{SessionMode: ModeQR})
	g.Record(true, OutcomeCheckedIn)
	g.RecordSelf(false, OutcomeRequired)
	g.RecordSelf(true, OutcomeCheckedIn)
	g.RecordSelf(true, OutcomeCheckedIn)
	text := g.Prometheus()
	for _, want := range []string{
		`skylab_guest_self_checkin_total{door_qr="present",outcome="checked_in"} 1`,
		`skylab_session_self_checkin_total{door_qr="present",outcome="checked_in"} 2`,
		`skylab_session_self_checkin_total{door_qr="absent",outcome="door_qr_required"} 1`,
		`skylab_guest_self_checkin_mode{mode="open"} 1`,
		`skylab_session_self_checkin_mode{mode="qr"} 1`,
		`skylab_session_self_checkin_mode{mode="open"} 0`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in\n%s", want, text)
		}
	}
	var nilGate *Gate
	nilGate.RecordSelf(true, OutcomeCheckedIn)
	if nilGate.SessionMode() != ModeOpen {
		t.Fatal("nil gate session mode")
	}
}

// The static attendance QR is the same token every time for a Session:
// `v1.s.<mac>`, bound to the Session and the Event, with no expiry and no
// use cap (the caller applies the Session window).
func TestStaticTokenIsStableAndBound(t *testing.T) {
	g, c := newGate(t, Config{Mode: ModeQR, DisplayMaxUses: 2, MaxUses: 2})
	first, err := g.MintFor(ClassStatic, sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Hour)
	again, err := g.MintFor(ClassStatic, sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Token != again.Token || first.URL != again.URL {
		t.Fatalf("not stable: %q %q", first.Token, again.Token)
	}
	if !strings.HasPrefix(first.Token, "v1.s.") || len(first.Token) != len("v1.s.")+16 {
		t.Fatalf("token %q", first.Token)
	}
	if first.Class != ClassStatic || first.MaxUses != 0 || first.RefreshAfter != 0 || !first.ExpiresAt.IsZero() {
		t.Fatalf("pass %+v", first)
	}
	// A month later and a thousand check-ins on: still the same answer.
	c.now = c.now.Add(30 * 24 * time.Hour)
	for i := range 1000 {
		use, err := g.Admit(first.Token, sessionID, eventID)
		if err != nil || !use.Static() {
			t.Fatalf("admit %d: %v %v", i+1, err, use.Static())
		}
		use.Release()
	}
	other, err := g.MintFor(ClassStatic, uuid.New(), eventID)
	if err != nil {
		t.Fatal(err)
	}
	if other.Token == first.Token {
		t.Fatal("two Sessions share a static token")
	}
	if _, err := g.Admit(first.Token, uuid.New(), eventID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("other session: %v", err)
	}
	if _, err := g.Admit(first.Token, sessionID, uuid.New()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("other event: %v", err)
	}
	foreign := NewGate([]byte("another key, another key, anothe"), Config{})
	if _, err := foreign.Admit(first.Token, sessionID, eventID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("other key: %v", err)
	}
	mac := strings.TrimPrefix(first.Token, "v1.s.")
	flipped := []byte(mac)
	if flipped[0] == 'A' {
		flipped[0] = 'B'
	} else {
		flipped[0] = 'A'
	}
	for name, raw := range map[string]string{
		"tampered":   "v1.s." + string(flipped),
		"short":      "v1.s." + mac[:10],
		"v2":         "v2.s." + mac,
		"label":      "v1.t." + mac,
		"as door":    "v1." + strconv.FormatInt(c.now.Add(time.Minute).Unix(), 36) + ".AAAAAAAA." + mac,
		"as display": "v1." + strconv.FormatInt(c.now.Add(time.Minute).Unix(), 36) + ".AAAAAAAA.a." + mac,
	} {
		if _, err := g.Admit(raw, sessionID, eventID); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A rotating token is never taken for a static one.
	door, err := g.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if use, err := g.Admit(door.Token, sessionID, eventID); err != nil || use.Static() {
		t.Fatalf("door token: %v %v", err, use.Static())
	}
}

// DOOR_QR_STATIC=off refuses to mint a static token and stops every one
// already printed.
func TestStaticOffRefusesMintAndAdmit(t *testing.T) {
	on, _ := newGate(t, Config{})
	pass, err := on.MintFor(ClassStatic, sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	off, _ := newGate(t, Config{StaticOff: true})
	if off.StaticOn() || !on.StaticOn() {
		t.Fatal("StaticOn")
	}
	if _, err := off.MintFor(ClassStatic, sessionID, eventID); !errors.Is(err, ErrStaticOff) {
		t.Fatalf("mint %v", err)
	}
	if _, err := off.Admit(pass.Token, sessionID, eventID); !errors.Is(err, ErrStaticOff) {
		t.Fatalf("admit %v", err)
	}
	// The rotating QR is untouched.
	door, err := off.Mint(sessionID, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if err := admit(off, door.Token); err != nil {
		t.Fatal(err)
	}
}

func TestSessionWindowMatchesSessionOpen(t *testing.T) {
	g, c := newGate(t, Config{SessionGrace: 2 * time.Hour})
	start, end := c.now.Add(3*time.Hour), c.now.Add(4*time.Hour)
	from, until := g.SessionWindow(&start, &end)
	if from == nil || until == nil || !from.Equal(c.now.Add(time.Hour)) || !until.Equal(c.now.Add(6*time.Hour)) {
		t.Fatalf("window %v %v", from, until)
	}
	c.now = from.Add(-time.Second)
	if g.SessionOpen(&start, &end, false) {
		t.Fatal("open before the window")
	}
	c.now = *from
	if !g.SessionOpen(&start, &end, false) {
		t.Fatal("closed at the window's start")
	}
	if f, u := g.SessionWindow(nil, nil); f != nil || u != nil {
		t.Fatal("open sides")
	}
}

// A display link's token lives as long as the link asks, within the bounds,
// and is taken to its end though it outlives the door's TTL; a door token
// cannot claim that long a life.
func TestDisplayTokenOfALinkLivesLonger(t *testing.T) {
	g, c := newGate(t, Config{Mode: ModeQR})
	for asked, want := range map[time.Duration]time.Duration{
		time.Second: MinDisplayTTL, 90 * time.Second: 90 * time.Second, time.Hour: MaxDisplayTTL,
	} {
		pass, err := g.MintDisplay(sessionID, eventID, asked)
		if err != nil {
			t.Fatal(err)
		}
		if pass.Class != ClassDisplay || pass.MaxUses != DefaultDisplayMaxUses || !pass.ExpiresAt.Equal(c.now.Add(want)) || pass.RefreshAfter != want/4 {
			t.Fatalf("%s: %+v", asked, pass)
		}
	}
	pass, err := g.MintDisplay(sessionID, eventID, MaxDisplayTTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := admit(g, pass.Token); err != nil {
		t.Fatalf("fresh: %v", err)
	}
	c.now = c.now.Add(MaxDisplayTTL - time.Second)
	if err := admit(g, pass.Token); err != nil {
		t.Fatalf("near its end: %v", err)
	}
	c.now = c.now.Add(time.Hour)
	if err := admit(g, pass.Token); !errors.Is(err, ErrExpired) {
		t.Fatalf("after its end: %v", err)
	}
	door, err := g.mint(ClassDoor, sessionID, eventID, c.now, MaxDisplayTTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := admit(g, door.Token); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a door token with a display's life: %v", err)
	}
}
