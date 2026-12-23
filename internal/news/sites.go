package news

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
	// RequestDropped: YK approved the version without it: not accepted, its
	// Team gone, or left out by hand.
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

// SurfaceOutcome is what YK's approval would do with one surface of the
// version waiting for it.
type SurfaceOutcome struct {
	Surface string `json:"surface"`
	// Answer is the request's state when there is one (waiting, accepted,
	// declined); without one, not_needed (a surface the owner Team targets
	// by itself) or not_asked (another Team's site).
	Answer string `json:"answer" enums:"not_needed,accepted,waiting,declined,not_asked"`
	// Drops: an approval now leaves the surface out. With every surface left
	// out the approval is refused (409 news_surface_not_accepted).
	Drops bool `json:"drops"`
	// CanAnswer: the caller may accept or decline for the site now.
	CanAnswer bool `json:"canAnswer"`
}

// The answers of a SurfaceOutcome that are no request's state.
const (
	AnswerNotNeeded = "not_needed"
	AnswerNotAsked  = "not_asked"
)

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

// siteTeam is the Team whose site key is, as Keycloak has it now, read once
// per request: found false when the key left the register or its Team was
// closed.
func (s *Service) siteTeam(ctx context.Context, c *caller, key string) (identity.WorkspaceGroup, bool, error) {
	if e, ok := c.sites[key]; ok {
		return e.g, e.found, nil
	}
	g, found, err := s.readSiteTeam(ctx, c, key)
	if err == nil {
		c.sites[key] = teamEntry{g: g, found: found}
	}
	return g, found, err
}

func (s *Service) readSiteTeam(ctx context.Context, c *caller, key string) (identity.WorkspaceGroup, bool, error) {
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

// siteAsk is a site a version asks for and its Team; leader is set when the
// caller leads it.
type siteAsk struct {
	surface string
	team    uuid.UUID
	leader  *Event
}

// siteAsks are the sites a version asks for as it goes to YK, read before the
// record is locked, and what they were read for: the version and the caller's
// basis. The transition sends it on only while both still hold (askSites).
type siteAsks struct {
	version uuid.UUID
	basis   string
	sites   []siteAsk
}

// foreignSites are the Teams' sites of v its owner Team may not choose by
// itself.
func (s *Service) foreignSites(ctx context.Context, c *caller, n News, v Version) ([]string, error) {
	owner, err := s.ownerOf(ctx, c, n)
	if err != nil {
		return nil, err
	}
	path := ""
	if owner != nil {
		path = owner.Path
	}
	own := s.surfaces.TeamSurfaces(path)
	return slices.DeleteFunc(slices.Clone(v.Surfaces), func(key string) bool {
		x, ok := s.surfaces.Get(key)
		return !ok || !x.site() || slices.Contains(own, key)
	}), nil
}

// asksOf are the sites v asks for. One without a Team asks nobody: a Leader
// cannot choose it (422), so YK put it there or it is live there already, and
// YK decides it with the version.
func (s *Service) asksOf(ctx context.Context, c *caller, n News, v Version) ([]siteAsk, error) {
	keys, err := s.foreignSites(ctx, c, n, v)
	if err != nil {
		return nil, err
	}
	var out []siteAsk
	for _, key := range keys {
		g, found, err := s.siteTeam(ctx, c, key)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		ask := siteAsk{surface: key}
		if ask.team, err = uuid.Parse(g.ID); err != nil {
			return nil, err
		}
		if ask.leader, err = s.leadsSite(ctx, c, key); err != nil {
			return nil, err
		}
		out = append(out, ask)
	}
	return out, nil
}

// submitAsks are the sites the draft at revision asks for when a Leader
// submits it (the transition refuses another, 412). A member's asks when its
// Leader forwards it; YK and ADMIN target every site.
func (s *Service) submitAsks(ctx context.Context, p authz.Principal, id uuid.UUID, revision int64) (siteAsks, error) {
	c := s.callerOf(p)
	n, a, err := s.read(ctx, c, id)
	if err != nil || n.Revision != revision || n.Draft == nil {
		return siteAsks{}, err
	}
	out := siteAsks{version: n.Draft.ID, basis: a.Basis}
	if a.Basis == BasisLeader {
		out.sites, err = s.asksOf(ctx, c, n, *n.Draft)
	}
	return out, err
}

// forwardAsks are the other Teams' sites the version waiting for its Leader
// asks for. Another version than versionID, or a caller who does not review,
// has none: the transition refuses both.
func (s *Service) forwardAsks(ctx context.Context, p authz.Principal, id, versionID uuid.UUID) (siteAsks, error) {
	c := s.callerOf(p)
	n, a, err := s.read(ctx, c, id)
	if err != nil || !a.LeaderReview || n.Pending == nil || n.Pending.ID != versionID {
		return siteAsks{}, err
	}
	out := siteAsks{version: versionID, basis: a.Basis}
	out.sites, err = s.asksOf(ctx, c, n, *n.Pending)
	return out, err
}

// askSites opens v's requests as it starts to wait for YK. A site whose
// Leader sends it on themselves is accepted at once, and the record says so
// (selfApproved), as YK's own News is. basis is the caller's now: asks read
// for another basis or version (the caller became or stopped being the Team's
// Leader meanwhile) would send it on without asking.
func (w *wtx) askSites(v Version, asks siteAsks, basis string, ev Event) error {
	if asks.version != v.ID || asks.basis != basis {
		return problem(409, CodeVersionChanged, "what you may do with the News changed meanwhile: read it again")
	}
	if len(asks.sites) == 0 {
		return nil
	}
	keys := make([]string, 0, len(asks.sites))
	for _, ask := range asks.sites {
		keys = append(keys, ask.surface)
	}
	ev.Surfaces, ev.Note = keys, nil
	if err := w.versionEvent(EventSurfaceRequested, v, ev); err != nil {
		return err
	}
	for _, ask := range asks.sites {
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
			TeamID: &ask.team, Decision: NoticeForSite, DueAt: w.now.Add(NoticeBatchWindow)}); err != nil {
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

// siteTeams are the other Teams' sites of a version, those it asked and those
// it did not, and whether each has a Team now.
type siteTeams struct {
	version uuid.UUID
	open    map[string]bool
}

// openSites reads them before YK's approval locks the record, which refuses
// another version than the one read here.
func (s *Service) openSites(ctx context.Context, p authz.Principal, id, versionID uuid.UUID) (siteTeams, error) {
	c := s.callerOf(p)
	if !c.approve {
		return siteTeams{}, nil
	}
	n, err := s.store.Get(ctx, id)
	if err != nil || n.Pending == nil || n.Pending.ID != versionID {
		return siteTeams{}, err
	}
	return s.siteTeamsOf(ctx, c, n, *n.Pending)
}

func (s *Service) siteTeamsOf(ctx context.Context, c *caller, n News, v Version) (siteTeams, error) {
	keys, err := s.foreignSites(ctx, c, n, v)
	if err != nil {
		return siteTeams{}, err
	}
	for _, r := range v.SurfaceRequests {
		keys = append(keys, r.Surface)
	}
	out := siteTeams{version: v.ID, open: map[string]bool{}}
	for _, key := range keys {
		if _, out.open[key], err = s.siteTeam(ctx, c, key); err != nil {
			return siteTeams{}, err
		}
	}
	return out, nil
}

// drops reports whether YK's approval of v leaves the surface key out: the one
// rule of the approval (acceptedSurfaces) and of what the News says before it
// (outcomes). A site that did not accept v is left out, and so is one whose
// Team is gone since it was asked. A site with a Team that was never asked (a
// core before the requests sent v on) did not accept either, but for YK's own
// version; one without a Team that was never asked is YK's to decide (asksOf),
// and a request no Team was asked (TeamID nil) is as it was answered.
func (t siteTeams) drops(v Version, key string) bool {
	r, asked := requestOf(v.SurfaceRequests, key)
	if asked {
		return r.State != RequestAccepted || r.TeamID != nil && !t.open[key]
	}
	return t.open[key] && !v.sentByManager
}

// answer is the SurfaceOutcome's: the request's state, else whether the site
// is another Team's.
func (t siteTeams) answer(v Version, key string) string {
	if r, asked := requestOf(v.SurfaceRequests, key); asked {
		return r.State
	}
	if _, foreign := t.open[key]; foreign {
		return AnswerNotAsked
	}
	return AnswerNotNeeded
}

// outcomesTimeout is how long a request reads Keycloak for its outcomes at
// most, all its News together.
const outcomesTimeout = 3 * time.Second

// outcomes fills in what YK's approval would do now with each surface of the
// version waiting for it, in the version's order. A version waiting for its
// Leader has asked nobody yet and an approved one is decided: they have none.
// They only add to the News: when Keycloak cannot be read, or not in time,
// they are left out of it and of the request's next ones (a list), and the
// News is answered. YK's approval reads the Teams itself (openSites) and is
// refused without them.
func (s *Service) outcomes(ctx context.Context, c *caller, n News) error {
	if n.Pending == nil || n.Pending.State != StateInReview || c.outcomesDown {
		return nil
	}
	start := time.Now()
	limited, cancel := context.WithTimeout(ctx, outcomesTimeout-c.outcomesSpent)
	defer cancel()
	out, err := s.outcomesOf(limited, c, n, *n.Pending)
	c.outcomesSpent += time.Since(start)
	if errors.Is(err, ErrUnavailable) {
		c.outcomesDown = true
		s.logf("news: the surfaces' outcomes are left out from %s on: %v", n.ID, err)
		return nil
	}
	n.Pending.SurfaceOutcomes = out
	return err
}

func (s *Service) outcomesOf(ctx context.Context, c *caller, n News, v Version) ([]SurfaceOutcome, error) {
	sites, err := s.siteTeamsOf(ctx, c, n, v)
	if err != nil {
		return nil, err
	}
	out := make([]SurfaceOutcome, 0, len(v.Surfaces))
	for _, key := range v.Surfaces {
		can, err := s.canAnswer(ctx, c, v, key)
		if err != nil {
			return nil, err
		}
		out = append(out, SurfaceOutcome{Surface: key, Answer: sites.answer(v, key), Drops: sites.drops(v, key), CanAnswer: can})
	}
	return out, nil
}

// canAnswer reports whether AnswerSurface takes the caller's answer for the
// surface key of v, waiting for YK: YK's and ADMIN's for any Team's site it
// goes to, a site's Leader's only when it was asked.
func (s *Service) canAnswer(ctx context.Context, c *caller, v Version, key string) (bool, error) {
	if x, ok := s.surfaces.Get(key); !ok || !x.site() {
		return false, nil
	}
	if c.manage || c.approve {
		return true, nil
	}
	if _, asked := requestOf(v.SurfaceRequests, key); !asked {
		return false, nil
	}
	ev, err := s.leadsSite(ctx, c, key)
	return ev != nil, err
}

// acceptedSurfaces are keys without those YK's approval of v leaves out
// (drops). The record names them, and the answer warns. Nothing left is a
// refusal: YK waits for the site or returns the version. A request for a site
// YK left out by hand ends too, without a warning.
func (w *wtx) acceptedSurfaces(v Version, keys []string, sites siteTeams, ev Event) ([]string, error) {
	if sites.version != v.ID {
		return nil, problem(409, CodeVersionChanged, "the version waiting changed: read the News again")
	}
	var kept, dropped []string
	for _, key := range keys {
		if sites.drops(v, key) {
			dropped = append(dropped, key)
			continue
		}
		kept = append(kept, key)
	}
	if len(kept) == 0 {
		return nil, fieldProblem(409, CodeSurfaceNotAccepted, "surfaces",
			"no site accepted the version yet: wait for "+strings.Join(dropped, ", ")+", or return it")
	}
	left := slices.Clone(dropped)
	for _, r := range v.SurfaceRequests {
		if slices.Contains(kept, r.Surface) || r.State == RequestDeclined {
			continue
		}
		if !slices.Contains(left, r.Surface) {
			left = append(left, r.Surface)
		}
		// The row is YK's answer now: the Leader's note stays in the audit
		// row of theirs.
		if err := w.exec(`UPDATE news_surface_requests SET state = 'dropped', decided_by = $3, decided_at = $4, note = NULL WHERE version_id = $1 AND surface = $2`,
			v.ID, r.Surface, ev.ActorID, w.now); err != nil {
			return nil, err
		}
	}
	if len(left) == 0 {
		return kept, nil
	}
	ev.Surfaces, ev.Note = left, nil
	if err := w.versionEvent(EventSurfaceDropped, v, ev); err != nil {
		return nil, err
	}
	if len(dropped) > 0 {
		w.warnings = append(w.warnings, Warning{Code: WarnSurfacesDropped, Field: "surfaces", Count: len(dropped),
			Detail: "approved without the sites whose Leaders did not accept it: " + strings.Join(dropped, ", ")})
	}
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
// version asks again. YK may also answer for a site the version goes to that
// was never asked.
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
		yk := c.manage || c.approve
		if !asked && !yk {
			return ErrNotFound
		}
		v, err := pendingIn(w, StateInReview, in.VersionID)
		if err != nil {
			return err
		}
		r, ok := requestOf(v.SurfaceRequests, key)
		if !ok && !(yk && slices.Contains(v.Surfaces, key)) {
			return ErrNotFound
		}
		if r.State == state {
			return errAnswered
		}
		w.keepRevision = true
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
// comes back as the draft. A version waiting for YK that goes to the site,
// asked, accepted or without asking, is declined for it, or YK's approval
// would bring the News back; they may accept it again.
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
		next, decision := w.n.Pending, EventSurfaceRemoved
		switch {
		case waiting:
			told = *next
			if err := s.removeScheduled(w, told, key, ev); err != nil {
				return err
			}
		case next != nil && next.State == StateInReview:
			decision = EventSurfaceDeclined
			declined, err := w.declineRemoved(*next, key, ev)
			if err != nil {
				return err
			}
			if !declined {
				next = nil
			}
		default:
			next = nil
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
		sender, err := w.approvedSubmitter(told)
		if err != nil {
			return err
		}
		told.SubmittedBy = sender
		if err := w.tellSubmitter(NoticeDecided, told, EventSurfaceRemoved, &c.id, false); err != nil {
			return err
		}
		// Another person sent the version waiting: they are told of theirs.
		if next != nil && !samePerson(next.SubmittedBy, told.SubmittedBy) {
			if err := w.tellSubmitter(NoticeDecided, *next, decision, &c.id, false); err != nil {
				return err
			}
		}
		s.metrics.add(EventSurfaceRemoved)
		return w.notice(Notice{Kind: NoticeRestricted, VersionID: &told.ID, VersionNumber: &told.Number, Audience: AudienceApprovers,
			Decision: EventSurfaceRemoved, DueAt: nextDigest(w.now)})
	})
	return err
}

func samePerson(a, b *uuid.UUID) bool { return a != nil && b != nil && *a == *b }

// approvedSubmitter is who sent the version YK approved that v is, or that v
// narrows: a narrowing's own submitter is whoever narrowed it, nobody for the
// scheduler's.
func (w *wtx) approvedSubmitter(v Version) (*uuid.UUID, error) {
	var by *uuid.UUID
	err := w.tx.QueryRow(w.ctx, `WITH RECURSIVE chain AS (
			SELECT approval, restricted_from_version_id, submitted_by FROM news_versions WHERE id = $1
			UNION ALL
			SELECT f.approval, f.restricted_from_version_id, f.submitted_by FROM chain c
			JOIN news_versions f ON f.id = c.restricted_from_version_id WHERE c.approval = 'restricted')
		SELECT submitted_by FROM chain WHERE approval = 'approved'`, v.ID).Scan(&by)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return by, err
}

// declineRemoved declines v, waiting for YK, for the site key its Leader
// takes the News off, with the removal's note if it has one: its request, or a
// row of its own when v targets the site without asking (the owner Team's own
// site, YK's version). False when v does not go there or is declined already.
func (w *wtx) declineRemoved(v Version, key string, ev Event) (bool, error) {
	r, asked := requestOf(v.SurfaceRequests, key)
	if !slices.Contains(v.Surfaces, key) || asked && r.State == RequestDeclined {
		return false, nil
	}
	if err := w.answerSite(v, key, RequestDeclined, ev); err != nil {
		return false, err
	}
	return true, w.unaskSite(v)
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
