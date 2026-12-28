// Package testinscribed starts a disposable real inscribed for integration
// tests: the image production runs (Image), configured as production's is,
// with the news and teams collections production has. Its tokens are signed
// by the test: a key made for the run, behind an issuer of the test's own
// (discovery and JWKS), which inscribed's External mode reads as it reads
// Keycloak's.
//
// The container shares the host's network, to reach the test's issuer and
// databases on the loopback: Linux only, which is CI
// (.github/workflows/inscribed.yml).
package testinscribed

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/testredis"
)

// Version and Image are the inscribed production runs, the image pinned by
// its index digest. When production moves to another version, move both.
const (
	Version = "2.1.0"
	Image   = "ghcr.io/fatiihnaz/inscribed:2.1.0@sha256:dc53ad20e7e6fffe829e8008d9d20380248716a302236222323d5b60add74ab9"
)

// audience is the audience inscribed asks of a token, as production's does.
const audience = "skycms"

// The definitions of the collections, as production has them: inscribed
// keeps them in its database, and imports these files when it has none.
//
//go:embed collections/*.json
var collections embed.FS

// Definition is a collection's definition ("news").
func Definition(t testing.TB, key string) []byte {
	t.Helper()
	raw, err := collections.ReadFile("collections/" + key + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Server is a running inscribed.
type Server struct {
	// CMS is its base with the /cms prefix (NEWS_INSCRIBED_URL).
	CMS    string
	keys   *testauth.Bundle
	issuer string
}

// Start runs Image on a database and a Redis of its own and returns once it
// is ready. Everything is removed when the test ends. It never skips: these
// tests are opt-in, and one that did not run proves nothing.
func Start(t *testing.T) *Server {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("docker not available: %v", err)
	}
	s := &Server{keys: testauth.New(t)}
	s.issuer = startIssuer(t, s.keys.JWKSURL)

	dir := t.TempDir()
	for _, key := range []string{"news", "teams"} {
		if err := os.WriteFile(filepath.Join(dir, key+".json"), Definition(t, key), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The container runs as another user.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db := testpostgres.Start(t).Config().ConnConfig
	redis := testredis.Start(t).Options().Addr
	address := freeAddress(t)
	base := "http://" + address
	name := fmt.Sprintf("core-inscribed-test-%d", time.Now().UnixNano())
	run := exec.Command("docker", "run", "-d", "--name", name, "--memory", "1g", "--network", "host",
		"-v", dir+":/app/collections:ro",
		"-e", "ASPNETCORE_URLS="+base,
		"-e", fmt.Sprintf("ConnectionStrings__Default=Host=%s;Port=%d;Database=%s;Username=%s;Password=%s",
			db.Host, db.Port, db.Database, db.User, db.Password),
		"-e", "ConnectionStrings__Redis="+redis,
		"-e", "Auth__Mode=External",
		"-e", "Auth__Authority="+s.issuer,
		"-e", "Auth__Audience="+audience,
		"-e", "Auth__TenantClaim=azp",
		"-e", "Auth__RolesClaim=roles",
		"-e", "Auth__RequireHttpsMetadata=false",
		Image)
	// Registered first: a container that was made and did not start goes too.
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("docker run inscribed: %v %s", err, out)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	last := "no answer"
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		resp, err := client.Get(base + "/health/ready")
		if err != nil {
			continue
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		last = string(raw)
		if resp.StatusCode != http.StatusOK {
			continue
		}
		var health struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(raw, &health); err != nil || health.Version != Version {
			t.Fatalf("inscribed answers version %q (%v), want %s", health.Version, err, Version)
		}
		s.CMS = base + "/cms"
		return s
	}
	logs, _ := exec.Command("docker", "logs", "--tail", "50", name).CombinedOutput()
	t.Fatalf("inscribed never became ready: %s\n%s", last, logs)
	return nil
}

// Token signs a token of inscribed's audience with claims (azp, roles, …).
func (s *Server) Token(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	claims["iss"], claims["aud"] = s.issuer, audience
	return s.keys.Token(t, claims)
}

// Do sends body (none: "") to path under CMS with token (none: "") and
// returns the answer.
func (s *Server) Do(t testing.TB, token, method, path, body string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.CMS+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp.StatusCode, string(raw)
}

// startIssuer serves the discovery document of an issuer whose keys are at
// jwksURL, and returns the issuer.
func startIssuer(t *testing.T, jwksURL string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		issuer := "http://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "jwks_uri": jwksURL,
			"authorization_endpoint": issuer + "/auth", "token_endpoint": issuer + "/token",
			"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// freeAddress is a loopback address nothing listens on.
func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}
