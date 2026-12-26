package news

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/qr"
	"github.com/skylab-kulubu/core-backend/internal/shorturl"
)

// The short link of a News (docs/news-workflow.md "Short link"): one link to
// its page that everyone who shares it uses, the channel told by the suffix
// (/ig, /wa). Any other link to the page is counted for the News too.

// ShortLinks reads and opens the News's short links (shorturl.Service).
type ShortLinks interface {
	NewsLink(ctx context.Context, newsID uuid.UUID) (shorturl.URL, error)
	OpenNewsLink(ctx context.Context, p authz.Principal, in shorturl.NewsLinkInput) (link shorturl.URL, opened bool, err error)
}

// ShortLink is the News's shared short link.
type ShortLink struct {
	Alias string `json:"alias" example:"bahar-senligi"`
	// ShortURL is the address people share; a channel's code goes after it.
	ShortURL string `json:"shortUrl" example:"https://skyl.app/bahar-senligi"`
	// URL is where it goes: the News's page, with utm_campaign alone.
	URL string `json:"url" example:"https://yildizskylab.com/haberler/bahar-senligi?utm_campaign=bahar-senligi"`
	// Channels are the codes that may go after ShortURL, always in this order.
	Channels []shorturl.Channel `json:"channels"`
}

func shortLinkOf(u shorturl.URL) ShortLink {
	return ShortLink{Alias: u.Alias, ShortURL: qr.ShortURL(u.Alias), URL: u.URL, Channels: shorturl.Channels()}
}

// ShortLink answers GET /v1/news/{id}/short-link: whoever reads the News
// sees its link, whoever opened it.
func (s *Service) ShortLink(ctx context.Context, p authz.Principal, id uuid.UUID) (ShortLink, error) {
	_, _, err := s.pageLink(ctx, p, id)
	if err != nil {
		return ShortLink{}, err
	}
	link, err := s.links.NewsLink(ctx, id)
	if errors.Is(err, shorturl.ErrNotFound) {
		return ShortLink{}, problem(404, CodeNoShortLink, "the News has no short link yet")
	}
	return shortLinkOf(link), err
}

// EnsureShortLink answers PUT /v1/news/{id}/short-link: the link there is, or
// a new one for a caller who may open short links; opened says which. A News
// off its page gets no new one.
func (s *Service) EnsureShortLink(ctx context.Context, p authz.Principal, id uuid.UUID) (link ShortLink, opened bool, err error) {
	n, target, err := s.pageLink(ctx, p, id)
	if err != nil {
		return ShortLink{}, false, err
	}
	u, err := s.links.NewsLink(ctx, id)
	if errors.Is(err, shorturl.ErrNotFound) {
		if !published(n) {
			return ShortLink{}, false, problem(409, CodeNotPublished, "the News is not published")
		}
		u, opened, err = s.links.OpenNewsLink(ctx, p, shorturl.NewsLinkInput{NewsID: id, Target: target, Alias: aliasOfSlug(n.recordSlug()), Label: n.Live.Title})
	}
	switch {
	case errors.Is(err, shorturl.ErrForbidden):
		return ShortLink{}, false, problem(403, CodeShortLinkNotAllowed, "the caller may not open short links")
	case errors.Is(err, shorturl.ErrNotFound):
		// Deleted since it was read.
		return ShortLink{}, false, ErrNotFound
	}
	return shortLinkOf(u), opened, err
}

// pageLink is the News the caller reads and the address its shared link goes
// to: its page, with the campaign the visits are told apart by.
func (s *Service) pageLink(ctx context.Context, p authz.Principal, id uuid.UUID) (News, string, error) {
	c := s.callerOf(p)
	n, _, err := s.read(ctx, c, id)
	if err != nil {
		return News{}, "", err
	}
	if n.Live == nil || n.recordSlug() == "" {
		return News{}, "", problem(409, CodeNotPublished, "the News is not published")
	}
	owner, err := s.ownerOf(ctx, c, n)
	if err != nil {
		return News{}, "", err
	}
	target := s.sharedTarget(owner, n, *n.Live)
	if target == "" || s.links == nil {
		return News{}, "", problem(409, CodeNoPage, "no site shows a page of the News")
	}
	return n, target, nil
}

// sharedTarget is where the News's shared link goes once v is published: its
// page, under the slug its record has; empty when no site shows one.
func (s *Service) sharedTarget(owner *identity.WorkspaceGroup, n News, v Version) string {
	slug := n.recordSlug()
	page := s.canonical(owner, n.Kind, v.Terms().Surfaces, slug)
	if page == "" || slug == "" {
		return ""
	}
	return page + "?utm_campaign=" + slug
}

// followPage takes the News's shared links to where its page is now, once
// inscribed has it there: a printed code stays good. A disabled one goes too,
// as it may be restored.
func followPage(ctx context.Context, tx pgx.Tx, newsID uuid.UUID, target string) error {
	_, err := tx.Exec(ctx, `UPDATE urls SET url = $2, updated_at = now() WHERE news_id = $1 AND url <> $2`, newsID, target)
	return err
}

// aliasOfSlug is the name the link would like: the slug, as much of it as a
// short link takes.
func aliasOfSlug(slug string) string {
	return strings.TrimRight(slug[:min(len(slug), 64)], "-")
}

// Pages finds the News an address is the page of (shorturl.NewsPages).
type Pages struct {
	Store    *PostgresStore
	Surfaces Surfaces
}

// NewsAt is the News whose page address is, nil when it is none's: what
// comes after the path (utm_*) does not matter.
func (p Pages) NewsAt(ctx context.Context, address string) (*uuid.UUID, error) {
	kind, slug, ok := p.Surfaces.pageAt(address)
	if !ok {
		return nil, nil
	}
	return p.Store.atPage(ctx, kind, slug)
}

// pageAt is the kind and the slug of the News page at address, whether or
// not there is such a News.
func (s Surfaces) pageAt(address string) (kind, slug string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Host == "" {
		return "", "", false
	}
	host := func(h string) string { return strings.TrimPrefix(strings.ToLower(h), "www.") }
	path := strings.TrimSuffix(u.Path, "/")
	for _, surface := range s {
		root, err := url.Parse(surface.URL)
		if err != nil || surface.URL == "" || host(root.Host) != host(u.Host) {
			continue
		}
		for kind, page := range surface.Paths {
			before, after, _ := strings.Cut(root.Path+page, "{slug}")
			slug, ok := strings.CutPrefix(path, before)
			if slug, ok2 := strings.CutSuffix(slug, after); ok && ok2 && slug != "" && !strings.Contains(slug, "/") {
				return kind, slug, true
			}
		}
	}
	return "", "", false
}

func (s *PostgresStore) atPage(ctx context.Context, kind, slug string) (*uuid.UUID, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT id FROM news WHERE (slug = $1 OR published_slug = $1) AND kind = $2`, slug, kind).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}
