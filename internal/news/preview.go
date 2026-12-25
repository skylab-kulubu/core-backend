package news

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// ClubAuthor is the byline of the club's own News (spec §4.1).
const ClubAuthor = "SKY LAB"

// Projection is a version as the readers would get it: what the
// publisher maps to inscribed's news record (spec §4.2). It
// names no person and carries none of the workflow's fields: the author
// is the owner Team's name, never someone's.
type Projection struct {
	NewsID        uuid.UUID         `json:"newsId"`
	VersionNumber int               `json:"versionNumber"`
	Kind          string            `json:"kind"`
	Slug          string            `json:"slug"`
	SlugFixed     bool              `json:"slugFixed"`
	Title         string            `json:"title"`
	Summary       string            `json:"summary"`
	Body          string            `json:"body"`
	Cover         *Cover            `json:"cover"`
	Gallery       []GalleryImage    `json:"gallery"`
	Attachments   []Attachment      `json:"attachments"`
	Links         []Link            `json:"links"`
	CTA           *CTA              `json:"cta"`
	Tags          []string          `json:"tags"`
	Author        string            `json:"author"`
	OwnerTeam     string            `json:"ownerTeam"`
	OwnerTeamName string            `json:"ownerTeamName"`
	RelatedTeams  []string          `json:"relatedTeams"`
	EventID       *uuid.UUID        `json:"eventId"`
	SeasonID      *uuid.UUID        `json:"seasonId"`
	SeasonName    string            `json:"seasonName,omitempty"`
	FormURL       *string           `json:"formUrl"`
	Surfaces      []ProjectedTarget `json:"surfaces"`
	CanonicalURL  string            `json:"canonicalUrl"`
	PublishAt     *time.Time        `json:"publishAt"`
	ExpiresAt     *time.Time        `json:"expiresAt"`
	FeaturedUntil *time.Time        `json:"featuredUntil"`
	SEO           *SEO              `json:"seo"`
	Credits       string            `json:"credits"`
}

// ProjectedTarget is a surface as a preview names it.
type ProjectedTarget struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

// The versions a preview shows (?version=).
const (
	PreviewLatest  = "latest"
	PreviewDraft   = "draft"
	PreviewPending = "pending"
	PreviewLive    = "live"
)

// Preview answers GET /v1/news/{id}/preview: a version as its readers
// would see it, for whoever reads the News. The slug is the News's fixed
// one, else the one its title would get now.
func (s *Service) Preview(ctx context.Context, p authz.Principal, id uuid.UUID, which string) (Projection, error) {
	c := s.callerOf(p)
	n, _, err := s.read(ctx, c, id)
	if err != nil {
		return Projection{}, err
	}
	v, err := versionOf(n, which)
	if err != nil {
		return Projection{}, err
	}
	return s.project(ctx, c, n, *v)
}

// versionOf is the version ?version= names: ErrNotFound when n has none.
func versionOf(n News, which string) (*Version, error) {
	var v *Version
	switch which {
	case "", PreviewLatest:
		v = n.Latest()
	case PreviewDraft:
		v = n.Draft
	case PreviewPending:
		v = n.Pending
	case PreviewLive:
		v = n.Live
	default:
		return nil, fieldProblem(400, "invalid_query", "version", "version is latest, draft, pending or live")
	}
	if v == nil {
		return nil, ErrNotFound
	}
	return v, nil
}

// project is v as its readers would get it: with YK's terms (its surfaces,
// its time, its featuring) in place of what it asked for, the owner and
// related Teams by code and name as Keycloak names them now, the Season by
// name, the slug (the News's fixed one, else the one its title would get
// now) and the canonical address. The publisher writes it (record).
func (s *Service) project(ctx context.Context, c *caller, n News, v Version) (Projection, error) {
	v.Content = v.Terms()
	var owner *identity.WorkspaceGroup
	if n.OwnerTeamID != nil {
		g, found, err := c.team(ctx, *n.OwnerTeamID)
		if err != nil {
			return Projection{}, err
		}
		if found {
			owner = &g
		}
	}
	out := Projection{NewsID: n.ID, VersionNumber: v.Number, Kind: n.Kind, Title: v.Title, Summary: v.Summary,
		Body: n.removed.body(v.Body), Cover: v.Cover, Gallery: v.Gallery, Attachments: v.Attachments, Links: v.Links,
		CTA: v.CTA, Tags: v.Tags, Author: ClubAuthor, EventID: v.EventID, SeasonID: v.SeasonID, FormURL: v.FormURL,
		PublishAt: v.PublishAt, ExpiresAt: v.ExpiresAt, FeaturedUntil: v.FeaturedUntil, SEO: v.SEO, Credits: v.Credits,
		RelatedTeams: []string{}, Surfaces: []ProjectedTarget{}}
	if owner != nil {
		out.OwnerTeam, out.OwnerTeamName = owner.Code, teamName(*owner)
		out.Author = out.OwnerTeamName
	}
	for _, rid := range v.RelatedTeamIDs {
		if g, found, err := c.team(ctx, rid); err != nil {
			return Projection{}, err
		} else if found {
			out.RelatedTeams = append(out.RelatedTeams, g.Code)
		}
	}
	if v.SeasonID != nil {
		switch found, err := s.seasons.Get(ctx, *v.SeasonID); {
		case err == nil:
			out.SeasonName = found.Name
		case !errors.Is(err, season.ErrNotFound):
			return Projection{}, err
		}
	}
	var err error
	if n.Slug != nil {
		out.Slug, out.SlugFixed = *n.Slug, true
	} else if out.Slug, err = s.candidateSlug(ctx, v.Title); err != nil {
		return Projection{}, err
	}
	for _, key := range v.Surfaces {
		if surface, ok := s.surfaces.Get(key); ok {
			out.Surfaces = append(out.Surfaces, ProjectedTarget{Key: key, Name: surface.Name, URL: surface.URL})
		}
	}
	out.CanonicalURL = s.canonical(owner, n.Kind, v.Surfaces, out.Slug)
	return out, nil
}

// teamName is a Team's byline (spec §4.1): "AIRLAB · Yapay Zekâ", its
// code and its Turkish name, or its code alone.
func teamName(g identity.WorkspaceGroup) string {
	name := strings.TrimSpace(g.DisplayName.TR)
	if name == "" {
		name = strings.TrimSpace(g.DisplayName.EN)
	}
	if name == "" || strings.EqualFold(name, g.Code) {
		return g.Code
	}
	return g.Code + " · " + name
}

// canonical is the News page's address (spec §4.5): the owner Team's own
// site when the News targets it and the site has News pages, else the main
// site when targeted, else none. The page path follows the kind
// (/haberler/…, /duyurular/…).
func (s *Service) canonical(owner *identity.WorkspaceGroup, kind string, targets []string, slug string) string {
	var own []string
	if owner != nil {
		own = s.surfaces.OwnTeamSurfaces(owner.Path)
	}
	page := func(key string) string {
		x, ok := s.surfaces.Get(key)
		if !ok || x.URL == "" || x.Paths[kind] == "" {
			return ""
		}
		return x.URL + strings.Replace(x.Paths[kind], "{slug}", slug, 1)
	}
	for _, key := range targets {
		if slices.Contains(own, key) {
			if address := page(key); address != "" {
				return address
			}
		}
	}
	for _, key := range targets {
		if x, _ := s.surfaces.Get(key); x.Everyone {
			if address := page(key); address != "" {
				return address
			}
		}
	}
	return ""
}

// candidateSlug is the slug title would get now: Slugify, made unique with
// -2, -3, … against the slugs core keeps (the workflow fixes it at the first approval).
func (s *Service) candidateSlug(ctx context.Context, title string) (string, error) {
	base := Slugify(title)
	slug := base
	for i := 2; ; i++ {
		taken, err := s.store.SlugTaken(ctx, slug)
		if err != nil || !taken {
			return slug, err
		}
		suffix := "-" + itoa(i)
		cut := base
		if len(cut)+len(suffix) > MaxSlug {
			cut = strings.TrimRight(cut[:MaxSlug-len(suffix)], "-")
		}
		slug = cut + suffix
	}
}

func itoa(i int) string {
	const digits = "0123456789"
	if i < 10 {
		return digits[i : i+1]
	}
	return itoa(i/10) + digits[i%10:i%10+1]
}

// Capabilities is the capabilities' news field (spec §6.1): the switch,
// the Teams whose News the caller writes and reviews, whether they approve
// and manage, and the surfaces they may target. A hint for the panel's
// menu: every request is decided again.
type Capabilities struct {
	Mode          Mode              `json:"mode"`
	WritableTeams []WritableTeam    `json:"writableTeams"`
	ReviewTeams   []TeamRef         `json:"reviewTeams"`
	CanApprove    bool              `json:"canApprove"`
	CanManage     bool              `json:"canManage"`
	CanReadAll    bool              `json:"canReadAll"`
	Surfaces      []ProjectedTarget `json:"surfaces"`
	Email         MailCapabilities  `json:"email"`
	// RequestableSurfaces are the Teams' sites a News may ask for: one
	// outside its owner Team's own surfaces (WritableTeams) waits for that
	// site's Leaders.
	RequestableSurfaces []ProjectedTarget `json:"requestableSurfaces"`
	// Sites are the Teams' sites the caller answers for: they accept what
	// asks for them and take News off them.
	Sites []ProjectedTarget `json:"sites"`
}

// WritableTeam is a Team the caller writes News for, and on what basis:
// leader, or member (the Team lets its members write).
type WritableTeam struct {
	TeamRef
	Basis string `json:"basis"`
	// Surfaces are the keys the Team's News targets without asking.
	Surfaces []string `json:"surfaces"`
}

// CapabilitiesFor never fails: Teams that cannot be read answer none, and
// err says so for the log.
func (s *Service) CapabilitiesFor(ctx context.Context, p authz.Principal) (Capabilities, error) {
	out := Capabilities{Mode: s.mode, WritableTeams: []WritableTeam{}, ReviewTeams: []TeamRef{}, Surfaces: []ProjectedTarget{},
		RequestableSurfaces: []ProjectedTarget{}, Sites: []ProjectedTarget{}}
	if !s.Enabled() {
		return out, nil
	}
	out.Email = s.mailCapabilities()
	c := s.callerOf(p)
	if !c.person {
		return out, nil
	}
	out.CanApprove, out.CanManage, out.CanReadAll = c.approve, c.manage, c.readAll
	if out.Email.Enabled && c.choosesAny() {
		switch year, err := s.currentYear(ctx); {
		case err == nil:
			out.Email.YearMembers = &year
		case errors.Is(err, ErrUnavailable):
			s.logf("news: the membership year is not read: %v", err)
		}
	}
	keys := map[string]bool{}
	if c.manage {
		for _, k := range s.surfaces.Keys() {
			keys[k] = true
		}
	}
	var err error
	{
		var teams []identity.PersonTeam
		teams, err = s.dir.PersonTeams(ctx, c.id)
		if err != nil {
			err = unavailable(err)
		}
		for _, t := range teams {
			id, perr := uuid.Parse(t.ID)
			if perr != nil {
				continue
			}
			g, found, terr := c.team(ctx, id)
			if terr != nil {
				err = terr
				break
			}
			if !found {
				continue
			}
			a, aerr := c.teamAccess(ctx, g)
			if aerr != nil {
				err = aerr
				break
			}
			basis := ""
			switch {
			case a.Leader:
				basis = BasisLeader
				out.ReviewTeams = append(out.ReviewTeams, *refOf(g))
			case a.Member && a.MembersWrite:
				basis = BasisMember
			}
			if basis == "" {
				continue
			}
			own := s.surfaces.TeamSurfaces(g.Path)
			out.WritableTeams = append(out.WritableTeams, WritableTeam{TeamRef: *refOf(g), Basis: basis, Surfaces: own})
			for _, k := range own {
				keys[k] = true
			}
		}
	}
	if c.manage || len(out.WritableTeams) > 0 {
		for _, k := range s.surfaces.TeamSurfaces("") {
			keys[k] = true
		}
	}
	for _, x := range s.surfaces {
		if keys[x.Key] {
			out.Surfaces = append(out.Surfaces, ProjectedTarget{Key: x.Key, Name: x.Name, URL: x.URL})
		}
	}
	return out, errors.Join(err, s.siteCapabilities(ctx, c, &out))
}
