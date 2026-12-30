package identity

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// accountGuard is the rule every write of another person's account follows
// (docs/user-accounts.md "Who"): a privileged person's is changed only by
// someone in the ADMIN root. The person card's writes (UserAccounts), the
// deletion, the end of every session and the direct roles (service) ask the
// same one.
type accountGuard struct {
	// people reads the person's Groups and roles in effect: Keycloak
	// itself, not a directory wrapped around it that hides HeldRoleReader.
	people Directory
	roots  []string
	// audit takes the writes' rows and the refusals' (docs/team-audit.md).
	audit teamaudit.Writer
	now   func() time.Time
	logf  func(string, ...any)

	mu sync.Mutex
	// denied is when a denied row was last written for a caller, target,
	// action and code: a refusal repeated within deniedWindow writes no
	// second row.
	denied map[string]time.Time
}

// deniedWindow is how long a repeated refusal writes no new denied row.
const deniedWindow = time.Minute

func newAccountGuard(people Directory, roots []string, audit teamaudit.Writer, now func() time.Time, logf func(string, ...any)) *accountGuard {
	return &accountGuard{people: people, roots: roots, audit: audit, now: now, logf: logf, denied: map[string]time.Time{}}
}

// privilegedRefusal is privileged_target (403), and its denied row, for a
// privileged person's account and a caller outside the ADMIN root, nil when
// the caller may go on. A read that fails is its error: the write is refused.
func (g *accountGuard) privilegedRefusal(ctx context.Context, p authz.Principal, id uuid.UUID, action teamaudit.Action) error {
	return g.recordRefusal(ctx, p, teamaudit.Record{Action: action, TargetUserID: id})
}

// recordRefusal is privilegedRefusal of the change r records: the denied row
// says what would have changed.
func (g *accountGuard) recordRefusal(ctx context.Context, p authz.Principal, r teamaudit.Record) error {
	if g.callerIsAdmin(p) {
		return nil
	}
	privileged, err := g.privilegedTarget(ctx, r.TargetUserID)
	if err != nil {
		return err
	}
	if privileged {
		g.denyRecord(ctx, r, AccountPrivilegedTarget)
		return accountError(403, AccountPrivilegedTarget)
	}
	return nil
}

// HeldRoleReader reads a person's roles in effect, as Keycloak resolves
// them: every realm role and every client role the person holds directly,
// through their Groups and the Groups above them, through the default role
// and through composites at any depth (Keycloak's role-mappings/…/composite).
// A realm role has an empty ClientID. The Keycloak and the memory
// directories have it.
type HeldRoleReader interface {
	HeldRoles(ctx context.Context, id uuid.UUID) ([]ClientRole, error)
}

var (
	_ HeldRoleReader = (*Keycloak)(nil)
	_ HeldRoleReader = (*Memory)(nil)
)

// everyonesRealmRoles are the realm roles that make nobody privileged
// (authz.EveryonesRealmRoles: the default role's Keycloak parts and the
// Java era's USER, which /UYELER holds until a later role cleanup step;
// ADR-0076). default-roles-<realm> is matched by its prefix.
var everyonesRealmRoles = authz.EveryonesRealmRoles()

// privilegedRole reports whether a role the person holds in effect is a
// privilege, as Entra counts one (only a Privileged Authentication
// Administrator resets the credentials of any admin role's holder): every
// realm role but everyone's, and every client role that is no app role
// (authz.ClassifyRole: an admin role or one nobody has classified). The
// account client's roles (one's own account) and broker/read-token (one's
// own identity provider token, which a first login once gave and the role
// cleanup takes) are nobody's privilege.
func privilegedRole(role ClientRole) bool {
	switch {
	case role.ClientID == "":
		return !strings.HasPrefix(role.Role, "default-roles-") && !slices.Contains(everyonesRealmRoles, role.Role)
	case role.ClientID == "account":
		return false
	case role.ClientID == "broker" && role.Role == "read-token":
		return false
	}
	return authz.ClassifyRole(role.ClientID, role.Role) != authz.RoleClassApp
}

// privilegedTarget reports whether the person is privileged: in a
// Privileged root (ADMIN, YK, DK, or a Group under one), or holding in
// effect a role privilegedRole counts (FORMS-ALL, SkyNotify's sending,
// approving and reading roles, place:admin, a Java era realm role or the
// admin role it holds as a composite, a role nobody has classified …).
// Keycloak resolves the roles: Groups above the person's, realm and client
// composites and the default role included. A directory that cannot read
// them answers privileged: only ADMIN changes the account.
func (g *accountGuard) privilegedTarget(ctx context.Context, id uuid.UUID) (bool, error) {
	groups, err := g.people.GroupsForUser(ctx, id)
	if err != nil {
		return false, err
	}
	for _, group := range groups {
		if authz.PrivilegedRoot(g.roots, group.Path) != "" {
			return true, nil
		}
	}
	reader, ok := g.people.(HeldRoleReader)
	if !ok {
		return true, nil
	}
	held, err := reader.HeldRoles(ctx, id)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(held, privilegedRole), nil
}

// callerIsAdmin reports whether the caller is in the ADMIN root (itself or
// a subgroup), read from the token's Groups.
func (g *accountGuard) callerIsAdmin(p authz.Principal) bool {
	for _, group := range p.Groups {
		if root := authz.PrivilegedRoot(g.roots, group); root != "" && authz.RootLabel(root) == "ADMIN" {
			return true
		}
	}
	return false
}

// deny writes a denied row; a row that cannot be written is logged, the
// refusal stands.
func (g *accountGuard) deny(ctx context.Context, p authz.Principal, id uuid.UUID, action teamaudit.Action, code string) {
	g.denyRecord(ctx, teamaudit.Record{Action: action, TargetUserID: id}, code)
}

func (g *accountGuard) denyRecord(ctx context.Context, r teamaudit.Record, code string) {
	actor, ok := teamaudit.ActorFrom(ctx)
	if !ok || g.audit == nil {
		return
	}
	// The same refusal again within deniedWindow is the first one's row: a
	// caller cannot fill the record (kept three years) by repeating it.
	// A caller with no right at all is one refusal whatever the person:
	// naming each person would let random ids fill the record anyway.
	target := r.TargetUserID.String()
	if code == "forbidden" {
		target = "*"
	}
	key := actor.ID.String() + "|" + target + "|" + string(r.Action) + "|" + code
	// A refused role change is the same only for the same role, given or taken.
	if r.Before != nil {
		key += "|before|" + strings.Join(r.Before.Roles, ",")
	}
	if r.After != nil {
		key += "|after|" + strings.Join(r.After.Roles, ",")
	}
	now := g.now()
	g.mu.Lock()
	if last, seen := g.denied[key]; seen && now.Sub(last) < deniedWindow {
		g.mu.Unlock()
		return
	}
	if len(g.denied) > 4096 {
		for k, at := range g.denied {
			if now.Sub(at) >= deniedWindow {
				delete(g.denied, k)
			}
		}
	}
	g.denied[key] = now
	g.mu.Unlock()
	actor.Basis = teamaudit.BasisNone
	actor.ViaGroupID = ""
	r.Actor = actor
	if err := g.audit.Deny(ctx, r, code); err != nil {
		g.logf("user accounts: denied row not written: %v", err)
	}
}

// write records do as action on id: a pending row, the write, its outcome.
// No row, no write (teamaudit.ErrUnavailable).
func (g *accountGuard) write(ctx context.Context, id uuid.UUID, action teamaudit.Action, before, after *teamaudit.State, do func() error) error {
	if g.audit == nil {
		return teamaudit.ErrUnavailable
	}
	return recordWrite(ctx, g.audit, g.logf, teamaudit.Record{
		Action: action, TargetUserID: id, Before: before, After: after,
	}, func() (*teamaudit.State, error) { return nil, do() })
}
