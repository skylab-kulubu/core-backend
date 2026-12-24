package teaminvite

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Memberships decides who may change a Group's membership
// (identity.Service): inviting to a Team is adding to it, later. The add
// itself is made as the inviter (PrincipalFor) once the invited accepts.
type Memberships interface {
	PrincipalFor(ctx context.Context, userID uuid.UUID) (authz.Principal, error)
	AddMember(ctx context.Context, p authz.Principal, groupRef string, userID uuid.UUID) error
	MembershipWriteDecision(ctx context.Context, p authz.Principal, groupRef string) (identity.MembershipDecision, error)
	GroupProtected(ctx context.Context, groupID string) (bool, error)
	CheckLeaderAdd(ctx context.Context, groupID string, userID uuid.UUID) error
}

// Groups reads a Group for its name and the Groups a person is directly in
// (identity.Directory).
type Groups interface {
	GroupsForUser(ctx context.Context, userID uuid.UUID) ([]identity.Group, error)
	GetGroup(ctx context.Context, idOrPath string) (identity.Group, error)
}

// People names the inviter in the mail (teammail.DirectoryPeople).
type People interface {
	DisplayName(ctx context.Context, id uuid.UUID) string
}

// Accounts reads core's rows of people, for the names a list shows and
// whether the caller's account is active (user.Store).
type Accounts interface {
	Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error)
}

// Mailer sends the invitation (mail.SkyNotify).
type Mailer interface {
	TeamInvitationConfigured() bool
	TeamInvitation(ctx context.Context, idempotencyKey, recipient string, in mail.TeamInvitation) error
}

// Config is what a Service takes.
type Config struct {
	Settings    Settings
	Rules       Rules
	Store       Store
	Memberships Memberships
	Groups      Groups
	People      People
	Accounts    Accounts
	Directory   Directory
	// YTUProvider is the YTÜ identity provider's alias
	// (commpref.YTUIdentityProviderFromEnv).
	YTUProvider string
	Mail        Mailer
	// DeclineKey is the secret of the decline links (DeriveDeclineKey).
	DeclineKey []byte
	Now        func() time.Time
	Logf       func(string, ...any)
}

// Service serves the invitation routes, sends the mails (Work) and ends the
// invitations whose day has passed (Maintain).
type Service struct {
	config Config
	now    func() time.Time
	logf   func(string, ...any)
	counts counts
}

// NewService checks config. Switched on, the invitations need the mail that
// carries them.
func NewService(config Config) (*Service, error) {
	if config.Store == nil {
		return nil, errors.New("teaminvite: no store")
	}
	if config.Settings.Enabled {
		switch {
		case config.Mail == nil || !config.Mail.TeamInvitationConfigured():
			return nil, fmt.Errorf("%s=on needs SkyNotify and SKYNOTIFY_TEAM_INVITATION_TEMPLATE_KEY: an invitation is its mail", ModeEnv)
		case config.Memberships == nil || config.Groups == nil || config.People == nil || config.Accounts == nil || config.Directory == nil:
			return nil, errors.New("teaminvite: no memberships, groups, people, accounts or directory")
		case config.YTUProvider == "":
			return nil, errors.New("teaminvite: no YTÜ identity provider")
		case len(config.DeclineKey) != declineKeyBytes:
			return nil, errors.New("teaminvite: no decline key")
		}
	}
	s := &Service{config: config, now: config.Now, logf: config.Logf, counts: newCounts()}
	if s.now == nil {
		s.now = time.Now
	}
	if s.logf == nil {
		s.logf = log.Printf
	}
	return s, nil
}

// Enabled reports whether the routes are served and the mails sent.
func (s *Service) Enabled() bool { return s != nil && s.config.Settings.Enabled }

// Receipt is the answer to an invitation: the same whether or not the
// address has an account.
type Receipt struct {
	ID     uuid.UUID `json:"id"`
	Status Status    `json:"status" enums:"pending" example:"pending"`
	// ExpiresAt is the end of the last day, 23:59:59 in Istanbul.
	ExpiresAt time.Time `json:"expiresAt"`
} //	@name	TeamInvitationReceipt

func receipt(i Invitation) Receipt {
	return Receipt{ID: i.ID, Status: i.Status, ExpiresAt: i.ExpiresAt.In(istanbul)}
}

// MailState is where an invitation's mail is.
type MailState string

const (
	// MailQueued: it waits to go, the first or a resent one.
	MailQueued MailState = "queued"
	// MailSent: SkyNotify took it.
	MailSent MailState = "sent"
	// MailNotSent: SkyNotify never took one.
	MailNotSent MailState = "not_sent"
)

// Item is one invitation of a Team's list.
type Item struct {
	ID uuid.UUID `json:"id"`
	// Email is masked (a***@example.com), and gone once the invitation is
	// finished.
	Email  string `json:"email,omitempty" example:"a***@example.com"`
	Status Status `json:"status" enums:"pending,accepted,declined,expired,revoked,void" example:"pending"`
	// InviterName is empty for an account that is no longer active.
	InviterName string     `json:"inviterName" example:"Ada Yılmaz"`
	CreatedAt   time.Time  `json:"createdAt"`
	ExpiresAt   time.Time  `json:"expiresAt"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty"`
	Mail        MailState  `json:"mail" enums:"queued,sent,not_sent" example:"sent"`
	// CanResend: the mail may be sent again now.
	CanResend bool `json:"canResend"`
} //	@name	TeamInvitation

// The actions that send a mail, as a refusal's log line names them.
const (
	actionCreate = "create"
	actionResend = "resend"
)

// team decides whether p may invite to groupRef and that it is a Team. A
// protected one takes no invitation, whoever sends it, but those it already
// has are still listed and taken back.
func (s *Service) team(ctx context.Context, p authz.Principal, groupRef, action string) (identity.Group, uuid.UUID, error) {
	inviter, err := uuid.Parse(p.ID)
	if err != nil || p.ServiceAccount || p.Product != "" {
		s.refused(action, "", identity.ErrForbidden)
		return identity.Group{}, uuid.Nil, identity.ErrForbidden
	}
	d, err := s.config.Memberships.MembershipWriteDecision(ctx, p, groupRef)
	if err != nil {
		s.refused(action, groupRef, err)
		return identity.Group{}, uuid.Nil, err
	}
	if !s.config.Rules.Team(d.Group.Path) {
		s.refused(action, d.Group.ID, errTarget)
		return identity.Group{}, uuid.Nil, errTarget
	}
	// A Leader's decision has refused it already.
	if sends := action == actionCreate || action == actionResend; sends && d.Basis == teamaudit.BasisPrivileged {
		protected, err := s.config.Memberships.GroupProtected(ctx, d.Group.ID)
		if err == nil && protected {
			err = errTarget
		}
		if err != nil {
			s.refused(action, d.Group.ID, err)
			return identity.Group{}, uuid.Nil, err
		}
	}
	return d.Group, inviter, nil
}

// Create invites address to the Team groupRef and queues the mail. The
// answer never says whether the address has an account.
func (s *Service) Create(ctx context.Context, p authz.Principal, groupRef, address string) (Receipt, error) {
	g, inviter, err := s.team(ctx, p, groupRef, actionCreate)
	if err != nil {
		return Receipt{}, err
	}
	groupID, err := uuid.Parse(g.ID)
	if err != nil {
		return Receipt{}, fmt.Errorf("teaminvite: group id: %w", err)
	}
	address = identity.NormalizeAddress(address)
	// The club's own addresses belong to no account core could match the
	// invitation to.
	if !identity.ValidAddress(address) || identity.IsClubDomain(address) {
		return Receipt{}, errEmail
	}
	now := s.now()
	inv, created, err := s.config.Store.Create(ctx, Invitation{
		ID: uuid.New(), GroupID: groupID, GroupPath: g.Path, Email: address, InviterID: &inviter, Status: StatusPending,
		CreatedAt: now, ExpiresAt: lastMoment(now.Add(s.config.Settings.TTL)),
	})
	if err != nil {
		s.refused(actionCreate, g.ID, err)
		return Receipt{}, err
	}
	if created {
		s.counts.invitation(resultCreated)
	} else {
		s.counts.invitation(resultDuplicate)
	}
	return receipt(inv), nil
}

// List are the Team's waiting invitations and those finished in the last 90
// days, for whoever may invite to it.
func (s *Service) List(ctx context.Context, p authz.Principal, groupRef string) ([]Item, error) {
	g, _, err := s.team(ctx, p, groupRef, "list")
	if err != nil {
		return nil, err
	}
	groupID, err := uuid.Parse(g.ID)
	if err != nil {
		return nil, fmt.Errorf("teaminvite: group id: %w", err)
	}
	now := s.now()
	rows, err := s.config.Store.List(ctx, groupID, now.Add(-RecentPeriod))
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, i := range rows {
		if i.InviterID != nil {
			ids = append(ids, *i.InviterID)
		}
	}
	accounts := map[uuid.UUID]user.Account{}
	if len(ids) > 0 {
		if accounts, err = s.config.Accounts.Accounts(ctx, ids); err != nil {
			return nil, err
		}
	}
	out := make([]Item, 0, len(rows))
	for _, i := range rows {
		item := Item{ID: i.ID, Status: i.StatusAt(now), CreatedAt: i.CreatedAt, ExpiresAt: i.ExpiresAt.In(istanbul), FinishedAt: i.FinishedAt,
			Mail: MailNotSent, CanResend: i.resendable(now)}
		switch {
		case i.MailQueuedAt != nil:
			item.Mail = MailQueued
		case i.LastSentAt != nil:
			item.Mail = MailSent
		}
		if item.Status == StatusPending {
			item.Email = identity.MaskEmail(i.Email)
		}
		if i.InviterID != nil {
			if a, ok := accounts[*i.InviterID]; ok && a.Stored && !a.Blocked && a.User.AccountState == user.AccountActive {
				item.InviterName = strings.TrimSpace(a.User.FirstName + " " + a.User.LastName)
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// Resend queues the invitation's mail again, for whoever may invite to its
// Team now; its last day stays. The new mail carries a decline key of its
// own, and the older mails' keep working.
func (s *Service) Resend(ctx context.Context, p authz.Principal, id uuid.UUID) (Receipt, error) {
	inv, err := s.config.Store.Get(ctx, id)
	if err != nil {
		return Receipt{}, err
	}
	if _, _, err := s.team(ctx, p, inv.GroupID.String(), actionResend); err != nil {
		return Receipt{}, err
	}
	sent, err := s.config.Store.Resend(ctx, id, s.now())
	if err != nil {
		s.refused(actionResend, inv.GroupID.String(), err)
		return Receipt{}, err
	}
	return receipt(sent), nil
}

// Revoke takes the invitation back: its inviter may, whatever became of
// their rights or the Team, and so may whoever manages the Team.
func (s *Service) Revoke(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	inv, err := s.config.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	caller, parseErr := uuid.Parse(p.ID)
	if parseErr != nil || p.ServiceAccount || p.Product != "" || inv.InviterID == nil || *inv.InviterID != caller {
		if _, _, err := s.team(ctx, p, inv.GroupID.String(), "revoke"); err != nil {
			return err
		}
	}
	return s.config.Store.Revoke(ctx, id, s.now())
}

// refused counts a refusal and writes one line of it: what was asked, the
// Group's id and why. Never the address.
func (s *Service) refused(action, group string, err error) {
	var why *RefusalError
	var delegated *identity.DelegationError
	code := ""
	switch {
	case errors.As(err, &why):
		code = why.Code
	case errors.As(err, &delegated):
		code = delegated.Code
	case errors.Is(err, identity.ErrForbidden):
		code = "forbidden"
	default:
		return
	}
	switch {
	case why == errTarget:
		s.counts.invitation(resultTarget)
	case why == errRate || why == errFull:
		s.counts.invitation(resultRate)
	case why == nil:
		s.counts.invitation(resultDenied)
	}
	if _, parseErr := uuid.Parse(group); parseErr != nil {
		// A route's own text is no id core gave.
		group = "-"
	}
	s.logf("team invitations: denied %s on group %s: %s", action, group, code)
}

// errorCode is what a failed write logs: the database's code alone, whose
// message could quote a row.
func errorCode(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return "database " + pg.Code
	}
	return "store unavailable"
}
