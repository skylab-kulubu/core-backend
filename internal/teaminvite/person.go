package teaminvite

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The invited person's side: the invitations waiting for the addresses they
// have proven, joining, and declining with or without a sign-in.

// Directory reads the caller's account for the addresses they have proven
// (identity.AccountDirectory).
type Directory interface {
	AccountUser(ctx context.Context, id uuid.UUID) (identity.AccountUser, error)
	LinkedIdentities(ctx context.Context, id uuid.UUID) ([]identity.LinkedIdentity, error)
}

// ErrUnavailable: something the answer rests on could not be read or
// locked now. Nothing was changed.
var ErrUnavailable = errors.New("teaminvite: unavailable")

// The codes the invited person's routes add.
const (
	CodeVoid    = "invitation_void"
	CodeExpired = "invitation_expired"
)

var (
	// errVoid ends the invitation; errTeamGone answers the same and leaves
	// it, since one 404 may be a passing fault.
	errVoid     = refusal(http.StatusGone, CodeVoid)
	errTeamGone = refusal(http.StatusGone, CodeVoid)
	errExpired  = refusal(http.StatusGone, CodeExpired)
)

// joinTimeout bounds a join: it holds the invitation's row while it reads
// and writes Keycloak, and goes on when the caller hangs up.
const joinTimeout = 30 * time.Second

// Waiting is an invitation of the caller's list.
type Waiting struct {
	ID uuid.UUID `json:"id"`
	// TeamName is the Team as the mail names it.
	TeamName string `json:"teamName" example:"WEBLAB · Web Geliştirme"`
	// InviterName is empty when core may not show it.
	InviterName string    `json:"inviterName" example:"Ada Yılmaz"`
	CreatedAt   time.Time `json:"createdAt"`
	// ExpiresAt is the end of the last day, 23:59:59 in Istanbul.
	ExpiresAt time.Time `json:"expiresAt"`
} //	@name	MyTeamInvitation

// Joined is the answer to a join.
type Joined struct {
	ID       uuid.UUID `json:"id"`
	Status   Status    `json:"status" enums:"accepted" example:"accepted"`
	GroupID  uuid.UUID `json:"groupId"`
	TeamName string    `json:"teamName" example:"WEBLAB · Web Geliştirme"`
} //	@name	JoinedTeamInvitation

// person is the caller and the addresses an invitation may have gone to.
func (s *Service) person(ctx context.Context, p authz.Principal) (uuid.UUID, []string, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil || p.ServiceAccount || p.Product != "" {
		return uuid.Nil, nil, identity.ErrForbidden
	}
	account, err := s.config.Directory.AccountUser(ctx, id)
	var links []identity.LinkedIdentity
	if err == nil {
		links, err = s.config.Directory.LinkedIdentities(ctx, id)
	}
	if errors.Is(err, identity.ErrNotFound) {
		return uuid.Nil, nil, identity.ErrForbidden
	}
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("%w: account", ErrUnavailable)
	}
	accounts, err := s.config.Accounts.Accounts(ctx, []uuid.UUID{id})
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("%w: account", ErrUnavailable)
	}
	stored := accounts[id]
	if !stored.Stored || stored.Blocked || stored.User.AccountState != user.AccountActive {
		return uuid.Nil, nil, identity.ErrForbidden
	}
	return id, identity.ProvenAddresses(account, links, s.config.YTUProvider), nil
}

// waitsFor reports whether i still waits for one of addresses. One finished
// has no address left, so nobody learns of it.
func (i Invitation) waitsFor(addresses []string) bool {
	return i.Status == StatusPending && i.Email != "" && slices.Contains(addresses, i.Email)
}

// Mine are the invitations waiting for the caller's proven addresses, newest
// first. One whose Team Keycloak does not know is left out.
func (s *Service) Mine(ctx context.Context, p authz.Principal) ([]Waiting, error) {
	_, addresses, err := s.person(ctx, p)
	if err != nil {
		return nil, err
	}
	out := []Waiting{}
	if len(addresses) == 0 {
		return out, nil
	}
	rows, err := s.config.Store.WaitingFor(ctx, addresses, s.now())
	if err != nil {
		return nil, err
	}
	for _, i := range rows {
		group, err := s.config.Groups.GetGroup(ctx, i.GroupID.String())
		if errors.Is(err, identity.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%w: group", ErrUnavailable)
		}
		item := Waiting{ID: i.ID, TeamName: teammail.GroupName(group), CreatedAt: i.CreatedAt, ExpiresAt: i.ExpiresAt.In(istanbul)}
		if i.InviterID != nil {
			item.InviterName = s.config.People.DisplayName(ctx, *i.InviterID)
		}
		out = append(out, item)
	}
	return out, nil
}

// Accept joins the caller to the invitation's Team, in the inviter's name
// and by the inviter's rights now: what they could not do themselves at this
// moment the invitation does not do either, and it ends as void. An
// invitation to an address the caller has not proven is ErrNotFound, as one
// that does not exist. Accepting again what the caller accepted changes
// nothing.
func (s *Service) Accept(ctx context.Context, p authz.Principal, id uuid.UUID) (Joined, error) {
	person, addresses, err := s.person(ctx, p)
	if err != nil {
		return Joined{}, err
	}
	mine := func(i Invitation) bool {
		return i.waitsFor(addresses) || i.Status == StatusAccepted && i.AcceptedBy != nil && *i.AcceptedBy == person
	}
	inv, err := s.config.Store.Get(ctx, id)
	if err == nil && !mine(inv) {
		err = ErrNotFound
	}
	if err != nil {
		return Joined{}, s.decided(err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), joinTimeout)
	defer cancel()
	void, joined := false, false
	err = s.config.Store.Settle(ctx, id, s.now(), func(ctx context.Context, i Invitation) (Ending, error) {
		switch {
		case !mine(i):
			// Ended since it was read.
			return Ending{}, ErrNotFound
		case i.Status == StatusAccepted:
			return Ending{}, nil
		case i.StatusAt(s.now()) == StatusExpired:
			return Ending{}, errExpired
		}
		switch err := s.join(ctx, i, person); {
		case err == errVoid:
			void = true
			return Ending{Status: StatusVoid}, nil
		case err != nil:
			return Ending{}, err
		}
		joined = true
		return Ending{Status: StatusAccepted, AcceptedBy: &person}, nil
	})
	if err == nil && void {
		s.logf("team invitations: void on accept, group %s: the inviter may not add to it now", inv.GroupID)
		err = errVoid
	}
	if err != nil {
		return Joined{}, s.decided(err)
	}
	if joined {
		s.counts.decision(decisionAccepted)
	}
	out := Joined{ID: id, Status: StatusAccepted, GroupID: inv.GroupID}
	// The person is in: a name that cannot be read now stays empty.
	if group, err := s.config.Groups.GetGroup(ctx, inv.GroupID.String()); err == nil {
		out.TeamName = teammail.GroupName(group)
	}
	return out, nil
}

// join adds person to i's Team as the inviter would, now. A person already
// directly in it is not added again.
func (s *Service) join(ctx context.Context, i Invitation, person uuid.UUID) error {
	if i.InviterID == nil {
		return errVoid
	}
	ref := i.GroupID.String()
	// Read before the decision, which answers a Leader's unknown Group as a
	// refusal.
	group, err := s.config.Groups.GetGroup(ctx, ref)
	switch {
	case errors.Is(err, identity.ErrNotFound):
		return errTeamGone
	case err != nil:
		return fmt.Errorf("%w: group", ErrUnavailable)
	case !s.config.Rules.Team(group.Path):
		return errVoid
	}
	inviter, err := s.config.Memberships.PrincipalFor(ctx, *i.InviterID)
	if errors.Is(err, identity.ErrForbidden) {
		return errVoid
	}
	if err != nil {
		return fmt.Errorf("%w: inviter", ErrUnavailable)
	}
	decision, err := s.config.Memberships.MembershipWriteDecision(ctx, inviter, ref)
	if err != nil {
		return voided(err)
	}
	leader := decision.Basis == teamaudit.BasisLeader
	if !leader {
		// A Leader's decision has refused a protected Team already.
		protected, err := s.config.Memberships.GroupProtected(ctx, group.ID)
		var refused *identity.DelegationError
		switch {
		case errors.As(err, &refused):
			return err
		case errors.Is(err, identity.ErrNotFound):
			return errTeamGone
		case err != nil:
			return fmt.Errorf("%w: protection", ErrUnavailable)
		case protected:
			return errVoid
		}
	}
	groups, err := s.config.Groups.GroupsForUser(ctx, person)
	if err != nil {
		return fmt.Errorf("%w: groups", ErrUnavailable)
	}
	if slices.ContainsFunc(groups, func(g identity.Group) bool { return g.ID == group.ID }) {
		return nil
	}
	if leader {
		if err := s.config.Memberships.CheckLeaderAdd(ctx, group.ID, person); err != nil {
			return voided(err)
		}
	}
	// The change is the inviter's; the request's client and id stay.
	actor, _ := teamaudit.ActorFrom(ctx)
	actor.ID, actor.Basis, actor.ViaGroupID = *i.InviterID, teamaudit.BasisPrivileged, ""
	ctx = teamaudit.WithVia(teamaudit.WithActor(ctx, actor), teamaudit.ViaInvitation)
	return voided(s.config.Memberships.AddMember(ctx, inviter, ref, person))
}

// voided is err, or errVoid for a refusal of the inviter's rights or of the
// Group's own roles. Any
// other answer (a conflict, a limit, protection that cannot be read) can
// pass, and the invitation stays.
func voided(err error) error {
	var refused *identity.DelegationError
	var rule *identity.RoleRuleError
	if errors.Is(err, identity.ErrForbidden) || errors.As(err, &refused) && refused.Status == http.StatusForbidden ||
		errors.As(err, &rule) && rule.Status == http.StatusForbidden {
		return errVoid
	}
	return err
}

// Decline ends an invitation waiting for one of the caller's proven
// addresses; any other is ErrNotFound.
func (s *Service) Decline(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	_, addresses, err := s.person(ctx, p)
	if err != nil {
		return err
	}
	now := s.now()
	inv, err := s.config.Store.Get(ctx, id)
	switch {
	case err != nil:
	case !inv.waitsFor(addresses):
		err = ErrNotFound
	case inv.StatusAt(now) == StatusExpired:
		err = errExpired
	default:
		err = s.config.Store.Decline(ctx, id, now)
	}
	return s.decided(err)
}

// DeclineByKey ends the invitation whose mail carries key. It never says
// whether there was one: the only error is a store that could not be asked.
func (s *Service) DeclineByKey(ctx context.Context, key string) error {
	if raw, err := base64.RawURLEncoding.DecodeString(key); err != nil || len(raw) != declineKeyBytes {
		return s.unknownKey()
	}
	declined, err := s.config.Store.DeclineByDigest(ctx, DeclineDigest(key), s.now())
	if err != nil {
		s.logf("team invitations: decline by link: %s", errorCode(err))
		return ErrUnavailable
	}
	if !declined {
		return s.unknownKey()
	}
	s.counts.decision(decisionDeclined)
	return nil
}

func (s *Service) unknownKey() error {
	s.counts.decision(decisionNotFound)
	return nil
}

// decided counts how an answer to one invitation came out and returns err;
// a join is counted where it is made.
func (s *Service) decided(err error) error {
	var why *RefusalError
	switch {
	case err == nil:
		s.counts.decision(decisionDeclined)
	case errors.Is(err, ErrNotFound):
		s.counts.decision(decisionNotFound)
	case errors.As(err, &why) && why.Code == CodeVoid:
		s.counts.decision(decisionVoid)
	case errors.As(err, &why) && why.Code == CodeExpired:
		s.counts.decision(decisionExpired)
	}
	return err
}
