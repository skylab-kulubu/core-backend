package accessrequest

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"golang.org/x/sync/errgroup"
)

// Memberships decides who may change a Group's membership and makes the add
// (identity.Service).
type Memberships interface {
	MembershipWriteDecision(ctx context.Context, p authz.Principal, groupRef string) (identity.MembershipDecision, error)
	MembershipAccessTo(ctx context.Context, p authz.Principal, groupIDs []string) (map[string]identity.MembershipAccess, error)
	GroupProtected(ctx context.Context, groupID string) (bool, error)
	CheckLeaderAdd(ctx context.Context, groupID string, userID uuid.UUID) error
	AddMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error
}

// Teams reads the Teams and who is in them (identity.TeamDelegation).
type Teams interface {
	RequestTeams(ctx context.Context) (map[string]identity.RequestTeam, error)
	PersonTeams(ctx context.Context, userID uuid.UUID) ([]identity.PersonTeam, error)
	WorkspaceGroupGone(ctx context.Context, id string) (bool, error)
	IsTeam(g identity.Group) bool
}

// Groups reads the Groups a person is directly in (identity.Directory).
type Groups interface {
	GroupsForUser(ctx context.Context, userID uuid.UUID) ([]identity.Group, error)
}

// Accounts reads core's rows of people (user.Store).
type Accounts interface {
	Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error)
}

// Config is what a Service takes.
type Config struct {
	Enabled     bool
	Store       *PostgresStore
	Memberships Memberships
	Teams       Teams
	Groups      Groups
	Accounts    Accounts
	Mail        MailConfig
	Now         func() time.Time
	Logf        func(string, ...any)
}

// Service serves the routes, sends the mails (Work) and ends the requests
// whose day has passed (Maintain).
type Service struct {
	config Config
	now    func() time.Time
	logf   func(string, ...any)
	counts counts

	mu      sync.Mutex
	pending map[uuid.UUID]pendingCount
}

// NewService checks config.
func NewService(config Config) (*Service, error) {
	if config.Store == nil {
		return nil, errors.New("accessrequest: no store")
	}
	if config.Enabled {
		if err := config.Mail.check(); err != nil {
			return nil, err
		}
		if config.Memberships == nil || config.Teams == nil || config.Groups == nil || config.Accounts == nil {
			return nil, errors.New("accessrequest: no memberships, teams, groups or accounts")
		}
	}
	s := &Service{config: config, now: config.Now, logf: config.Logf, counts: newCounts(), pending: map[uuid.UUID]pendingCount{}}
	if s.now == nil {
		s.now = time.Now
	}
	if s.logf == nil {
		s.logf = log.Printf
	}
	return s, nil
}

// Enabled reports whether the routes are served.
func (s *Service) Enabled() bool { return s != nil && s.config.Enabled }

// person is the caller, a person and no service.
func person(p authz.Principal) (uuid.UUID, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil || p.ServiceAccount || p.Product != "" {
		return uuid.Nil, identity.ErrForbidden
	}
	return id, nil
}

// active is person with an active account.
func (s *Service) active(ctx context.Context, p authz.Principal) (uuid.UUID, error) {
	id, err := person(p)
	if err != nil {
		return uuid.Nil, err
	}
	accounts, err := s.config.Accounts.Accounts(ctx, []uuid.UUID{id})
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: account", ErrUnavailable)
	}
	if !isActive(accounts[id]) {
		return uuid.Nil, identity.ErrForbidden
	}
	return id, nil
}

func isActive(a user.Account) bool {
	return a.Stored && !a.Blocked && a.User.AccountState == user.AccountActive
}

// teams are the Teams as core keeps them.
func (s *Service) teams(ctx context.Context) (map[string]identity.RequestTeam, error) {
	teams, err := s.config.Teams.RequestTeams(ctx)
	return teams, unread(err, "teams")
}

// unread is err, a failed read of what, as ErrUnavailable unless it already
// says what the answer is.
func unread(err error, what string) error {
	var refused *identity.DelegationError
	if err == nil || errors.As(err, &refused) {
		return err
	}
	return fmt.Errorf("%w: %s", ErrUnavailable, what)
}

// TargetState is what a person is to a Team they could ask to join.
type TargetState string

const (
	// TargetMember: in the Team or a Sub-team of it, or a Leader over it.
	TargetMember      TargetState = "member"
	TargetPending     TargetState = "pending"
	TargetRequestable TargetState = "requestable"
)

// Target is a Team a request may name.
type Target struct {
	ID          string                 `json:"id"`
	Code        string                 `json:"code" example:"WEBLAB"`
	Path        string                 `json:"path" example:"/UYELER/ARGE/WEBLAB"`
	DisplayName identity.LocalizedText `json:"displayName"`
	State       TargetState            `json:"state" enums:"member,pending,requestable" example:"requestable"`
	// RequestableFrom is when the Team takes the person's request again
	// after a denial; absent when it does now.
	RequestableFrom *time.Time `json:"requestableFrom,omitempty"`
} //	@name	AccessRequestTarget

// Targets are the publicly listed Teams and their Sub-teams, in path order,
// without the protected ones.
func (s *Service) Targets(ctx context.Context, p authz.Principal) ([]Target, error) {
	id, err := s.active(ctx, p)
	if err != nil {
		return nil, err
	}
	teams, err := s.teams(ctx)
	if err != nil {
		return nil, err
	}
	mine, err := s.config.Teams.PersonTeams(ctx, id)
	if err != nil {
		return nil, unread(err, "person's teams")
	}
	now := s.now()
	requests, err := s.config.Store.Of(ctx, id, now.Add(-DeniedCooldown))
	if err != nil {
		return nil, err
	}
	out := []Target{}
	for groupID, team := range teams {
		if !team.Listed || team.Protected {
			continue
		}
		target := Target{ID: groupID, Code: team.Group.Name, Path: team.Group.Path, DisplayName: team.DisplayName, State: TargetRequestable}
		for _, r := range requests {
			if r.GroupID.String() != groupID {
				continue
			}
			switch r.StatusAt(now) {
			case StatusPending:
				target.State = TargetPending
			case StatusDenied:
				from := r.FinishedAt.Add(DeniedCooldown)
				target.RequestableFrom = &from
			}
		}
		if slices.ContainsFunc(mine, func(t identity.PersonTeam) bool { return t.ID == groupID }) {
			target.State, target.RequestableFrom = TargetMember, nil
		}
		out = append(out, target)
	}
	slices.SortFunc(out, func(a, b Target) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// Mine is one of the caller's own requests.
type Mine struct {
	ID      uuid.UUID `json:"id"`
	GroupID uuid.UUID `json:"groupId"`
	// TeamName is the Team as the mails name it.
	TeamName string `json:"teamName" example:"WEBLAB · Web Geliştirme"`
	// Justification is gone once the request is finished.
	Justification string    `json:"justification,omitempty"`
	Status        Status    `json:"status" enums:"pending,approved,denied,expired,cancelled,void" example:"pending"`
	CreatedAt     time.Time `json:"createdAt"`
	// ExpiresAt is the end of the last day, 23:59:59 in Istanbul.
	ExpiresAt  time.Time  `json:"expiresAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
} //	@name	MyAccessRequest

// teamName names r's Team, by its path when core does not know it any more.
func teamName(r Request, teams map[string]identity.RequestTeam) string {
	if team, ok := teams[r.GroupID.String()]; ok {
		return teammail.GroupName(team.Group)
	}
	return teammail.GroupName(identity.Group{Path: r.GroupPath})
}

func mine(r Request, name string, now time.Time) Mine {
	out := Mine{ID: r.ID, GroupID: r.GroupID, TeamName: name, Status: r.StatusAt(now), CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt.In(istanbul), FinishedAt: r.FinishedAt}
	if out.Status == StatusPending {
		out.Justification = r.Justification
	}
	return out
}

// Create asks for the caller to join the Team groupRef.
func (s *Service) Create(ctx context.Context, p authz.Principal, groupRef, why string) (Mine, error) {
	out, err := s.create(ctx, p, groupRef, why)
	s.refused("create", groupRef, err)
	if err == nil {
		s.counts.add(resultCreated, 1)
	}
	return out, err
}

func (s *Service) create(ctx context.Context, p authz.Principal, groupRef, why string) (Mine, error) {
	id, err := s.active(ctx, p)
	if err != nil {
		return Mine{}, err
	}
	if why, err = justification(why); err != nil {
		return Mine{}, err
	}
	groupID, err := uuid.Parse(groupRef)
	if err != nil {
		return Mine{}, errTarget
	}
	teams, err := s.teams(ctx)
	if err != nil {
		return Mine{}, err
	}
	team, ok := teams[groupID.String()]
	if !ok || !team.Listed || team.Protected {
		return Mine{}, errTarget
	}
	protected, err := s.config.Memberships.GroupProtected(ctx, groupID.String())
	switch {
	case errors.Is(err, identity.ErrNotFound) || err == nil && protected:
		return Mine{}, errTarget
	case err != nil:
		return Mine{}, unread(err, "protection")
	}
	in, err := s.config.Teams.PersonTeams(ctx, id)
	if err != nil {
		return Mine{}, unread(err, "person's teams")
	}
	if slices.ContainsFunc(in, func(t identity.PersonTeam) bool { return t.ID == groupID.String() }) {
		return Mine{}, errMember
	}
	now := s.now()
	r := Request{ID: uuid.New(), RequesterID: id, GroupID: groupID, GroupPath: team.Group.Path, Justification: why,
		Status: StatusPending, CreatedAt: now, ExpiresAt: lastMoment(now)}
	if err := s.config.Store.Create(ctx, r); err != nil {
		return Mine{}, err
	}
	return mine(r, teammail.GroupName(team.Group), now), nil
}

// ListMine are the caller's waiting requests and those finished in the last
// 90 days, newest first.
func (s *Service) ListMine(ctx context.Context, p authz.Principal) ([]Mine, error) {
	id, err := person(p)
	if err != nil {
		return nil, err
	}
	now := s.now()
	rows, err := s.config.Store.Of(ctx, id, now.Add(-RecentPeriod))
	if err != nil || len(rows) == 0 {
		return []Mine{}, err
	}
	teams, err := s.teams(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := s.config.Groups.GroupsForUser(ctx, id)
	if err != nil {
		return nil, unread(err, "groups")
	}
	out := make([]Mine, 0, len(rows))
	for _, r := range rows {
		if r, err = s.current(ctx, r, teams, groups); err != nil {
			return nil, err
		}
		out = append(out, mine(r, teamName(r, teams), now))
	}
	return out, nil
}

// current is r as groups, the Groups the person is directly in, and teams make
// it. It ends as approved when they have joined the Team another way, and as
// void when the Team is protected now or gone: missing from the realm's Groups
// and unknown when asked for alone, since one 404 may be a passing fault.
func (s *Service) current(ctx context.Context, r Request, teams map[string]identity.RequestTeam, groups []identity.Group) (Request, error) {
	now := s.now()
	if r.StatusAt(now) != StatusPending {
		return r, nil
	}
	if directlyIn(groups, r) {
		if err := s.end(ctx, r.ID, StatusApproved, resultApproved); err != nil {
			return r, err
		}
		r.Status, r.FinishedAt = StatusApproved, &now
		return r, nil
	}
	team, known := teams[r.GroupID.String()]
	void := team.Protected
	if !known {
		var err error
		if void, err = s.config.Teams.WorkspaceGroupGone(ctx, r.GroupID.String()); err != nil {
			return r, unread(err, "group")
		}
	}
	if !void {
		return r, nil
	}
	if err := s.end(ctx, r.ID, StatusVoid, resultVoid); err != nil {
		return r, err
	}
	r.Status, r.FinishedAt = StatusVoid, &now
	return r, nil
}

func directlyIn(groups []identity.Group, r Request) bool {
	return slices.ContainsFunc(groups, func(g identity.Group) bool { return g.ID == r.GroupID.String() })
}

// end ends a request nobody decided.
func (s *Service) end(ctx context.Context, id uuid.UUID, status Status, result string) error {
	ended, err := s.config.Store.End(ctx, id, status, nil, s.now())
	if ended {
		s.counts.add(result, 1)
	}
	return err
}

// Cancel takes the caller's own waiting request back; again changes nothing.
func (s *Service) Cancel(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	caller, err := person(p)
	if err != nil {
		return err
	}
	r, err := s.config.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	if r.RequesterID != caller {
		return ErrNotFound
	}
	if r.Status == StatusCancelled {
		return nil
	}
	ended, err := s.config.Store.End(ctx, id, StatusCancelled, nil, s.now())
	switch {
	case err != nil:
		return err
	case !ended:
		return errClosed
	}
	s.counts.add(resultCancelled, 1)
	return nil
}

// Requester is who asks, as the approver sees them.
type Requester struct {
	Name string `json:"name" example:"Ada Yılmaz"`
	// Email is masked (a***@example.com).
	Email     string `json:"email" example:"a***@example.com"`
	YTULinked bool   `json:"ytuLinked"`
} //	@name	AccessRequester

// Item is a waiting request of the approvers' list.
type Item struct {
	ID            uuid.UUID `json:"id"`
	GroupID       uuid.UUID `json:"groupId"`
	TeamName      string    `json:"teamName" example:"WEBLAB · Web Geliştirme"`
	Requester     Requester `json:"requester"`
	Justification string    `json:"justification,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	// ExpiresAt is the end of the last day, 23:59:59 in Istanbul.
	ExpiresAt time.Time `json:"expiresAt"`
	// CanDecide: the caller may approve or deny it. A Privileged reader may
	// not, and nobody their own.
	CanDecide bool `json:"canDecide"`
} //	@name	AccessRequest

// seen are the waiting requests p may see, newest first, and what p may do
// with each one's Group. Those of an account that is not active are left out.
func (s *Service) seen(ctx context.Context, p authz.Principal) ([]Request, map[string]identity.MembershipAccess, map[uuid.UUID]user.Account, error) {
	rows, err := s.config.Store.Waiting(ctx, s.now())
	if err != nil || len(rows) == 0 {
		return nil, nil, nil, err
	}
	var groupIDs []string
	for _, r := range rows {
		if id := r.GroupID.String(); !slices.Contains(groupIDs, id) {
			groupIDs = append(groupIDs, id)
		}
	}
	access, err := s.config.Memberships.MembershipAccessTo(ctx, p, groupIDs)
	if err != nil {
		return nil, nil, nil, unread(err, "access")
	}
	rows = slices.DeleteFunc(rows, func(r Request) bool { return !access[r.GroupID.String()].Read })
	if len(rows) == 0 {
		return nil, nil, nil, nil
	}
	accounts, err := s.config.Accounts.Accounts(ctx, requesters(rows))
	if err != nil {
		return nil, nil, nil, err
	}
	rows = slices.DeleteFunc(rows, func(r Request) bool { return !isActive(accounts[r.RequesterID]) })
	return rows, access, accounts, nil
}

// requesters are the people of rows, each once.
func requesters(rows []Request) []uuid.UUID {
	var out []uuid.UUID
	for _, r := range rows {
		if !slices.Contains(out, r.RequesterID) {
			out = append(out, r.RequesterID)
		}
	}
	return out
}

// groupReads is how many people's Groups List reads at once.
const groupReads = 8

// List are the waiting requests the caller may decide, newest first; a
// Privileged reader sees every one.
func (s *Service) List(ctx context.Context, p authz.Principal) ([]Item, error) {
	caller, err := person(p)
	if err != nil {
		return nil, err
	}
	out := []Item{}
	rows, access, accounts, err := s.seen(ctx, p)
	if err != nil || len(rows) == 0 {
		return out, err
	}
	teams, err := s.teams(ctx)
	if err != nil {
		return nil, err
	}
	people := requesters(rows)
	groups := make([][]identity.Group, len(people))
	var reads errgroup.Group
	reads.SetLimit(groupReads)
	for i, id := range people {
		reads.Go(func() error {
			// One whose Groups cannot be read stays in the list: the
			// approval reads them again.
			groups[i], _ = s.config.Groups.GroupsForUser(ctx, id)
			return nil
		})
	}
	_ = reads.Wait()
	for _, r := range rows {
		if r, err = s.current(ctx, r, teams, groups[slices.Index(people, r.RequesterID)]); err != nil {
			return nil, err
		}
		if r.Status != StatusPending {
			continue
		}
		a := accounts[r.RequesterID]
		out = append(out, Item{ID: r.ID, GroupID: r.GroupID, TeamName: teamName(r, teams),
			Requester:     Requester{Name: strings.TrimSpace(a.User.FirstName + " " + a.User.LastName), Email: identity.MaskEmail(a.User.Email), YTULinked: a.User.YTULinked},
			Justification: r.Justification, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt.In(istanbul),
			CanDecide: access[r.GroupID.String()].Write && r.RequesterID != caller})
	}
	return out, nil
}

// Decided is the answer to a decision.
type Decided struct {
	ID     uuid.UUID `json:"id"`
	Status Status    `json:"status" enums:"approved,denied" example:"approved"`
} //	@name	DecidedAccessRequest

// decidable is the request id and the caller, who may change its Team's
// membership now. A Team that is protected by now or gone ends the request
// as void. leader: the caller decides as a Leader.
func (s *Service) decidable(ctx context.Context, p authz.Principal, id uuid.UUID) (r Request, caller uuid.UUID, leader bool, err error) {
	if caller, err = person(p); err != nil {
		return r, caller, false, err
	}
	if r, err = s.config.Store.Get(ctx, id); err != nil {
		return r, caller, false, err
	}
	ref := r.GroupID.String()
	decision, err := s.config.Memberships.MembershipWriteDecision(ctx, p, ref)
	var refused *identity.DelegationError
	protected := errors.As(err, &refused) && refused.Code == authz.RefusalProtectedGroup
	if err != nil && !protected && !errors.Is(err, identity.ErrNotFound) {
		return r, caller, false, err
	}
	if r.RequesterID == caller {
		return r, caller, false, errOwn
	}
	if r.StatusAt(s.now()) != StatusPending {
		// Told below what became of it.
		return r, caller, false, nil
	}
	gone := false
	switch {
	case errors.Is(err, identity.ErrNotFound):
		// One 404 may be a passing fault: asked for again.
		if gone, err = s.config.Teams.WorkspaceGroupGone(ctx, ref); err != nil {
			return r, caller, false, unread(err, "group")
		}
		if !gone {
			return r, caller, false, fmt.Errorf("%w: group", ErrUnavailable)
		}
	case !protected:
		// Moved out of the Teams.
		gone = !s.config.Teams.IsTeam(decision.Group)
	}
	leader = decision.Basis == teamaudit.BasisLeader
	if !gone && !protected && !leader {
		// A Leader's decision has refused a protected Team already.
		if protected, err = s.config.Memberships.GroupProtected(ctx, ref); err != nil {
			return r, caller, false, unread(err, "protection")
		}
	}
	if gone || protected {
		if err := s.end(ctx, id, StatusVoid, resultVoid); err != nil {
			return r, caller, false, err
		}
		return r, caller, false, errVoid
	}
	return r, caller, leader, nil
}

// Deny ends a waiting request; the person may ask for the Team again after
// DeniedCooldown. One of a person who has joined the Team meanwhile ends as
// approved instead (errClosed).
func (s *Service) Deny(ctx context.Context, p authz.Principal, id uuid.UUID) (Decided, error) {
	r, caller, _, err := s.decidable(ctx, p, id)
	if err == nil && r.Status != StatusDenied {
		err = s.closeJoined(ctx, r)
	}
	if err == nil && r.Status != StatusDenied {
		var ended bool
		if ended, err = s.config.Store.End(ctx, id, StatusDenied, &caller, s.now()); err == nil && !ended {
			err = errClosed
		}
		if ended {
			s.counts.add(resultDenied, 1)
			s.forgetPending(caller)
		}
	}
	if err != nil {
		s.refused("deny", r.GroupID.String(), err)
		return Decided{}, err
	}
	return Decided{ID: id, Status: StatusDenied}, nil
}

// closeJoined ends r as approved, and answers errClosed, when the person is
// directly in the Team already.
func (s *Service) closeJoined(ctx context.Context, r Request) error {
	if r.StatusAt(s.now()) != StatusPending {
		return nil
	}
	groups, err := s.config.Groups.GroupsForUser(ctx, r.RequesterID)
	if err != nil && !errors.Is(err, identity.ErrNotFound) {
		return fmt.Errorf("%w: groups", ErrUnavailable)
	}
	if !directlyIn(groups, r) {
		return nil
	}
	if err := s.end(ctx, r.ID, StatusApproved, resultApproved); err != nil {
		return err
	}
	return errClosed
}

// approveTimeout bounds an approval: it holds the request's row while it
// reads and writes Keycloak, and goes on when the caller hangs up.
const approveTimeout = 30 * time.Second

// Approve adds the person to the Team as the caller would, and ends the
// request. A person already directly in it is not added again; a request
// already approved stays as it is.
func (s *Service) Approve(ctx context.Context, p authz.Principal, id uuid.UUID) (Decided, error) {
	r, caller, leader, err := s.decidable(ctx, p, id)
	if err == nil {
		err = s.approve(ctx, p, caller, id, leader)
	}
	if err != nil {
		s.refused("approve", r.GroupID.String(), err)
		return Decided{}, err
	}
	return Decided{ID: id, Status: StatusApproved}, nil
}

func (s *Service) approve(ctx context.Context, p authz.Principal, caller, id uuid.UUID, leader bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), approveTimeout)
	defer cancel()
	var end Status
	err := s.config.Store.Settle(ctx, id, caller, s.now(), func(ctx context.Context, r Request) (Status, error) {
		switch r.StatusAt(s.now()) {
		case StatusApproved:
			return "", nil
		case StatusPending:
		default:
			return "", errClosed
		}
		var err error
		end, err = s.add(ctx, p, r, leader)
		return end, err
	})
	if err != nil {
		return err
	}
	s.forgetPending(caller)
	switch end {
	case StatusApproved:
		s.counts.add(resultApproved, 1)
	case StatusVoid:
		s.counts.add(resultVoid, 1)
		return errVoid
	}
	return nil
}

// add makes the person a member and answers how the request ends: void when
// their account is not active.
func (s *Service) add(ctx context.Context, p authz.Principal, r Request, leader bool) (Status, error) {
	accounts, err := s.config.Accounts.Accounts(ctx, []uuid.UUID{r.RequesterID})
	if err != nil {
		return "", fmt.Errorf("%w: account", ErrUnavailable)
	}
	if !isActive(accounts[r.RequesterID]) {
		return StatusVoid, nil
	}
	ref := r.GroupID.String()
	groups, err := s.config.Groups.GroupsForUser(ctx, r.RequesterID)
	if err != nil {
		return "", fmt.Errorf("%w: groups", ErrUnavailable)
	}
	if directlyIn(groups, r) {
		return StatusApproved, nil
	}
	if leader {
		// What stands in the way for the person's or the tree's sake spends
		// none of the Leader's writes.
		if err := s.config.Memberships.CheckLeaderAdd(ctx, ref, r.RequesterID); err != nil {
			return "", err
		}
	}
	if err := s.config.Memberships.AddMember(teamaudit.WithVia(ctx, teamaudit.ViaAccessRequest), p, ref, r.RequesterID); err != nil {
		return "", err
	}
	return StatusApproved, nil
}

// A caller's PendingFor is kept: every page of the panel asks for it. One that
// failed is kept shorter, and a read waits pendingTimeout at most.
const (
	pendingTTL        = 30 * time.Second
	pendingFailureTTL = 10 * time.Second
	pendingTimeout    = 3 * time.Second
)

type pendingCount struct {
	n       int
	expires time.Time
}

// PendingFor is how many waiting requests the caller may decide, for the
// panel's badge: a hint, which List corrects. A failure is answered once, then
// 0 while it is kept.
func (s *Service) PendingFor(ctx context.Context, p authz.Principal) (int, error) {
	caller, err := person(p)
	if err != nil {
		return 0, nil
	}
	s.mu.Lock()
	kept, ok := s.pending[caller]
	s.mu.Unlock()
	if ok && s.now().Before(kept.expires) {
		return kept.n, nil
	}
	ctx, cancel := context.WithTimeout(ctx, pendingTimeout)
	defer cancel()
	n, ttl := 0, pendingTTL
	rows, access, _, err := s.seen(ctx, p)
	if err != nil {
		ttl = pendingFailureTTL
	}
	for _, r := range rows {
		if access[r.GroupID.String()].Write && r.RequesterID != caller {
			n++
		}
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, c := range s.pending {
		if !now.Before(c.expires) {
			delete(s.pending, id)
		}
	}
	s.pending[caller] = pendingCount{n: n, expires: now.Add(ttl)}
	return n, err
}

// forgetPending drops the caller's own count: they decided one.
func (s *Service) forgetPending(caller uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, caller)
}

// ExpiryInterval is how often Maintain runs: a justification goes within the
// hour of its request's last day.
const ExpiryInterval = time.Hour

// Maintain sweeps at once and every interval until ctx is cancelled. Every
// replica may run it.
func (s *Service) Maintain(ctx context.Context, interval time.Duration) <-chan struct{} {
	return loop(ctx, interval, func() { s.Sweep(ctx) })
}

// Sweep ends the requests whose last day has passed and gives up on the mails
// past 72 hours, whether or not the requests are on. On, the people are told,
// and the approvers of what has waited for ReminderAfter are reminded.
func (s *Service) Sweep(ctx context.Context) {
	n, err := s.config.Store.Expire(ctx, s.now(), s.Enabled())
	switch {
	case err != nil && ctx.Err() == nil:
		s.logf("access requests: expiry: %s", errorCode(err))
	case n > 0:
		s.counts.add(resultExpired, n)
		s.logf("access requests: %d expired", n)
	}
	if err := s.maintainMails(ctx); err != nil && ctx.Err() == nil {
		s.logf("access request mail: %s", errorCode(err))
	}
}

func loop(ctx context.Context, interval time.Duration, pass func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			pass()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

// refused counts a refusal and writes one line of it: what was asked, the
// Group's id and why. Nil and anything that is no refusal are left alone.
func (s *Service) refused(action, group string, err error) {
	var why *RefusalError
	var delegated *identity.DelegationError
	var code, result string
	switch {
	case errors.As(err, &why):
		code, result = why.Code, refusalResults[why.Code]
	case errors.As(err, &delegated):
		code, result = delegated.Code, resultForbidden
	case errors.Is(err, identity.ErrForbidden):
		code, result = "forbidden", resultForbidden
	default:
		return
	}
	if result != "" {
		s.counts.add(result, 1)
	}
	if _, err := uuid.Parse(group); err != nil {
		// A route's own text is no id core gave.
		group = "-"
	}
	s.logf("access requests: refused %s on group %s: %s", action, group, code)
}
