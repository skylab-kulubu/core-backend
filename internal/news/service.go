package news

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// Options wire a Service.
type Options struct {
	Mode     Mode
	Store    *PostgresStore
	Dir      Directory
	Authz    authz.Authorizer
	Events   Events
	Seasons  Seasons
	Surfaces Surfaces
	// Media checks the Media a version names (ticket 11); nil refuses
	// every Media.
	Media MediaCheck
	// Outbox takes the publisher's jobs (ticket 10): PostgresOutbox; nil
	// keeps none (NoOutbox).
	Outbox Outbox
	// Inscribed is the news collection the publisher writes (ticket 10);
	// nil: no publisher runs (the jobs wait in the outbox) and no
	// consistency check.
	Inscribed Inscribed
	// Addresses answers a live version's Media addresses for the
	// publisher; nil: Media, when it answers them (MediaLookup), else no
	// Media is written.
	Addresses MediaAddresses
	// Revalidate are the hooks of the surfaces whose sites are told about a
	// change (RevalidateHooksFromEnv); none tells no site.
	Revalidate map[string]RevalidateHook
	// Notifier sends the notices through Notify (newsnotice.Sender); nil logs and
	// counts them as unsent.
	Notifier Notifier
	// ShortLinks reads and opens the News's short links (shorturl.Service);
	// nil has none.
	ShortLinks ShortLinks
	// Names reads the names of the people an answer names (its people):
	// AccountNames over core's accounts; nil names no one ({}).
	Names Names
	// PrivilegedRoots are the policy's; none is the default ones.
	PrivilegedRoots []string
	// Logf writes the scheduler's lines; nil is log.Printf.
	Logf func(string, ...any)
	Now  func() time.Time
}

// Service decides and keeps News.
type Service struct {
	mode      Mode
	store     *PostgresStore
	dir       Directory
	az        authz.Authorizer
	events    Events
	seasons   Seasons
	surfaces  Surfaces
	media     MediaCheck
	outbox    Outbox
	inscribed Inscribed
	addresses MediaAddresses
	// revalidate: the surfaces' hooks by key.
	revalidate map[string]RevalidateHook
	notifier   Notifier
	names      Names
	links      ShortLinks
	// privilegedRoots: for who sees a hidden Team (seesTeam).
	privilegedRoots []string
	logf            func(string, ...any)
	metrics         *metrics
	now             func() time.Time
	// nightSeen is the last night (its date) whose consistency check this
	// core ran or found taken.
	nightSeen atomic.Value
	// mail sends the News e-mails; nil: off (SendMailWith).
	mail *Mail
}

// NewService wires a Service; a nil Now is time.Now.
func NewService(o Options) (*Service, error) {
	if o.Store == nil || o.Dir == nil || o.Authz == nil || o.Events == nil || o.Seasons == nil || len(o.Surfaces) == 0 {
		return nil, errors.New("news: a store, a directory, an authorizer, the Events, the Seasons and the surfaces are needed")
	}
	if o.Mode == "" {
		o.Mode = ModeOff
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Outbox == nil {
		o.Outbox = NoOutbox{}
	}
	if o.Addresses == nil {
		if a, ok := o.Media.(MediaAddresses); ok {
			o.Addresses = a
		}
	}
	if o.Logf == nil {
		o.Logf = log.Printf
	}
	return &Service{mode: o.Mode, store: o.Store, dir: o.Dir, az: o.Authz, events: o.Events, seasons: o.Seasons,
		surfaces: o.Surfaces, media: o.Media, outbox: o.Outbox, inscribed: o.Inscribed, addresses: o.Addresses, revalidate: o.Revalidate, notifier: o.Notifier,
		names: o.Names, links: o.ShortLinks, privilegedRoots: o.PrivilegedRoots, logf: o.Logf, metrics: newMetrics(), now: o.Now}, nil
}

// Mode is the switch the service runs with.
func (s *Service) Mode() Mode { return s.mode }

// Enabled reports whether the routes are served.
func (s *Service) Enabled() bool { return s.mode == ModeOn }

type ctxKey int

const correlationKey ctxKey = 0

// WithCorrelationID carries the request's id to the audit rows.
func WithCorrelationID(ctx context.Context, id string) context.Context {
	if len(id) > 128 {
		id = id[:128]
	}
	return context.WithValue(ctx, correlationKey, id)
}

func correlationID(ctx context.Context) string {
	id, _ := ctx.Value(correlationKey).(string)
	return id
}

// TeamRef names a Team in an answer.
type TeamRef struct {
	ID          string                 `json:"id"`
	Code        string                 `json:"code"`
	Path        string                 `json:"path"`
	DisplayName identity.LocalizedText `json:"displayName"`
}

func refOf(g identity.WorkspaceGroup) *TeamRef {
	return &TeamRef{ID: g.ID, Code: g.Code, Path: g.Path, DisplayName: g.DisplayName}
}

// View is a News as an answer shows it: the record, its owner Team as
// Keycloak names it now, its state, what the caller may do, and the names
// of the people it names (People: the record's createdBy; the draft's, the
// waiting, the live and the last decided version's createdBy, updatedBy,
// submittedBy, leaderReviewedBy and decidedBy).
type View struct {
	News
	OwnerTeam *TeamRef `json:"ownerTeam"`
	// State is the trash's, else the latest version's (Latest): what
	// ?state= filters by. PendingState is the waiting version's, when one
	// waits (the review and approval queues list by it).
	State        string `json:"state"`
	PendingState string `json:"pendingState,omitempty"`
	// Publication is where the News stands with its readers: none,
	// scheduled (approved for later), live, expired, unpublished or
	// archived.
	Publication string          `json:"publication"`
	Can         map[string]bool `json:"can"`
	// LastDecided is the latest version that came back (returned,
	// rejected, withdrawn, dropped), with its note: on GET only.
	LastDecided *Version `json:"lastDecided,omitempty"`
	// Warnings are what a write took out of what was sent and the editor
	// should know (an image the body may not show); only on a write's
	// answer.
	Warnings []Warning `json:"warnings,omitempty"`
	People   People    `json:"people"`
	// Media are the Media any version of the News links, with their roles
	// (cover, gallery, body, og, attachment): what "Görseli kaldır" may
	// take off, an older version's included. Only for whoever removes
	// (can.removeMedia).
	Media []LinkedMediaRef `json:"media,omitempty"`
	// EmailSends are the News's e-mails, the latest first: on GET only, as is
	// can.withdrawEmail.
	EmailSends []EmailSend `json:"emailSends,omitempty"`
	// EmailTeams name the Teams of the e-mails' audiences, by id. A Team
	// Keycloak no longer has, or could not be read, is not in it.
	EmailTeams map[uuid.UUID]*TeamRef `json:"emailTeams,omitempty"`
}

func stateOf(n News) string {
	if n.TrashedAt != nil {
		return StateTrashed
	}
	if v := n.Latest(); v != nil {
		return v.State
	}
	return StateDraft
}

func pendingStateOf(n News) string {
	if n.Pending != nil {
		return n.Pending.State
	}
	return ""
}

func (s *Service) view(ctx context.Context, c *caller, n News, a Access) (View, error) {
	v := View{News: n, State: stateOf(n), PendingState: pendingStateOf(n), Publication: publicationOf(n), Can: can(c, n, a),
		People: People{}}
	// A body's img at a removed Media's address is not shown ("Görseli
	// kaldır"); the versions keep their frozen text.
	v.Draft, v.Pending, v.Live = n.removed.shown(n.Draft), n.removed.shown(n.Pending), n.removed.shown(n.Live)
	if v.Can["removeMedia"] {
		media, err := s.store.linkedRoles(ctx, n.ID)
		if err != nil {
			return View{}, err
		}
		v.Media = media
	}
	if n.OwnerTeamID != nil {
		g, found, err := c.team(ctx, *n.OwnerTeamID)
		if err != nil {
			return View{}, err
		}
		if found {
			v.OwnerTeam = refOf(g)
		}
	}
	return v, nil
}

// CreateInput is a new News: its kind, its owner Team (none: the club's)
// and its first draft. Surfaces left out are the default (spec §5): the
// owner Team's own sites, the main site and SkyApp; a duyuru's end left
// out is 30 days after it is published.
type CreateInput struct {
	Kind        string     `json:"kind"`
	OwnerTeamID *uuid.UUID `json:"ownerTeamId"`
	Content
}

// Create writes a new News and its first draft (POST /v1/news), with its
// created row in the audit record.
func (s *Service) Create(ctx context.Context, p authz.Principal, in CreateInput) (View, error) {
	return s.create(ctx, p, in, createOptions{})
}

// createOptions are what an import (Import) sets that the panel never
// does: the News's id, its source and the created row's basis and note.
// The zero value is the panel's: a new id, source panel.
type createOptions struct {
	id     uuid.UUID
	source string
	basis  string
	note   *string
}

func (s *Service) create(ctx context.Context, p authz.Principal, in CreateInput, o createOptions) (View, error) {
	if in.Kind != KindHaber && in.Kind != KindDuyuru {
		return View{}, fieldProblem(422, CodeFieldInvalid, "kind", "kind is haber or duyuru")
	}
	c := s.callerOf(p)
	a, owner, err := c.createAccess(ctx, in.OwnerTeamID)
	if err != nil {
		return View{}, err
	}
	if o.id == uuid.Nil {
		o.id = uuid.New()
	}
	if o.source == "" {
		o.source = sourceOf(ctx)
	}
	if o.basis == "" {
		o.basis = a.Basis
	}
	history := o.source == SourceImport
	now := s.now().UTC().Truncate(time.Microsecond)
	content := in.Content
	if content.Surfaces == nil {
		path := ""
		if owner != nil {
			path = owner.Path
		}
		content.Surfaces = s.surfaces.DefaultSurfaces(path)
	}
	// An imported duyuru keeps the end it had, or none (Imported).
	if in.Kind == KindDuyuru && content.ExpiresAt == nil && !history {
		start := now
		if content.PublishAt != nil && content.PublishAt.After(start) {
			start = *content.PublishAt
		}
		end := start.Add(DefaultAnnouncementLife).Truncate(time.Second)
		content.ExpiresAt = &end
	}
	content, warnings, err := check{s: s, c: c, kind: in.Kind, basis: a.Basis, owner: owner, now: now, history: history}.validate(ctx, content)
	if err != nil {
		return View{}, err
	}
	n := News{ID: o.id, Kind: in.Kind, OwnerTeamID: in.OwnerTeamID, Source: o.source, CreatedBy: &c.id, CreatedAt: now}
	draft := Version{ID: uuid.New(), Number: 1, State: StateDraft, CreatedBy: &c.id, CreatedAt: now, Content: content}
	ev := Event{ID: uuid.New(), NewsID: n.ID, VersionID: &draft.ID, VersionNumber: &draft.Number, Kind: EventCreated,
		OccurredAt: now, ActorID: &c.id, ActorBasis: o.basis, ActorViaGroupID: a.Via, OwnerTeamID: in.OwnerTeamID,
		Source: o.source, Surfaces: content.Surfaces, Note: o.note, CorrelationID: correlationID(ctx)}
	if err := s.store.Create(ctx, n, draft, ev); errors.Is(err, ErrMediaGone) {
		return View{}, problem(422, CodeMediaInvalid, "a Media can no longer be linked")
	} else if err != nil {
		return View{}, err
	}
	v, err := s.Get(ctx, p, n.ID)
	v.Warnings = warnings
	return v, err
}

// read reads n for the caller: ErrNotFound when they may not read it.
func (s *Service) read(ctx context.Context, c *caller, id uuid.UUID) (News, Access, error) {
	if !c.person {
		return News{}, Access{}, ErrNotFound
	}
	n, err := s.store.Get(ctx, id)
	if err != nil {
		return News{}, Access{}, err
	}
	a, err := c.newsAccess(ctx, n)
	if err != nil {
		return News{}, Access{}, err
	}
	if !a.Read {
		return News{}, Access{}, ErrNotFound
	}
	return n, a, nil
}

// Get answers GET /v1/news/{id}.
func (s *Service) Get(ctx context.Context, p authz.Principal, id uuid.UUID) (View, error) {
	c := s.callerOf(p)
	n, a, err := s.read(ctx, c, id)
	if err != nil {
		return View{}, err
	}
	if err := s.outcomes(ctx, c, n); err != nil {
		return View{}, err
	}
	v, err := s.view(ctx, c, n, a)
	if err != nil {
		return View{}, err
	}
	if v.LastDecided, err = s.store.LastDecided(ctx, id); err != nil {
		return View{}, err
	}
	v.LastDecided = n.removed.shown(v.LastDecided)
	if v.EmailSends, err = s.store.mails(ctx, s.store.pool, id); err != nil {
		return View{}, err
	}
	waits, sending := takeable(v.EmailSends)
	v.Can["withdrawEmail"] = v.Can["restrict"] && waits && !sending
	return s.answered(ctx, c, v)
}

// writable refuses a caller who reads n but may not write it.
func writable(a Access) error {
	switch {
	case a.Write:
		return nil
	case a.MemberAuthoringOff:
		return problem(403, CodeMemberAuthoringOff, "the Team's Leaders write its News; its members do not now")
	default:
		return problem(403, CodeNotWritable, "you may not write this News")
	}
}

// PatchDraft writes a JSON merge patch (RFC 7396) over the News's draft
// (PATCH /v1/news/{id}/draft): a field left out keeps its value, null
// clears it, an object merges, a list is replaced whole. revision is the
// If-Match the caller sent: a record changed since is 412. With no draft
// (the last version submitted or live, ticket 09) the patch makes a new
// draft from that version.
func (s *Service) PatchDraft(ctx context.Context, p authz.Principal, id uuid.UUID, revision int64, patch []byte) (View, error) {
	c := s.callerOf(p)
	n, a, err := s.read(ctx, c, id)
	if err != nil {
		return View{}, err
	}
	if err := writable(a); err != nil {
		return View{}, err
	}
	switch {
	case n.TrashedAt != nil:
		return View{}, problem(409, CodeTrashed, "the News is in the trash")
	case n.ArchivedAt != nil:
		return View{}, problem(409, CodeArchived, "the News is archived: unarchive it first")
	case n.Revision != revision:
		return View{}, problem(412, CodeVersionConflict, "the News changed since you read it")
	}
	// A new draft starts from what the latest version shows (an approved
	// one with YK's terms), never from what it once asked for.
	var base Content
	if v := n.Latest(); v != nil {
		base = v.Terms()
		if v.State != StateDraft {
			base.ChangeNote = ""
		}
		if v.State == StateLive {
			// Its e-mail was that version's: another is asked for anew.
			base.Email = nil
		}
	}
	next, err := applyPatch(base, patch)
	if err != nil {
		return View{}, err
	}
	var owner *identity.WorkspaceGroup
	if n.OwnerTeamID != nil {
		g, found, err := c.team(ctx, *n.OwnerTeamID)
		if err != nil {
			return View{}, err
		}
		if found {
			owner = &g
		}
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	next, warnings, err := check{s: s, c: c, kind: n.Kind, basis: a.Basis, owner: owner, news: &n.ID, before: base, now: now, removed: n.removed.addresses,
		history: Imported(n)}.validate(ctx, next)
	if err != nil {
		return View{}, err
	}
	saved, err := s.store.SaveDraft(ctx, id, revision, next, c.id, now)
	switch {
	case errors.Is(err, ErrRevision):
		return View{}, problem(412, CodeVersionConflict, "the News changed since you read it")
	case errors.Is(err, ErrTrashedRecord):
		return View{}, problem(409, CodeTrashed, "the News is in the trash")
	case errors.Is(err, ErrArchivedRecord):
		return View{}, problem(409, CodeArchived, "the News is archived: unarchive it first")
	case errors.Is(err, ErrMediaGone):
		return View{}, problem(422, CodeMediaInvalid, "a Media can no longer be linked")
	case err != nil:
		return View{}, err
	}
	if err := s.outcomes(ctx, c, saved); err != nil {
		return View{}, err
	}
	v, err := s.view(ctx, c, saved, a)
	if err != nil {
		return View{}, err
	}
	v.Warnings = warnings
	return s.answered(ctx, c, v)
}

// applyPatch merges patch (RFC 7396) over base and reads the result back
// strictly: a field the draft does not have is 400, kind and the owner
// Team 422 (they never change).
func applyPatch(base Content, patch []byte) (Content, error) {
	var p map[string]any
	dec := json.NewDecoder(bytes.NewReader(patch))
	dec.UseNumber()
	if err := dec.Decode(&p); err != nil || dec.More() || p == nil {
		return Content{}, ErrInvalid
	}
	for _, key := range []string{"kind", "ownerTeamId"} {
		if _, ok := p[key]; ok {
			return Content{}, fieldProblem(422, CodeKindImmutable, key, "a News keeps its kind and owner Team")
		}
	}
	raw, err := json.Marshal(base)
	if err != nil {
		return Content{}, err
	}
	var target map[string]any
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&target); err != nil {
		return Content{}, err
	}
	merged, err := json.Marshal(mergePatch(target, p))
	if err != nil {
		return Content{}, err
	}
	var out Content
	strict := json.NewDecoder(bytes.NewReader(merged))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&out); err != nil {
		return Content{}, ErrInvalid
	}
	return out, nil
}

// mergePatch is RFC 7396's MergePatch(target, patch).
func mergePatch(target any, patch any) any {
	p, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	t, ok := target.(map[string]any)
	if !ok {
		t = map[string]any{}
	}
	for key, value := range p {
		if value == nil {
			delete(t, key)
			continue
		}
		t[key] = mergePatch(t[key], value)
	}
	return t
}

// Trash puts a News never published in the trash (POST /v1/news/{id}/trash),
// with its trashed row; revision, when the caller sent If-Match, must be
// the record's.
func (s *Service) Trash(ctx context.Context, p authz.Principal, id uuid.UUID, revision *int64) (View, error) {
	c := s.callerOf(p)
	n, a, err := s.read(ctx, c, id)
	if err != nil {
		return View{}, err
	}
	if err := writable(a); err != nil {
		return View{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	ev := Event{ID: uuid.New(), NewsID: id, Kind: EventTrashed, OccurredAt: now, ActorID: &c.id, ActorBasis: a.Basis,
		ActorViaGroupID: a.Via, OwnerTeamID: n.OwnerTeamID, Source: sourceOf(ctx), CorrelationID: correlationID(ctx)}
	trashed, err := s.store.Trash(ctx, id, revision, c.id, now, ev)
	switch {
	case errors.Is(err, ErrRevision):
		return View{}, problem(412, CodeVersionConflict, "the News changed since you read it")
	case errors.Is(err, ErrTrashedRecord):
		return View{}, problem(409, CodeTrashed, "the News is in the trash")
	case errors.Is(err, ErrNotTrashable):
		return View{}, problem(409, CodeNotTrashable, "only a News never published, and not waiting for a decision, goes to the trash")
	case err != nil:
		return View{}, err
	}
	v, err := s.view(ctx, c, trashed, a)
	if err != nil {
		return View{}, err
	}
	return s.answered(ctx, c, v)
}

// The lists' views (GET /v1/news?view=).
const (
	// ViewMine: the News the caller wrote and still reads.
	ViewMine = "mine"
	// ViewTeam: the News of the Teams the caller leads (and those below).
	ViewTeam = "team"
	// ViewReview: members' versions waiting for a Leader (ticket 09):
	// the Teams the caller leads; every Team's for news:manage and
	// news:approve.
	ViewReview = "review"
	// ViewQueue: versions waiting for YK (news:approve).
	ViewQueue = "queue"
	// ViewAll: every News (news:manage, news:approve, DK, global:read).
	ViewAll = "all"
)

// ListParams are a list's query.
type ListParams struct {
	View     string
	State    string
	Team     *uuid.UUID
	Kind     string
	SeasonID *uuid.UUID
	Limit    int
	Cursor   string
}

// Page is a list's answer, with the names of the people it names (People:
// its items' createdBy, pending.submittedBy and pending.leaderReviewedBy).
type Page struct {
	Items      []Summary `json:"items"`
	NextCursor *string   `json:"nextCursor"`
	People     People    `json:"people"`
}

// Summary is a News in a list.
type Summary struct {
	ID           uuid.UUID       `json:"id"`
	Kind         string          `json:"kind"`
	OwnerTeamID  *uuid.UUID      `json:"ownerTeamId"`
	OwnerTeam    *TeamRef        `json:"ownerTeam"`
	Slug         *string         `json:"slug"`
	State        string          `json:"state"`
	PendingState string          `json:"pendingState,omitempty"`
	Title        string          `json:"title"`
	Surfaces     []string        `json:"surfaces"`
	PublishAt    *time.Time      `json:"publishAt"`
	CreatedBy    *uuid.UUID      `json:"createdBy,omitempty"`
	CreatedAt    time.Time       `json:"createdAt"`
	UpdatedAt    time.Time       `json:"updatedAt"`
	Revision     int64           `json:"revision"`
	Live         bool            `json:"live"`
	Can          map[string]bool `json:"can"`
	// Publication is where the News stands with its readers, as GET
	// /v1/news/{id} answers it.
	Publication string `json:"publication"`
	// FailingSince is since when its publication to inscribed fails (the
	// panel's "Yayın bekliyor").
	FailingSince *time.Time      `json:"failingSince,omitempty"`
	Pending      *PendingSummary `json:"pending,omitempty"`
}

// PendingSummary is the version waiting (before a Leader, before YK, or
// approved for later), in a list: what the review and approval queues show
// of it.
type PendingSummary struct {
	ID     uuid.UUID `json:"id"`
	Number int       `json:"number"`
	State  string    `json:"state"`
	Title  string    `json:"title"`
	// Surfaces and EmailRequested are what the version itself asks for
	// (not YK's terms).
	Surfaces         []string   `json:"surfaces"`
	EmailRequested   bool       `json:"emailRequested"`
	ChangeNote       string     `json:"changeNote"`
	SubmittedBy      *uuid.UUID `json:"submittedBy,omitempty"`
	SubmittedAt      *time.Time `json:"submittedAt,omitempty"`
	LeaderReviewedBy *uuid.UUID `json:"leaderReviewedBy,omitempty"`
	LeaderReviewedAt *time.Time `json:"leaderReviewedAt,omitempty"`
	// SurfaceRequests are the other Teams' sites it asks for.
	SurfaceRequests []SurfaceRequest `json:"surfaceRequests,omitempty"`
	// SurfaceOutcomes are what YK's approval would do now with each of its
	// surfaces: only while it waits for YK (in_review), and left out when the
	// Teams could not be read from Keycloak.
	SurfaceOutcomes []SurfaceOutcome `json:"surfaceOutcomes,omitempty"`
}

func pendingSummaryOf(v *Version) *PendingSummary {
	if v == nil {
		return nil
	}
	surfaces := v.Surfaces
	if surfaces == nil {
		surfaces = []string{}
	}
	return &PendingSummary{ID: v.ID, Number: v.Number, State: v.State, Title: v.Title, Surfaces: surfaces,
		EmailRequested: v.Email != nil && v.Email.Requested, ChangeNote: v.ChangeNote, SubmittedBy: v.SubmittedBy,
		SubmittedAt: v.SubmittedAt, LeaderReviewedBy: v.LeaderReviewedBy, LeaderReviewedAt: v.LeaderReviewedAt,
		SurfaceRequests: v.SurfaceRequests, SurfaceOutcomes: v.SurfaceOutcomes}
}

var states = []string{StateDraft, StateLeaderReview, StateInReview, StateApproved, StateLive, StateSuperseded, StateReturned,
	StateRejected, StateDropped, StateWithdrawn, StateTrashed}

// List answers GET /v1/news.
func (s *Service) List(ctx context.Context, p authz.Principal, params ListParams) (Page, error) {
	c := s.callerOf(p)
	if !c.person {
		return Page{}, ErrForbidden
	}
	if params.State != "" && !slices.Contains(states, params.State) {
		return Page{}, fieldProblem(400, "invalid_query", "state", "no such state")
	}
	if params.Kind != "" && params.Kind != KindHaber && params.Kind != KindDuyuru {
		return Page{}, fieldProblem(400, "invalid_query", "kind", "kind is haber or duyuru")
	}
	q := ListQuery{State: params.State, Kind: params.Kind, SeasonID: params.SeasonID, Team: params.Team, Limit: params.Limit}
	if params.Cursor != "" {
		after, err := parseCursor(params.Cursor)
		if err != nil {
			return Page{}, fieldProblem(400, "invalid_query", "cursor", "not a cursor")
		}
		q.After = &after
	}
	every := c.manage || c.approve
	switch params.View {
	case "", ViewMine:
		q.CreatedBy = &c.id
	case ViewTeam:
		led, err := s.ledTeams(ctx, c)
		if err != nil {
			return Page{}, err
		}
		q.OwnerTeams = led
	case ViewReview:
		q.PendingStates = []string{StateLeaderReview}
		if !every {
			led, err := s.ledTeams(ctx, c)
			if err != nil {
				return Page{}, err
			}
			q.OwnerTeams = led
		}
	case ViewQueue:
		if !c.approve {
			return Page{}, problem(403, CodeViewNotAllowed, "the approval queue is YK's")
		}
		q.PendingStates = []string{StateInReview}
	case ViewAll:
		if !c.readAll {
			return Page{}, problem(403, CodeViewNotAllowed, "every News is YK's and DK's to list")
		}
	default:
		return Page{}, fieldProblem(400, "invalid_query", "view", "view is mine, team, review, queue or all")
	}
	if q.Limit <= 0 || q.Limit > MaxPage {
		q.Limit = DefaultPage
	}
	out := Page{Items: []Summary{}, People: People{}}
	if q.OwnerTeams != nil && len(q.OwnerTeams) == 0 {
		return out, nil
	}
	list, err := s.store.List(ctx, q)
	if err != nil {
		return Page{}, err
	}
	for _, n := range list {
		a, err := c.newsAccess(ctx, n)
		if err != nil {
			return Page{}, err
		}
		if !a.Read {
			continue
		}
		if err := s.outcomes(ctx, c, n); err != nil {
			return Page{}, err
		}
		v, err := s.view(ctx, c, n, a)
		if err != nil {
			return Page{}, err
		}
		out.Items = append(out.Items, summaryOf(v))
	}
	if len(list) == q.Limit {
		last := list[len(list)-1]
		next := formatCursor(Cursor{UpdatedAt: last.UpdatedAt, ID: last.ID})
		out.NextCursor = &next
	}
	if out.People, err = s.people(ctx, pagePeople(out.Items)); err != nil {
		return Page{}, err
	}
	return out, nil
}

// pagePeople are the people a list's page names.
func pagePeople(items []Summary) []*uuid.UUID {
	out := make([]*uuid.UUID, 0, 3*len(items))
	for _, item := range items {
		out = append(out, item.CreatedBy)
		if item.Pending != nil {
			out = append(out, item.Pending.SubmittedBy, item.Pending.LeaderReviewedBy)
			for _, r := range item.Pending.SurfaceRequests {
				out = append(out, r.DecidedBy)
			}
		}
	}
	return out
}

func summaryOf(v View) Summary {
	out := Summary{ID: v.ID, Kind: v.Kind, OwnerTeamID: v.OwnerTeamID, OwnerTeam: v.OwnerTeam, Slug: v.Slug, State: v.State,
		PendingState: v.PendingState,
		CreatedBy:    v.CreatedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, Revision: v.Revision, Live: v.LiveVersionID != nil,
		Can: v.Can, Surfaces: []string{}, Publication: v.Publication, FailingSince: v.Inscribed.FailingSince,
		Pending: pendingSummaryOf(v.Pending)}
	if latest := v.Latest(); latest != nil {
		out.Title, out.Surfaces, out.PublishAt = latest.Title, latest.Surfaces, latest.PublishAt
	}
	return out
}

func formatCursor(c Cursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.UpdatedAt.UnixMicro(), 10) + "." + c.ID.String()))
}

func parseCursor(raw string) (Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return Cursor{}, err
	}
	at, id, ok := strings.Cut(string(b), ".")
	if !ok {
		return Cursor{}, ErrInvalid
	}
	micros, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return Cursor{}, err
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return Cursor{}, err
	}
	return Cursor{UpdatedAt: time.UnixMicro(micros).UTC(), ID: parsed}, nil
}

// ledTeams are the Teams the caller leads now (with those below them), as
// the decision reads them: their ids.
func (s *Service) ledTeams(ctx context.Context, c *caller) ([]uuid.UUID, error) {
	teams, err := s.dir.PersonTeams(ctx, c.id)
	if err != nil {
		return nil, unavailable(err)
	}
	out := []uuid.UUID{}
	for _, t := range teams {
		if t.Role != identity.TeamRoleLeader {
			continue
		}
		id, err := uuid.Parse(t.ID)
		if err != nil {
			continue
		}
		g, found, err := c.team(ctx, id)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		a, err := c.teamAccess(ctx, g)
		if err != nil {
			return nil, err
		}
		if a.Leader {
			out = append(out, id)
		}
	}
	return out, nil
}
