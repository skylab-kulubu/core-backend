// Package newsnotice sends the News workflow's notices through SkyNotify
// (docs/news-workflow.md "Notices"): it reads who a Team's Leaders and the
// approvers are when a notice goes, and tells each person by their subject.
package newsnotice

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"golang.org/x/sync/errgroup"
)

const (
	// maxItems is how many News one notice names; its Count is all of them.
	maxItems = 20
	// reads is how many people are read at once.
	reads = 6

	queuePath  = "/news/queue"
	healthPath = "/news/health"
	newsPath   = "/news"
)

// Records reads what the notices speak of (news.PostgresStore).
type Records interface {
	NoticeNews(ctx context.Context, items []news.NoticeItem) ([]*news.NoticeNews, error)
}

// Mailer posts a notice to one person (mail.SkyNotify).
type Mailer interface {
	NewsNotice(ctx context.Context, typ, key string, person uuid.UUID, vars map[string]any) error
}

// Directory is what is read of Keycloak (identity.Directory).
type Directory interface {
	teammail.RosterDirectory
	ClientRoleHolders(ctx context.Context, clientID, role string) ([]identity.Group, []identity.Person, error)
}

// People reads whether a person can be written to (teammail.DirectoryPeople).
type People interface {
	Recipient(ctx context.Context, id uuid.UUID) (teammail.Recipient, teammail.SkipReason, error)
}

// Principals reads a person's rights as they are now (identity.Service).
type Principals interface {
	PrincipalFor(ctx context.Context, id uuid.UUID) (authz.Principal, error)
}

// Sender is the News workflow's Notifier.
type Sender struct {
	Records    Records
	Mailer     Mailer
	Directory  Directory
	People     People
	Principals Principals
	Authz      authz.Authorizer
	// LeaderSubgroups name a Team's Leader groups; PrivilegedRoots are the
	// Privileged Groups, among whose members approvers are looked for.
	LeaderSubgroups, PrivilegedRoots []string
	// PanelURL is the panel's origin, empty for a notice without a link.
	PanelURL string
	Logf     func(string, ...any)
}

// Item is one News of a notice, as its template reads it.
type Item struct {
	Title string
	// NewsKind is duyuru or haber.
	NewsKind string
	// TeamName is the owner Team's, empty for the club's.
	TeamName string
	// Change is what happened to it (docs/news-workflow.md "Notices").
	Change string
	URL    string `json:"Url"`
}

// NewsNotice tells b's audience what still holds of it.
func (s *Sender) NewsNotice(ctx context.Context, key string, b news.NoticeBatch) error {
	records, err := s.Records.NoticeNews(ctx, b.Items)
	if err != nil {
		return err
	}
	type told struct {
		item news.NoticeItem
		news *news.NoticeNews
	}
	var items []told
	for i, n := range records {
		if n != nil && holds(b, b.Items[i], n) {
			items = append(items, told{b.Items[i], n})
		}
	}
	if len(items) == 0 {
		return news.ErrNothingToTell
	}
	people, err := s.audience(ctx, b)
	if err != nil {
		return err
	}
	teams := map[uuid.UUID]string{}
	sent, refused := 0, 0
	var failed error
	for _, person := range people {
		var theirs []Item
		count := 0
		for _, t := range items {
			// Nobody is asked to look at what they submitted themselves,
			// nor reminded of it, but for their other Team's site.
			site := t.item.Decision == news.NoticeForSite
			if asks(b.Kind) && !site && t.news.SubmittedBy != nil && *t.news.SubmittedBy == person {
				continue
			}
			if count++; count > maxItems {
				continue
			}
			team, err := s.teamName(ctx, teams, t.news.OwnerID)
			if err != nil {
				return err
			}
			change := t.item.Decision
			if b.Kind == news.NoticeReminder {
				change = t.news.Waiting
			}
			page := newsPath + "/" + t.item.NewsID.String()
			if site {
				// A site's Leaders do not read the News itself.
				page = queuePath
			}
			theirs = append(theirs, Item{Title: t.news.Title, NewsKind: t.news.Kind, TeamName: team, Change: change, URL: s.link(page)})
		}
		if count == 0 {
			continue
		}
		vars := map[string]any{
			"Title": theirs[0].Title, "NewsKind": theirs[0].NewsKind, "TeamName": theirs[0].TeamName,
			"Decision": theirs[0].Change, "Late": "", "Live": "", "Audience": b.Audience, "Count": count, "Items": theirs, "Url": s.url(b.Kind, theirs),
		}
		if b.Items[0].Late {
			vars["Late"] = "yes"
		}
		// Live is said of an approval alone: a site's removal speaks of a
		// version that went out too.
		if b.Kind == news.NoticeDecided && theirs[0].Change == news.EventApproved && items[0].news.Live {
			vars["Live"] = "yes"
		}
		err := s.Mailer.NewsNotice(ctx, b.Template, key+":"+person.String()+":v1", person, vars)
		var answer *mail.SendError
		switch {
		case err == nil, errors.As(err, &answer) && answer.KeyReused():
			// Key reused: an earlier try went and its answer was lost; a
			// title or a name differs since.
			sent++
		case errors.As(err, &answer) && answer.Permanent():
			refused++
		default:
			// The others are still told; every key is tried again.
			failed = err
		}
	}
	switch {
	case failed != nil:
		return failed
	case refused > 0 && sent == 0:
		return news.ErrNoticeRefused
	case refused > 0:
		s.Logf("news: notice %s refused by Notify for %d of %d people", b.Template, refused, sent+refused)
	case sent == 0:
		return news.ErrNothingToTell
	}
	return nil
}

// asks: the notice asks its audience to decide, the first time or again.
func asks(kind string) bool {
	return kind == news.NoticeReviewRequested || kind == news.NoticeApprovalRequested || kind == news.NoticeReminder
}

// holds: what item of b says of n is still so. A version decided, withdrawn or
// passed on since is not asked about any more; the rest tell of what happened.
func holds(b news.NoticeBatch, item news.NoticeItem, n *news.NoticeNews) bool {
	if !asks(b.Kind) {
		return true
	}
	if b.Audience == news.AudienceLeaders && item.Decision == news.NoticeForSite {
		return n.Waiting == news.StateInReview
	}
	if b.Audience == news.AudienceLeaders {
		return n.Waiting == news.StateLeaderReview
	}
	return n.Waiting == news.StateInReview || b.Kind == news.NoticeReminder && n.Waiting == news.StateLeaderReview
}

func (s *Sender) link(p string) string {
	if s.PanelURL == "" {
		return ""
	}
	return strings.TrimRight(s.PanelURL, "/") + p
}

// url is where the notice leads: the one News, else its kind's page.
func (s *Sender) url(kind string, items []Item) string {
	switch {
	case len(items) == 1:
		return items[0].URL
	case kind == news.NoticeSyncFailing || kind == news.NoticeSyncDrift:
		return s.link(healthPath)
	case kind == news.NoticeRestricted || kind == news.NoticeMailFailed:
		return s.link(newsPath)
	}
	return s.link(queuePath)
}

func (s *Sender) teamName(ctx context.Context, known map[uuid.UUID]string, id *uuid.UUID) (string, error) {
	if id == nil {
		return "", nil
	}
	if name, ok := known[*id]; ok {
		return name, nil
	}
	name := ""
	group, err := s.Directory.GetGroup(ctx, id.String())
	switch {
	case err == nil:
		name = teammail.GroupName(group)
	case !errors.Is(err, identity.ErrNotFound):
		return "", err
	}
	known[*id] = name
	return name, nil
}

// audience are the people b goes to now. A Team's Leaders are those of the
// nearest Team, from it up, with one who can be written to; without any, the
// approvers, who may decide there too.
func (s *Sender) audience(ctx context.Context, b news.NoticeBatch) ([]uuid.UUID, error) {
	switch b.Audience {
	case news.AudiencePerson:
		if b.PersonID == nil {
			return nil, nil
		}
		return s.reachable(ctx, []uuid.UUID{*b.PersonID}, nil)
	case news.AudienceLeaders:
		leaders, err := s.leaders(ctx, b.TeamID)
		if err != nil || len(leaders) > 0 {
			return leaders, err
		}
	}
	return s.approvers(ctx)
}

func (s *Sender) leaders(ctx context.Context, team *uuid.UUID) ([]uuid.UUID, error) {
	if team == nil {
		return nil, nil
	}
	group, err := s.Directory.GetGroup(ctx, team.String())
	if errors.Is(err, identity.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for at := group.Path; ; at = path.Dir(at) {
		if _, ok := teammail.TeamOf(at, s.PrivilegedRoots); !ok {
			return nil, nil
		}
		var ids []uuid.UUID
		for _, sub := range s.LeaderSubgroups {
			g, err := s.Directory.GetGroup(ctx, at+"/"+sub)
			if errors.Is(err, identity.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			members, err := s.Directory.Members(ctx, g.ID)
			if err != nil {
				return nil, err
			}
			for _, m := range members {
				ids = append(ids, m.ID)
			}
		}
		if ids, err = s.reachable(ctx, ids, nil); err != nil || len(ids) > 0 {
			return ids, err
		}
	}
}

// approvers are the people core lets approve a News now: looked for among the
// role's holders and the Privileged Groups, and each decided on by their own
// rights, as their request would be.
func (s *Sender) approvers(ctx context.Context) ([]uuid.UUID, error) {
	groups, direct, err := s.Directory.ClientRoleHolders(ctx, authn.ResourceAudience, authz.RoleNewsApprove)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, p := range direct {
		ids = append(ids, p.ID)
	}
	paths := slices.Clone(s.PrivilegedRoots)
	for _, g := range groups {
		paths = append(paths, g.Path)
	}
	slices.Sort(paths)
	for _, p := range slices.Compact(paths) {
		members, err := teammail.DirectoryRosters{Directory: s.Directory}.MemberIDs(ctx, p)
		if err != nil {
			return nil, err
		}
		ids = append(ids, members...)
	}
	return s.reachable(ctx, ids, func(ctx context.Context, id uuid.UUID) (bool, error) {
		p, err := s.Principals.PrincipalFor(ctx, id)
		if errors.Is(err, identity.ErrForbidden) {
			return false, nil
		}
		return err == nil && s.Authz.Allow(p, authz.Resource{Type: authz.TypeNews}, authz.Approve), err
	})
}

// reachable are those of ids who can be written to and whom may, when set,
// lets through; each once, in their order.
func (s *Sender) reachable(ctx context.Context, ids []uuid.UUID, may func(context.Context, uuid.UUID) (bool, error)) ([]uuid.UUID, error) {
	var once []uuid.UUID
	for _, id := range ids {
		if id != uuid.Nil && !slices.Contains(once, id) {
			once = append(once, id)
		}
	}
	keep := make([]bool, len(once))
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(reads)
	for i, id := range once {
		group.Go(func() error {
			to, skip, err := s.People.Recipient(ctx, id)
			if err != nil || skip != "" || to.ServiceAccount {
				return err
			}
			if keep[i] = may == nil; may != nil {
				keep[i], err = may(ctx, id)
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	var out []uuid.UUID
	for i, id := range once {
		if keep[i] {
			out = append(out, id)
		}
	}
	return out, nil
}
