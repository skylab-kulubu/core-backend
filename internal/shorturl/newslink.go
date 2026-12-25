package shorturl

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// The short links of a News (docs/news-workflow.md "Short link"). One is
// shared by everyone and managed by the News (URL.NewsID), as a form's is by
// its form. Any link whose target is the News's page is bound to it
// (URL.PageNewsID), whoever made it, and its clicks are counted for the News,
// for as long as the News is kept.

// NewsPages says which News an address is the page of (news.Pages); nil,
// none.
type NewsPages interface {
	NewsAt(ctx context.Context, address string) (*uuid.UUID, error)
}

// Option is an optional part of the service.
type Option func(*service)

// WithNewsPages binds the links to the News whose page they open. Without it
// no link is bound.
func WithNewsPages(pages NewsPages) Option {
	return func(s *service) { s.pages = pages }
}

func (s *service) newsAt(ctx context.Context, target string) (*uuid.UUID, error) {
	if s.pages == nil {
		return nil, nil
	}
	return s.pages.NewsAt(ctx, target)
}

// NewsLinkInput is the shared link of a News: Target its page with the
// campaign and no channel (the channel comes with the link's suffix), Alias
// the name it would like.
type NewsLinkInput struct {
	NewsID uuid.UUID
	Target string
	Alias  string
	Label  string
}

// newsLinkTries is how often a name taken meanwhile is replaced by the next.
const newsLinkTries = 3

// NewsLink is the News's shared link; ErrNotFound when it has none. The
// caller may read the News: that is all it takes.
func (s *service) NewsLink(ctx context.Context, newsID uuid.UUID) (URL, error) {
	return s.store.GetByNews(ctx, newsID)
}

// OpenNewsLink opens the News's shared link for p, who may open short links
// and read the News. Asked twice at once it opens one, and answers it to
// both; opened says whether this call did.
func (s *service) OpenNewsLink(ctx context.Context, p authz.Principal, in NewsLinkInput) (link URL, opened bool, err error) {
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeURL}, authz.Create) {
		return URL{}, false, ErrForbidden
	}
	for range newsLinkTries {
		var alias string
		if alias, err = s.readableAlias(ctx, in.Alias, uuid.Nil); err != nil {
			return URL{}, false, err
		}
		news := in.NewsID
		link, opened, err = s.store.OpenNewsLink(ctx, URL{Alias: alias, URL: in.Target, NewsID: &news, PageNewsID: &news, Label: cleanLabel(in.Label), CreatedBy: principalID(p)})
		if !errors.Is(err, ErrConflict) {
			break
		}
	}
	return link, opened, err
}

// newsClick is what one click adds to its News's day (news_click_days): no
// person, address or browser. A click is a click, a link preview's or a
// crawler's is automated and nothing else.
type newsClick struct {
	Day, Source              string
	Clicks, Scans, Automated int
}

// clubZone is the zone the days are counted in (LinkStatsTimeZone).
var clubZone = sync.OnceValue(func() *time.Location {
	loc, err := time.LoadLocation(LinkStatsTimeZone)
	if err != nil {
		return time.UTC
	}
	return loc
})

func newsClickOf(target string, h Hit) newsClick {
	c := newsClick{Day: h.CreatedAt.In(clubZone()).Format(time.DateOnly), Source: clickedOn(target, h.UTM.Source)}
	switch {
	case DeviceOf(h.UserAgent) == DeviceBot:
		c.Automated = 1
	case h.scanned():
		c.Clicks, c.Scans = 1, 1
	default:
		c.Clicks = 1
	}
	return c
}

// clickedOn is the channel of a click: its own, else the one written into
// the target (a link made for Instagram).
func clickedOn(target, source string) string {
	if source = KeptSource(source); source != "" {
		return source
	}
	u, err := url.Parse(target)
	if err != nil {
		return ""
	}
	return KeptSource(u.Query().Get("utm_source"))
}
