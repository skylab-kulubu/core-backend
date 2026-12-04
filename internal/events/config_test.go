package events

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestConfigOffByDefault(t *testing.T) {
	for _, raw := range []string{"", "false", " false "} {
		config, err := ConfigFromEnv(env(map[string]string{EnabledEnv: raw, HostEnv: "ignored"}))
		if err != nil || config.Enabled {
			t.Fatalf("%q: %+v %v", raw, config.Enabled, err)
		}
		// Off reads nothing else: no broker, no user.
		if config.Host != "" || config.Username != "" || config.Password != "" {
			t.Fatalf("%q: read the broker settings while off", raw)
		}
	}
}

func TestConfigOn(t *testing.T) {
	config, err := ConfigFromEnv(env(map[string]string{
		EnabledEnv: "true", HostEnv: "rabbitmq", UsernameEnv: "core_a", PasswordEnv: " s3cret pass ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !config.Enabled || config.Host != "rabbitmq" || config.Port != DefaultPort || config.Vhost != DefaultVhost ||
		config.Username != "core_a" || config.Password != " s3cret pass " {
		t.Fatalf("config = %#v (password kept as given: %v)", config, config.Password == " s3cret pass ")
	}
	config, err = ConfigFromEnv(env(map[string]string{
		EnabledEnv: "true", HostEnv: "events.internal", PortEnv: "5673", VhostEnv: "other",
		UsernameEnv: "core_b", PasswordEnv: "p",
	}))
	if err != nil || config.Port != 5673 || config.Vhost != "other" || config.addr() != "events.internal:5673" {
		t.Fatalf("config = %#v, %v", config, err)
	}
}

func TestConfigRefusesWhatItCannotRead(t *testing.T) {
	base := map[string]string{EnabledEnv: "true", HostEnv: "rabbitmq", UsernameEnv: "core_a", PasswordEnv: "the-password"}
	for name, change := range map[string]map[string]string{
		"flag":          {EnabledEnv: "yes"},
		"no host":       {HostEnv: ""},
		"host with url": {HostEnv: "amqp://core_a:x@rabbitmq"},
		"host:port":     {HostEnv: "rabbitmq:5672"},
		"port":          {PortEnv: "0"},
		"port text":     {PortEnv: "amqp"},
		"no user":       {UsernameEnv: " "},
		"no password":   {PasswordEnv: ""},
		"publish flag":  {PublishEnv: "1"},
	} {
		values := map[string]string{}
		for k, v := range base {
			values[k] = v
		}
		for k, v := range change {
			values[k] = v
		}
		_, err := ConfigFromEnv(env(values))
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if strings.Contains(err.Error(), "the-password") || strings.Contains(err.Error(), "amqp://") {
			t.Fatalf("%s: the error carries a value: %v", name, err)
		}
	}
}

// The password appears in no summary, whatever verb prints the config.
func TestConfigNeverPrintsThePassword(t *testing.T) {
	config := Config{Enabled: true, Host: "rabbitmq", Port: 5672, Vhost: "skylab", Username: "core_a", Password: "hunter2-secret"}
	for _, text := range []string{config.String(), fmt.Sprintf("%v", config), fmt.Sprintf("%+v", config), fmt.Sprintf("%#v", config), fmt.Sprint(config)} {
		if strings.Contains(text, "hunter2-secret") {
			t.Fatalf("printed the password: %s", text)
		}
	}
	if got := config.String(); got != `on, rabbitmq:5672 vhost "skylab" as "core_a"; core's events off (EVENTS_PUBLISH_ENABLED=false)` {
		t.Fatalf("String = %s", got)
	}
	if got := (Config{}).String(); !strings.Contains(got, "off") {
		t.Fatalf("off String = %s", got)
	}
}

// The publisher of core's own events has its own switch, off by default,
// and shares the consumer's broker settings: on without EVENTS_ENABLED it
// stops startup.
func TestConfigPublish(t *testing.T) {
	base := map[string]string{EnabledEnv: "true", HostEnv: "rabbitmq", UsernameEnv: "core_a", PasswordEnv: "p"}
	config, err := ConfigFromEnv(env(base))
	if err != nil || config.Publish {
		t.Fatalf("default: publish %v, %v", config.Publish, err)
	}
	base[PublishEnv] = "true"
	config, err = ConfigFromEnv(env(base))
	if err != nil || !config.Publish || !strings.HasSuffix(config.String(), "core's events on core.events") {
		t.Fatalf("on: %v %v %s", config.Publish, err, config)
	}
	_, err = ConfigFromEnv(env(map[string]string{PublishEnv: "true"}))
	if err == nil || !strings.Contains(err.Error(), EnabledEnv) {
		t.Fatalf("on without the consumer's settings: %v", err)
	}
}

// TLS (tls.go): off by default; on, amqps with the TLS port unless one is
// set, the broker's name from RABBITMQ_HOST, and the CA file read at startup
// and again at every dial.
func TestConfigTLS(t *testing.T) {
	base := map[string]string{EnabledEnv: "true", HostEnv: "sky-lab-sandbox-rabbitmq-abc123", UsernameEnv: "core_a", PasswordEnv: "p"}
	config, err := ConfigFromEnv(env(base))
	if err != nil || config.TLS || config.Port != DefaultPort || config.url() != "amqp://sky-lab-sandbox-rabbitmq-abc123:5672/" {
		t.Fatalf("default: %#v %v %s", config, err, config.url())
	}
	if tlsConfig, err := config.tlsConfig(); tlsConfig != nil || err != nil {
		t.Fatalf("plain has a TLS configuration: %v %v", tlsConfig, err)
	}

	base[TLSEnv] = "true"
	config, err = ConfigFromEnv(env(base))
	if err != nil || !config.TLS || config.Port != DefaultTLSPort || config.CACertFile != "" {
		t.Fatalf("on: %#v %v", config, err)
	}
	if got := config.url(); got != "amqps://sky-lab-sandbox-rabbitmq-abc123:5671/" {
		t.Fatalf("url = %s", got)
	}
	if got := config.String(); !strings.HasPrefix(got, "on, sky-lab-sandbox-rabbitmq-abc123:5671 over TLS vhost") {
		t.Fatalf("String = %s", got)
	}
	first, err := config.tlsConfig()
	if err != nil || first.ServerName != "sky-lab-sandbox-rabbitmq-abc123" || first.MinVersion != tls.VersionTLS12 ||
		first.RootCAs != nil || first.InsecureSkipVerify {
		t.Fatalf("TLS configuration without a CA file: %+v %v", first, err)
	}
	if second, _ := config.tlsConfig(); second == first {
		t.Fatal("a dial shares another's TLS configuration")
	}

	base[CACertFileEnv] = writeCA(t, "SKY LAB Test Root CA")
	base[PortEnv] = "5673"
	config, err = ConfigFromEnv(env(base))
	if err != nil || config.Port != 5673 || config.CACertFile != base[CACertFileEnv] {
		t.Fatalf("CA file and port: %#v %v", config, err)
	}
	withCA, err := config.tlsConfig()
	if err != nil || withCA.RootCAs == nil || withCA.RootCAs.Equal(x509.NewCertPool()) {
		t.Fatalf("the CA file's pool: %v", err)
	}

	// Off reads no TLS setting: a broken one does not matter.
	if _, err := ConfigFromEnv(env(map[string]string{TLSEnv: "yes", CACertFileEnv: "/nowhere"})); err != nil {
		t.Fatalf("off read the TLS settings: %v", err)
	}
}

// A TLS setting core cannot use stops startup with the variable's name; a CA
// file that goes bad after startup fails the dial, not the process.
func TestConfigRefusesTLSItCannotUse(t *testing.T) {
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "not.pem")
	if err := os.WriteFile(notPEM, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := map[string]string{EnabledEnv: "true", HostEnv: "rabbitmq", UsernameEnv: "core_a", PasswordEnv: "the-password", TLSEnv: "true"}
	for name, change := range map[string]map[string]string{
		"flag":       {TLSEnv: "on"},
		"plain port": {PortEnv: "5672"},
		"no CA file": {CACertFileEnv: filepath.Join(dir, "missing.pem")},
		"not PEM":    {CACertFileEnv: notPEM},
		"directory":  {CACertFileEnv: dir},
	} {
		values := map[string]string{}
		for k, v := range base {
			values[k] = v
		}
		for k, v := range change {
			values[k] = v
		}
		_, err := ConfigFromEnv(env(values))
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if !strings.Contains(err.Error(), "RABBITMQ_") || strings.Contains(err.Error(), "the-password") {
			t.Fatalf("%s: %v", name, err)
		}
	}

	good := writeCA(t, "SKY LAB Test Root CA")
	config, err := ConfigFromEnv(env(map[string]string{
		EnabledEnv: "true", HostEnv: "rabbitmq", UsernameEnv: "core_a", PasswordEnv: "p", TLSEnv: "true", CACertFileEnv: good,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(good, []byte("replaced badly"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.tlsConfig(); err == nil || !strings.Contains(err.Error(), CACertFileEnv) {
		t.Fatalf("a CA file gone bad: %v", err)
	}
	if _, err := dial(config); err == nil || !strings.Contains(err.Error(), CACertFileEnv) {
		t.Fatalf("dial with a CA file gone bad: %v", err)
	}
}

// writeCA writes a new self-signed CA certificate as PEM and returns its
// file.
func writeCA(t *testing.T, name string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}
