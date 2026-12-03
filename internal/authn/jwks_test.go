package authn_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
)

func TestJWKSRejectsUnsigned(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	t.Cleanup(srv.Close)
	v := authn.NewJWKS(srv.URL)
	if err := v.Verify(unsignedJWT(`{"sub":"11111111-1111-1111-1111-111111111111"}`)); err == nil {
		t.Fatal("expected reject")
	}
}

func TestJWKSAcceptsSigned(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
	jwks, err := json.Marshal(map[string]any{
		"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig", "n": n, "e": e,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwks)
	}))
	t.Cleanup(srv.Close)

	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"sub":    id.String(),
		"email":  "yk@example.com",
		"groups": []string{"/UYELER/YK"},
		"iss":    "https://auth.example.test/realms/e-skylab",
		"aud":    "core",
		"exp":    time.Now().Add(time.Hour).Unix(),
		"typ":    "Bearer",
	})
	tok.Header["kid"] = "k1"
	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	v := authn.NewJWKS(srv.URL)
	if err := v.Verify(signed); err != nil {
		t.Fatal(err)
	}
	got, err := authn.ParseAndVerify(signed, v.Verify, "https://auth.example.test/realms/e-skylab", "core")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Groups[0] != "/UYELER/YK" {
		t.Fatalf("got %+v", got)
	}
}

// rsaJWK is key's public half as Keycloak's JWKS lists it under kid.
func rsaJWK(key *rsa.PrivateKey, kid string) map[string]string {
	return map[string]string{
		"kty": "RSA", "kid": kid, "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}
}

func signedWith(t *testing.T, key *rsa.PrivateKey, kid string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"sub": uuid.NewString(), "exp": time.Now().Add(time.Hour).Unix()})
	tok.Header["kid"] = kid
	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

// forgedKid is a token naming a key id nobody issued; its signature is never
// checked, the key is not found first.
func forgedKid(i int) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"forged-` + strconv.Itoa(i) + `"}`))
	body := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"11111111-1111-1111-1111-111111111111"}`))
	return header + "." + body + ".c2ln"
}

// A stream of made-up key ids fetches Keycloak's JWKS at most once in ten
// seconds, a Keycloak that is down too; a key Keycloak rotated in is found
// once that time passed, and keys are read again when ten minutes old.
func TestJWKSFetchesAtMostOnceInTenSeconds(t *testing.T) {
	t.Parallel()
	first, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	second, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	fetches, down := 0, false
	keys := []map[string]string{rsaJWK(first, "k1")}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fetches++
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	t.Cleanup(srv.Close)
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return fetches
	}

	now := time.Date(2026, 12, 3, 22, 0, 0, 0, time.UTC)
	v := authn.NewJWKS(srv.URL)
	authn.SetJWKSClock(v, func() time.Time { return now })
	if err := v.Verify(signedWith(t, first, "k1")); err != nil || count() != 1 {
		t.Fatalf("first key: %v, %d fetches", err, count())
	}
	for i := range 50 {
		if err := v.Verify(forgedKid(i)); err == nil {
			t.Fatalf("forged kid %d verified", i)
		}
	}
	if count() != 1 {
		t.Fatalf("made-up key ids fetched %d times", count())
	}

	mu.Lock()
	keys = append(keys, rsaJWK(second, "k2"))
	mu.Unlock()
	rotated := signedWith(t, second, "k2")
	if err := v.Verify(rotated); err == nil || count() != 1 {
		t.Fatalf("within ten seconds: %v, %d fetches", err, count())
	}
	now = now.Add(10 * time.Second)
	if err := v.Verify(rotated); err != nil || count() != 2 {
		t.Fatalf("rotated key after ten seconds: %v, %d fetches", err, count())
	}
	if err := v.Verify(signedWith(t, first, "k1")); err != nil || count() != 2 {
		t.Fatalf("known key: %v, %d fetches", err, count())
	}
	now = now.Add(10 * time.Minute)
	if err := v.Verify(rotated); err != nil || count() != 3 {
		t.Fatalf("ten minutes old: %v, %d fetches", err, count())
	}

	mu.Lock()
	down = true
	mu.Unlock()
	now = now.Add(10 * time.Minute)
	for i := range 20 {
		if err := v.Verify(forgedKid(i)); err == nil {
			t.Fatalf("forged kid %d verified with Keycloak down", i)
		}
		if err := v.Verify(rotated); err == nil {
			t.Fatal("a stale key verified with Keycloak down")
		}
	}
	if count() != 4 {
		t.Fatalf("Keycloak down: %d fetches", count())
	}
	mu.Lock()
	down = false
	mu.Unlock()
	now = now.Add(10 * time.Second)
	if err := v.Verify(rotated); err != nil || count() != 5 {
		t.Fatalf("Keycloak back: %v, %d fetches", err, count())
	}
}

// The ten seconds count from the end of a fetch: a Keycloak that hangs
// until the client's timeout is not asked again by the requests that queued
// behind it.
func TestJWKSWaitsAfterAFetchThatHung(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	now := time.Date(2026, 12, 3, 22, 0, 0, 0, time.UTC)
	fetches := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fetches++
		now = now.Add(10 * time.Second) // hung until the client's timeout
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	t.Cleanup(srv.Close)
	v := authn.NewJWKS(srv.URL)
	authn.SetJWKSClock(v, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	for i := range 5 {
		if err := v.Verify(forgedKid(i)); err == nil {
			t.Fatalf("forged kid %d verified", i)
		}
	}
	mu.Lock()
	got := fetches
	now = now.Add(9 * time.Second)
	mu.Unlock()
	if got != 1 {
		t.Fatalf("after a hung fetch: %d fetches", got)
	}
	_ = v.Verify(forgedKid(5))
	mu.Lock()
	got = fetches
	now = now.Add(time.Second)
	mu.Unlock()
	if got != 1 {
		t.Fatalf("nine seconds after a hung fetch: %d fetches", got)
	}
	_ = v.Verify(forgedKid(6))
	mu.Lock()
	defer mu.Unlock()
	if fetches != 2 {
		t.Fatalf("ten seconds after a hung fetch: %d fetches", fetches)
	}
}
