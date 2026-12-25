// Package news is the News workflow's foundation (docs/news-workflow.md,
// ADR 0099): a club or Team News, its versions and its audit record, kept
// in core. inscribed's news collection stays the one published store; a
// draft never leaves core. Who writes a News is decided here, from what
// core reads from Keycloak with its own service account (the team
// workspace's reads, identity.TeamDelegation) and Privileged's answer
// (authz.TypeNews), never from the caller's token paths.
package news

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/skylab-kulubu/core-backend/config"
)

// ModeEnv switches the News routes: off (the default) or on; anything
// else stops startup.
const ModeEnv = "NEWS_WORKFLOW"

// Mode is NEWS_WORKFLOW.
type Mode string

const (
	// ModeOff serves none of the routes: each answers 404 and the
	// capabilities' news says off.
	ModeOff Mode = "off"
	// ModeOn serves them.
	ModeOn Mode = "on"
)

// ModeFromEnv reads ModeEnv: empty is off; a value that is neither off nor
// on is an error that names the variable, so a typo cannot open the routes.
func ModeFromEnv(getenv func(string) string) (Mode, error) {
	switch raw := strings.TrimSpace(getenv(ModeEnv)); raw {
	case "", string(ModeOff):
		return ModeOff, nil
	case string(ModeOn):
		return ModeOn, nil
	default:
		return "", fmt.Errorf("%s: %q is not %q or %q", ModeEnv, raw, ModeOff, ModeOn)
	}
}

// Surface is a place a News may appear (spec §5): the main site, a Team's
// or an event's site, SkyApp. inscribed's surfaces field holds the keys and
// the readers filter by them.
type Surface struct {
	// Key is the surface's name in the News (inscribed's surfaces).
	Key string `json:"key"`
	// Name is what the panel shows.
	Name string `json:"name"`
	// URL is the site's root and Paths its News pages under it by kind
	// (haber, duyuru), each with {slug}: the canonical address the
	// publisher writes. None for a surface whose site shows
	// no News page of its own (SkyApp; a site that is not ours or has no
	// News pages yet): such a surface is never canonical.
	URL   string            `json:"url,omitempty"`
	Paths map[string]string `json:"paths,omitempty"`
	// OwnerTeams are the Team codes whose News may target the surface: a
	// Team whose path names one of them (the Team, or a Team or area above
	// it), case aside. Everyone opens it to every author.
	OwnerTeams []string `json:"ownerTeams,omitempty"`
	// DefaultTeams are those of OwnerTeams whose site it is: their new
	// News targets it at once and it is their canonical page. For the
	// others it is only a surface they may choose (a Lab's News on an
	// event's site: AIRLAB on ARTLAB's; orchestrator 2026-12-02).
	DefaultTeams []string `json:"defaultTeams,omitempty"`
	Everyone     bool     `json:"everyone,omitempty"`
	// RevalidateURL is the address of the surface's site core tells about
	// a change (docs/news-workflow.md "Site revalidation"), under URL. Not
	// a secret: the secret that signs the message is RevalidateSecretEnv's.
	RevalidateURL string `json:"revalidateUrl,omitempty"`
}

// Surfaces is the register (config/news-surfaces.json), in its order.
type Surfaces []Surface

var surfaceKeyPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// LoadSurfaces reads the register carried in the binary. Core refuses to
// start when it returns an error.
func LoadSurfaces() (Surfaces, error) { return ParseSurfaces(config.NewsSurfaces) }

// ErrSurfacesInvalid is a register core cannot read.
var ErrSurfacesInvalid = errors.New("news-surfaces.json: invalid")

// ParseSurfaces reads and checks a register: unique keys of lower-case
// words, a name each, an absolute https root without query or fragment and
// a page path with {slug} (or neither), Team codes without "/".
func ParseSurfaces(data []byte) (Surfaces, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file struct {
		Surfaces []Surface `json:"surfaces"`
	}
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSurfacesInvalid, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: content after the register", ErrSurfacesInvalid)
	}
	if len(file.Surfaces) == 0 || len(file.Surfaces) > MaxSurfaces {
		return nil, fmt.Errorf("%w: 1 to %d surfaces", ErrSurfacesInvalid, MaxSurfaces)
	}
	seen := map[string]bool{}
	for i, s := range file.Surfaces {
		switch {
		case !surfaceKeyPattern.MatchString(s.Key) || len(s.Key) > 40:
			return nil, fmt.Errorf("%w: surface %d: key %q", ErrSurfacesInvalid, i+1, s.Key)
		case seen[s.Key]:
			return nil, fmt.Errorf("%w: %s named twice", ErrSurfacesInvalid, s.Key)
		case strings.TrimSpace(s.Name) == "":
			return nil, fmt.Errorf("%w: %s has no name", ErrSurfacesInvalid, s.Key)
		case (s.URL == "") != (len(s.Paths) == 0):
			return nil, fmt.Errorf("%w: %s: url and paths go together", ErrSurfacesInvalid, s.Key)
		case !s.Everyone && len(s.OwnerTeams) == 0:
			return nil, fmt.Errorf("%w: %s: no Team targets it", ErrSurfacesInvalid, s.Key)
		}
		seen[s.Key] = true
		if s.URL != "" {
			u, err := url.Parse(s.URL)
			if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
				strings.HasSuffix(s.URL, "/") {
				return nil, fmt.Errorf("%w: %s: url %q is not an https root", ErrSurfacesInvalid, s.Key, s.URL)
			}
			if len(s.Paths) != 2 {
				return nil, fmt.Errorf("%w: %s: paths names haber and duyuru", ErrSurfacesInvalid, s.Key)
			}
			for _, kind := range []string{KindHaber, KindDuyuru} {
				path := s.Paths[kind]
				if !strings.HasPrefix(path, "/") || strings.Count(path, "{slug}") != 1 {
					return nil, fmt.Errorf("%w: %s: the %s path %q needs one {slug}", ErrSurfacesInvalid, s.Key, kind, path)
				}
			}
		}
		if s.RevalidateURL != "" {
			u, err := url.Parse(s.RevalidateURL)
			if err != nil || s.URL == "" || !strings.HasPrefix(s.RevalidateURL, s.URL+"/") || u.RawQuery != "" || u.Fragment != "" {
				return nil, fmt.Errorf("%w: %s: revalidateUrl %q is not under the site's url", ErrSurfacesInvalid, s.Key, s.RevalidateURL)
			}
		}
		for _, code := range s.OwnerTeams {
			if strings.TrimSpace(code) == "" || strings.ContainsAny(code, "/ ") {
				return nil, fmt.Errorf("%w: %s: Team code %q", ErrSurfacesInvalid, s.Key, code)
			}
		}
		for _, code := range s.DefaultTeams {
			if !slices.ContainsFunc(s.OwnerTeams, func(owner string) bool { return strings.EqualFold(owner, code) }) {
				return nil, fmt.Errorf("%w: %s: default Team %q is not one of its Teams", ErrSurfacesInvalid, s.Key, code)
			}
		}
	}
	return Surfaces(file.Surfaces), nil
}

// Get is the surface key names.
func (s Surfaces) Get(key string) (Surface, bool) {
	i := slices.IndexFunc(s, func(x Surface) bool { return x.Key == key })
	if i < 0 {
		return Surface{}, false
	}
	return s[i], true
}

// Keys are every surface's key, in the register's order.
func (s Surfaces) Keys() []string {
	out := make([]string, 0, len(s))
	for _, x := range s {
		out = append(out, x.Key)
	}
	return out
}

// TeamSurfaces are the keys of the surfaces a Team's News may target,
// for the Team at path ("" is the club, which targets only the surfaces
// open to everyone): those open to everyone and those whose Team codes
// name the Team or a Group above it.
func (s Surfaces) TeamSurfaces(path string) []string {
	return s.matching(path, func(x Surface) []string { return x.OwnerTeams }, true)
}

// DefaultSurfaces are the keys a new News of the Team at path targets when
// its author names none (spec §5): those open to everyone and the Team's
// own sites (DefaultTeams); a site it may only choose is left out.
func (s Surfaces) DefaultSurfaces(path string) []string {
	return s.matching(path, func(x Surface) []string { return x.DefaultTeams }, true)
}

// OwnTeamSurfaces are the keys of the surfaces a Team's own site makes
// (its canonical pages): DefaultSurfaces without those open to everyone.
func (s Surfaces) OwnTeamSurfaces(path string) []string {
	return s.matching(path, func(x Surface) []string { return x.DefaultTeams }, false)
}

// matching are the keys of the surfaces whose codes name the Team at path
// or a Group above it, case aside, and those open to everyone when
// everyone.
func (s Surfaces) matching(path string, codes func(Surface) []string, everyone bool) []string {
	var segments []string
	for _, seg := range strings.Split(path, "/") {
		if seg != "" {
			segments = append(segments, seg)
		}
	}
	out := []string{}
	for _, x := range s {
		if everyone && x.Everyone || slices.ContainsFunc(codes(x), func(code string) bool {
			return slices.ContainsFunc(segments, func(seg string) bool { return strings.EqualFold(seg, code) })
		}) {
			out = append(out, x.Key)
		}
	}
	return out
}

// SurfaceRootsEnv overrides the roots of the surfaces with News pages, for
// an environment whose sites live elsewhere (the sandbox):
// "key=https://root,key=https://root". Unset, the register's own
// (production's) stand.
const SurfaceRootsEnv = "NEWS_SURFACE_ROOTS"

// WithRoots is s with the roots raw names (SurfaceRootsEnv): each key a
// surface with News pages, each root an https root as the register's. An
// error names the variable and the key, never stops at a typo silently.
func (s Surfaces) WithRoots(raw string) (Surfaces, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return s, nil
	}
	out := slices.Clone(s)
	for _, pair := range strings.Split(raw, ",") {
		key, root, ok := strings.Cut(strings.TrimSpace(pair), "=")
		key, root = strings.TrimSpace(key), strings.TrimSpace(root)
		i := slices.IndexFunc(out, func(x Surface) bool { return x.Key == key })
		if !ok || i < 0 {
			return nil, fmt.Errorf("%s: %q names no surface", SurfaceRootsEnv, key)
		}
		if out[i].URL == "" {
			return nil, fmt.Errorf("%s: %s has no News pages to move", SurfaceRootsEnv, key)
		}
		u, err := url.Parse(root)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			strings.HasSuffix(root, "/") {
			return nil, fmt.Errorf("%s: %s's root is not an https root", SurfaceRootsEnv, key)
		}
		// The site moves with its hook: a sandbox never tells production's.
		if out[i].RevalidateURL != "" {
			out[i].RevalidateURL = root + strings.TrimPrefix(out[i].RevalidateURL, out[i].URL)
		}
		out[i].URL = root
	}
	return out, nil
}

// The publisher's variables (docs/news-workflow.md "Publisher"):
// inscribed's internal base with its /cms prefix (as
// ACCOUNT_ERASURE_CMS_URL), and the core-news-publisher client's id and
// secret (an OpenBao reference in Dokploy, ADR-0049; rotated with the
// others, ADR-0050).
const (
	InscribedURLEnv          = "NEWS_INSCRIBED_URL"
	PublisherClientIDEnv     = "NEWS_PUBLISHER_CLIENT_ID"
	PublisherClientSecretEnv = "NEWS_PUBLISHER_CLIENT_SECRET"
	// DefaultPublisherClientID is the Keycloak client e-skylab-keycloak
	// reconciles.
	DefaultPublisherClientID = "core-news-publisher"
)

// PublisherConfig is where the publisher writes and who it is.
type PublisherConfig struct {
	BaseURL  string
	ClientID string
	// Secret reads the client secret for every token request; it is
	// never kept.
	Secret func() (string, error)
}

// PublisherConfigFromEnv reads the publisher's variables: nil while
// NEWS_INSCRIBED_URL is unset (no publisher: the jobs wait in the
// outbox). Set, the secret is required; an error names the variable,
// never its value.
func PublisherConfigFromEnv(getenv func(string) string) (*PublisherConfig, error) {
	raw := strings.TrimSpace(getenv(InscribedURLEnv))
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("%s must be an absolute http or https base URL without credentials, query or fragment", InscribedURLEnv)
	}
	out := &PublisherConfig{BaseURL: strings.TrimRight(raw, "/"), ClientID: strings.TrimSpace(getenv(PublisherClientIDEnv))}
	if out.ClientID == "" {
		out.ClientID = DefaultPublisherClientID
	}
	out.Secret = func() (string, error) {
		if secret := strings.TrimSpace(getenv(PublisherClientSecretEnv)); secret != "" {
			return secret, nil
		}
		return "", fmt.Errorf("%s is not set", PublisherClientSecretEnv)
	}
	// Startup only proves the secret is there; the value is not kept.
	if _, err := out.Secret(); err != nil {
		return nil, err
	}
	return out, nil
}
