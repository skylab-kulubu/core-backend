package identity

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"golang.org/x/sync/errgroup"
)

type Service interface {
	ListGroups(ctx context.Context, p authz.Principal) ([]Group, error)
	GetGroup(ctx context.Context, p authz.Principal, groupRef string) (Group, error)
	CreateGroup(ctx context.Context, p authz.Principal, parentRef, name string) (Group, error)
	UpdateGroup(ctx context.Context, p authz.Principal, groupRef, name string, attrs map[string]string) (Group, error)
	DeleteGroup(ctx context.Context, p authz.Principal, groupID string) error
	Members(ctx context.Context, p authz.Principal, groupRef string) ([]GroupMember, error)
	AddMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error
	RemoveMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error
	// RemoveDirectMember is RemoveMember for a person who is in the Group
	// itself; one who is only in a Group under it, or in none of them, is
	// ErrNotFound and nothing is written.
	RemoveDirectMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error
	ListUsers(ctx context.Context, p authz.Principal, q string, seat ...ClientRole) ([]Person, error)
	// UserDirectory is a page of the people core holds (GET
	// /v1/users/directory), under ListUsers's read rule.
	UserDirectory(ctx context.Context, p authz.Principal, q UserDirectoryQuery) (UserDirectoryPage, error)
	ListClientRoles(ctx context.Context, p authz.Principal) ([]ClientRole, error)
	GetUser(ctx context.Context, p authz.Principal, id uuid.UUID) (UserCard, error)
	PatchUser(ctx context.Context, p authz.Principal, id uuid.UUID, in user.ProfilePatch) (UserCard, error)
	CreateUser(ctx context.Context, p authz.Principal, in Person) (Person, error)
	DeleteUser(ctx context.Context, p authz.Principal, id uuid.UUID) error
	GroupClientRoles(ctx context.Context, p authz.Principal, groupRef string) ([]ClientRole, error)
	SetGroupClientRoles(ctx context.Context, p authz.Principal, groupRef string, roles []ClientRole) error
	AddUserExtraRole(ctx context.Context, p authz.Principal, id uuid.UUID, role ClientRole) error
	RemoveUserExtraRole(ctx context.Context, p authz.Principal, id uuid.UUID, role ClientRole) error
	LogoutAllSessions(ctx context.Context, p authz.Principal, id uuid.UUID) error
	ListPublicTeams(ctx context.Context) ([]PublicTeam, error)
	// OwnerTeams are the Teams a record may name as its Owner team or as a
	// Co-organizer (GET /v1/owner-teams), listed on the sites or not.
	OwnerTeams(ctx context.Context, p authz.Principal) ([]OwnerTeam, error)
	PublicMembers(ctx context.Context, team string) (Roster, error)
	PublicLeaders(ctx context.Context, team string) (Roster, error)
	// ManagedGroups is the caller's managed tree (docs/team-delegation.md).
	ManagedGroups(ctx context.Context, p authz.Principal) ([]ManagedNode, error)
	// MemberCandidates searches the people the caller may add to a Group.
	MemberCandidates(ctx context.Context, p authz.Principal, groupRef, q string) ([]MemberCandidate, error)
	// SetTeamSettings writes a Team's own settings (PUT
	// /v1/groups/{id}/settings): its manager (a Leader of it or of a Team
	// above, delegation on) or Privileged.
	SetTeamSettings(ctx context.Context, p authz.Principal, groupRef string, change TeamSettingsChange) (TeamSettings, error)
	// SetTeamProfile writes a Team's names, short description and logo
	// (PATCH /v1/groups/{id}/profile), decided as SetTeamSettings is.
	SetTeamProfile(ctx context.Context, p authz.Principal, groupRef string, change TeamProfileChange) (TeamProfile, error)
	// MembershipWriteDecision is whether the caller may change the Group's
	// membership, as AddMember decides, without writing
	// (membership_decision.go).
	MembershipWriteDecision(ctx context.Context, p authz.Principal, groupRef string) (MembershipDecision, error)
	// GroupProtected is whether the Group, or one above it, is a Protected
	// group, read from Keycloak now.
	GroupProtected(ctx context.Context, groupID string) (bool, error)
	// MembershipAccessTo is MembershipWriteDecision for a list: what p may
	// do with each Group's membership, from what core keeps.
	MembershipAccessTo(ctx context.Context, p authz.Principal, groupIDs []string) (map[string]MembershipAccess, error)
	// CheckLeaderAdd is what a Leader who manages the Group would be refused
	// with for adding userID, without a write, a denied row or their budget.
	CheckLeaderAdd(ctx context.Context, groupID string, userID uuid.UUID) error
	// PrincipalFor is a person's authority now, read from Keycloak instead
	// of a token, for a decision made when they are not the caller
	// (principal_for.go). Fail-closed: no active account is ErrForbidden, a
	// failed read ErrPrincipalUnavailable.
	PrincipalFor(ctx context.Context, userID uuid.UUID) (authz.Principal, error)
	// CreateSubTeam opens a Sub-team under a Team (POST
	// /v1/groups/{id}/children) and ChangeTeamCode changes a Team's code
	// (PUT /v1/groups/{id}/code): Privileged, or a Leader with delegation on
	// (docs/team-delegation.md "Team structure").
	CreateSubTeam(ctx context.Context, p authz.Principal, parentRef string, in NewSubTeam) (Group, error)
	ChangeTeamCode(ctx context.Context, p authz.Principal, groupRef, code string) (Group, error)
	// TeamLeaders, AddTeamLeader and RemoveTeamLeader are a Team's Leaders
	// (GET, POST and DELETE /v1/groups/{id}/leaders): Privileged, or a
	// Leader with delegation on (docs/team-delegation.md "Leaders").
	TeamLeaders(ctx context.Context, p authz.Principal, groupRef string) ([]TeamLeader, error)
	AddTeamLeader(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID, kind string) error
	RemoveTeamLeader(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) (LeaderRemoval, error)
	// MoveTeam and MoveTeamPreview move a Team under another (POST
	// /v1/groups/{id}/move, GET /v1/groups/{id}/move-preview):
	// Privileged, or a Leader who manages both sides (docs/team-delegation.md
	// "Moving a Team").
	MoveTeam(ctx context.Context, p authz.Principal, groupRef, parentRef string) (Group, error)
	MoveTeamPreview(ctx context.Context, p authz.Principal, groupRef, parentRef string) (MovePreview, error)
	// MemberCheck is what adding a person to a Group would warn of
	// it never refuses the add.
	MemberCheck(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) (MemberCheck, error)
	// The app assignments (docs/app-assignments.md).
	Apps(ctx context.Context, p authz.Principal) ([]AppSummary, error)
	AppAssignments(ctx context.Context, p authz.Principal, clientID string, filter AppAssignmentFilter) (AppAssignments, error)
	AssignApp(ctx context.Context, p authz.Principal, clientID string, in AppAssignmentInput) (AppAssignment, bool, error)
	UnassignApp(ctx context.Context, p authz.Principal, clientID string, in AppAssignmentInput) error
	AppAudit(ctx context.Context, p authz.Principal, clientID string) ([]AppAuditEntry, error)
	AppTargets(ctx context.Context, p authz.Principal, clientID, kind, q string) ([]AppTarget, error)
	// TeamAuditRecords is a page of the Team audit record
	// (docs/team-audit.md).
	TeamAuditRecords(ctx context.Context, p authz.Principal, q AuditQuery) (AuditPage, error)
}

type service struct {
	dir                   Directory
	users                 user.Store
	assign                user.Service
	authz                 authz.Authorizer
	userSync              interface{ Wake() }
	accountErasureEnabled bool
	accessProjector       DeletionProjector
	groupCache            GroupCache
	shared                *SharedGroupCache
	teamTree              interface{ ForgetAll() }
	membership            MembershipNotifier
	groupRoles            GroupRolesNotifier
	privilegedRoots       []string
	names                 teamcode.Rules
	codes                 teamcode.Ledger
	delegation            *TeamDelegation
	audit                 teamaudit.Writer
	guard                 *accountGuard
	directUserRoles       bool
	roleNotices           bool
	adminGroups           KeycloakAdminGroups
	memberSeats           bool
	seats                 *seatCache
	apps                  []authz.App
	appAudit              teamaudit.AppReader
	auditRecords          teamaudit.Reader
	appAssignments        bool
	appStats              *appStatsCache
	teamPage              *TeamPageVisibility
	teamWorkspace         func(code string) bool
	newsWorkflow          bool
	problemReportApps     *ProblemReportApps
	logos                 *media.TeamLogos
	yearMembers           YearMembers
	clock                 func() time.Time
}

func NewService(dir Directory, users user.Store, az authz.Authorizer) Service {
	return NewServiceWithOptions(dir, users, az, Options{})
}

type Options struct {
	AccountErasureEnabled bool
	// TeamTree is the realm's Groups kept for the Owner team decisions
	// (TeamTree): forgotten when core writes a Team's name or settings.
	TeamTree        interface{ ForgetAll() }
	AccessProjector DeletionProjector
	// GroupCache is what core remembers of people's Groups for Group
	// overage tokens (OverageGroups). The service's membership writes and
	// Group renames drop it at once. Nil remembers nothing. A
	// SharedGroupCache also carries the service's other caches' forgets
	// (delegation, TeamTree, seat search, app counts) to and from the other
	// core processes.
	GroupCache GroupCache
	// Membership hears of every person added to or removed from a Group it
	// Notifies of (the team membership mail, internal/teammail). Nil hears
	// nothing, and the membership writes read nothing for it.
	Membership MembershipNotifier
	// GroupRoles hears of every change to a Group's role mappings made
	// through SetGroupClientRoles (the privilege notice,
	// docs/privilege-change-mail.md). Nil hears nothing, and the write
	// reads nothing for it.
	GroupRoles GroupRolesNotifier
	// PrivilegedRoots are the Privileged roots (AUTHZ_PRIVILEGED_ROOTS):
	// adding someone who is not YTÜ-linked to one, or under one, is flagged
	// (docs/team-audit.md, "Unverified account"). Nil is
	// authz.DefaultPrivilegedRoots.
	PrivilegedRoots []string
	// People reads a person's Groups and roles in effect for the rule of a
	// privileged person's account (docs/user-accounts.md), as
	// UserAccountOptions.People: the directory itself, since one wrapped for
	// the audit record cannot read the roles (HeldRoleReader) and everyone
	// then counts as privileged. Nil is the service's directory.
	People Directory
	// GroupNames is the Team code rule every Group create and rename passes
	// (docs/team-codes.md). Nil is the default policy's.
	GroupNames *teamcode.Rules
	// TeamCodes are the codes core's records hold and the lock a create or
	// rename holds from its check to its write. Nil is a ledger of this
	// process only, with no records.
	TeamCodes teamcode.Ledger
	// Delegation decides and reads for team delegation
	// (docs/team-delegation.md): the Group routes' delegated way, the
	// managed tree. Nil, or switched off, leaves the Group routes
	// Privileged's alone, as before.
	Delegation *TeamDelegation
	// TeamAudit receives the denied rows of delegated writes (the changes
	// themselves are recorded by AuditedDirectory) and the rows of a role
	// given to, or taken from, a person directly. Nil records none and
	// refuses a direct role change (teamaudit.ErrUnavailable).
	TeamAudit teamaudit.Writer
	// DirectUserRoles lets a client role be given to a person directly
	// (DIRECT_USER_ROLES=on). Off, the default, a role
	// reaches a person only through a Group; a client's service account
	// still takes one. Taking a role off a person is always allowed.
	DirectUserRoles bool
	// RoleNotices is whether people are told of their direct role changes
	// (RECORD_NOTIFICATION). On, the person's roles in effect are read
	// before a role is given to them (givingRole).
	RoleNotices bool
	// AdminGroups reads whether a Group holds a Keycloak administration
	// role (realm-management): core changes no membership there. Nil reads
	// nothing and refuses nothing (memory setups).
	AdminGroups KeycloakAdminGroups
	// NoMemberSeatSearch switches the members' seat search off
	// (SEAT_SEARCH_MEMBERS=off): a member without users:read gets 403 from
	// GET /v1/users?role=skyforms:access, as before the members'
	// seat search. The zero value, on, lets a member find Forms' seat holders
	// (memberSeatSearch).
	NoMemberSeatSearch bool
	// Now is the clock of the seat search's minute (what it keeps and the
	// members' search budget) and of the user directory's "new" filter.
	// Nil is time.Now.
	Now func() time.Time
	// Apps is the app catalogue of the app assignments
	// (docs/app-assignments.md). Nil is the one core carries
	// (authz.LoadApps).
	Apps []authz.App
	// AppAudit reads the app assignment rows of the Team audit record (the
	// app's audit tab, who assigned what when). Nil reads none: the list
	// says no row for any assignment.
	AppAudit teamaudit.AppReader
	// AuditRecords reads the Team audit record for its reading route
	// (GET /v1/team-audit-records). Nil reads none: every page is empty.
	AuditRecords teamaudit.Reader
	// AppAssignments is APP_ASSIGNMENTS: on, the app roles of a Team, a
	// Sub-team and a Leader group are the panel's (POST and DELETE
	// /v1/apps/{clientId}/assignments), and SetGroupClientRoles refuses to
	// change them (authz.PlacementUseAppAssignments). Off, it changes them
	// as before.
	AppAssignments bool
	// UserSync is woken when an admin creates a user, so the user sync
	// (docs/user-sync.md) sends the Welcome mail soon rather than at its next
	// tick. Nil: the mail waits for the tick.
	UserSync interface{ Wake() }
	// TeamPage is who the public rosters show (TeamPageVisibility). Nil
	// shows everyone, as before the team page consent: tests and tools
	// only; production always sets it.
	TeamPage *TeamPageVisibility
	// TeamWorkspace reports whether the top Team of code has its team
	// workspace open (TEAM_WORKSPACE, workspace.Config.Opens): only such a
	// Team's settings take and answer the workspace's
	// (meetingLateMinutes, absenceNoticeExcused, memberResources;
	// docs/team-workspace.md "Team settings"). Nil opens none, as TEAM_WORKSPACE=off.
	TeamWorkspace func(code string) bool
	// NewsWorkflow is whether the News routes are on (NEWS_WORKFLOW,
	// docs/news-workflow.md): only then do the Team settings take and
	// answer newsMemberAuthoring. Off, as the workspace's settings with
	// TEAM_WORKSPACE off.
	NewsWorkflow bool
	// ProblemReportApps enables the report access setting on owner Teams.
	// Nil while PROBLEM_REPORTS is off.
	ProblemReportApps *ProblemReportApps
	// TeamLogos links the logos of Teams (docs/team-delegation.md "Team
	// profile"). Nil takes and shows none (memory setups).
	TeamLogos *media.TeamLogos
	// YearMembers marks who is a member of the club's year on the rosters of
	// the callers who may see it. Nil, while CLUB_MEMBERSHIP is off, marks
	// nobody.
	YearMembers YearMembers
}

// MembershipNotifier hears of membership changes made through the service.
type MembershipNotifier interface {
	// Notifies reports whether changes to g are wanted. It is asked before
	// the change, so a Group nobody wants costs no extra read.
	Notifies(g Group) bool
	// MembershipChanged is told of one change that took place: after the
	// directory accepted it, and only when the person's membership of the
	// Group did change. It must not fail or hold up the request.
	MembershipChanged(ctx context.Context, change MembershipChange)
	// PrecheckFailed is told that the reads that tell a change from a
	// repeat failed: the write went on, and no change is reported for it.
	PrecheckFailed()
}

// GroupRolesNotifier hears of role mapping changes made through the service.
type GroupRolesNotifier interface {
	// GroupRolesChanged is told of one write that changed a Group's role
	// mappings: after the directory took it, with the roles it added and
	// removed. It must not fail or hold up the request.
	GroupRolesChanged(ctx context.Context, change GroupRolesChange)
	// RolesPrecheckFailed is told that the Group's role mappings could not
	// be read before a write: the write went on, and no change is reported
	// for it.
	RolesPrecheckFailed()
}

// GroupRolesChange is one write of a Group's role mappings that changed
// them.
type GroupRolesChange struct {
	Group   Group
	Added   []ClientRole
	Removed []ClientRole
	// ActorID is the caller's subject (authz.Principal.ID).
	ActorID string
	// Console and At are a change made in Keycloak's console, read back
	// from its admin events (docs/console-audit.md): the notice names the
	// console, and At is when Keycloak made it. Zero for core's own writes.
	Console bool
	At      time.Time
}

// membershipReadTimeout bounds the reads an add makes for the notifier, so
// a slow Keycloak delays the write by at most this much.
const membershipReadTimeout = 3 * time.Second

// MembershipChange is one person added to, or removed from, one Group. The
// Group is the one the person's membership changed in: on a removal through
// a parent roster, the subgroup they sat in.
type MembershipChange struct {
	UserID uuid.UUID
	Group  Group
	Added  bool
	// ActorID is the caller's subject (authz.Principal.ID), as the token
	// carried it.
	ActorID string
	// Console and At: as GroupRolesChange's.
	Console bool
	At      time.Time
}

type DeletionProjector interface {
	Project(context.Context, user.DeletionRequest) error
}

func NewServiceWithOptions(dir Directory, users user.Store, az authz.Authorizer, options Options) Service {
	s := &service{
		dir: dir, users: users, assign: user.NewService(users, dir), authz: az,
		accountErasureEnabled: options.AccountErasureEnabled,
		accessProjector:       options.AccessProjector,
		groupCache:            options.GroupCache,
		teamTree:              options.TeamTree,
		membership:            options.Membership,
		groupRoles:            options.GroupRoles,
		privilegedRoots:       options.PrivilegedRoots,
		codes:                 options.TeamCodes,
		delegation:            options.Delegation,
		audit:                 options.TeamAudit,
		directUserRoles:       options.DirectUserRoles,
		roleNotices:           options.RoleNotices,
		adminGroups:           options.AdminGroups,
		userSync:              options.UserSync,
		memberSeats:           !options.NoMemberSeatSearch,
		seats:                 newSeatCache(options.Now),
		apps:                  options.Apps,
		appAudit:              options.AppAudit,
		auditRecords:          options.AuditRecords,
		appAssignments:        options.AppAssignments,
		appStats:              newAppStatsCache(options.Now),
		teamPage:              options.TeamPage,
		teamWorkspace:         options.TeamWorkspace,
		newsWorkflow:          options.NewsWorkflow,
		problemReportApps:     options.ProblemReportApps,
		logos:                 options.TeamLogos,
		yearMembers:           options.YearMembers,
		clock:                 options.Now,
	}
	if shared, ok := options.GroupCache.(*SharedGroupCache); ok {
		shared.Join(ownCaches{s})
		s.shared = shared
	}
	if s.apps == nil {
		// The catalogue core carries passed its checks in its tests
		// (TestAppCatalogueIsAppRoles); main loads it itself and stops on
		// an error.
		s.apps, _ = authz.LoadApps()
	}
	if options.GroupNames != nil {
		s.names = *options.GroupNames
	} else {
		s.names = teamcode.NewRules(authz.DefaultPolicy())
	}
	if s.codes == nil {
		s.codes = teamcode.NewMemoryLedger()
	}
	// The problem report app register names owner codes, too.
	s.codes = registerLedger{s.codes}
	if s.privilegedRoots == nil {
		s.privilegedRoots = authz.DefaultPrivilegedRoots()
	}
	people := options.People
	if people == nil {
		people = dir
	}
	s.guard = newAccountGuard(people, s.privilegedRoots, s.audit, s.now, log.Printf)
	return s
}

// now is the service's clock (Options.Now, else time.Now).
func (s *service) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

func (s *service) allow(p authz.Principal, t authz.Type, a authz.Action) error {
	if !s.authz.Allow(p, authz.Resource{Type: t}, a) {
		return ErrForbidden
	}
	return nil
}

func (s *service) allowUserRead(p authz.Principal) error {
	if s.allow(p, authz.TypeUser, authz.Read) == nil {
		return nil
	}
	for _, role := range p.Roles {
		if role == "users:read" {
			return nil
		}
	}
	return ErrForbidden
}

func (s *service) ListGroups(ctx context.Context, p authz.Principal) ([]Group, error) {
	if err := s.allow(p, authz.TypeGroup, authz.Read); err != nil {
		return nil, err
	}
	return s.dir.ListGroups(ctx)
}

func (s *service) GetGroup(ctx context.Context, p authz.Principal, groupRef string) (Group, error) {
	if err := s.allow(p, authz.TypeGroup, authz.Read); err != nil {
		_, _, g, err := s.delegatedRead(ctx, p, groupRef)
		return g, err
	}
	return s.dir.GetGroup(ctx, groupRef)
}

// CreateGroup creates name under parentRef, or at the realm's top. The name
// passes the Team code rule (docs/team-codes.md), checked and written under
// the Team code lock.
func (s *service) CreateGroup(ctx context.Context, p authz.Principal, parentRef, name string) (Group, error) {
	if err := s.allow(p, authz.TypeGroup, authz.Create); err != nil {
		return Group{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return Group{}, fieldRequired("name")
	}
	parentPath := ""
	if parentRef != "" {
		parent, err := s.dir.GetGroup(ctx, parentRef)
		if err != nil {
			return Group{}, err
		}
		// The Group the rule was checked under is the one written under.
		parentRef, parentPath = parent.ID, parent.Path
	}
	if err := roleGroupStaysLeaf(parentPath); err != nil {
		return Group{}, err
	}
	scope, err := s.names.Create(parentPath, name)
	if err != nil {
		return Group{}, err
	}
	if err := s.leaderGroupsByLeadersRoute(name); err != nil {
		return Group{}, err
	}
	if err := s.nothingUnderLeaderGroups(parentPath); err != nil {
		return Group{}, err
	}
	// A new Group is a new Team for the Owner team list and decisions on
	// every core process; forgotten even when the write fails: it may have
	// reached Keycloak.
	defer s.forgetAllGroups()
	var created Group
	err = s.codes.Locked(ctx, func(ctx context.Context, records teamcode.Records) error {
		if err := s.nameFree(ctx, records, scope, parentPath+"/"+name, name, ""); err != nil {
			return err
		}
		var err error
		created, err = s.dir.CreateGroup(ctx, parentRef, name)
		return err
	})
	if err != nil {
		return Group{}, err
	}
	return created, nil
}

// UpdateGroup writes the Group's attributes, and its name when name is a new
// one. A new name passes the Team code rule as a create's does, and the old
// one is retired with the write: no new Group takes it again. A rename is
// refused with code_in_use while core's records still name the old code, as
// a Team code change is. The same name, blanks aside, is no rename, whatever
// rule the name predates; a change of case keeps the code.
func (s *service) UpdateGroup(ctx context.Context, p authz.Principal, groupRef, name string, attrs map[string]string) (Group, error) {
	if err := s.allow(p, authz.TypeGroup, authz.Update); err != nil {
		return Group{}, err
	}
	if err := checkAttributes(attrs); err != nil {
		return Group{}, err
	}
	g, err := s.dir.GetGroup(ctx, groupRef)
	if err != nil {
		return Group{}, err
	}
	if attrs != nil {
		// A Team's settings are attributes too (team_settings.go)
		defer s.forgetTeamTree()
	}
	name = strings.TrimSpace(name)
	if name == "" || name == strings.TrimSpace(g.Name) {
		// Attributes only, under the Team code lock as every other Group
		// write of core: Keycloak's write sends every attribute, so a Team
		// settings write or a rename that ran meanwhile is read again by
		// id inside the lock and not written back over. No name is sent:
		// the one Keycloak has stays.
		return s.lockedAttributes(ctx, p, g.ID, attrs)
	}
	// A new name is a new path for the Group and everything under it;
	// forgotten even when the write fails: it may have reached Keycloak.
	defer s.forgetAllGroups()
	var updated Group
	err = s.codes.Locked(ctx, func(ctx context.Context, records teamcode.Records) error {
		// Read again by id inside the lock, as a Team code change does: a
		// rename that ran while this one waited changed the name it gives
		// up, and that name is the one to check and retire.
		fresh, err := s.dir.GetGroup(ctx, g.ID)
		if err != nil {
			return err
		}
		next := groupAttributes(fresh, attrs)
		updated, err = s.withLogo(ctx, p, fresh, next, func() (Group, error) {
			renamed := fresh
			renamed.Attributes = next
			return s.renameGroup(ctx, records, renamed, name)
		})
		return err
	})
	if err != nil {
		return Group{}, err
	}
	return updated, nil
}

// groupAttributes are the attributes a Group update with attrs leaves fresh
// with: attrs as a whole but for the report access setting, or fresh's own
// when the update sends none.
func groupAttributes(fresh Group, attrs map[string]string) map[string]string {
	if attrs == nil {
		return fresh.Attributes
	}
	return preserveReportAccess(fresh.Attributes, attrs)
}

// lockedAttributes writes attrs (groupAttributes) to the Group id, read
// again inside the Team code lock: no core write of the Group can land
// between the read and the write. No name is sent, so the one Keycloak has
// stays. A lock the database cannot give is teamcode.ErrUnavailable (503
// audit_unavailable): the write was not made, as when the Team audit record
// cannot open its row, which this write needs anyway.
func (s *service) lockedAttributes(ctx context.Context, p authz.Principal, id string, attrs map[string]string) (Group, error) {
	var updated Group
	err := s.codes.Locked(ctx, func(ctx context.Context, _ teamcode.Records) error {
		fresh, err := s.dir.GetGroup(ctx, id)
		if err != nil {
			return err
		}
		next := groupAttributes(fresh, attrs)
		updated, err = s.withLogo(ctx, p, fresh, next, func() (Group, error) {
			g := fresh
			g.Name, g.Attributes = "", next
			return s.dir.UpdateGroup(ctx, g)
		})
		return err
	})
	if err != nil {
		return Group{}, err
	}
	return updated, nil
}

// renameGroup renames g, read inside the Team code lock, to name (blanks
// trimmed): the Team code rule, the role placement, the records that name
// the old code and the new name's place are checked, and the old code is
// retired with the write. A name that is already g's, blanks aside, only
// writes g.
func (s *service) renameGroup(ctx context.Context, records teamcode.Records, g Group, name string) (Group, error) {
	old := strings.TrimSpace(g.Name)
	if name == old {
		return s.dir.UpdateGroup(ctx, g)
	}
	subgroups, err := s.dir.Subgroups(ctx, g.ID)
	if err != nil {
		return Group{}, err
	}
	scope, err := s.names.Rename(g.Path, name, len(subgroups) == 0)
	if err != nil {
		return Group{}, err
	}
	if err := s.leaderGroupsByLeadersRoute(name); err != nil {
		return Group{}, err
	}
	if err := s.renameKeepsPlacement(ctx, g, name, len(subgroups) > 0); err != nil {
		return Group{}, err
	}
	// A change of case keeps the code: the records that hold it are this
	// Group's own, and nothing is retired.
	sameCode := strings.EqualFold(old, name)
	checked := scope
	if sameCode {
		checked = teamcode.AtPath
	} else if err := codeInUse(ctx, records, old); err != nil {
		// The records that name the old code would lose their Group.
		return Group{}, err
	}
	path := g.Path[:strings.LastIndex(g.Path, "/")+1] + name
	if err := s.nameFree(ctx, records, checked, path, name, g.ID); err != nil {
		return Group{}, err
	}
	if !sameCode && !s.names.Reserved(old) {
		// Retired blanks aside, as the name a later Group asks for is.
		if err := records.Retire(ctx, old, g.ID, teamcode.ReasonRenamed); err != nil {
			return Group{}, err
		}
	}
	g.Name = name
	return s.dir.UpdateGroup(ctx, g)
}

// nameFree checks that no Group of the realm but except sits at path and,
// for a name that must be free Everywhere, that no other Group, Owner team
// record or retired code holds name. Names compare without case.
func (s *service) nameFree(ctx context.Context, records teamcode.Records, scope teamcode.Scope, path, name, except string) error {
	groups, err := s.dir.ListGroups(ctx)
	if err != nil {
		return err
	}
	for _, g := range groups {
		if g.ID == except {
			continue
		}
		if strings.EqualFold(g.Path, path) || (scope == teamcode.Everywhere && strings.EqualFold(strings.TrimSpace(g.Name), name)) {
			return teamcode.Taken(name)
		}
	}
	if scope != teamcode.Everywhere {
		return nil
	}
	held, err := records.Held(ctx, name)
	if err != nil {
		return err
	}
	if held {
		return teamcode.Taken(name)
	}
	return nil
}

func (s *service) Members(ctx context.Context, p authz.Principal, groupRef string) ([]GroupMember, error) {
	if err := s.allow(p, authz.TypeGroup, authz.Read); err != nil {
		return s.delegatedMembers(ctx, p, groupRef)
	}
	g, err := s.dir.GetGroup(ctx, groupRef)
	if err != nil {
		return nil, err
	}
	hits, err := s.memberHits(ctx, g)
	if err != nil {
		return nil, err
	}
	roster := rosterMembers(g, hits)
	if s.seesYearMembers(ctx, p, groupRef) {
		s.markYearMembers(ctx, roster)
	}
	return roster, nil
}

func (s *service) AddMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error {
	if err := s.allow(p, authz.TypeGroup, authz.Update); err != nil {
		return s.delegatedAddMember(ctx, p, groupRef, userID)
	}
	return s.codes.Locked(ctx, func(ctx context.Context, _ teamcode.Records) error {
		return s.addMember(ctx, p, groupRef, userID)
	})
}

func (s *service) addMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error {
	if err := s.notKeycloakAdminGroup(ctx, groupRef); err != nil {
		return err
	}
	// Forgotten even when the write fails: it may have reached Keycloak.
	defer s.forgetGroups(userID)
	ctx = s.markUnverified(ctx, groupRef, userID)
	g, notify := s.addNotification(ctx, groupRef, userID)
	if err := s.dir.AddMember(ctx, groupRef, userID); err != nil {
		return err
	}
	if notify {
		s.membership.MembershipChanged(ctx, MembershipChange{UserID: userID, Group: g, Added: true, ActorID: p.ID})
	}
	return nil
}

// addNotification is the Group an add is about to change and whether the
// notifier hears of it: a Group it wants, that the person is not yet
// directly in. Keycloak takes the add of a member again without a word, so
// this is the only place that can tell a change from a repeat. A read that
// fails tells nothing; the add itself goes on as before.
func (s *service) addNotification(ctx context.Context, groupRef string, userID uuid.UUID) (Group, bool) {
	if s.membership == nil {
		return Group{}, false
	}
	// A Group named by its path is asked about before anything is read.
	if strings.HasPrefix(groupRef, "/") && !s.membership.Notifies(Group{Path: groupRef}) {
		return Group{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, membershipReadTimeout)
	defer cancel()
	g, err := s.dir.GetGroup(ctx, groupRef)
	if err != nil {
		// An unknown Group fails the add itself, which says so.
		if !errors.Is(err, ErrNotFound) {
			s.membership.PrecheckFailed()
		}
		return Group{}, false
	}
	if !s.membership.Notifies(g) {
		return Group{}, false
	}
	groups, err := s.dir.GroupsForUser(ctx, userID)
	if err != nil {
		s.membership.PrecheckFailed()
		return Group{}, false
	}
	for _, current := range groups {
		if current.ID == g.ID {
			return Group{}, false
		}
	}
	return g, true
}

func (s *service) RemoveMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error {
	return s.removeMember(ctx, p, groupRef, userID, false)
}

func (s *service) RemoveDirectMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error {
	return s.removeMember(ctx, p, groupRef, userID, true)
}

// removeMember takes userID out of the Group they are on groupRef's roster
// by; direct, only out of groupRef itself.
func (s *service) removeMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID, direct bool) error {
	if err := s.allow(p, authz.TypeGroup, authz.Update); err != nil {
		return s.delegatedRemoveMember(ctx, p, groupRef, userID, direct)
	}
	defer s.forgetGroups(userID)
	g, err := s.dir.GetGroup(ctx, groupRef)
	if err != nil {
		return err
	}
	hits, err := s.memberHits(ctx, g)
	if err != nil {
		return err
	}
	if direct && !onRosterOf(hits, g, userID) {
		return ErrNotFound
	}
	for _, h := range hits {
		if h.person.ID == userID {
			if err := s.notKeycloakAdminGroup(ctx, h.source.ID); err != nil {
				return err
			}
			if err := s.dir.RemoveMember(ctx, h.source.ID, userID); err != nil {
				return err
			}
			if s.membership != nil && s.membership.Notifies(h.source) {
				s.membership.MembershipChanged(ctx, MembershipChange{UserID: userID, Group: h.source, Added: false, ActorID: p.ID})
			}
			return nil
		}
	}
	// Not on the roster: nothing changes, and nobody is told.
	if err := s.notKeycloakAdminGroup(ctx, g.ID); err != nil {
		return err
	}
	return s.dir.RemoveMember(ctx, g.ID, userID)
}

// onRosterOf reports whether userID is directly in g by hits, g's roster.
func onRosterOf(hits []memberHit, g Group, userID uuid.UUID) bool {
	return slices.ContainsFunc(hits, func(h memberHit) bool { return h.person.ID == userID && h.source.ID == g.ID })
}

// RemoveMemberAsSystem takes userID out of the Group groupRef for one of
// core's own jobs, client naming it (teamaudit.SystemTermRemoval: the
// management term job, 30 days after a term's end; ADR-0078).
// No person decides, so nothing is authorized; the write is
// recorded with the system basis and client (teamaudit.BasisSystem), and
// the notifiers hear of it as of a member route's removal, with no actor
// (the membership mail, the privilege notice, the term's end). Only a
// direct membership is removed: a person not directly in the Group is
// ErrNotFound and nothing is written. A Group that grants Keycloak's admin
// console is refused as on the route.
func (s *service) RemoveMemberAsSystem(ctx context.Context, client, groupRef string, userID uuid.UUID) error {
	g, err := s.dir.GetGroup(ctx, groupRef)
	if err != nil {
		return err
	}
	members, err := s.dir.Members(ctx, g.ID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(members, func(p Person) bool { return p.ID == userID }) {
		return ErrNotFound
	}
	if err := s.notKeycloakAdminGroup(ctx, g.ID); err != nil {
		return err
	}
	// Forgotten even when the write fails: it may have reached Keycloak.
	defer s.forgetGroups(userID)
	ctx = teamaudit.WithActor(ctx, teamaudit.Actor{Basis: teamaudit.BasisSystem, Client: client})
	if err := s.dir.RemoveMember(ctx, g.ID, userID); err != nil {
		return err
	}
	if s.membership != nil && s.membership.Notifies(g) {
		s.membership.MembershipChanged(ctx, MembershipChange{UserID: userID, Group: g, Added: false})
	}
	return nil
}

// forgetGroups drops what core remembers of userID's Groups: for Group
// overage tokens and for team delegation. A SharedGroupCache carries it to
// the other core processes.
func (s *service) forgetGroups(userID uuid.UUID) {
	if s.groupCache != nil {
		s.groupCache.Forget(userID)
	}
	ownCaches{s}.Forget(userID)
}

func (s *service) forgetAllGroups() {
	if s.groupCache != nil {
		s.groupCache.ForgetAll()
	}
	ownCaches{s}.ForgetAll()
}

// forgetAllElsewhere tells the other core processes to forget everything
// they keep of Groups, after a write this process forgets only some of its
// caches for (a Team's settings, a role mapping, an app assignment).
func (s *service) forgetAllElsewhere() {
	if s.shared != nil {
		s.shared.ForgetAllElsewhere()
	}
}

// ownCaches are what the service itself keeps of Groups beside the Group
// overage cache: team delegation, the Owner team tree, seat search and app
// counts. Joined to a SharedGroupCache, the other processes' writes reach
// them too.
type ownCaches struct{ s *service }

func (o ownCaches) Forget(userID uuid.UUID) {
	o.s.delegation.Forget(userID)
	o.s.seats.forget()
	o.s.appStats.forget()
}

func (o ownCaches) ForgetAll() {
	if o.s.teamTree != nil {
		o.s.teamTree.ForgetAll()
	}
	o.s.delegation.ForgetAll()
	o.s.seats.forget()
	o.s.appStats.forget()
}

func (s *service) ListClientRoles(ctx context.Context, p authz.Principal) ([]ClientRole, error) {
	if err := s.allow(p, authz.TypeUser, authz.Read); err != nil {
		return nil, err
	}
	roles, err := s.dir.ListClientRoles(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(roles, func(a, b ClientRole) int {
		if a.ClientID != b.ClientID {
			return strings.Compare(a.ClientID, b.ClientID)
		}
		return strings.Compare(a.Role, b.Role)
	})
	return roles, nil
}

func (s *service) ListUsers(ctx context.Context, p authz.Principal, q string, seat ...ClientRole) ([]Person, error) {
	q = strings.TrimSpace(q)
	seated := len(seat) > 0 && strings.TrimSpace(seat[0].Role) != ""
	clientID, role := "", ""
	if seated {
		clientID = strings.TrimSpace(seat[0].ClientID)
		if clientID == "" {
			clientID = "forms"
		}
		role = strings.TrimSpace(seat[0].Role)
	}
	if err := s.allow(p, authz.TypeUser, authz.Read); err != nil {
		if !seated {
			return nil, err
		}
		// No users:read: a member may still find Forms' seat holders,
		// narrowly.
		return s.memberSeatSearch(ctx, p, clientID, role, q)
	}
	full := s.authz.Allow(p, authz.Resource{Type: authz.TypeUser}, authz.ReadFull)
	if seated && q == "" {
		// Without a query the list stays the role's direct holders and the
		// members of the Groups it is mapped to; finding everyone who holds
		// it in effect would read the whole realm.
		people, err := s.dir.UsersWithClientRole(ctx, clientID, role)
		if err != nil {
			return nil, err
		}
		people, err = s.overlayShadow(ctx, people)
		if err != nil {
			return nil, err
		}
		return projectPeople(people, full), nil
	}
	if seated {
		matches := func(person Person) bool { return safePersonMatches(person, q) }
		if full {
			matches = func(person Person) bool { return personMatches(person, q) }
		}
		people, err := s.seatSearch(ctx, clientID, role, q, matches, false)
		if err != nil {
			return nil, err
		}
		return projectPeople(people, full), nil
	}
	if q != "" {
		people, err := s.searchUsers(ctx, q, full)
		return projectPeople(people, full), err
	}
	people, err := s.dir.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	if !full {
		people, err = s.overlayShadow(ctx, people)
		return projectPeople(people, false), err
	}
	out := make([]Person, 0, len(people))
	for _, person := range people {
		// The list reads core's row and ensures only a person whose row
		// Ensure would change: it is opened on every visit to several panel
		// pages, and Ensure's write stamps updated_at even when nothing
		// changed.
		shadow, err := s.users.Get(ctx, person.ID)
		if err != nil && !errors.Is(err, user.ErrNotFound) {
			return nil, err
		}
		if err == nil && shadow.AccountState != user.AccountActive {
			continue
		}
		if err != nil || listChanges(person, shadow) {
			shadow, _, err = s.assign.Ensure(ctx, person.ID, user.Profile{
				Email:       person.Email,
				FirstName:   person.FirstName,
				LastName:    person.LastName,
				Username:    person.Username,
				SchoolEmail: person.SchoolEmail,
				SkyNumber:   person.SkyNumber,
			})
		}
		if err != nil {
			if errors.Is(err, user.ErrAccountBlocked) {
				continue
			}
			if errors.Is(err, user.ErrConflict) {
				out = append(out, person)
				continue
			}
			return nil, err
		}
		if shadow.ID == person.ID {
			person.FirstName = shadow.FirstName
			person.LastName = shadow.LastName
			if shadow.SchoolEmail != "" {
				person.SchoolEmail = shadow.SchoolEmail
			}
			if shadow.SkyNumber != "" {
				person.SkyNumber = shadow.SkyNumber
			}
			person = withProfilePicture(person, shadow)
		}
		out = append(out, person)
	}
	return projectPeople(out, full), nil
}

// listChanges reports whether Ensure would change the active row shadow of
// a person the full list read from the directory: what user's Upsert takes
// from the directory (a non-empty e-mail, username or school e-mail that
// differs; never the names, and a Sky number only where the row has none),
// and a missing Sky number, which Ensure assigns.
func listChanges(person Person, shadow user.User) bool {
	differs := func(directory, stored string) bool { return directory != "" && directory != stored }
	return shadow.SkyNumber == "" ||
		differs(person.Email, shadow.Email) ||
		differs(person.Username, shadow.Username) ||
		differs(person.SchoolEmail, shadow.SchoolEmail)
}

func projectPeople(people []Person, full bool) []Person {
	out := make([]Person, 0, len(people))
	for _, person := range people {
		if !full {
			person = Person{
				ID: person.ID, Email: person.Email, FirstName: person.FirstName, LastName: person.LastName,
				ProfilePictureURL: person.ProfilePictureURL, ProfilePictureSizes: person.ProfilePictureSizes,
			}
		}
		out = append(out, activePerson(person))
	}
	return out
}

func safePersonMatches(person Person, query string) bool {
	needle := foldSearch(strings.TrimSpace(query))
	for _, field := range []string{person.Email, person.FirstName, person.LastName, strings.TrimSpace(person.FirstName + " " + person.LastName)} {
		if strings.Contains(foldSearch(field), needle) {
			return true
		}
	}
	return false
}

// GetUser answers a person who is erased, being erased, or the placeholder
// subject with erasedPerson, to every caller allowed to read users, whatever
// Keycloak still holds: core's row (or, after the hard purge, its deletion
// marker) decides. A caller who may not read users is refused first, so it
// learns nothing of the id.
func (s *service) GetUser(ctx context.Context, p authz.Principal, id uuid.UUID) (UserCard, error) {
	if err := s.allowUserRead(p); err != nil {
		return UserCard{}, err
	}
	if id == user.DeletedSubject {
		return UserCard{Person: erasedPerson(id, user.ReadStatusDeleted)}, nil
	}
	shadow, shadowErr := s.users.Get(ctx, id)
	switch {
	case shadowErr == nil:
		if shadow.AccountState != user.AccountActive {
			return UserCard{Person: erasedPerson(id, shadow.AccountState.ReadStatus())}, nil
		}
	case errors.Is(shadowErr, user.ErrNotFound):
		// No row: a deletion marker means the person was hard-purged.
		state, err := s.users.AttributionState(ctx, id)
		if err != nil {
			return UserCard{}, err
		}
		if state == user.AttributionBlocked {
			return UserCard{Person: erasedPerson(id, user.ReadStatusDeleted)}, nil
		}
	default:
		// Without core's row the answer cannot say whether the person is
		// erased; it is not guessed from Keycloak.
		return UserCard{}, shadowErr
	}
	person, err := s.dir.GetUser(ctx, id)
	if err != nil {
		return UserCard{}, err
	}
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeUser}, authz.ReadFull) {
		if shadowErr == nil {
			person.FirstName = shadow.FirstName
			person.LastName = shadow.LastName
		}
		return nameOnlyCard(UserCard{Person: withProfilePicture(Person{
			ID:        person.ID,
			Email:     person.Email,
			FirstName: person.FirstName,
			LastName:  person.LastName,
		}, shadow)}), nil
	}
	if shadowErr == nil {
		person = overlayPerson(person, shadow)
	}
	groups, err := s.dir.GroupsForUser(ctx, id)
	if err != nil {
		return UserCard{}, err
	}
	inherited := make([]ClientRole, 0)
	seen := map[string]struct{}{}
	for _, g := range groups {
		roles, err := s.dir.GroupClientRoles(ctx, g.ID)
		if err != nil {
			return UserCard{}, err
		}
		for _, r := range roles {
			key := r.ClientID + ":" + r.Role
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			inherited = append(inherited, r)
		}
	}
	extra, err := s.dir.UserExtraRoles(ctx, id)
	if err != nil {
		return UserCard{}, err
	}
	if groups == nil {
		groups = []Group{}
	}
	if extra == nil {
		extra = []ClientRole{}
	}
	return userCard(person, groups, inherited, extra, shadow), nil
}

func nameOnlyCard(card UserCard) UserCard {
	return UserCard{
		Person: activePerson(Person{
			ID:                  card.ID,
			Email:               card.Email,
			FirstName:           card.FirstName,
			LastName:            card.LastName,
			ProfilePictureURL:   card.ProfilePictureURL,
			ProfilePictureSizes: card.ProfilePictureSizes,
		}),
	}
}

// activePerson marks a person whose account is active.
func activePerson(person Person) Person {
	person.Status = user.ReadStatusActive
	person.DisplayName = strings.TrimSpace(person.FirstName + " " + person.LastName)
	return person
}

// erasedPerson is the answer for a person who is erased or being erased
// (docs/account-erasure-command.md §8): the id, the status, and the fixed
// name in displayName and firstName, so a client that joins firstName and
// lastName shows "Silinmiş kullanıcı" too. Nothing else of the person.
func erasedPerson(id uuid.UUID, status user.ReadStatus) Person {
	return Person{ID: id, FirstName: user.DeletedDisplayName, Status: status, DisplayName: user.DeletedDisplayName}
}

func overlayPerson(person Person, shadow user.User) Person {
	if shadow.SchoolEmail != "" {
		person.SchoolEmail = shadow.SchoolEmail
	}
	if shadow.SkyNumber != "" {
		person.SkyNumber = shadow.SkyNumber
	}
	person.FirstName = shadow.FirstName
	person.LastName = shadow.LastName
	return person
}

func userCard(person Person, groups []Group, inherited, extra []ClientRole, shadow user.User) UserCard {
	return UserCard{
		Person:         activePerson(withProfilePicture(person, shadow)),
		Linkedin:       shadow.Linkedin,
		University:     shadow.University,
		Faculty:        shadow.Faculty,
		Department:     shadow.Department,
		YTULinked:      shadow.YTULinked,
		Phone:          shadow.Phone,
		StudentCardUid: shadow.StudentCardUID,
		Groups:         groups,
		InheritedRoles: inherited,
		ExtraRoles:     extra,
	}
}

func (s *service) PatchUser(ctx context.Context, p authz.Principal, id uuid.UUID, in user.ProfilePatch) (UserCard, error) {
	if err := s.allow(p, authz.TypeUser, authz.Update); err != nil {
		return UserCard{}, err
	}
	person, err := s.dir.GetUser(ctx, id)
	if err != nil {
		return UserCard{}, err
	}
	if _, err := s.users.Get(ctx, id); errors.Is(err, user.ErrNotFound) {
		if _, _, err := s.assign.Ensure(ctx, id, user.Profile{
			Email:       person.Email,
			FirstName:   person.FirstName,
			LastName:    person.LastName,
			Username:    person.Username,
			SchoolEmail: person.SchoolEmail,
			SkyNumber:   person.SkyNumber,
		}); err != nil {
			return UserCard{}, err
		}
	} else if err != nil {
		return UserCard{}, err
	}
	if _, err := s.assign.Patch(ctx, id, in); err != nil {
		return UserCard{}, err
	}
	return s.GetUser(ctx, p, id)
}

func (s *service) GroupClientRoles(ctx context.Context, p authz.Principal, groupRef string) ([]ClientRole, error) {
	if err := s.allow(p, authz.TypeGroup, authz.Read); err != nil {
		return nil, err
	}
	g, err := s.dir.GetGroup(ctx, groupRef)
	if err != nil {
		return nil, err
	}
	return s.dir.GroupClientRoles(ctx, g.ID)
}

func (s *service) SetGroupClientRoles(ctx context.Context, p authz.Principal, groupRef string, roles []ClientRole) error {
	if err := s.allow(p, authz.TypeGroup, authz.Update); err != nil {
		return err
	}
	return s.codes.Locked(ctx, func(ctx context.Context, _ teamcode.Records) error {
		return s.setGroupClientRoles(ctx, p, groupRef, roles)
	})
}

func (s *service) setGroupClientRoles(ctx context.Context, p authz.Principal, groupRef string, roles []ClientRole) error {
	g, err := s.dir.GetGroup(ctx, groupRef)
	if err != nil {
		return err
	}
	if err := s.appRolesStayOnThePanel(ctx, g, roles); err != nil {
		return err
	}
	added := s.addedRoles(ctx, g, roles)
	if err := s.noKeycloakAdminRole(ctx, added); err != nil {
		return err
	}
	if err := s.placementAllows(ctx, g, added); err != nil {
		return err
	}
	// A Group's role mappings decide whether it is protected: forgotten
	// even when the write fails, since it may have reached Keycloak, and
	// everywhere else after it.
	defer s.forgetAllElsewhere()
	defer s.delegation.ForgetAll()
	defer s.seats.forget()
	defer s.appStats.forget()
	before, known := s.rolesBefore(ctx, g)
	err = s.dir.SetGroupClientRoles(ctx, g.ID, roles)
	if known {
		s.reportRoles(ctx, p, g, before, roles, err)
	}
	return err
}

// rolesBefore reads the Group's role mappings before a write, for the
// notifier: nothing without one. A read that fails is counted and reports
// nothing; the write goes on.
func (s *service) rolesBefore(ctx context.Context, g Group) ([]ClientRole, bool) {
	if s.groupRoles == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, membershipReadTimeout)
	defer cancel()
	before, err := s.dir.GroupClientRoles(ctx, g.ID)
	if err != nil {
		s.groupRoles.RolesPrecheckFailed()
		return nil, false
	}
	return before, true
}

// reportRoles tells the notifier what a role mapping write changed. A write
// that failed may still have reached Keycloak in part (it writes client by
// client), so the mappings are read again and whatever did change is told.
func (s *service) reportRoles(ctx context.Context, p authz.Principal, g Group, before, want []ClientRole, writeErr error) {
	after := want
	if writeErr != nil {
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), membershipReadTimeout)
		defer cancel()
		var err error
		if after, err = s.dir.GroupClientRoles(readCtx, g.ID); err != nil {
			s.groupRoles.RolesPrecheckFailed()
			return
		}
	}
	added, removed := roleDiff(before, after)
	if len(added)+len(removed) == 0 {
		return
	}
	s.groupRoles.GroupRolesChanged(ctx, GroupRolesChange{Group: g, Added: added, Removed: removed, ActorID: p.ID})
}

// roleDiff is what going from before to after adds and removes, each role
// once, in after's and before's order.
func roleDiff(before, after []ClientRole) (added, removed []ClientRole) {
	key := func(r ClientRole) string { return r.ClientID + "\x00" + r.Role }
	had := map[string]bool{}
	for _, r := range before {
		had[key(r)] = true
	}
	has := map[string]bool{}
	for _, r := range after {
		if !has[key(r)] && !had[key(r)] {
			added = append(added, r)
		}
		has[key(r)] = true
	}
	seen := map[string]bool{}
	for _, r := range before {
		if !has[key(r)] && !seen[key(r)] {
			removed = append(removed, r)
		}
		seen[key(r)] = true
	}
	return added, removed
}

// AddUserExtraRole gives the role to the person directly, with a user.roles
// row in the Team audit record. A role rule's refusal is a denied row, and so
// is directRoleRefusal's.
func (s *service) AddUserExtraRole(ctx context.Context, p authz.Principal, id uuid.UUID, role ClientRole) error {
	if err := s.allow(p, authz.TypeUser, authz.Update); err != nil {
		return err
	}
	if err := namedRole(role); err != nil {
		return err
	}
	person, err := s.dir.GetUser(ctx, id)
	if err != nil {
		return err
	}
	r := teamaudit.Record{
		Action: teamaudit.ActionUserRoles, TargetUserID: id,
		After: &teamaudit.State{Roles: roleNames([]ClientRole{role})},
	}
	if !s.directUserRoles && !person.ServiceAccount {
		s.denyApp(ctx, r, teamaudit.BasisPrivileged, CodeDirectRoleNotAllowed)
		return directRoleRefused()
	}
	if err := s.noKeycloakAdminRole(ctx, []ClientRole{role}); err != nil {
		var rule *RoleRuleError
		if errors.As(err, &rule) {
			s.denyApp(ctx, r, teamaudit.BasisPrivileged, rule.Code)
		}
		return err
	}
	if held, err := s.holdsDirectly(ctx, id, role); err == nil && held {
		return nil
	}
	if err := s.directRoleRefusal(ctx, p, person, r); err != nil {
		return err
	}
	ctx = roleChangeOf(s.givingRole(ctx, id, role), person)
	return s.writeUserRoles(ctx, r, func() error { return s.dir.AddUserExtraRole(ctx, id, role) })
}

// RemoveUserExtraRole takes the role off the person, with its user.roles
// row. A role the person's Groups carry stays. One's own role one may always
// give up; anyone else's follows directRoleRefusal.
func (s *service) RemoveUserExtraRole(ctx context.Context, p authz.Principal, id uuid.UUID, role ClientRole) error {
	if err := s.allow(p, authz.TypeUser, authz.Update); err != nil {
		return err
	}
	if err := namedRole(role); err != nil {
		return err
	}
	if held, err := s.holdsDirectly(ctx, id, role); err == nil && !held {
		// A role or client Keycloak does not know keeps its refusal below.
		if _, err := s.dir.RoleProtection(ctx, role); err == nil {
			return nil
		}
	}
	r := teamaudit.Record{
		Action: teamaudit.ActionUserRoles, TargetUserID: id,
		Before: &teamaudit.State{Roles: roleNames([]ClientRole{role})},
	}
	// ADMIN's change does not wait for the read: unread, the account is taken
	// for a person, who is told. Anyone else's stops with it.
	person, err := s.dir.GetUser(ctx, id)
	if p.ID != id.String() && !s.guard.callerIsAdmin(p) {
		if err != nil {
			return err
		}
		if err := s.directRoleRefusal(ctx, p, person, r); err != nil {
			return err
		}
	}
	ctx = roleChangeOf(ctx, person)
	return s.writeUserRoles(ctx, r, func() error { return s.dir.RemoveUserExtraRole(ctx, id, role) })
}

// directRoleRefusal is the guard's refusal of a change of the person's direct
// roles, with its denied row: a privileged person's are changed only by
// someone in the ADMIN root (403 privileged_target), and so are a client's
// service account's, which its product works with (403 service_account).
func (s *service) directRoleRefusal(ctx context.Context, p authz.Principal, person Person, r teamaudit.Record) error {
	if s.guard.callerIsAdmin(p) {
		return nil
	}
	if person.IsServiceAccount() {
		s.guard.denyRecord(ctx, r, AccountServiceAccount)
		return accountError(403, AccountServiceAccount)
	}
	return s.guard.recordRefusal(ctx, p, r)
}

// holdsDirectly reports whether the person holds role directly. The two
// writes above skip a change that is already so, with no row; when it
// cannot be read they write as if it were not.
func (s *service) holdsDirectly(ctx context.Context, id uuid.UUID, role ClientRole) (bool, error) {
	roles, err := s.dir.UserExtraRoles(ctx, id)
	return slices.Contains(roles, role), err
}

// givingRole is the ctx to give the person id role directly with: a role they
// hold in effect already, through a Group say, is no news to them
// (docs/record-notices.md). Unreadable, they are told: one notice too many
// is better than none. With the notices off nothing is read. A role taken
// needs no reading here: it is settled when the notice is sent.
func (s *service) givingRole(ctx context.Context, id uuid.UUID, role ClientRole) context.Context {
	if !s.roleNotices {
		return ctx
	}
	if held, _ := HoldsInEffect(ctx, s.dir, id, role); held {
		return teamaudit.WithoutNotice(ctx)
	}
	return ctx
}

// roleChangeOf is the ctx to change the person's direct roles with: a service
// account is told nothing.
func roleChangeOf(ctx context.Context, person Person) context.Context {
	if person.ServiceAccount || strings.HasPrefix(person.Username, serviceAccountPrefix) {
		return teamaudit.WithoutNotice(ctx)
	}
	return ctx
}

// EffectiveRoles reads the client roles a person holds in effect (Directory).
type EffectiveRoles interface {
	EffectiveClientRoles(ctx context.Context, userID uuid.UUID, clientID string) ([]string, error)
}

// HoldsInEffect reports whether the person holds role in effect, by any way
// Keycloak knows (directly, through Groups, the default roles, composites)
// or through skyforms:*. It is read now, not from a cache.
func HoldsInEffect(ctx context.Context, roles EffectiveRoles, id uuid.UUID, role ClientRole) (bool, error) {
	names, err := roles.EffectiveClientRoles(ctx, id, role.ClientID)
	return err == nil && holdsSeat(names, role.Role), err
}

// writeUserRoles makes the direct role change with its row in the Team
// audit record: no row, no change. AuditedDirectory does not record these
// two writes: the app assignments make them too, under rows of their own.
// What core keeps of role holders is dropped as writeApp drops it.
func (s *service) writeUserRoles(ctx context.Context, r teamaudit.Record, do func() error) error {
	if s.audit == nil {
		return teamaudit.ErrUnavailable
	}
	defer s.forgetAllElsewhere()
	defer s.delegation.ForgetAll()
	defer s.seats.forget()
	defer s.appStats.forget()
	return recordWrite(ctx, s.audit, log.Printf, r, func() (*teamaudit.State, error) { return nil, do() })
}

func (s *service) CreateUser(ctx context.Context, p authz.Principal, in Person) (Person, error) {
	if err := s.allow(p, authz.TypeUser, authz.Create); err != nil {
		return Person{}, err
	}
	if in.Email == "" {
		return Person{}, fieldRequired("email")
	}
	created, err := s.dir.CreateUser(ctx, in)
	if err != nil {
		return Person{}, err
	}
	shadow, _, err := s.assign.Ensure(ctx, created.ID, user.Profile{
		Email:       created.Email,
		FirstName:   created.FirstName,
		LastName:    created.LastName,
		SchoolEmail: created.SchoolEmail,
		SkyNumber:   created.SkyNumber,
	})
	if err != nil {
		_ = s.dir.DeleteUser(ctx, created.ID)
		return Person{}, err
	}
	created.SkyNumber = shadow.SkyNumber
	// The Welcome mail is the user sync's: it marks the row when it sends.
	if s.userSync != nil {
		s.userSync.Wake()
	}
	return created, nil
}

// LogoutAllSessions ends every session of the person. A privileged
// person's are ended only by someone in the ADMIN root, as their account is
// changed (accountGuard); one's own always. It is recorded, and a refusal of
// the caller too (user.logout).
func (s *service) LogoutAllSessions(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	const action = teamaudit.ActionUserLogout
	if err := s.allow(p, authz.TypeUser, authz.Update); err != nil {
		s.guard.deny(ctx, p, id, action, "forbidden")
		return err
	}
	if _, err := s.dir.GetUser(ctx, id); err != nil {
		return err
	}
	if p.ID != id.String() {
		if err := s.guard.privilegedRefusal(ctx, p, id, action); err != nil {
			return err
		}
	}
	return s.guard.write(ctx, id, action, nil, nil, func() error {
		return s.dir.LogoutAllSessions(ctx, id)
	})
}

// DeleteUser asks for the person's erasure. A privileged person's is asked
// for only by someone in the ADMIN root, as their account is changed
// (accountGuard). A person whose erasure is asked for already is past that
// decision: a repeat goes on with the same request (a projection that
// failed), whoever makes it. A client's service account is no person to
// erase: service_account, ADMIN's request too. Each request is recorded, and a refusal of the
// caller too (user.delete); the row is about the request, which stands
// whether or not its projection succeeds.
func (s *service) DeleteUser(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	const action = teamaudit.ActionUserDelete
	if err := s.allow(p, authz.TypeUser, authz.Delete); err != nil {
		s.guard.deny(ctx, p, id, action, "forbidden")
		return err
	}
	// The caller's own account is erased from the Account center, as the
	// other account writes refuse it (own_account).
	if p.ID == id.String() {
		s.guard.deny(ctx, p, id, action, AccountOwn)
		return accountError(409, AccountOwn)
	}
	if !s.accountErasureEnabled {
		return ErrAccountErasureDisabled
	}
	state, err := s.users.AttributionState(ctx, id)
	if err != nil {
		return err
	}
	if state != user.AttributionBlocked {
		if err := s.erasureRefusal(ctx, p, id, action); err != nil {
			return err
		}
	}
	var requestedBy *uuid.UUID
	if actorID, err := uuid.Parse(p.ID); err == nil {
		requestedBy = &actorID
	}
	var request user.DeletionRequest
	if err := s.guard.write(ctx, id, action, nil, nil, func() (err error) {
		request, err = s.requestDeletion(ctx, id, requestedBy)
		return err
	}); err != nil {
		return err
	}
	if s.accessProjector == nil {
		return ErrAccountAccessUnavailable
	}
	if err := s.accessProjector.Project(ctx, request); err != nil {
		return fmt.Errorf("%w: %v", ErrAccountAccessUnavailable, err)
	}
	return nil
}

// requestDeletion opens the erasure request, or returns the one that is
// there. A person core has no row of gets one first, from Keycloak's.
func (s *service) requestDeletion(ctx context.Context, id uuid.UUID, requestedBy *uuid.UUID) (user.DeletionRequest, error) {
	request, err := s.users.RequestDeletion(ctx, id, requestedBy)
	if !errors.Is(err, user.ErrNotFound) {
		return request, err
	}
	person, err := s.dir.GetUser(ctx, id)
	if err != nil {
		return user.DeletionRequest{}, err
	}
	if _, _, err := s.assign.Ensure(ctx, id, user.Profile{
		Email: person.Email, FirstName: person.FirstName, LastName: person.LastName,
		Username: person.Username, SchoolEmail: person.SchoolEmail, SkyNumber: person.SkyNumber,
	}); err != nil {
		return user.DeletionRequest{}, err
	}
	return s.users.RequestDeletion(ctx, id, requestedBy)
}

// erasureRefusal is why a first erasure request is refused: the account is a
// client's service account, or the guard's privileged_target. A person
// Keycloak does not hold has no Group or role there to protect: core's row is
// erased as before.
func (s *service) erasureRefusal(ctx context.Context, p authz.Principal, id uuid.UUID, action teamaudit.Action) error {
	person, err := s.dir.GetUser(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if person.IsServiceAccount() {
		return accountError(409, AccountServiceAccount)
	}
	return s.guard.privilegedRefusal(ctx, p, id, action)
}

func (s *service) ListPublicTeams(ctx context.Context) ([]PublicTeam, error) {
	if err := s.allow(authz.Principal{}, authz.TypeTeam, authz.Read); err != nil {
		return nil, err
	}
	groups, err := s.dir.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	listed := make([]Group, 0)
	for _, g := range groups {
		if attrTrue(g.Attributes, "public_listing") {
			listed = append(listed, g)
		}
	}
	logos := s.teamLogos(ctx, listed...)
	out := make([]PublicTeam, 0, len(listed))
	for _, g := range listed {
		out = append(out, PublicTeam{
			ID:          g.ID,
			Team:        g.Name,
			Path:        g.Path,
			DisplayName: displayName(g),
			TeamLogo:    logos[g.ID],
		})
	}
	return out, nil
}

func (s *service) PublicMembers(ctx context.Context, team string) (Roster, error) {
	g, err := s.publicGroup(ctx, team, false)
	if err != nil {
		return Roster{}, err
	}
	people, err := s.collectMembers(ctx, g, true)
	if err != nil {
		return Roster{}, err
	}
	leaders, err := s.leaderIDs(ctx, g)
	if err != nil {
		return Roster{}, err
	}
	return s.buildRoster(ctx, g, people, leaders)
}

func (s *service) PublicLeaders(ctx context.Context, team string) (Roster, error) {
	g, err := s.publicGroup(ctx, team, true)
	if err != nil {
		return Roster{}, err
	}
	order, err := s.leaders(ctx, g)
	if err != nil {
		return Roster{}, err
	}
	people := make([]Person, 0, len(order))
	for _, id := range order {
		p, err := s.dir.GetUser(ctx, id)
		if err != nil {
			continue
		}
		people = append(people, p)
	}
	return s.buildRoster(ctx, g, people, idSet(order))
}

func (s *service) publicGroup(ctx context.Context, team string, leaders bool) (Group, error) {
	if err := s.allow(authz.Principal{}, authz.TypeTeam, authz.Read); err != nil {
		return Group{}, err
	}
	g, err := s.dir.GetGroup(ctx, team)
	if err != nil {
		return Group{}, ErrNotFound
	}
	if leaders {
		if !attrTrue(g.Attributes, "public_listing") && !attrTrue(g.Attributes, "public_leaders") {
			return Group{}, ErrNotFound
		}
		return g, nil
	}
	if !attrTrue(g.Attributes, "public_listing") {
		return Group{}, ErrNotFound
	}
	return g, nil
}

type memberHit struct {
	person Person
	source Group
}

func (s *service) memberHits(ctx context.Context, root Group) ([]memberHit, error) {
	groups := []Group{root}
	desc, err := s.descendants(ctx, root)
	if err != nil {
		return nil, err
	}
	groups = append(groups, desc...)
	slices.SortFunc(groups, func(a, b Group) int {
		da, db := strings.Count(a.Path, "/"), strings.Count(b.Path, "/")
		if da != db {
			return da - db
		}
		return strings.Compare(a.Path, b.Path)
	})
	best := make(map[uuid.UUID]memberHit)
	order := make([]uuid.UUID, 0)
	for _, g := range groups {
		members, err := s.dir.Members(ctx, g.ID)
		if err != nil {
			return nil, err
		}
		for _, p := range members {
			if _, ok := best[p.ID]; ok {
				continue
			}
			best[p.ID] = memberHit{person: p, source: g}
			order = append(order, p.ID)
		}
	}
	out := make([]memberHit, 0, len(order))
	for _, id := range order {
		out = append(out, best[id])
	}
	return out, nil
}

func rosterMembers(root Group, hits []memberHit) []GroupMember {
	out := make([]GroupMember, 0, len(hits))
	for _, h := range hits {
		m := GroupMember{Person: h.person}
		if h.source.ID != root.ID {
			m.SourceGroupID = h.source.ID
			m.SourceGroupPath = h.source.Path
		}
		out = append(out, m)
	}
	return out
}

func (s *service) collectMembers(ctx context.Context, root Group, recursive bool) ([]Person, error) {
	if !recursive {
		return s.dir.Members(ctx, root.ID)
	}
	hits, err := s.memberHits(ctx, root)
	if err != nil {
		return nil, err
	}
	out := make([]Person, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.person)
	}
	return out, nil
}

func (s *service) descendants(ctx context.Context, root Group) ([]Group, error) {
	children, err := s.dir.Subgroups(ctx, root.ID)
	if err != nil {
		return nil, err
	}
	out := make([]Group, 0, len(children))
	for _, child := range children {
		out = append(out, child)
		nested, err := s.descendants(ctx, child)
		if err != nil {
			return nil, err
		}
		out = append(out, nested...)
	}
	return out, nil
}

func (s *service) leaderIDs(ctx context.Context, team Group) (map[uuid.UUID]struct{}, error) {
	order, err := s.leaders(ctx, team)
	if err != nil {
		return nil, err
	}
	return idSet(order), nil
}

// leaders are a team's leaders, each once, in one order on every read:
// the leader subgroups in the policy's order (LIDERLER, then
// KOORDINATORLER), and in each by username, then by ID, the order /members
// lists a group in (Keycloak answers a group's members by username).
// Someone in two leader subgroups stands where first seen.
func (s *service) leaders(ctx context.Context, team Group) ([]uuid.UUID, error) {
	children, err := s.dir.Subgroups(ctx, team.ID)
	if err != nil {
		return nil, err
	}
	seen := make(map[uuid.UUID]struct{})
	out := make([]uuid.UUID, 0)
	for _, sub := range authz.DefaultPolicy().LeaderSubgroups {
		for _, child := range children {
			if child.Name != sub {
				continue
			}
			members, err := s.dir.Members(ctx, child.ID)
			if err != nil {
				return nil, err
			}
			slices.SortFunc(members, byUsername)
			for _, p := range members {
				if _, ok := seen[p.ID]; ok {
					continue
				}
				seen[p.ID] = struct{}{}
				out = append(out, p.ID)
			}
		}
	}
	return out, nil
}

// byUsername orders people by username, then by ID for people without one.
func byUsername(a, b Person) int {
	if c := strings.Compare(a.Username, b.Username); c != 0 {
		return c
	}
	return bytes.Compare(a.ID[:], b.ID[:])
}

func idSet(ids []uuid.UUID) map[uuid.UUID]struct{} {
	set := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func attrTrue(attrs map[string]string, key string) bool {
	if attrs == nil {
		return false
	}
	return strings.EqualFold(attrs[key], "true")
}

func displayName(g Group) LocalizedText {
	tr := g.Name
	en := ""
	if g.Attributes != nil {
		if v := g.Attributes["display_name_tr"]; v != "" {
			tr = v
		}
		en = g.Attributes["display_name_en"]
	}
	return LocalizedText{TR: tr, EN: en}
}

func description(g Group) *LocalizedText {
	if g.Attributes == nil {
		return nil
	}
	tr := g.Attributes["description_tr"]
	en := g.Attributes["description_en"]
	if tr == "" && en == "" {
		return nil
	}
	return &LocalizedText{TR: tr, EN: en}
}

// buildRoster is the public list of a team's people, read with core's
// profiles in one query (Store.Accounts). Someone core may no longer show
// (erased or being erased) is no member of it, nor is the placeholder
// subject, while Keycloak still holds them in the Group. Without core's
// rows the list cannot say who that is, and is not answered.
func (s *service) buildRoster(ctx context.Context, g Group, people []Person, leaders map[uuid.UUID]struct{}) (Roster, error) {
	ids := make([]uuid.UUID, 0, len(people))
	for _, p := range people {
		ids = append(ids, p.ID)
	}
	accounts, err := s.users.Accounts(ctx, ids)
	if err != nil {
		return Roster{}, err
	}
	listed := make([]uuid.UUID, 0, len(people))
	for _, p := range people {
		if p.ID != user.DeletedSubject && !accounts[p.ID].Blocked {
			listed = append(listed, p.ID)
		}
	}
	visible, err := s.teamPageShown(ctx, g, listed)
	if err != nil {
		return Roster{}, err
	}
	members := make([]PublicMember, 0, len(people))
	for _, p := range people {
		account := accounts[p.ID]
		if p.ID == user.DeletedSubject || account.Blocked || visible[p.ID] == shownNot {
			continue
		}
		_, leader := leaders[p.ID]
		m := PublicMember{
			FirstName: p.FirstName,
			LastName:  p.LastName,
			Leader:    leader && visible[p.ID] == shownFull,
		}
		if account.Stored {
			shadow := account.User
			m.FirstName = shadow.FirstName
			m.LastName = shadow.LastName
		}
		if account.Stored && visible[p.ID] == shownFull {
			shadow := account.User
			m.Linkedin = shadow.Linkedin
			m.University = shadow.University
			m.Faculty = shadow.Faculty
			m.Department = shadow.Department
			pictured := withProfilePicture(Person{ID: p.ID}, shadow)
			m.ProfilePictureURL, m.ProfilePictureSizes = pictured.ProfilePictureURL, pictured.ProfilePictureSizes
		}
		members = append(members, m)
	}
	return Roster{
		Team:        g.Name,
		DisplayName: displayName(g),
		Description: description(g),
		TeamLogo:    s.teamLogos(ctx, g)[g.ID],
		Count:       len(members),
		Members:     members,
	}, nil
}

// overlayShadow puts core's profile over the directory's people and leaves
// out the people who are erased or being erased: a list is for finding
// people, and the full list (ListUsers) never had them either.
func (s *service) overlayShadow(ctx context.Context, people []Person) ([]Person, error) {
	out := make([]Person, 0, len(people))
	for _, person := range people {
		shadow, err := s.users.Get(ctx, person.ID)
		if err != nil {
			out = append(out, person)
			continue
		}
		if shadow.AccountState != user.AccountActive {
			continue
		}
		person.FirstName = shadow.FirstName
		person.LastName = shadow.LastName
		if shadow.SchoolEmail != "" {
			person.SchoolEmail = shadow.SchoolEmail
		}
		if shadow.SkyNumber != "" {
			person.SkyNumber = shadow.SkyNumber
		}
		out = append(out, withProfilePicture(person, shadow))
	}
	return out, nil
}

// userSearchKeycloakLimit is how many people a people search takes from
// Keycloak's search.
const userSearchKeycloakLimit = 500

// searchUsers answers GET /v1/users?q=: the people core holds a row for from
// core's own search, and from one Keycloak search those it cannot find: a
// person core has no row for yet (just signed up, or disabled before core
// knew them), and one whose row is behind Keycloak's e-mail or username. The
// realm is never read whole. Keycloak does not fold, so it is asked with a
// wider pattern (keycloakFoldedInfix) and its people are matched here; past
// its first userSearchKeycloakLimit a person without a row is found by a
// longer query. Core's names, and Keycloak's e-mail and username, are the
// ones answered. Not full (a caller without ReadFull): matched by the e-mail
// and the names alone, the fields such a caller sees. People who are erased
// or being erased are left out. A failed read is an error, never a shorter
// list.
func (s *service) searchUsers(ctx context.Context, q string, full bool) ([]Person, error) {
	rows, err := s.users.Search(ctx, q)
	if err != nil {
		return nil, err
	}
	found, err := s.dir.SearchUsers(ctx, keycloakFoldedInfix(q), userSearchKeycloakLimit)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(found))
	for _, person := range found {
		ids = append(ids, person.ID)
	}
	accounts, err := s.users.Accounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Person, 0, len(rows))
	at := make(map[uuid.UUID]int, len(rows))
	for _, u := range rows {
		at[u.ID] = len(out)
		out = append(out, personFromUser(u))
	}
	for _, person := range found {
		account := accounts[person.ID]
		if person.ID == uuid.Nil || account.Blocked {
			continue
		}
		if i, ok := at[person.ID]; ok {
			out[i].Email = cmp.Or(person.Email, out[i].Email)
			out[i].Username = cmp.Or(person.Username, out[i].Username)
			continue
		}
		if account.Stored {
			person = withProfilePicture(overlayPerson(person, account.User), account.User)
		}
		if personMatches(person, q) {
			at[person.ID] = len(out)
			out = append(out, person)
		}
	}
	if !full {
		out = slices.DeleteFunc(out, func(person Person) bool { return !safePersonMatches(person, q) })
	}
	return out, nil
}

// seatSearchLimit is how many people a seat search takes from Keycloak's
// search, and how many of the people found by search (not as a holder
// through a direct mapping) it reads the effective roles of.
const seatSearchLimit = 50

// seatSearchConcurrency bounds the effective role reads one search runs at
// once.
const seatSearchConcurrency = 8

// seatSearch answers the people matching (matches) who hold clientID's role
// in effect, as Keycloak puts it in their token: directly, through a Group
// or a Group above theirs, through the default roles or a composite role at
// any depth. A skyforms: role is also held through skyforms:*.
//
// The holders through a direct mapping (on a person, or on a Group and so
// every Group under it) are read whole and kept a minute (seatHolders), so
// a short query finds every one of them, matched by core's profile names,
// Turkish letters folded (foldSearch). Keycloak's role/groups and
// role/users see no composite and no default role, so Keycloak's search for
// q (its first seatSearchLimit) and core's own profile search add the
// people who may hold it that way, and of those matching, the first
// seatSearchLimit are kept only if Keycloak's effective roles hold the role
// (kept a minute too).
//
// membersOnly (the members' search, memberSeatSearch) keeps only members:
// a holder through a member's Group or a role group, else a person whose
// Groups make them one (isMember). People who are erased or being erased
// are left out, and so are those Keycloak finds disabled (they get no
// token). A realm without clientID holds nobody; core logs that once per
// search, naming the client alone. A failed read is an error, never a
// shorter list.
func (s *service) seatSearch(ctx context.Context, clientID, role, q string, matches func(Person) bool, membersOnly bool) ([]Person, error) {
	holders, err := s.seatHolders(ctx, clientID, role)
	if err != nil {
		return nil, err
	}
	seen := make(map[uuid.UUID]struct{}, len(holders))
	out := make([]Person, 0)
	// check are the people whose membership is still to be read (and, for
	// those not among the holders, their seat).
	type check struct {
		person Person
		seat   bool
	}
	var checks []check
	for _, h := range holders {
		seen[h.ID] = struct{}{}
		if !matches(h.Person) {
			continue
		}
		if membersOnly && !h.member {
			checks = append(checks, check{person: h.Person})
			continue
		}
		out = append(out, h.Person)
	}
	var candidates []Person
	add := func(person Person) {
		if person.ID == uuid.Nil {
			return
		}
		if _, ok := seen[person.ID]; ok {
			return
		}
		seen[person.ID] = struct{}{}
		candidates = append(candidates, person)
	}
	found, err := s.dir.SearchUsers(ctx, keycloakInfix(q), seatSearchLimit)
	if err != nil {
		return nil, err
	}
	for _, person := range found {
		if !person.Enabled && person.ID != uuid.Nil {
			// Disabled: seen, so core's own search does not bring them back.
			seen[person.ID] = struct{}{}
			continue
		}
		add(person)
	}
	shadows, err := s.users.Search(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, u := range shadows {
		add(personFromUser(u))
	}
	candidates, err = s.overlayShadow(ctx, candidates)
	if err != nil {
		return nil, err
	}
	extra := 0
	for _, person := range candidates {
		if extra == seatSearchLimit {
			break
		}
		if matches(person) {
			checks = append(checks, check{person: person, seat: true})
			extra++
		}
	}
	keep := make([]bool, len(checks))
	var noClient atomic.Bool
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(seatSearchConcurrency)
	for i, c := range checks {
		g.Go(func() error {
			if c.seat {
				holds, err := s.holdsSeatInEffect(gctx, clientID, role, c.person.ID)
				if errors.Is(err, ErrClientNotFound) {
					noClient.Store(true)
					return nil
				}
				if err != nil || !holds {
					return err
				}
			}
			if membersOnly {
				member, err := s.isMember(gctx, c.person.ID)
				if err != nil || !member {
					return err
				}
			}
			keep[i] = true
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	if noClient.Load() {
		log.Printf("identity: seat search: Keycloak has no client %q; nobody holds %q", clientID, role)
	}
	for i, c := range checks {
		if keep[i] {
			out = append(out, c.person)
		}
	}
	return out, nil
}

// holdsSeat reports whether the role names include role, or skyforms:* for
// a skyforms: role.
func holdsSeat(names []string, role string) bool {
	for _, name := range names {
		if name == role || (strings.HasPrefix(role, "skyforms:") && name == "skyforms:*") {
			return true
		}
	}
	return false
}

// keycloakInfix is the longest word of q as Keycloak's infix search
// (*word*): Keycloak's plain search is a prefix search of one string, so
// "ada love" or "love" would miss Ada Lovelace. The caller matches the whole
// query afterwards.
func keycloakInfix(q string) string {
	longest := ""
	for _, word := range strings.Fields(q) {
		word = strings.Trim(word, "*")
		if len([]rune(word)) > len([]rune(longest)) {
			longest = word
		}
	}
	return "*" + longest + "*"
}

// keycloakFoldedInfix is keycloakInfix for a search that must find a name
// however its Turkish letters were typed: the word of q with the most
// letters of one spelling, as user.FoldPattern.
func keycloakFoldedInfix(q string) string {
	best, most := "*", 0
	for _, word := range strings.Fields(q) {
		pattern := user.FoldPattern(word)
		if n := utf8.RuneCountInString(strings.ReplaceAll(pattern, "*", "")); n > most {
			best, most = pattern, n
		}
	}
	return best
}

func personMatches(p Person, q string) bool {
	n := foldSearch(q)
	return slices.ContainsFunc(searchedFields(p), func(f string) bool { return strings.Contains(foldSearch(f), n) })
}

// searchedFields are the fields a caller who reads people whole searches.
func searchedFields(p Person) []string {
	return []string{
		p.Email, p.FirstName, p.LastName, p.Username, p.SchoolEmail, p.SkyNumber,
		strings.TrimSpace(p.FirstName + " " + p.LastName),
	}
}

func personFromUser(u user.User) Person {
	return withProfilePicture(Person{
		ID:          u.ID,
		Email:       u.Email,
		FirstName:   u.FirstName,
		LastName:    u.LastName,
		Username:    u.Username,
		SchoolEmail: u.SchoolEmail,
		SkyNumber:   u.SkyNumber,
	}, u)
}

// profilePicture is the profile picture core stores for a person as every
// people read answers it (the public team list, the user reads): its
// address and its card and page addresses, from the base and address mode
// core is configured with (identity has no media dependency to carry its
// own). Both are empty for a profile without a picture.
func profilePicture(shadow user.User) (string, map[string]media.ImageAddress) {
	addresses := media.ConfiguredAddresses()
	return addresses.Object(shadow.ProfilePictureURL), addresses.LinkedSizes(shadow.ProfilePicture)
}

// withProfilePicture puts on person the picture of their profile, shadow,
// read with it: none when shadow is another person's (an e-mail conflict),
// or a profile core no longer shows (erased or being erased), or for the
// placeholder subject.
func withProfilePicture(person Person, shadow user.User) Person {
	if shadow.ID != person.ID || person.ID == user.DeletedSubject || shadow.AccountState != user.AccountActive {
		return person
	}
	person.ProfilePictureURL, person.ProfilePictureSizes = profilePicture(shadow)
	return person
}
