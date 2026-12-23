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
)

// Another Team's site (docs/news-workflow.md "Another Team's site"): a
// version may ask for a site its owner Team may not choose by itself. The
// site's Leaders answer while it waits for YK; YK approves it only with the
// sites that said yes, and the site's Leaders may take any News off their
// own site later, without approval.

// The states of a SurfaceRequest.
const (
	RequestWaiting  = "waiting"
	RequestAccepted = "accepted"
	RequestDeclined = "declined"
	// RequestDropped: not accepted, or its Team gone, when YK approved the
	// version without it.
	RequestDropped = "dropped"
	// RequestRemoved: the site's Leader took the approved version off the
	// site before it was published.
	RequestRemoved = "removed"
)

// The audit rows of another Team's site; surfaces names the sites.
const (
	EventSurfaceRequested = "surface_requested"
	EventSurfaceAccepted  = "surface_accepted"
	EventSurfaceDeclined  = "surface_declined"
	EventSurfaceDropped   = "surface_dropped"
	// EventSurfaceRemoved: a News left one site: from the live version (a
	// narrowing) or from an approved one waiting for its time.
	EventSurfaceRemoved = "surface_removed"
)

const (
	// CodeSiteNotAllowed: the site is another Team's.
	CodeSiteNotAllowed = "news_site_not_allowed"
	// CodeSurfaceNotAccepted: no surface of the version was accepted.
	CodeSurfaceNotAccepted = "news_surface_not_accepted"
	// WarnSurfacesDropped: YK's approval left out sites (count) whose
	// Leaders did not accept.
	WarnSurfacesDropped = "news_surfaces_dropped"
)

// NoticeForSite is the decision of a review_requested or reminder notice that
// asks a site's Leaders instead of the owner Team's.
const NoticeForSite = "site"

// SurfaceRequest is a site a version asks for and its Team's answer.
type SurfaceRequest struct {
	Surface string     `json:"surface"`
	State   string     `json:"state"`
	AskedAt time.Time  `json:"askedAt"`
	TeamID  *uuid.UUID `json:"teamId,omitempty"`
	// DecidedBy, DecidedAt and Note are the last answer's.
	DecidedBy *uuid.UUID `json:"decidedBy,omitempty"`
	DecidedAt *time.Time `json:"decidedAt,omitempty"`
	Note      *string    `json:"note,omitempty"`
}

func requestOf(list []SurfaceRequest, key string) (SurfaceRequest, bool) {
	i := slices.IndexFunc(list, func(r SurfaceRequest) bool { return r.Surface == key })
	if i < 0 {
		return SurfaceRequest{}, false
	}
	return list[i], true
}

// withoutRemoved are the keys the site's Leaders did not take off.
func withoutRemoved(keys []string, requests []SurfaceRequest) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool {
		r, ok := requestOf(requests, key)
		return ok && r.State == RequestRemoved
	})
}

// site reports whether x is a Team's own site, whose Team can be asked.
func (x Surface) site() bool { return !x.Everyone && len(x.DefaultTeams) > 0 }

// siteTeam is the Team whose site key is, as Keycloak has it now: found
// false when the key left the register or its Team was closed.
func (s *Service) siteTeam(ctx context.Context, c *caller, key string) (identity.WorkspaceGroup, bool, error) {
	x, ok := s.surfaces.Get(key)
	if !ok || !x.site() {
		return identity.WorkspaceGroup{}, false, nil
	}
	for _, code := range x.DefaultTeams {
		raw, err := s.dir.TeamWithCode(ctx, code)
		if errors.Is(err, identity.ErrNotFound) {
			continue
		}
		if err != nil {
			return identity.WorkspaceGroup{}, false, unavailable(err)
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		if g, found, err := c.team(ctx, id); err != nil || found {
			return g, found, err
		}
	}
	return identity.WorkspaceGroup{}, false, nil
}

// leadsSite is the audit row's who for a Leader of the site's Team or of one
// above it; nil when the caller is none.
func (s *Service) leadsSite(ctx context.Context, c *caller, key string) (*Event, error) {
	if !c.person {
		return nil, nil
	}
	g, found, err := s.siteTeam(ctx, c, key)
	if err != nil || !found {
		return nil, err
	}
	a, err := c.teamAccess(ctx, g)
	if err != nil || !a.Leader {
		return nil, err
	}
	return &Event{ActorID: &c.id, ActorBasis: BasisLeader, ActorViaGroupID: a.LeaderVia}, nil
}

// siteActor decides who answers for the site key: its Leaders, else YK and
// ADMIN (news:manage, news:approve) in their place. 403 for anyone else.
func (s *Service) siteActor(ctx context.Context, c *caller, key string) (Event, error) {
	x, ok := s.surfaces.Get(key)
	if !ok || !x.site() {
		return Event{}, ErrNotFound
	}
	ev, err := s.leadsSite(ctx, c, key)
	switch {
	case err != nil:
		return Event{}, err
	case ev != nil:
		return *ev, nil
	case c.manage:
		return Event{ActorID: &c.id, ActorBasis: BasisManager}, nil
	case c.approve:
		return approver(c), nil
	}
	return Event{}, problem(403, CodeSiteNotAllowed, "the site is another Team's: its Leaders and YK decide what it shows")
}

// sitesOf are the sites the caller answers for: every one for YK and ADMIN,
// else those whose Team they lead, as siteActor decides each.
func (s *Service) sitesOf(ctx context.Context, c *caller) ([]Surface, error) {
	out := []Surface{}
	for _, x := range s.surfaces {
		if !x.site() {
			continue
		}
		if !c.manage && !c.approve {
			ev, err := s.leadsSite(ctx, c, x.Key)
			if err != nil {
				return nil, err
			}
			if ev == nil {
				continue
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// siteAsk is what a submission knows of a site its version asks for, read
// before the record is locked. Team is nil when the site has no Team now;
// leader is set when the caller leads it.
type siteAsk struct {
	surface string
	team    *uuid.UUID
	leader  *Event
}

// siteAsks are the sites of v its owner Team may not choose by itself. None
// for news:manage submitting: YK and ADMIN target every surface.
func (s *Service) siteAsks(ctx context.Context, c *caller, n News, v *Version) ([]siteAsk, error) {
	if v == nil {
		return nil, nil
	}
	owner, err := s.ownerOf(ctx, c, n)
	if err != nil {
		return nil, err
	}
	path := ""
	if owner != nil {
		path = owner.Path
	}
	own := s.surfaces.TeamSurfaces(path)
	var out []siteAsk
	for _, key := range v.Surfaces {
		if x, ok := s.surfaces.Get(key); !ok || !x.site() || slices.Contains(own, key) {
			continue
		}
		ask := siteAsk{surface: key}
		g, found, err := s.siteTeam(ctx, c, key)
		if err != nil {
			return nil, err
		}
		if found {
			if id, err := uuid.Parse(g.ID); err == nil {
				ask.team = &id
			}
			if ask.leader, err = s.leadsSite(ctx, c, key); err != nil {
				return nil, err
			}
		}
		out = append(out, ask)
	}
	return out, nil
}

// submitAsks are the sites the draft at revision asks for when a Leader
// submits it (the transition refuses another, 412). A member's asks when its
// Leader forwards it; YK and ADMIN target every site.
func (s *Service) submitAsks(ctx context.Context, p authz.Principal, id uuid.UUID, revision int64) ([]siteAsk, error) {
	c := s.callerOf(p)
	n, a, err := s.read(ctx, c, id)
	if err != nil || n.Revision != revision || a.Basis != BasisLeader {
		return nil, err
	}
	return s.siteAsks(ctx, c, n, n.Draft)
}

// forwardAsks are the other Teams' sites the version waiting for its Leader
// asks for. Another version than versionID, or a caller who does not review,
// has none: the transition refuses both.
func (s *Service) forwardAsks(ctx context.Context, p authz.Principal, id, versionID uuid.UUID) ([]siteAsk, error) {
	c := s.callerOf(p)
	n, a, err := s.read(ctx, c, id)
	if err != nil || !a.LeaderReview || n.Pending == nil || n.Pending.ID != versionID {
		return nil, err
	}
	return s.siteAsks(ctx, c, n, n.Pending)
}

// askSites opens v's requests as it starts to wait for YK. A site whose
// Leader sends it on themselves is accepted at once, and the record says so
// (selfApproved), as YK's own News is.
func (w *wtx) askSites(v Version, asks []siteAsk, ev Event) error {
	if len(asks) == 0 {
		return nil
	}
	keys := make([]string, 0, len(asks))
	for _, ask := range asks {
		if ask.team == nil {
			return siteClosed(ask.surface)
		}
		keys = append(keys, ask.surface)
	}
	ev.Surfaces, ev.Note = keys, nil
	if err := w.versionEvent(EventSurfaceRequested, v, ev); err != nil {
		return err
	}
	for _, ask := range asks {
		if err := w.exec(`INSERT INTO news_surface_requests (news_id, version_id, surface, team_group_id, asked_at)
			VALUES ($1, $2, $3, $4, $5)`, w.n.ID, v.ID, ask.surface, ask.team, w.now); err != nil {
			return err
		}
		if ask.leader != nil {
			own := *ask.leader
			own.SelfApproved = true
			if err := w.answerSite(v, ask.surface, RequestAccepted, own); err != nil {
				return err
			}
			continue
		}
		if err := w.notice(Notice{Kind: NoticeReviewRequested, VersionID: &v.ID, VersionNumber: &v.Number, Audience: AudienceLeaders,
			TeamID: ask.team, Decision: NoticeForSite, DueAt: w.now.Add(NoticeBatchWindow)}); err != nil {
			return err
		}
	}
	return nil
}

func siteClosed(key string) error {
	return fieldProblem(422, CodeSurfaceNotAllowed, "surfaces", "the site has no Team to ask now: "+key)
}

var siteEvents = map[string]string{
	RequestAccepted: EventSurfaceAccepted, RequestDeclined: EventSurfaceDeclined, RequestDropped: EventSurfaceDropped,
	RequestRemoved: EventSurfaceRemoved,
}

// answerSite writes a request's state with its audit row. A site that was not
// asked gets a row only when it is taken off (RequestRemoved).
func (w *wtx) answerSite(v Version, key, state string, ev Event) error {
	if err := w.exec(`INSERT INTO news_surface_requests (news_id, version_id, surface, state, asked_at, decided_by, decided_at, note)
		VALUES ($1, $2, $3, $4, $6, $5, $6, $7)
		ON CONFLICT (version_id, surface) DO UPDATE SET state = $4, decided_by = $5, decided_at = $6, note = $7`,
		w.n.ID, v.ID, key, state, ev.ActorID, w.now, ev.Note); err != nil {
		return err
	}
	ev.Surfaces = []string{key}
	return w.versionEvent(siteEvents[state], v, ev)
}

// unaskSite ends the notice that still waits to ask a Team about v once
// nothing of it waits for that Team.
func (w *wtx) unaskSite(v Version) error {
	return w.exec(`UPDATE news_notices n SET done_at = $2, outcome = 'unsent'
		WHERE n.version_id = $1 AND n.decision = 'site' AND n.done_at IS NULL AND n.claimed_until IS NULL AND n.batch_id IS NULL
		  AND NOT EXISTS (SELECT 1 FROM news_surface_requests r
			WHERE r.version_id = n.version_id AND r.team_group_id = n.team_group_id AND r.state = 'waiting')`, v.ID, w.now)
}

// remindSites tells the Leaders who have not answered again.
func (w *wtx) remindSites(v Version) error {
	var told []uuid.UUID
	for _, r := range v.SurfaceRequests {
		if r.State != RequestWaiting || r.TeamID == nil || slices.Contains(told, *r.TeamID) {
			continue
		}
		told = append(told, *r.TeamID)
		if err := w.notice(Notice{Kind: NoticeReminder, VersionID: &v.ID, VersionNumber: &v.Number, Audience: AudienceLeaders,
			TeamID: r.TeamID, Decision: NoticeForSite}); err != nil {
			return err
		}
	}
	return nil
}

// openSites says of each site the version asks for whether its Team still
// exists, read before YK's approval locks the record; nil when it asks for
// none.
func (s *Service) openSites(ctx context.Context, p authz.Principal, versionID uuid.UUID) (map[string]bool, error) {
	c := s.callerOf(p)
	if !c.approve {
		return nil, nil
	}
	requests, err := surfaceRequestsOf(ctx, s.store.pool, []uuid.UUID{versionID})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range requests[versionID] {
		if _, out[r.Surface], err = s.siteTeam(ctx, c, r.Surface); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// acceptedSurfaces are keys without the sites that did not accept v, or whose
// Team is gone: YK approves the version without them. The record names them,
// and the answer warns. Nothing left is a refusal: YK waits for the site or
// returns the version.
func (w *wtx) acceptedSurfaces(v Version, keys []string, open map[string]bool, ev Event) ([]string, error) {
	var kept, dropped []string
	for _, key := range keys {
		r, asked := requestOf(v.SurfaceRequests, key)
		if _, known := open[key]; asked && !known {
			// Forwarded since openSites read it.
			return nil, problem(409, CodeVersionChanged, "the version waiting changed: read the News again")
		}
		if asked && (r.State != RequestAccepted || !open[key]) {
			dropped = append(dropped, key)
			continue
		}
		kept = append(kept, key)
	}
	if len(dropped) == 0 {
		return keys, nil
	}
	if len(kept) == 0 {
		return nil, fieldProblem(409, CodeSurfaceNotAccepted, "surfaces",
			"no site accepted the version yet: wait for "+strings.Join(dropped, ", ")+", or return it")
	}
	for _, r := range v.SurfaceRequests {
		if !slices.Contains(dropped, r.Surface) || r.State == RequestDeclined {
			continue
		}
		if err := w.exec(`UPDATE news_surface_requests SET state = 'dropped', decided_by = $3, decided_at = $4 WHERE version_id = $1 AND surface = $2`,
			v.ID, r.Surface, ev.ActorID, w.now); err != nil {
			return nil, err
		}
	}
	ev.Surfaces, ev.Note = dropped, nil
	if err := w.versionEvent(EventSurfaceDropped, v, ev); err != nil {
		return nil, err
	}
	w.warnings = append(w.warnings, Warning{Code: WarnSurfacesDropped, Field: "surfaces", Count: len(dropped),
		Detail: "approved without the sites whose Leaders did not accept it: " + strings.Join(dropped, ", ")})
	return kept, w.unaskSite(v)
}

// siteTransition runs fn on the News for whoever answers for the site key.
// They may not read the News itself, so nothing of it is answered here.
func (s *Service) siteTransition(ctx context.Context, p authz.Principal, id uuid.UUID, key string,
	fn func(w *wtx, c *caller, ev Event) error) (*caller, error) {
	c := s.callerOf(p)
	ev, err := s.siteActor(ctx, c, key)
	if err != nil {
		return nil, err
	}
	_, err = s.store.transition(ctx, id, s.now().UTC().Truncate(time.Microsecond), s.outbox, func(w *wtx) error {
		if w.n.TrashedAt != nil || w.n.ArchivedAt != nil {
			return ErrNotFound
		}
		return fn(w, c, ev)
	})
	return c, err
}

// AnswerSurface is the site's Leader's "Kabul et" and "Geri çevir" (POST
// /v1/news/{id}/surface-requests/{surface}/accept, …/decline): for the
// version waiting for YK. The answer may change until YK decides; a later
// version asks again.
func (s *Service) AnswerSurface(ctx context.Context, p authz.Principal, id uuid.UUID, key string, accept bool, in DecisionInput) (SiteRequest, error) {
	text, err := note(in.Note, !accept)
	if err != nil {
		return SiteRequest{}, err
	}
	state := RequestDeclined
	if accept {
		state = RequestAccepted
	}
	c, err := s.siteTransition(ctx, p, id, key, func(w *wtx, c *caller, ev Event) error {
		var asked bool
		if err := w.tx.QueryRow(w.ctx, `SELECT EXISTS (SELECT 1 FROM news_surface_requests WHERE news_id = $1 AND surface = $2)`,
			w.n.ID, key).Scan(&asked); err != nil {
			return err
		}
		if !asked {
			return ErrNotFound
		}
		v, err := pendingIn(w, StateInReview, in.VersionID)
		if err != nil {
			return err
		}
		r, ok := requestOf(v.SurfaceRequests, key)
		if !ok {
			return ErrNotFound
		}
		if r.State == state {
			return errAnswered
		}
		ev.Note = text
		ev.SelfApproved = accept && v.SubmittedBy != nil && *v.SubmittedBy == c.id
		if err := w.answerSite(v, key, state, ev); err != nil {
			return err
		}
		if err := w.unaskSite(v); err != nil {
			return err
		}
		if accept {
			return nil
		}
		return w.tellSubmitter(NoticeDecided, v, EventSurfaceDeclined, &c.id, false)
	})
	if err != nil && !errors.Is(err, errAnswered) {
		return SiteRequest{}, err
	}
	list, err := s.siteRequests(ctx, c, []string{key}, &id)
	if err != nil {
		return SiteRequest{}, err
	}
	if len(list.Items) == 0 {
		// YK decided right after.
		return SiteRequest{}, problem(409, CodeNotPending, "no version waits for this decision")
	}
	return list.Items[0], nil
}

// errAnswered: the request has that answer already; nothing is written.
var errAnswered = errors.New("news: answered already")

// RemoveFromSite takes a News off one site at once, without approval (POST
// /v1/news/{id}/surfaces/{surface}/remove): the site's Leaders, or YK in
// their place. The live version is narrowed by that site alone, and an
// approved one waiting for its time goes out without it; the owner Team keeps
// everything else. A News that was only there is unpublished, a waiting one
// comes back as the draft.
func (s *Service) RemoveFromSite(ctx context.Context, p authz.Principal, id uuid.UUID, key string, in OffInput) error {
	text, err := note(in.Note, false)
	if err != nil {
		return err
	}
	_, err = s.siteTransition(ctx, p, id, key, func(w *wtx, c *caller, ev Event) error {
		ev.Note = text
		live := published(w.n) && slices.Contains(w.n.Live.Terms().Surfaces, key)
		waiting := w.n.Pending != nil && w.n.Pending.State == StateApproved && slices.Contains(w.n.Pending.Terms().Surfaces, key)
		if !live && !waiting {
			return ErrNotFound
		}
		var told Version
		if waiting {
			told = *w.n.Pending
			if err := s.removeScheduled(w, told, key, ev); err != nil {
				return err
			}
		}
		if live {
			told = *w.n.Live
			if err := s.removeLive(w, told, key, ev); err != nil {
				return err
			}
			if err := w.exec(`DELETE FROM news_surface_pins WHERE surface = $1 AND news_id = $2`, key, w.n.ID); err != nil {
				return err
			}
		}
		if err := w.tellSubmitter(NoticeDecided, told, EventSurfaceRemoved, &c.id, false); err != nil {
			return err
		}
		s.metrics.add(EventSurfaceRemoved)
		return w.notice(Notice{Kind: NoticeRestricted, VersionID: &told.ID, VersionNumber: &told.Number, Audience: AudienceApprovers,
			Decision: EventSurfaceRemoved, DueAt: nextDigest(w.now)})
	})
	return err
}

// removeScheduled takes the approved version v off the site key before its
// time: YK's terms never change, so the request's row says so and publishDue
// leaves the site out.
func (s *Service) removeScheduled(w *wtx, v Version, key string, ev Event) error {
	if err := w.answerSite(v, key, RequestRemoved, ev); err != nil {
		return err
	}
	if len(v.Terms().Surfaces) > 1 {
		return nil
	}
	if err := s.dropApproved(w, ev, "its only site took it off"); err != nil {
		return err
	}
	return w.copyToDraft(v, v.SubmittedBy)
}

// removeLive narrows the live version by the site key alone.
func (s *Service) removeLive(w *wtx, live Version, key string, ev Event) error {
	next := live.Terms()
	next.Surfaces = slices.DeleteFunc(next.Surfaces, func(k string) bool { return k == key })
	if len(next.Surfaces) > 0 {
		next.ChangeNote = ""
		return s.narrowTo(w, live, Version{}, next, ev, EventSurfaceRemoved, []string{key})
	}
	if err := w.exec(`UPDATE news SET unpublished_at = $2, unpublished_by = $3 WHERE id = $1`, w.n.ID, w.now, ev.ActorID); err != nil {
		return err
	}
	if err := w.publication(PublishArchive, ReasonUnpublished, &live); err != nil {
		return err
	}
	ev.Surfaces = []string{key}
	if err := w.versionEvent(EventSurfaceRemoved, live, ev); err != nil {
		return err
	}
	ev.Surfaces = nil
	return w.versionEvent(EventUnpublished, live, ev)
}

// leaveRemoved narrows v, live at its time just now, by the sites that took
// it off while it waited: the publisher only ever writes the narrowed one.
func (s *Service) leaveRemoved(w *wtx, v Version) error {
	next := v.Terms()
	if len(next.Surfaces) == len(v.ApprovedSurfaces) {
		return nil
	}
	v, err := w.version(v.ID)
	if err != nil {
		return err
	}
	w.n.Live, w.n.Pending = &v, nil
	next.PublishAt, next.ChangeNote = v.Terms().PublishAt, ""
	ev := systemActor
	why := "taken off by the site before it was published"
	ev.Note = &why
	return s.narrowTo(w, v, Version{}, next, ev, EventRestricted, next.Surfaces)
}

// SiteRequest is a request as the site's Leaders see it: what the version is
// and whose, never its workflow or its writer.
type SiteRequest struct {
	NewsID        uuid.UUID       `json:"newsId"`
	VersionID     uuid.UUID       `json:"versionId"`
	VersionNumber int             `json:"versionNumber"`
	Kind          string          `json:"kind"`
	Title         string          `json:"title"`
	Summary       string          `json:"summary"`
	OwnerTeam     *TeamRef        `json:"ownerTeam"`
	Site          ProjectedTarget `json:"site"`
	State         string          `json:"state"`
	AskedAt       time.Time       `json:"askedAt"`
	DecidedBy     *uuid.UUID      `json:"decidedBy,omitempty"`
	DecidedAt     *time.Time      `json:"decidedAt,omitempty"`
	Note          *string         `json:"note,omitempty"`
	// OnSite: the News's live version is on the site now; this one would
	// replace it.
	OnSite bool `json:"onSite"`
	// CanAnswer: the caller accepts and declines (DK only reads).
	CanAnswer bool `json:"canAnswer"`
	ownerID   *uuid.UUID
}

// SiteRequestList is GET /v1/news/surface-requests' answer.
type SiteRequestList struct {
	Items  []SiteRequest `json:"items"`
	People People        `json:"people"`
}

// readableSites are the keys of the sites whose requests and News the caller
// lists, only itself when only is not empty: those they answer for, every one
// for DK too.
func (s *Service) readableSites(ctx context.Context, c *caller, only string) ([]string, error) {
	if !c.person {
		return nil, ErrForbidden
	}
	if only != "" {
		if x, ok := s.surfaces.Get(only); !ok || !x.site() {
			return nil, fieldProblem(400, "invalid_query", "surface", "surface is a Team's site")
		}
		if !c.readAll {
			if _, err := s.siteActor(ctx, c, only); err != nil {
				return nil, err
			}
		}
		return []string{only}, nil
	}
	sites, err := s.sitesOf(ctx, c)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(sites))
	for _, x := range s.surfaces {
		if x.site() && (c.readAll || slices.ContainsFunc(sites, func(y Surface) bool { return y.Key == x.Key })) {
			keys = append(keys, x.Key)
		}
	}
	return keys, nil
}

// SiteRequests answers GET /v1/news/surface-requests: what the caller's sites
// are asked now, the longest waiting first. A request is listed while its
// version waits for YK, an answered one too: the answer may change until then.
func (s *Service) SiteRequests(ctx context.Context, p authz.Principal, surface string) (SiteRequestList, error) {
	c := s.callerOf(p)
	keys, err := s.readableSites(ctx, c, surface)
	if err != nil {
		return SiteRequestList{}, err
	}
	return s.siteRequests(ctx, c, keys, nil)
}

func (s *Service) siteRequests(ctx context.Context, c *caller, keys []string, newsID *uuid.UUID) (SiteRequestList, error) {
	out := SiteRequestList{Items: []SiteRequest{}, People: People{}}
	if len(keys) == 0 {
		return out, nil
	}
	items, err := s.store.siteRequests(ctx, keys, newsID)
	if err != nil {
		return out, err
	}
	answers := map[string]bool{}
	sites, err := s.sitesOf(ctx, c)
	if err != nil {
		return out, err
	}
	for _, x := range sites {
		answers[x.Key] = true
	}
	var people []*uuid.UUID
	for _, r := range items {
		if r.OwnerTeam, err = c.teamRef(ctx, r.ownerID); err != nil {
			return out, err
		}
		r.Site, r.CanAnswer = s.target(r.Site.Key), answers[r.Site.Key]
		people = append(people, r.DecidedBy)
		out.Items = append(out.Items, r)
	}
	out.People, err = s.people(ctx, people)
	return out, err
}

func (s *Service) target(key string) ProjectedTarget {
	x, _ := s.surfaces.Get(key)
	return ProjectedTarget{Key: key, Name: x.Name, URL: x.URL}
}

// teamRef names the Team id as Keycloak does now; nil for the club, or a Team
// that is gone.
func (c *caller) teamRef(ctx context.Context, id *uuid.UUID) (*TeamRef, error) {
	if id == nil {
		return nil, nil
	}
	g, found, err := c.team(ctx, *id)
	if err != nil || !found {
		return nil, err
	}
	return refOf(g), nil
}

// SiteRequestPreview answers GET
// /v1/news/{id}/surface-requests/{surface}/preview: the version waiting for
// YK that asks for the site, as its readers would get it.
func (s *Service) SiteRequestPreview(ctx context.Context, p authz.Principal, id uuid.UUID, key string) (Projection, error) {
	c := s.callerOf(p)
	if !c.readAll {
		if _, err := s.siteActor(ctx, c, key); err != nil {
			return Projection{}, err
		}
	}
	n, err := s.store.Get(ctx, id)
	if err != nil {
		return Projection{}, err
	}
	if n.TrashedAt != nil || n.ArchivedAt != nil || n.Pending == nil || n.Pending.State != StateInReview {
		return Projection{}, ErrNotFound
	}
	if _, ok := requestOf(n.Pending.SurfaceRequests, key); !ok {
		return Projection{}, ErrNotFound
	}
	return s.project(ctx, c, n, *n.Pending)
}

// SiteNews is a News on a Team's site, or approved to be.
type SiteNews struct {
	NewsID    uuid.UUID `json:"newsId"`
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Slug      string    `json:"slug,omitempty"`
	OwnerTeam *TeamRef  `json:"ownerTeam"`
	// Live: on the site now. ScheduledAt: a version approved for later
	// brings it there, or changes it there.
	Live        bool       `json:"live"`
	PublishedAt *time.Time `json:"publishedAt,omitempty"`
	ScheduledAt *time.Time `json:"scheduledAt,omitempty"`
	// PinnedUntil: the site keeps it at the top until then.
	PinnedUntil *time.Time `json:"pinnedUntil,omitempty"`
	ownerID     *uuid.UUID
	cursor      Cursor
}

// SiteNewsPage is GET /v1/news/sites/{surface}'s answer.
type SiteNewsPage struct {
	Site  ProjectedTarget `json:"site"`
	Items []SiteNews      `json:"items"`
	// Pinned are the site's pinned News, whatever page they are on.
	Pinned PinnedList `json:"pinned"`
	// CanManage: the caller takes News off the site and pins them (DK only
	// reads).
	CanManage  bool    `json:"canManage"`
	NextCursor *string `json:"nextCursor"`
}

// SiteNews answers GET /v1/news/sites/{surface}: what the site shows and is
// approved to show, whoever wrote it, the latest change first.
func (s *Service) SiteNews(ctx context.Context, p authz.Principal, key string, limit int, cursor string) (SiteNewsPage, error) {
	c := s.callerOf(p)
	if !c.person {
		return SiteNewsPage{}, ErrForbidden
	}
	_, err := s.siteActor(ctx, c, key)
	var refused *ProblemError
	if err != nil && !(c.readAll && errors.As(err, &refused) && refused.Code == CodeSiteNotAllowed) {
		return SiteNewsPage{}, err
	}
	out := SiteNewsPage{Site: s.target(key), Items: []SiteNews{}, CanManage: err == nil}
	var after *Cursor
	if cursor != "" {
		at, err := parseCursor(cursor)
		if err != nil {
			return SiteNewsPage{}, fieldProblem(400, "invalid_query", "cursor", "not a cursor")
		}
		after = &at
	}
	if limit <= 0 || limit > MaxPage {
		limit = DefaultPage
	}
	items, err := s.store.siteNews(ctx, key, limit, after)
	if err != nil {
		return SiteNewsPage{}, err
	}
	pinned, err := s.store.pinned(ctx, s.store.pool, s.now().UTC(), key, false)
	if err != nil {
		return SiteNewsPage{}, err
	}
	out.Pinned = PinnedList{Limit: MaxPinned, Items: pinned}
	for _, n := range items {
		if i := slices.IndexFunc(pinned, func(p PinnedNews) bool { return p.ID == n.NewsID }); i >= 0 {
			n.PinnedUntil = &pinned[i].PinnedUntil
		}
		if n.OwnerTeam, err = c.teamRef(ctx, n.ownerID); err != nil {
			return SiteNewsPage{}, err
		}
		out.Items = append(out.Items, n)
	}
	if len(items) == limit {
		next := formatCursor(items[len(items)-1].cursor)
		out.NextCursor = &next
	}
	return out, nil
}

// siteCapabilities fills the Teams' sites of the caller's capabilities; one
// who neither writes nor leads has none, without a read.
func (s *Service) siteCapabilities(ctx context.Context, c *caller, out *Capabilities) error {
	if len(out.WritableTeams) > 0 {
		for _, x := range s.surfaces {
			_, found, err := s.siteTeam(ctx, c, x.Key)
			if err != nil {
				return err
			}
			if found {
				out.RequestableSurfaces = append(out.RequestableSurfaces, s.target(x.Key))
			}
		}
	}
	if len(out.ReviewTeams) == 0 && !c.manage && !c.approve {
		return nil
	}
	sites, err := s.sitesOf(ctx, c)
	for _, x := range sites {
		out.Sites = append(out.Sites, s.target(x.Key))
	}
	return err
}
