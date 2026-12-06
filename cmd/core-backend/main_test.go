package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

func TestLoadSkyPassKeyPrefersExplicitP256Environment(t *testing.T) {
	want, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(want)
	if err != nil {
		t.Fatal(err)
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	got, err := loadSkyPassKey(envMap(map[string]string{
		"SKYPASS_EC_PRIVATE_KEY":  string(raw),
		"SKYPASS_RSA_PRIVATE_KEY": "invalid legacy value",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got.Curve != elliptic.P256() || got.D.Cmp(want.D) != 0 {
		t.Fatal("loaded key does not match explicit P-256 key")
	}
}

func TestAccountErasureCannotStartWithoutEnforcedAccessGate(t *testing.T) {
	t.Parallel()

	if err := validateAccountErasureGate(false, accessgate.ModeOff); err != nil {
		t.Fatal(err)
	}
	if err := validateAccountErasureGate(true, accessgate.ModeOff); err == nil {
		t.Fatal("erasure worker started while the shared access gate was off")
	}
	if err := validateAccountErasureGate(true, accessgate.ModeEnforce); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledAccountAccessGateRemainsNilAtHTTPBoundary(t *testing.T) {
	t.Parallel()

	var gate *accessgate.RedisGate
	if reader := optionalAccountAccessGate(gate); reader != nil {
		t.Fatal("disabled account access gate became a non-nil HTTP dependency")
	}
}

func TestLoadSkyPassKeyDerivesES256FromLegacyRSAEnvironment(t *testing.T) {
	legacy, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(legacy)})
	key, err := loadSkyPassKey(envMap(map[string]string{"SKYPASS_RSA_PRIVATE_KEY": string(raw)}))
	if err != nil {
		t.Fatal(err)
	}
	if key.Curve != elliptic.P256() {
		t.Fatalf("curve = %v", key.Curve)
	}
}

func envMap(env map[string]string) func(string) string {
	return func(k string) string { return env[k] }
}

func ecKeyPEM(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
}

// Outside development a missing key stops startup: a random key would change
// at every restart and differ between replicas, so SkyPass and door QRs
// issued by one process would fail on the next.
func TestLoadSkyPassKeyRefusesToStartWithoutAKey(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"", "false"} {
		key, err := loadSkyPassKey(envMap(map[string]string{skyPassEphemeralKeyEnv: flag}))
		if err == nil || key != nil {
			t.Fatalf("%s=%q: started without a SkyPass key", skyPassEphemeralKeyEnv, flag)
		}
		if !strings.Contains(err.Error(), "SKYPASS_EC_PRIVATE_KEY") || !strings.Contains(err.Error(), skyPassEphemeralKeyEnv) {
			t.Fatalf("error does not name the variables: %v", err)
		}
	}
}

func TestLoadSkyPassKeyMakesARandomKeyOnlyWhenDevelopmentAsksForIt(t *testing.T) {
	t.Parallel()

	a, err := loadSkyPassKey(envMap(map[string]string{skyPassEphemeralKeyEnv: "true"}))
	if err != nil {
		t.Fatal(err)
	}
	b, err := loadSkyPassKey(envMap(map[string]string{skyPassEphemeralKeyEnv: " true "}))
	if err != nil {
		t.Fatal(err)
	}
	if a.Curve != elliptic.P256() || a.D.Cmp(b.D) == 0 {
		t.Fatal("development key is not a fresh P-256 key")
	}
	if _, err := loadSkyPassKey(envMap(map[string]string{skyPassEphemeralKeyEnv: "yes"})); err == nil ||
		!strings.Contains(err.Error(), skyPassEphemeralKeyEnv) {
		t.Fatalf("a flag typo was accepted: %v", err)
	}
}

func TestLoadSkyPassKeyPrefersTheConfiguredKeyOverTheDevelopmentFlag(t *testing.T) {
	t.Parallel()

	want, raw := ecKeyPEM(t)
	got, err := loadSkyPassKey(envMap(map[string]string{"SKYPASS_EC_PRIVATE_KEY": raw, skyPassEphemeralKeyEnv: "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if got.D.Cmp(want.D) != 0 {
		t.Fatal("the development flag replaced the configured key")
	}
}

// A one-line env file carries the PEM with \n escapes; core reads it the same.
func TestLoadSkyPassKeyReadsAPEMWithEscapedNewlines(t *testing.T) {
	t.Parallel()

	want, raw := ecKeyPEM(t)
	oneLine := strings.ReplaceAll(strings.TrimRight(raw, "\n"), "\n", `\n`)
	if strings.Contains(oneLine, "\n") {
		t.Fatal("test value still has a newline")
	}
	got, err := loadSkyPassKey(envMap(map[string]string{"SKYPASS_EC_PRIVATE_KEY": oneLine}))
	if err != nil {
		t.Fatal(err)
	}
	if got.D.Cmp(want.D) != 0 {
		t.Fatal("escaped PEM loaded another key")
	}
}

func TestLoadSkyPassKeyNamesTheBadVariableButNeverItsValue(t *testing.T) {
	t.Parallel()

	const secretish = "not-a-key-but-must-not-be-logged"
	for _, name := range []string{"SKYPASS_EC_PRIVATE_KEY", "SKYPASS_RSA_PRIVATE_KEY"} {
		_, err := loadSkyPassKey(envMap(map[string]string{name: secretish, skyPassEphemeralKeyEnv: "true"}))
		if err == nil {
			t.Fatalf("%s: a malformed key was accepted (or replaced by a random one)", name)
		}
		if !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), secretish) {
			t.Fatalf("%s: error %q", name, err)
		}
	}
}

func TestGotenbergURLDefaultsToComposeService(t *testing.T) {
	t.Setenv("GOTENBERG_URL", "")
	if got := gotenbergURL(); got != "http://gotenberg:3000" {
		t.Fatalf("gotenberg URL = %q", got)
	}

	t.Setenv("GOTENBERG_URL", " http://pdf.internal:3010/ ")
	if got := gotenbergURL(); got != "http://pdf.internal:3010/" {
		t.Fatalf("explicit gotenberg URL = %q", got)
	}
}

func TestAccountErasureWorkerIsDefaultOffAndRequiresFullKeycloakConfig(t *testing.T) {
	values := map[string]string{}
	getenv := func(key string) string { return values[key] }

	enabled, err := accountErasureWorkerEnabled(getenv)
	if err != nil || enabled {
		t.Fatalf("default enabled=%v err=%v", enabled, err)
	}
	values["KEYCLOAK_URL"] = "https://identity.example.test"
	enabled, err = accountErasureWorkerEnabled(getenv)
	if err != nil || enabled {
		t.Fatalf("Keycloak alone enabled=%v err=%v", enabled, err)
	}

	values["ACCOUNT_ERASURE_WORKER_ENABLED"] = "true"
	if enabled, err = accountErasureWorkerEnabled(getenv); err == nil || enabled {
		t.Fatalf("incomplete config enabled=%v err=%v", enabled, err)
	}
	values["KEYCLOAK_REALM"] = "e-skylab"
	values["KEYCLOAK_CLIENT_ID"] = "core"
	values["KEYCLOAK_CLIENT_SECRET"] = "secret"
	if enabled, err = accountErasureWorkerEnabled(getenv); err != nil || !enabled {
		t.Fatalf("full config enabled=%v err=%v", enabled, err)
	}

	values["ACCOUNT_ERASURE_WORKER_ENABLED"] = "yes"
	if enabled, err = accountErasureWorkerEnabled(getenv); err == nil || enabled {
		t.Fatalf("invalid flag enabled=%v err=%v", enabled, err)
	}
}

func TestAccountSelfDeletionReceiptKeyIsRequiredOnlyWhenFeatureEnabled(t *testing.T) {
	t.Parallel()
	values := map[string]string{}
	getenv := func(key string) string { return values[key] }

	disabled, err := accountSelfDeletionConfig(getenv, false)
	if err != nil || disabled.Enabled || len(disabled.ReceiptKey) != 0 {
		t.Fatalf("disabled config=%+v err=%v", disabled, err)
	}
	if _, err := accountSelfDeletionConfig(getenv, true); err == nil {
		t.Fatal("enabled self deletion accepted a missing receipt key")
	}
	values["ACCOUNT_DELETION_RECEIPT_KEY"] = base64.RawURLEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	enabled, err := accountSelfDeletionConfig(getenv, true)
	if err != nil || !enabled.Enabled || len(enabled.ReceiptKey) != 32 {
		t.Fatalf("enabled config=%+v err=%v", enabled, err)
	}
}

func TestTemplateKeyDefaultsToTheSeededKeyAndAnEmptyValueOptsOut(t *testing.T) {
	t.Parallel()
	values := map[string]string{}
	lookup := func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}
	welcome := func() string {
		return templateKey(lookup, "SKYNOTIFY_WELCOME_TEMPLATE_KEY", mail.DefaultWelcomeTemplateKey)
	}

	if got := welcome(); got != "core.welcome" {
		t.Fatalf("unset key = %q", got)
	}
	if got := templateKey(lookup, "SKYNOTIFY_CERTIFICATE_TEMPLATE_KEY", mail.DefaultCertificateTemplateKey); got != "core.certificate" {
		t.Fatalf("unset certificate key = %q", got)
	}

	values["SKYNOTIFY_WELCOME_TEMPLATE_KEY"] = "  core.welcome.next  "
	if got := welcome(); got != "core.welcome.next" {
		t.Fatalf("explicit key = %q", got)
	}

	// An empty variable is the documented way back to the template id while the
	// keys are being seeded; it must not be read as "unset" and defaulted.
	values["SKYNOTIFY_WELCOME_TEMPLATE_KEY"] = ""
	if got := welcome(); got != "" {
		t.Fatalf("emptied key = %q", got)
	}
}

// The sudo proof is introspected with the realm issuer and Core's own
// confidential client; no new setting exists. Missing any part leaves the
// sudo proof unverifiable, and the intake then refuses it.
func TestSudoIntrospectionReusesIssuerAndCoreClientCredentials(t *testing.T) {
	t.Parallel()
	values := map[string]string{}
	getenv := func(key string) string { return values[key] }
	issuer := "https://identity.example.test/realms/e-skylab"

	if _, ok := sudoIntrospection(getenv, issuer); ok {
		t.Fatal("introspection configured without client credentials")
	}
	values["KEYCLOAK_CLIENT_ID"] = "core"
	if _, ok := sudoIntrospection(getenv, issuer); ok {
		t.Fatal("introspection configured without a client secret")
	}
	values["KEYCLOAK_CLIENT_SECRET"] = "secret"
	if _, ok := sudoIntrospection(getenv, ""); ok {
		t.Fatal("introspection configured without an issuer")
	}

	got, ok := sudoIntrospection(getenv, issuer)
	if !ok {
		t.Fatal("full configuration refused")
	}
	if got.URL != issuer+"/protocol/openid-connect/token/introspect" || got.ClientID != "core" || got.ClientSecret != "secret" {
		t.Fatalf("introspection = {URL:%q ClientID:%q}", got.URL, got.ClientID)
	}
	if got.HTTP == nil || got.HTTP.Timeout <= 0 || got.HTTP.Timeout > 5*time.Second {
		t.Fatalf("introspection client has no short timeout: %+v", got.HTTP)
	}
}

func TestAccountErasureStartupRefusesAMissingServiceSettingByName(t *testing.T) {
	t.Parallel()
	values := map[string]string{
		"KEYCLOAK_URL": "https://identity.example.test", "KEYCLOAK_REALM": "e-skylab",
		"KEYCLOAK_CLIENT_ID": "core", "KEYCLOAK_CLIENT_SECRET": "secret",
	}
	getenv := func(key string) string { return values[key] }

	enabled, config, err := accountErasureStartup(getenv)
	if err != nil || enabled || len(config.Endpoints) != 0 {
		t.Fatalf("worker off: enabled=%v config=%+v err=%v", enabled, config, err)
	}

	values["ACCOUNT_ERASURE_WORKER_ENABLED"] = "true"
	values["ACCOUNT_ERASURE_SKYNOTIFY_URL"] = "http://skynotify-backend:8080"
	values["ACCOUNT_ERASURE_CMS_URL"] = "http://cms-backend:8080"
	values["ACCOUNT_ERASURE_FORMS_URL"] = "http://forms-backend:8080"
	values["ACCOUNT_ERASURE_SKYMAIL_URL"] = "http://skymail-backend:3000"
	values["ACCOUNT_ERASURE_CLIENT_ID"] = "core-erasure"
	_, _, err = accountErasureStartup(getenv)
	if err == nil || err.Error() != "ACCOUNT_ERASURE_CLIENT_SECRET is required when ACCOUNT_ERASURE_WORKER_ENABLED=true" {
		t.Fatalf("missing secret error = %v", err)
	}

	values["ACCOUNT_ERASURE_CLIENT_SECRET"] = "erasure-secret-value"
	enabled, config, err = accountErasureStartup(getenv)
	if err != nil || !enabled || len(config.Endpoints) != 4 || config.AlertAfter != 480*time.Hour {
		t.Fatalf("full config: enabled=%v endpoints=%d alert=%s err=%v", enabled, len(config.Endpoints), config.AlertAfter, err)
	}

	values["ACCOUNT_ERASURE_CMS_URL"] = "cms-backend"
	if _, _, err = accountErasureStartup(getenv); err == nil || strings.Contains(err.Error(), "cms-backend") ||
		!strings.HasPrefix(err.Error(), "ACCOUNT_ERASURE_CMS_URL ") {
		t.Fatalf("bad URL error = %v", err)
	}
}

// A Keycloak that stops answering must not hold the Welcome mail of a first
// login for ever: the mail runs inside that request, and a token request on
// http.DefaultClient has no timeout.
func TestSkyNotifyTokenRequestEndsAtItsTimeout(t *testing.T) {
	t.Parallel()
	var path atomic.Value
	keycloak := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		// The server notices a client that went away only once the body is read.
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(func() {
		keycloak.CloseClientConnections()
		keycloak.Close()
	})
	sky := newSkyNotify(keycloak.URL, "e-skylab", "core", "secret", "https://mail.example", 200*time.Millisecond)
	if sky.HTTP == nil || sky.HTTP.Timeout != 200*time.Millisecond {
		t.Fatalf("SkyNotify client %+v, want the timeout", sky.HTTP)
	}

	done := make(chan error, 1)
	go func() {
		_, err := sky.Tokens.Token(context.Background())
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a Keycloak that never answers gave a token")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the token request was still waiting after five seconds")
	}
	if got := path.Load(); got != "/realms/e-skylab/protocol/openid-connect/token" {
		t.Fatalf("token request went to %v", got)
	}
}
