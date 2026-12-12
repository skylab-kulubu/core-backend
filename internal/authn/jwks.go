package authn

import (
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/skylab-kulubu/skykit-go/obs"
)

type jwkRSA struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type jwksDoc struct {
	Keys []jwkRSA `json:"keys"`
}

const (
	// jwksMaxAge is how long fetched keys are trusted: read again when
	// older, so a key Keycloak dropped stops being trusted.
	jwksMaxAge = 10 * time.Minute
	// jwksMinRefresh bounds the fetches: at most one in this long, whatever
	// the tokens name. A key Keycloak just rotated in is found once it
	// passed; a stream of made-up key ids, or a Keycloak that is down,
	// fetches nothing more (the same bound as SkyNotify's).
	jwksMinRefresh = 10 * time.Second
	// jwksMaxBody bounds what is read of Keycloak's answer.
	jwksMaxBody = 1 << 20
)

// JWKS is Keycloak's signing keys, fetched when a token names a key it does
// not hold or when they are old, at most once in jwksMinRefresh.
type JWKS struct {
	url    string
	client *http.Client
	now    func() time.Time
	mu     sync.Mutex
	keys   map[string]*rsa.PublicKey
	expiry time.Time
	// tried is when the last fetch ended, failed is whether it failed.
	tried  time.Time
	failed bool
}

func NewJWKS(url string) *JWKS {
	return &JWKS{
		url:    url,
		client: &http.Client{Timeout: 10 * time.Second, Transport: obs.Transport(nil)},
		now:    time.Now,
		keys:   map[string]*rsa.PublicKey{},
	}
}

func (j *JWKS) Verify(token string) error {
	parser := jwt.NewParser(jwt.WithValidMethods([]string{"RS256"}))
	_, err := parser.Parse(token, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		key, err := j.key(kid)
		if err != nil {
			return nil, err
		}
		return key, nil
	})
	return err
}

func (j *JWKS) key(kid string) (*rsa.PublicKey, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.now()
	key, ok := j.keys[kid]
	if ok && now.Before(j.expiry) {
		return key, nil
	}
	if !j.tried.IsZero() && now.Sub(j.tried) < jwksMinRefresh {
		if j.failed {
			return nil, errJWKSFetch
		}
		return nil, ErrInvalidToken
	}
	err := j.refreshLocked(now)
	// The gap counts from the end of the fetch: a Keycloak that hangs until
	// the client's timeout is not asked again by the request that waited.
	j.tried = j.now()
	if err != nil {
		j.failed = true
		return nil, err
	}
	j.failed = false
	key, ok = j.keys[kid]
	if !ok {
		return nil, ErrInvalidToken
	}
	return key, nil
}

var errJWKSFetch = errors.New("authn: jwks fetch failed")

func (j *JWKS) refreshLocked(now time.Time) error {
	resp, err := j.client.Get(j.url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errJWKSFetch
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, jwksMaxBody))
	if err != nil {
		return err
	}
	var doc jwksDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return err
	}
	next := map[string]*rsa.PublicKey{}
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || k.N == "" || k.E == "" {
			continue
		}
		pub, err := rsaPublic(k.N, k.E)
		if err != nil {
			continue
		}
		next[k.Kid] = pub
	}
	j.keys = next
	j.expiry = now.Add(jwksMaxAge)
	return nil
}

func rsaPublic(nB64, eB64 string) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(nB64)
	if err != nil {
		return nil, err
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(eB64)
	if err != nil {
		return nil, err
	}
	n := new(big.Int).SetBytes(nBytes)
	e := 0
	for _, b := range eBytes {
		e = e<<8 + int(b)
	}
	if n.Sign() <= 0 || e < 2 {
		return nil, ErrInvalidToken
	}
	return &rsa.PublicKey{N: n, E: e}, nil
}
