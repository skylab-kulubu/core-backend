package accessreview

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Directory reads Keycloak's Groups, their direct members, a person's Groups
// and the people an app role is given to (identity.Directory).
type Directory interface {
	ListGroups(ctx context.Context) ([]identity.Group, error)
	GetGroup(ctx context.Context, idOrPath string) (identity.Group, error)
	Members(ctx context.Context, groupID string) ([]identity.Person, error)
	GroupsForUser(ctx context.Context, userID uuid.UUID) ([]identity.Group, error)
	ClientRoleMappings(ctx context.Context, clientID, role string) ([]identity.Group, []identity.Person, error)
}

// Seasons reads the seasons (season.Store).
type Seasons interface {
	List(ctx context.Context, activeOnly bool) ([]season.Season, error)
}

// Accounts reads core's rows of people (user.Store).
type Accounts interface {
	Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error)
}

// Memberships decide who may change a Group's membership and change it, and
// take an app role off a person, as the routes do (identity.Service): their
// writes are authorized, recorded and mailed there. PrincipalFor is a
// person's rights now.
type Memberships interface {
	MembershipWriteDecision(ctx context.Context, p authz.Principal, groupRef string) (identity.MembershipDecision, error)
	PrincipalFor(ctx context.Context, userID uuid.UUID) (authz.Principal, error)
	RemoveDirectMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error
	UnassignApp(ctx context.Context, p authz.Principal, clientID string, in identity.AppAssignmentInput) error
}

// Mailer sends the reviews' mails (mail.SkyNotify).
type Mailer interface {
	AccessReviewConfigured() bool
	AccessReview(ctx context.Context, key string, m mail.AccessReview) error
}

// Teams are the Teams a Leader manages (identity.TeamDelegation), kept for a
// moment: what a list and a count show. An answer is decided by Memberships.
type Teams interface {
	// On reports whether Leaders manage their Teams at all.
	On() bool
	Tree(ctx context.Context, userID uuid.UUID, privileged bool) ([]identity.ManagedNode, error)
}

// Rosters read who sits in a Group's tree (teammail.DirectoryRosters).
type Rosters interface {
	MemberIDs(ctx context.Context, path string) ([]uuid.UUID, error)
}

// History is the Team audit record's last adds, assignments and removals
// (teamaudit.Postgres).
type History interface {
	LastMemberAdds(ctx context.Context, groups, people []uuid.UUID) ([]teamaudit.MemberAdd, error)
	LatestAppRows(ctx context.Context, client string) ([]teamaudit.Row, error)
	LastRemovals(ctx context.Context, people []uuid.UUID, since time.Time) ([]teamaudit.Removal, error)
}

// Config is what a Service takes.
type Config struct {
	Mode      Mode
	Rules     Rules
	Apps      []authz.App
	Store     *PostgresStore
	Directory Directory
	Seasons   Seasons
	Accounts  Accounts
	Teams     Teams
	Rosters   Rosters
	History   History
	Authz     authz.Authorizer
	// Mail is nil when core sends none; PanelURL is the panel's origin the
	// mails link to, empty for no link.
	Mail     Mailer
	PanelURL string
	Now      func() time.Time
	Logf     func(string, ...any)
	// RetryAfter is how soon the job looks again after a look that failed
	// or found another replica at work; RetryAfter (the constant) when 0.
	RetryAfter time.Duration
}

// mails reports whether core can mail the reviewers.
func (c Config) mails() bool { return c.Mail != nil && c.Mail.AccessReviewConfigured() }

// Service opens and closes the reviews (Run) and serves the routes.
type Service struct {
	config      Config
	memberships Memberships
	now         func() time.Time
	logf        func(string, ...any)
	wake        chan struct{}
	// page is the panel's page of the reviews, empty for none.
	page string

	mu       sync.Mutex
	gauges   gauges
	failures int64
	outcomes map[Outcome]int64
	mails    map[mailResult]int64
	admins   adminsEntry
	// pendingOff is until when PendingFor does not try, after it failed.
	pendingOff time.Time
	// warned is the last warning of each topic (warnOnce).
	warned map[string]string
}

// NewService checks config.
func NewService(config Config) (*Service, error) {
	switch {
	case config.Mode != ModeOff && config.Mode != ModeDryRun && config.Mode != ModeApply:
		return nil, fmt.Errorf("accessreview: mode %q", config.Mode)
	case config.Store == nil, config.Directory == nil, config.Seasons == nil, config.Accounts == nil, config.Teams == nil,
		config.Rosters == nil, config.Authz == nil:
		return nil, errors.New("accessreview: a dependency is missing")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Logf == nil {
		config.Logf = log.Printf
	}
	if config.RetryAfter <= 0 {
		config.RetryAfter = RetryAfter
	}
	page := ""
	if config.Mode != ModeOff {
		var err error
		if page, err = panelPage(config.PanelURL); err != nil {
			return nil, err
		}
	}
	if config.Mode == ModeApply && !config.mails() {
		config.Logf("access reviews: WARN SkyNotify is not configured (SKYNOTIFY_URL): reviewers are not mailed, and people answered remove are still taken out")
	}
	return &Service{config: config, now: func() time.Time { return config.Now().UTC() }, logf: config.Logf, wake: make(chan struct{}, 1), page: page,
		outcomes: map[Outcome]int64{}, mails: map[mailResult]int64{}, warned: map[string]string{}}, nil
}

// UseMemberships gives the service the identity service, before it serves a
// route or runs the job: identity is built after it.
func (s *Service) UseMemberships(m Memberships) { s.memberships = m }

// Mode is the configured mode.
func (s *Service) Mode() Mode {
	if s == nil {
		return ModeOff
	}
	return s.config.Mode
}

// On reports whether reviews run and the routes are served.
func (s *Service) On() bool { return s.Mode() != ModeOff }

// reach is what a caller sees and answers.
type reach struct {
	caller uuid.UUID
	// all: a reader of every Group (Privileged, DK).
	all bool
	// writer: a Privileged writer (ADMIN, YK).
	writer bool
	// admin: in ADMIN.
	admin bool
	// teams are the Teams the caller may change the membership of, for one
	// who is no writer.
	teams []uuid.UUID
}

// privileged is p's reach without the Teams they lead, which is all of a
// Privileged writer's; identity.ErrForbidden for a service account.
func (s *Service) privileged(p authz.Principal) (reach, error) {
	caller, err := uuid.Parse(p.ID)
	if err != nil || p.ServiceAccount || p.Product != "" {
		return reach{}, identity.ErrForbidden
	}
	return reach{
		caller: caller,
		all:    s.config.Authz.Allow(p, authz.Resource{Type: authz.TypeGroup}, authz.Read),
		writer: s.config.Authz.Allow(p, authz.Resource{Type: authz.TypeGroup}, authz.Update),
		admin:  s.config.Rules.admin(p),
		teams:  []uuid.UUID{},
	}, nil
}

// reachOf is p's reach; identity.ErrForbidden for someone who reviews
// nothing and for a service account.
func (s *Service) reachOf(ctx context.Context, p authz.Principal) (reach, error) {
	r, err := s.privileged(p)
	if err != nil || r.writer {
		return r, err
	}
	nodes, err := s.config.Teams.Tree(ctx, r.caller, false)
	if err != nil {
		return reach{}, directoryError(ctx, err)
	}
	var walk func([]identity.ManagedNode)
	walk = func(nodes []identity.ManagedNode) {
		for _, node := range nodes {
			if id, err := uuid.Parse(node.ID); err == nil && node.Can["members.write"] {
				r.teams = append(r.teams, id)
			}
			walk(node.Children)
		}
	}
	walk(nodes)
	if !r.all && len(r.teams) == 0 {
		return reach{}, identity.ErrForbidden
	}
	return r, nil
}

// shown narrows a read to what r sees; nil is everything.
func (r reach) shown() []uuid.UUID {
	if r.all {
		return nil
	}
	return r.teams
}

// admins is what is known of ADMIN when its items are judged. Unread, a
// Privileged writer outside it answers none of them: whether its members
// can answer for each other is not known.
type admins struct {
	read   bool
	people []uuid.UUID
}

// only reports whether person is the only member of ADMIN.
func (a admins) only(person uuid.UUID) bool {
	return a.read && len(a.people) == 1 && a.people[0] == person
}

// answers reports whether r answers items of t, their own aside. only says
// whether an ADMIN item is of ADMIN's only member, whom a Privileged writer
// answers for then.
func (r reach) answers(t Target, only bool) bool {
	switch t.Scope {
	case ScopeTeamMember:
		return r.writer || t.GroupID != nil && slices.Contains(r.teams, *t.GroupID)
	case ScopeAdmin:
		return r.writer && (r.admin || only)
	}
	return r.writer
}

// directoryError keeps a refusal or a cancelled request as it is and calls
// any other failure to read Keycloak ErrDirectory.
func directoryError(ctx context.Context, err error) error {
	var refused *identity.DelegationError
	if err == nil || ctx.Err() != nil || errors.As(err, &refused) || errors.Is(err, identity.ErrForbidden) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrDirectory, err)
}

const (
	// adminsTTL is how long a list or a count uses the ADMIN members read
	// last.
	adminsTTL = time.Minute
	// failureTTL is how long a list or a count takes a failed read as the
	// answer, rather than wait for Keycloak again.
	failureTTL = 15 * time.Second
	// pendingTimeout bounds PendingFor, which every page of the panel waits
	// for.
	pendingTimeout = 3 * time.Second
)

type adminsEntry struct {
	people  []uuid.UUID
	err     error
	expires time.Time
}

// errNoAdmins: ADMIN was read with nobody in it. The club always has one:
// Keycloak answered for a Group that was not there, or did not show it all.
var errNoAdmins = errors.New("accessreview: ADMIN reads empty")

// adminPeople are the people in ADMIN now, each once; fresh reads them
// again. ErrDirectory when they could not be read, or nobody was there.
func (s *Service) adminPeople(ctx context.Context, fresh bool) ([]uuid.UUID, error) {
	now := s.now()
	s.mu.Lock()
	entry := s.admins
	s.mu.Unlock()
	if !fresh && now.Before(entry.expires) {
		return entry.people, entry.err
	}
	entry = adminsEntry{expires: now.Add(adminsTTL)}
	entry.people, entry.err = s.readAdmins(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if entry.err != nil {
		entry.expires = now.Add(failureTTL)
	}
	s.mu.Lock()
	s.admins = entry
	s.mu.Unlock()
	return entry.people, entry.err
}

func (s *Service) readAdmins(ctx context.Context) ([]uuid.UUID, error) {
	var people []uuid.UUID
	for _, root := range s.config.Rules.roots(adminLabel) {
		ids, err := s.config.Rosters.MemberIDs(ctx, root)
		if err != nil {
			return nil, directoryError(ctx, err)
		}
		for _, id := range ids {
			if !slices.Contains(people, id) {
				people = append(people, id)
			}
		}
	}
	if len(people) == 0 {
		return nil, directoryError(ctx, errNoAdmins)
	}
	return people, nil
}

// adminsFor is what a read's ADMIN items are judged with, for a caller who
// is not in ADMIN. Keycloak failing makes them items they cannot answer now,
// and fails nothing else of the read.
func (s *Service) adminsFor(ctx context.Context) (admins, error) {
	people, err := s.adminPeople(ctx, false)
	if errors.Is(err, ErrDirectory) {
		s.warnOnce(adminLabel, "ADMIN could not be read: "+errorCode(err))
		return admins{}, nil
	}
	if err == nil {
		s.warnOnce(adminLabel, "")
	}
	return admins{read: err == nil, people: people}, err
}

// ReviewTarget is a target with its counts, as one caller sees it.
type ReviewTarget struct {
	TargetCounts
	// AppName is an app's name in core's catalogue.
	AppName string `json:"appName,omitempty"`
	// Pending is how many undecided items the caller may answer.
	Pending int `json:"pending"`
} //	@name	AccessReviewTargetProgress

// MissingApp is an app of core's catalogue that Keycloak had no client of.
type MissingApp struct {
	ClientID string `json:"clientId"`
	AppName  string `json:"appName,omitempty"`
} //	@name	AccessReviewMissingApp

// ReviewView is a review as the routes answer it.
type ReviewView struct {
	ID       uuid.UUID  `json:"id"`
	Kind     Kind       `json:"kind" enums:"yearly,manual"`
	Status   Status     `json:"status" enums:"opening,open,closing,closed"`
	SeasonID *uuid.UUID `json:"seasonId"`
	Scopes   []Scope    `json:"scopes"`
	// DryRun: a trial, its answers take nobody out.
	DryRun   bool      `json:"dryRun"`
	OpensAt  time.Time `json:"opensAt"`
	ClosesAt time.Time `json:"closesAt"`
	// OpenedAt is null while it is opening, and on a closed review that
	// never opened.
	OpenedAt *time.Time `json:"openedAt"`
	ClosedAt *time.Time `json:"closedAt"`
	// Counts are the caller's targets' counts added up.
	Counts Counts `json:"counts"`
	// Pending is how many undecided items the caller may answer.
	Pending int `json:"pending"`
	// Targets are the Teams, packages and apps the caller sees: every one
	// for a reader of Groups, their own Teams for a Leader. Empty once the
	// items are deleted.
	Targets []ReviewTarget `json:"targets"`
	// MissingApps are the apps left out of the review: Keycloak had no
	// client of them when it opened, so nobody had a role to review, or had
	// it no more later, and their items are gone. Empty for someone who
	// reads no app's items.
	MissingApps []MissingApp `json:"missingApps"`
	// Summary is what stays of a closed review once its items are deleted,
	// for a reader of Groups. Null before: its counts beside Counts, which
	// take the caller's own item as undecided, would say what was answered
	// about them.
	Summary *Summary `json:"summary"`
} //	@name	AccessReview

// List is every review, the newest first, each with what the caller sees of
// it.
func (s *Service) List(ctx context.Context, p authz.Principal) ([]ReviewView, error) {
	r, err := s.reachOf(ctx, p)
	if err != nil {
		return nil, err
	}
	reviews, err := s.config.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ReviewView, 0, len(reviews))
	for _, review := range reviews {
		view, err := s.view(ctx, r, review)
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, nil
}

func (s *Service) view(ctx context.Context, r reach, review Review) (ReviewView, error) {
	view := ReviewView{
		ID: review.ID, Kind: review.Kind, Status: review.StatusAt(s.now()), SeasonID: review.SeasonID, Scopes: review.Scopes,
		DryRun: review.DryRun, OpensAt: review.OpensAt, ClosesAt: review.ClosesAt, OpenedAt: review.OpenedAt, ClosedAt: review.ClosedAt,
		Targets: []ReviewTarget{}, MissingApps: []MissingApp{},
	}
	targets, err := s.progress(ctx, r, review, view.Status == StatusOpen)
	if err != nil {
		return ReviewView{}, err
	}
	for _, t := range targets {
		view.Counts.add(t.Counts)
		view.Pending += t.Pending
		view.Targets = append(view.Targets, t)
	}
	if !r.all {
		return view, nil
	}
	for _, client := range review.MissingApps {
		app, _ := authz.AppOf(s.config.Apps, client)
		view.MissingApps = append(view.MissingApps, MissingApp{ClientID: client, AppName: app.Name})
	}
	if len(targets) == 0 {
		view.Summary = review.Summary
	}
	return view, nil
}

// progress are the review's targets r sees; open says whether it takes
// answers, or nothing is pending.
func (s *Service) progress(ctx context.Context, r reach, review Review, open bool) ([]ReviewTarget, error) {
	counts, err := s.config.Store.Progress(ctx, review.ID, r.caller, r.shown())
	if err != nil {
		return nil, err
	}
	out := make([]ReviewTarget, 0, len(counts))
	for _, c := range counts {
		t := ReviewTarget{TargetCounts: c.TargetCounts}
		if app, ok := authz.AppOf(s.config.Apps, t.ClientID); ok {
			t.AppName = app.Name
		}
		if undecided := c.Undecided - c.own; open && undecided > 0 {
			only := false
			if t.Scope == ScopeAdmin && r.writer && !r.admin {
				known, err := s.adminsFor(ctx)
				if err != nil {
					return nil, err
				}
				only = known.read && len(known.people) == 1
			}
			if r.answers(t.Target, only) {
				t.Pending = undecided
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// ItemFilter narrows a review's items.
type ItemFilter struct {
	GroupID *uuid.UUID
	Scope   Scope
	State   State
	// Cursor is the page before's NextCursor.
	Cursor string
	// Limit is 1 to MaxPage; 0 is DefaultPage.
	Limit int
}

// Decider is who gave an answer.
type Decider struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
} //	@name	AccessReviewDecider

// ItemView is an item as the routes answer it. Names and addresses are read
// for the answer and never stored with the review.
type ItemView struct {
	ID uuid.UUID `json:"id"`
	Target
	// AppName is the app's name in core's catalogue, and Role the role, of
	// an app assignment.
	AppName string `json:"appName,omitempty"`
	Role    string `json:"role,omitempty"`
	// The person: names empty for an account core may no longer show, the
	// address masked (a***@example.com).
	UserID    uuid.UUID `json:"userId"`
	FirstName string    `json:"firstName"`
	LastName  string    `json:"lastName"`
	Email     string    `json:"email"`
	YTULinked bool      `json:"ytuLinked"`
	// Since is the last add or assignment core recorded; null when it
	// recorded none.
	Since *time.Time `json:"since"`
	// Decision is null while nobody answered, and with DecidedBy and
	// DecidedAt always on the caller's own item: nobody is shown what was
	// answered about them, or by whom. DecidedBy is null too once the
	// reviewer's account was erased.
	Decision  *Decision  `json:"decision" enums:"keep,remove"`
	DecidedBy *Decider   `json:"decidedBy"`
	DecidedAt *time.Time `json:"decidedAt"`
	// Gone: the membership or the assignment ended, by itself or by the
	// review; there is nothing left to answer.
	Gone bool `json:"gone"`
	// Outcome is what became of a remove answer once core acted on it: null
	// before, in a trial and on the caller's own item. While the review is
	// closing a failed one may be tried once more.
	Outcome *Outcome `json:"outcome" enums:"removed,gone,skipped_reviewer_lost_right,skipped_now_management,skipped_added_again,skipped_last_admin,failed"`
	// Self: the caller's own, which someone else answers. Filters and counts
	// take it as undecided whatever was answered.
	Self bool `json:"self"`
	// CanDecide is whether the caller may answer it now.
	CanDecide bool `json:"canDecide"`
} //	@name	AccessReviewItem

// ItemPage is a page of items.
type ItemPage struct {
	Items []ItemView `json:"items"`
	// NextCursor is the next page's cursor, null on the last page.
	NextCursor *string `json:"nextCursor"`
} //	@name	AccessReviewItemPage

// Items is a page of the review's items the caller sees: every one for a
// reader of Groups, those of their own Teams for a Leader, their own
// membership among them. The memberships of the page are read from Keycloak
// again: one that ended meanwhile is recorded gone.
func (s *Service) Items(ctx context.Context, p authz.Principal, id uuid.UUID, f ItemFilter) (ItemPage, error) {
	r, err := s.reachOf(ctx, p)
	if err != nil {
		return ItemPage{}, err
	}
	q := itemQuery{scope: f.Scope, group: f.GroupID, state: f.State, teams: r.shown(), caller: r.caller, limit: f.Limit}
	if q.limit == 0 {
		q.limit = DefaultPage
	}
	if q.limit < 0 || q.limit > MaxPage || f.Scope != "" && !f.Scope.Valid() || f.State != "" && !f.State.Valid() {
		return ItemPage{}, ErrInvalid
	}
	if f.Cursor != "" {
		if q.after, err = parseCursor(f.Cursor); err != nil {
			return ItemPage{}, err
		}
	}
	review, err := s.config.Store.Get(ctx, id)
	if err != nil {
		return ItemPage{}, err
	}
	size := q.limit
	q.limit++
	items, err := s.config.Store.Items(ctx, id, q)
	if err != nil {
		return ItemPage{}, err
	}
	page := ItemPage{}
	if len(items) > size {
		items = items[:size]
		next := cursorOf(items[size-1])
		page.NextCursor = &next
	}
	open := review.StatusAt(s.now()) == StatusOpen
	var known map[uuid.UUID]identity.Person
	if open {
		if known, err = s.refresh(ctx, review, items); err != nil {
			return ItemPage{}, err
		}
	}
	page.Items, err = s.views(ctx, r, items, known, open)
	return page, err
}

func cursorOf(i Item) string {
	raw, _ := json.Marshal(i.key())
	return base64.RawURLEncoding.EncodeToString(raw)
}

func parseCursor(token string) (*itemKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, ErrInvalid
	}
	var key itemKey
	if err := json.Unmarshal(raw, &key); err != nil || !key.Scope.Valid() || strings.ContainsRune(key.Of+key.Role, 0) {
		return nil, ErrInvalid
	}
	return &key, nil
}

// refresh compares items with Keycloak, marks the ones that ended (in items
// too) and answers the people it read, for the names of those core has no
// row of. A Group or a role that is not there now is left as it was: only
// the job, which reads every Group, calls it gone.
func (s *Service) refresh(ctx context.Context, review Review, items []Item) (map[uuid.UUID]identity.Person, error) {
	present, err := s.read(ctx, items)
	if err != nil {
		return nil, directoryError(ctx, err)
	}
	if err := s.config.Store.AddMissing(ctx, review.ID, present.absent); err != nil {
		return nil, err
	}
	now := s.now()
	var gone []Item
	for i := range items {
		if items[i].GoneAt == nil && present.lacks(items[i]) {
			items[i].GoneAt = &now
			gone = append(gone, items[i])
		}
	}
	removed, err := s.endedByReview(ctx, review, gone)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if slices.Contains(removed, items[i].ID) {
			items[i].Outcome = OutcomeRemoved
		}
	}
	if err := s.config.Store.MarkGone(ctx, idsOf(gone), removed, now); err != nil {
		return nil, err
	}
	s.applied(OutcomeRemoved, len(removed))
	return present.people, nil
}

func idsOf(items []Item) []uuid.UUID {
	out := make([]uuid.UUID, len(items))
	for i, item := range items {
		out[i] = item.ID
	}
	return out
}

func (s *Service) views(ctx context.Context, r reach, items []Item, known map[uuid.UUID]identity.Person, open bool) ([]ItemView, error) {
	ids := map[uuid.UUID]bool{}
	admin := false
	for _, item := range items {
		ids[item.UserID] = true
		if item.DecidedBy != nil && item.UserID != r.caller {
			ids[*item.DecidedBy] = true
		}
		admin = admin || item.Scope == ScopeAdmin
	}
	accounts := map[uuid.UUID]user.Account{}
	if len(ids) > 0 {
		var err error
		if accounts, err = s.config.Accounts.Accounts(ctx, keys(ids)); err != nil {
			return nil, err
		}
	}
	since, err := s.since(ctx, items)
	if err != nil {
		return nil, err
	}
	var adminNow admins
	if admin && open && r.writer && !r.admin {
		if adminNow, err = s.adminsFor(ctx); err != nil {
			return nil, err
		}
	}
	out := make([]ItemView, 0, len(items))
	for _, item := range items {
		view := ItemView{
			ID: item.ID, Target: item.Target, Role: item.Role, UserID: item.UserID, Since: since[item.ID],
			Gone: item.GoneAt != nil, Self: item.UserID == r.caller,
		}
		if app, ok := authz.AppOf(s.config.Apps, item.ClientID); ok {
			view.AppName = app.Name
		}
		account := accounts[item.UserID]
		switch {
		case account.Blocked:
		case account.Stored:
			view.FirstName, view.LastName, view.YTULinked = account.User.FirstName, account.User.LastName, account.User.YTULinked
			view.Email = masked(account.User.Email)
		default:
			person := known[item.UserID]
			view.FirstName, view.LastName, view.Email = person.FirstName, person.LastName, masked(person.Email)
		}
		if item.Decision != "" && !view.Self {
			view.Decision, view.DecidedAt = &item.Decision, item.DecidedAt
			if item.DecidedBy != nil {
				view.DecidedBy = &Decider{ID: *item.DecidedBy}
				if by := accounts[*item.DecidedBy]; by.Stored && !by.Blocked {
					view.DecidedBy.Name = strings.TrimSpace(by.User.FirstName + " " + by.User.LastName)
				}
			}
		}
		if item.Outcome != "" && !view.Self {
			view.Outcome = &item.Outcome
		}
		view.CanDecide = open && !view.Gone && !view.Self && r.answers(item.Target, adminNow.only(item.UserID))
		out = append(out, view)
	}
	return out, nil
}

func masked(address string) string {
	if strings.TrimSpace(address) == "" {
		return ""
	}
	return identity.MaskEmail(address)
}

func keys[K comparable, V any](m map[K]V) []K {
	out := make([]K, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// since are the items' last recorded adds and assignments, by item.
func (s *Service) since(ctx context.Context, items []Item) (map[uuid.UUID]*time.Time, error) {
	out := map[uuid.UUID]*time.Time{}
	if s.config.History == nil {
		return out, nil
	}
	groups, people, clients := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}, map[string]bool{}
	for _, item := range items {
		if item.GroupID != nil {
			groups[*item.GroupID], people[item.UserID] = true, true
		} else {
			clients[item.ClientID] = true
		}
	}
	type membership struct{ group, person uuid.UUID }
	added := map[membership]time.Time{}
	if len(groups) > 0 {
		adds, err := s.config.History.LastMemberAdds(ctx, keys(groups), keys(people))
		if err != nil {
			return nil, err
		}
		for _, add := range adds {
			added[membership{add.GroupID, add.UserID}] = add.At
		}
	}
	type assignment struct {
		client, role string
		person       uuid.UUID
	}
	assigned := map[assignment]time.Time{}
	for client := range clients {
		rows, err := s.config.History.LatestAppRows(ctx, client)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.Action == teamaudit.ActionAppAssign && row.TargetUserID != uuid.Nil && row.After != nil {
				assigned[assignment{client, row.After.Role, row.TargetUserID}] = row.OccurredAt
			}
		}
	}
	for _, item := range items {
		var at time.Time
		var ok bool
		if item.GroupID != nil {
			at, ok = added[membership{*item.GroupID, item.UserID}]
		} else {
			at, ok = assigned[assignment{item.ClientID, item.Role, item.UserID}]
		}
		if ok {
			out[item.ID] = &at
		}
	}
	return out, nil
}

// Answer is one item's answer in a request.
type Answer struct {
	ItemID   uuid.UUID `json:"itemId" format:"uuid" validate:"required"`
	Decision Decision  `json:"decision" enums:"keep,remove" validate:"required"`
} //	@name	AccessReviewAnswer

// Receipt says what became of a request's answers.
type Receipt struct {
	// Saved is how many were written.
	Saved int `json:"saved"`
	// Gone are the items whose membership or assignment ended before the
	// answer came: nothing was written for them and nothing is left to do.
	Gone      []uuid.UUID `json:"gone"`
	DecidedAt time.Time   `json:"decidedAt"`
} //	@name	AccessReviewDecisionReceipt

// Decide writes the caller's answers, 1 to MaxDecisions of them, each item
// once. Every item is decided on with the rights the caller has now; one
// they may not answer (their own among them) refuses the whole request, and
// nothing is written. An item that ended meanwhile does not: it is named in
// the receipt.
func (s *Service) Decide(ctx context.Context, p authz.Principal, id uuid.UUID, in []Answer) (Receipt, error) {
	caller, err := uuid.Parse(p.ID)
	if err != nil || p.ServiceAccount || p.Product != "" {
		return Receipt{}, identity.ErrForbidden
	}
	answers := map[uuid.UUID]Decision{}
	for _, a := range in {
		if a.ItemID == uuid.Nil || a.Decision != Keep && a.Decision != Remove {
			return Receipt{}, ErrInvalid
		}
		answers[a.ItemID] = a.Decision
	}
	if len(in) == 0 || len(in) > MaxDecisions || len(answers) != len(in) {
		return Receipt{}, ErrInvalid
	}
	now := s.now()
	review, err := s.config.Store.Get(ctx, id)
	if err != nil {
		return Receipt{}, err
	}
	if err := review.takesAnswers(now); err != nil {
		return Receipt{}, err
	}
	items, err := s.config.Store.ItemsByID(ctx, id, keys(answers))
	if err != nil {
		return Receipt{}, err
	}
	rights := &rights{s: s, p: p, caller: caller, groups: map[uuid.UUID]groupRight{}}
	var refused []RefusedItem
	for _, a := range in {
		item, ok := items[a.ItemID]
		if !ok || item.GoneAt != nil {
			delete(answers, a.ItemID)
			continue
		}
		right, err := rights.to(ctx, item)
		switch {
		case err != nil:
			return Receipt{}, err
		case right.gone:
			delete(answers, a.ItemID)
		case right.code != "":
			refused = append(refused, RefusedItem{ItemID: a.ItemID, Code: right.code})
		}
	}
	if len(refused) > 0 {
		code := refused[0].Code
		if slices.ContainsFunc(refused, func(r RefusedItem) bool { return r.Code == CodeSelfReview }) {
			code = CodeSelfReview
		}
		return Receipt{}, &RefusalError{Status: http.StatusForbidden, Code: code, Items: refused}
	}
	written := map[uuid.UUID]bool{}
	if len(answers) > 0 {
		if written, err = s.config.Store.Decide(ctx, id, caller, answers, now); err != nil {
			return Receipt{}, err
		}
	}
	receipt := Receipt{Saved: len(written), Gone: []uuid.UUID{}, DecidedAt: now}
	for _, a := range in {
		if !written[a.ItemID] {
			receipt.Gone = append(receipt.Gone, a.ItemID)
		}
	}
	return receipt, nil
}

// rights are a caller's rights to a request's items, each Group's read once.
type rights struct {
	s      *Service
	p      authz.Principal
	caller uuid.UUID
	groups map[uuid.UUID]groupRight
	admins admins
}

// groupRight is one right: code names a refusal, gone says the Group is not
// there.
type groupRight struct {
	code string
	gone bool
}

func (r *rights) to(ctx context.Context, item Item) (groupRight, error) {
	if item.UserID == r.caller {
		return groupRight{code: CodeSelfReview}, nil
	}
	if item.Scope == ScopeTeamMember {
		right, ok := r.groups[*item.GroupID]
		if !ok {
			var err error
			if right, err = r.team(ctx, *item.GroupID); err != nil {
				return groupRight{}, err
			}
			r.groups[*item.GroupID] = right
		}
		return right, nil
	}
	allowed := r.s.config.Authz.Allow(r.p, authz.Resource{Type: authz.TypeGroup}, authz.Update)
	if item.Scope == ScopeAdmin && allowed && !r.s.config.Rules.admin(r.p) {
		if !r.admins.read {
			people, err := r.s.adminPeople(ctx, true)
			if err != nil {
				return groupRight{}, err
			}
			r.admins = admins{read: true, people: people}
		}
		allowed = r.admins.only(item.UserID)
	}
	if !allowed {
		return groupRight{code: CodeForbidden}, nil
	}
	return groupRight{}, nil
}

// team is the right to answer for the members of the Team group: whoever may
// change its membership now, wherever it sits now. A Leader is refused a
// deleted Team as one they do not manage, so a refusal looks whether it is
// there.
func (r *rights) team(ctx context.Context, group uuid.UUID) (groupRight, error) {
	_, err := r.s.memberships.MembershipWriteDecision(ctx, r.p, group.String())
	var refused *identity.DelegationError
	switch {
	case err == nil:
		return groupRight{}, nil
	case errors.Is(err, identity.ErrNotFound):
		return groupRight{gone: true}, nil
	case errors.Is(err, identity.ErrForbidden), errors.As(err, &refused) && refused.Status == http.StatusForbidden:
		if _, err := r.s.config.Directory.Members(ctx, group.String()); errors.Is(err, identity.ErrNotFound) {
			return groupRight{gone: true}, nil
		}
		return groupRight{code: CodeForbidden}, nil
	}
	return groupRight{}, directoryError(ctx, err)
}

// StartInput is a manual review's request. Opens is any moment of its first
// Istanbul day, Closes of its last.
type StartInput struct {
	Opens  time.Time
	Closes time.Time
	Scopes []Scope
}

// Start opens a review by hand, for a Privileged writer: MinDays to MaxDays
// long, from MaxAhead days from today at the latest, one at a time. One whose
// first day is today opens as soon as Keycloak is read.
func (s *Service) Start(ctx context.Context, p authz.Principal, in StartInput) (ReviewView, error) {
	r, err := s.writer(p)
	if err != nil {
		return ReviewView{}, err
	}
	scopes := slices.Clone(in.Scopes)
	slices.Sort(scopes)
	if len(scopes) == 0 || len(slices.Compact(scopes)) != len(in.Scopes) || slices.ContainsFunc(scopes, func(s Scope) bool { return !s.Valid() }) {
		return ReviewView{}, ErrInvalid
	}
	now := s.now()
	if n, first := days(in.Opens, in.Closes), days(now, in.Opens); n < MinDays || n > MaxDays || first < 1 || first > MaxAhead+1 {
		return ReviewView{}, errPeriod
	}
	opens := startOfDay(in.Opens)
	if opens.Before(now) {
		opens = now
	}
	review := Review{
		ID: uuid.New(), Kind: KindManual, Scopes: in.Scopes, DryRun: s.config.Mode != ModeApply, OpensAt: opens, ClosesAt: endOfDay(in.Closes),
		Status: StatusOpening, CreatedBy: &r.caller, CreatedAt: now,
	}
	created, err := s.config.Store.Create(ctx, review)
	if err != nil {
		return ReviewView{}, err
	}
	if !created {
		return ReviewView{}, errRunning
	}
	s.Wake()
	return s.view(ctx, r, review)
}

// writer is p's reach when they start and close reviews: a Privileged
// writer.
func (s *Service) writer(p authz.Principal) (reach, error) {
	r, err := s.privileged(p)
	if err == nil && !r.writer {
		err = identity.ErrForbidden
	}
	return r, err
}

// Close closes the review before its last day, for a Privileged writer: no
// more answers are taken and the job does the rest. One that has no items
// yet ends at once; a yearly one starts anew when the job looks next, within
// the hour. Only ACCESS_REVIEWS_MODE=off keeps it from coming back.
func (s *Service) Close(ctx context.Context, p authz.Principal, id uuid.UUID) (ReviewView, error) {
	r, err := s.writer(p)
	if err != nil {
		return ReviewView{}, err
	}
	review, err := s.config.Store.Get(ctx, id)
	if err != nil {
		return ReviewView{}, err
	}
	now := s.now()
	done := false
	switch review.StatusAt(now) {
	case StatusOpening:
		done, err = s.config.Store.Close(ctx, id, StatusOpening, nil, nil, now)
	case StatusOpen:
		if done, err = s.config.Store.StopAnswers(ctx, id, now); done {
			s.Wake()
		}
	}
	if err != nil {
		return ReviewView{}, err
	}
	if !done {
		return ReviewView{}, errClosed
	}
	if review, err = s.config.Store.Get(ctx, id); err != nil {
		return ReviewView{}, err
	}
	return s.view(ctx, r, review)
}

// Pending is what waits for a reviewer in the open review.
type Pending struct {
	ID       uuid.UUID `json:"id"`
	ClosesAt time.Time `json:"closesAt"`
	// PendingItems is how many undecided items the person may answer.
	PendingItems int `json:"pendingItems"`
	// Trial is whether its answers take nobody out (dryRun).
	Trial bool `json:"trial"`
} //	@name	AccessReviewPending

// PendingFor is the open review as p's capabilities show it; nil when none
// is open or p answers nothing in it. It takes no longer than
// pendingTimeout, and for a moment after a failure it is nil without
// another try.
func (s *Service) PendingFor(ctx context.Context, p authz.Principal) (*Pending, error) {
	if !s.On() {
		return nil, nil
	}
	s.mu.Lock()
	off := s.now().Before(s.pendingOff)
	s.mu.Unlock()
	if off {
		return nil, nil
	}
	bounded, cancel := context.WithTimeout(ctx, pendingTimeout)
	defer cancel()
	out, err := s.pendingFor(bounded, p)
	if err != nil && ctx.Err() == nil {
		s.count(func() { s.pendingOff = s.now().Add(failureTTL) })
	}
	return out, err
}

func (s *Service) pendingFor(ctx context.Context, p authz.Principal) (*Pending, error) {
	review, err := s.config.Store.Running(ctx)
	if errors.Is(err, ErrNotFound) || err == nil && review.StatusAt(s.now()) != StatusOpen {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := s.reachOf(ctx, p)
	if errors.Is(err, identity.ErrForbidden) || err == nil && !r.writer && len(r.teams) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	targets, err := s.progress(ctx, r, review, true)
	if err != nil {
		return nil, err
	}
	out := &Pending{ID: review.ID, ClosesAt: review.ClosesAt, Trial: review.DryRun}
	for _, t := range targets {
		out.PendingItems += t.Pending
	}
	return out, nil
}
