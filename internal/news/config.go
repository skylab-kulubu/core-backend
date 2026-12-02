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
	// publisher writes (ticket 10). None for a surface whose site shows
	// no News page of its own (SkyApp; a site that is not ours or has no
	// News pages yet): such a surface is never canonical.
	URL   string            `json:"url,omitempty"`
	Paths map[string]string `json:"paths,omitempty"`
	// OwnerTeams are the Team codes whose News may target the surface: a
	// Team whose path names one of them (the Team, or a Team or area above
	// it), case aside. Everyone opens it to every author.
	OwnerTeams []string `json:"ownerTeams,omitempty"`
	Everyone   bool     `json:"everyone,omitempty"`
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
		for _, code := range s.OwnerTeams {
			if strings.TrimSpace(code) == "" || strings.ContainsAny(code, "/ ") {
				return nil, fmt.Errorf("%w: %s: Team code %q", ErrSurfacesInvalid, s.Key, code)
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
	var segments []string
	for _, seg := range strings.Split(path, "/") {
		if seg != "" {
			segments = append(segments, seg)
		}
	}
	out := []string{}
	for _, x := range s {
		if x.Everyone || slices.ContainsFunc(x.OwnerTeams, func(code string) bool {
			return slices.ContainsFunc(segments, func(seg string) bool { return strings.EqualFold(seg, code) })
		}) {
			out = append(out, x.Key)
		}
	}
	return out
}

// OwnTeamSurfaces are the keys of the surfaces a Team's own site makes:
// TeamSurfaces without those open to everyone.
func (s Surfaces) OwnTeamSurfaces(path string) []string {
	out := []string{}
	for _, key := range s.TeamSurfaces(path) {
		if x, _ := s.Get(key); !x.Everyone {
			out = append(out, key)
		}
	}
	return out
}
