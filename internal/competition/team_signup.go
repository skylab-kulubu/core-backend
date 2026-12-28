package competition

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The teams competitors make themselves: one opens a team, which makes them
// its captain, and the others join with the code the captain gives them
// (docs/competition-team-signup.md).

const (
	// TeamInviteTTL is how long an invitation code opens its team.
	TeamInviteTTL = 7 * 24 * time.Hour
	// MaxTeamsOpened is how many teams one person may open in a Competition,
	// those they left included: a team is never deleted.
	MaxTeamsOpened = 5
)

// teamSignupStatuses are the statuses competitors open, join and leave teams
// in: while the Competition runs only an organizer changes one.
var teamSignupStatuses = []Status{StatusOpen}

// TeamRefusal is why a person may not do that about a team, as the API's code.
type TeamRefusal string

func (r TeamRefusal) Error() string { return "competition: team refused: " + string(r) }

const (
	TeamRefusedStatus TeamRefusal = "competition_status"
	// TeamRefusedMode is a Competition that takes no teams.
	TeamRefusedMode TeamRefusal = "entrant_mode"
	// TeamRefusedTaken is a person who is in the Competition already, on
	// their own or in a team.
	TeamRefusedTaken TeamRefusal = "ticket_taken"
	// TeamRefusedJudge is one of the Competition's judges.
	TeamRefusedJudge TeamRefusal = "judge_assigned"
	TeamRefusedLimit TeamRefusal = "team_limit"
	TeamRefusedFull  TeamRefusal = "team_full"
	// TeamRefusedScored is a team with something in the ledger: nobody comes
	// into a score by their own hand.
	TeamRefusedScored TeamRefusal = "team_scored"
	// TeamRefusedInvite is every code that opens no team here, so that it
	// tells nothing of another's: a wrong one, one that ended or was taken
	// back, another Competition's, that of a team that is out.
	TeamRefusedInvite TeamRefusal = "invite_not_found"
	TeamRefusedNoTeam TeamRefusal = "not_in_team"
	// TeamRefusedOrganizers is a team an organizer made: they change it.
	TeamRefusedOrganizers TeamRefusal = "team_by_organizer"
	// TeamRefusedInactive is a team that was withdrawn or disqualified.
	TeamRefusedInactive TeamRefusal = "entrant_status"
	// TeamRefusedOwn is one who runs the Competition too, or reads it as those
	// who do: out of their team they would read what the others handed in
	// (ErrOwnEntrant).
	TeamRefusedOwn     TeamRefusal = "own_entrant"
	TeamRefusedCaptain TeamRefusal = "not_team_captain"
	// TeamRefusedUnknown is one whose rights Keycloak did not say.
	TeamRefusedUnknown TeamRefusal = "directory_unavailable"
)

// MyTeam is a Competition that takes teams, of an Event the caller has an
// active Ticket of, and their team in it.
type MyTeam struct {
	Competition TeamCompetition    `json:"competition"`
	Event       MyCompetitionEvent `json:"event"`
	// CanEnter is whether they may open a team or join one now, EnterRefusal
	// why not: the code opening or joining would be refused with.
	CanEnter     bool        `json:"canEnter"`
	EnterRefusal TeamRefusal `json:"enterRefusal,omitempty" enums:"competition_status,entrant_mode,ticket_taken,judge_assigned"`
	// Team is null while they are in none.
	Team *OwnTeam `json:"team"`

	// entered is whether they are in the Competition, on their own too, and
	// opened how many teams they opened in it.
	entered bool
	opened  int
}

// TeamCompetition names the Competition and says how big its teams are.
type TeamCompetition struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name" example:"Oyun Jam"`
	Status Status    `json:"status" swaggertype:"string" enums:"open,running,closed,cancelled"`
	// TeamMin and TeamMax are null for no limit. A team below the least may
	// be open; one with TeamMax members takes nobody.
	TeamMin *int `json:"teamMin" example:"2"`
	TeamMax *int `json:"teamMax" example:"4"`
}

// OwnTeam is a team as one of its own members sees it.
type OwnTeam struct {
	ID       uuid.UUID `json:"id"`
	TeamName string    `json:"teamName" example:"Kediler"`
	Status   string    `json:"status" enums:"active,withdrawn,disqualified"`
	// Members are in the order they came.
	Members []TeamMate `json:"members"`
	// Captain is whether the caller is the captain, who alone gives the code
	// and takes it back.
	Captain bool `json:"captain"`
	// InviteExpiresAt is when the code that opens the team now ends; null
	// without one, and for whoever is not the captain. The code itself is
	// shown once, when it is made.
	InviteExpiresAt *time.Time `json:"inviteExpiresAt"`
	// CanLeave is whether the caller may leave now, LeaveRefusal why not.
	CanLeave     bool        `json:"canLeave"`
	LeaveRefusal TeamRefusal `json:"leaveRefusal,omitempty" enums:"competition_status,team_by_organizer,entrant_status,own_entrant,directory_unavailable"`

	openedByMember bool
}

// TeamChanger is who changes their team, on the right the record keeps:
// audit.BasisEntrant, or an organizer's basis for one who runs the Competition
// too.
type TeamChanger struct {
	audit.Actor
	// Stays is whether they may read the Competition as its organizers do, or
	// run it: then they do not leave the team they are in.
	Stays bool
}

// changedBy is m for whoever changes their team as by.
func (m MyTeam) changedBy(by TeamChanger) MyTeam {
	if by.Stays {
		return m.staysFor(TeamRefusedOwn)
	}
	return m
}

// staysFor is m where the caller may not leave their team for why, unless they
// may not anyway.
func (m MyTeam) staysFor(why TeamRefusal) MyTeam {
	if m.Team != nil && m.Team.CanLeave {
		m.Team.CanLeave, m.Team.LeaveRefusal = false, why
	}
	return m
}

// TeamMate is a member of the caller's team.
type TeamMate struct {
	DisplayName string `json:"displayName" example:"Ada Lovelace"`
	Captain     bool   `json:"captain"`
	Me          bool   `json:"me"`
}

// TeamInvite is a new invitation code. Core keeps its digest alone, so it is
// answered this once.
type TeamInvite struct {
	Code      string    `json:"code" example:"7K2M-9QXT-4B8C-HJ5R"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// enterRefusal is why the person of m may open or join no team; "" when they
// may.
func (m MyTeam) enterRefusal(mode string, judge bool) TeamRefusal {
	switch {
	case !allowed(m.Competition.Status, teamSignupStatuses):
		return TeamRefusedStatus
	case takesKind(mode, KindTeam) != nil:
		return TeamRefusedMode
	case m.entered:
		return TeamRefusedTaken
	case judge:
		return TeamRefusedJudge
	}
	return ""
}

// leaveRefusal is why a member may not leave t on their own; "" when they may.
func (t OwnTeam) leaveRefusal(status Status) TeamRefusal {
	switch {
	case !allowed(status, teamSignupStatuses):
		return TeamRefusedStatus
	case !t.openedByMember:
		return TeamRefusedOrganizers
	case t.Status != EntrantActive:
		return TeamRefusedInactive
	}
	return ""
}

// inviteRefusal is why the person of m may neither give nor take back a code;
// "" when they may.
func (m MyTeam) inviteRefusal() TeamRefusal {
	switch {
	case m.Team == nil:
		return TeamRefusedNoTeam
	case !allowed(m.Competition.Status, teamSignupStatuses):
		return TeamRefusedStatus
	case !m.Team.Captain:
		return TeamRefusedCaptain
	case m.Team.Status != EntrantActive:
		return TeamRefusedInactive
	}
	return ""
}

// TeamSignupStore keeps the teams competitors make. Every call is one
// person's: ErrNotFound for a Competition they hold no active Ticket of the
// Event of, or that Mine would not show, as for one that does not exist. What
// it refuses is a TeamRefusal, read under the lock it writes with.
type TeamSignupStore interface {
	MyTeams(ctx context.Context, person uuid.UUID) ([]MyTeam, error)
	OpenTeam(ctx context.Context, competitionID uuid.UUID, by TeamChanger, name string) (MyTeam, error)
	// JoinTeam puts them into the team codeHash opens; nothing changes when
	// they are in it already.
	JoinTeam(ctx context.Context, competitionID uuid.UUID, by TeamChanger, codeHash string) (MyTeam, error)
	LeaveTeam(ctx context.Context, competitionID uuid.UUID, by TeamChanger) (MyTeam, error)
	// InviteToTeam replaces the team's code and answers when the new one ends.
	InviteToTeam(ctx context.Context, competitionID, person uuid.UUID, codeHash string, ttl time.Duration) (time.Time, error)
	DropTeamInvite(ctx context.Context, competitionID, person uuid.UUID) error
}

// TeamSignup lets the competitors make their own teams. No organizer's right is
// needed: a person's Ticket says what they may do, and only about themselves.
// One who has it as well is still an organizer in what they do here.
type TeamSignup struct {
	competitions *service
	people       People
	store        TeamSignupStore
}

// People says what a person may do now, whatever a token of theirs carries
// (identity.Service): identity.ErrForbidden for one without an active account.
type People interface {
	PrincipalFor(ctx context.Context, id uuid.UUID) (authz.Principal, error)
}

// peopleTimeout bounds the read of what a person may do now: the list of
// teams waits for it, and answers without it.
const peopleTimeout = 2 * time.Second

func NewTeamSignup(competitions Store, events event.Store, az authz.Authorizer, people People, store TeamSignupStore) *TeamSignup {
	return &TeamSignup{competitions: &service{store: competitions, events: events, authz: az}, people: people, store: store}
}

// changers says who the caller changes their team as in each Competition: a
// competitor on no right but their own, or an organizer on the right that makes
// them one. Elsewhere a token without a right is refused and that is all. Here
// it would make an organizer a competitor, and it may only be one that carries
// no Groups or roles, or is from before they had any. So what such a token does
// not say Keycloak does, and unless it does nobody is taken for a competitor
// (TeamRefusedUnknown).
func (s *TeamSignup) changers(ctx context.Context, p authz.Principal) (func(competitionID uuid.UUID) (TeamChanger, error), error) {
	person, err := ownID(p)
	if err != nil {
		return nil, err
	}
	now := sync.OnceValues(func() (authz.Principal, error) {
		ctx, cancel := context.WithTimeout(ctx, peopleTimeout)
		defer cancel()
		p, err := s.people.PrincipalFor(ctx, person)
		switch {
		case errors.Is(err, identity.ErrForbidden):
			err = ErrForbidden
		case err != nil:
			err = TeamRefusedUnknown
		}
		return p, err
	})
	return func(id uuid.UUID) (TeamChanger, error) {
		by, err := s.changerAs(ctx, p, person, id)
		if err != nil || by.Basis != audit.BasisEntrant {
			return by, err
		}
		p, err := now()
		if err != nil {
			return TeamChanger{}, err
		}
		reads := by.Stays
		by, err = s.changerAs(ctx, p, person, id)
		by.Stays = by.Stays || reads
		return by, err
	}, nil
}

// changerAs is who person changes their team as on p's rights.
func (s *TeamSignup) changerAs(ctx context.Context, p authz.Principal, person, id uuid.UUID) (TeamChanger, error) {
	own := TeamChanger{Actor: competitorActor(person)}
	_, ev, err := s.competitions.fetch(ctx, p, id, false)
	switch {
	case errors.Is(err, ErrNotFound):
		return own, nil
	case err != nil:
		return TeamChanger{}, err
	case s.competitions.allow(p, ev, authz.Update) == nil:
		return TeamChanger{Actor: s.competitions.actor(p, ev), Stays: true}, nil
	}
	own.Stays = s.competitions.allow(p, ev, authz.Read) == nil
	return own, nil
}

func (s *TeamSignup) changer(ctx context.Context, p authz.Principal, id uuid.UUID) (TeamChanger, error) {
	changers, err := s.changers(ctx, p)
	if err != nil {
		return TeamChanger{}, err
	}
	return changers(id)
}

// Mine are the Competitions the caller may enter with a team, and those they
// are in one of. It is answered when Keycloak does not say what they may do as
// well: then they may not leave, as Leave refuses them.
func (s *TeamSignup) Mine(ctx context.Context, p authz.Principal) ([]MyTeam, error) {
	person, err := ownID(p)
	if err != nil {
		return nil, err
	}
	changers, err := s.changers(ctx, p)
	if err != nil {
		return nil, err
	}
	list, err := s.store.MyTeams(ctx, person)
	if err != nil {
		return nil, err
	}
	for i, m := range list {
		if m.Team == nil || !m.Team.CanLeave {
			continue
		}
		by, err := changers(m.Competition.ID)
		switch {
		case errors.Is(err, TeamRefusedUnknown):
			list[i] = m.staysFor(TeamRefusedUnknown)
		case err != nil:
			return nil, err
		default:
			list[i] = m.changedBy(by)
		}
	}
	return list, nil
}

// Open makes a team with the caller alone in it, its captain.
func (s *TeamSignup) Open(ctx context.Context, p authz.Principal, id uuid.UUID, name string) (MyTeam, error) {
	by, err := s.changer(ctx, p, id)
	if err != nil {
		return MyTeam{}, err
	}
	if name, err = cleanTeamName(name); err != nil {
		return MyTeam{}, err
	}
	return s.store.OpenTeam(ctx, id, by, name)
}

// Join puts the caller into the team code opens.
func (s *TeamSignup) Join(ctx context.Context, p authz.Principal, id uuid.UUID, code string) (MyTeam, error) {
	by, err := s.changer(ctx, p, id)
	if err != nil {
		return MyTeam{}, err
	}
	return s.store.JoinTeam(ctx, id, by, teamInviteHash(code))
}

// Leave takes the caller out of their team. The last one out withdraws it. An
// organizer of the Competition is refused, and whoever reads it as they do,
// however they came into the team and whenever they became one (TeamRefusedOwn).
func (s *TeamSignup) Leave(ctx context.Context, p authz.Principal, id uuid.UUID) (MyTeam, error) {
	by, err := s.changer(ctx, p, id)
	if err != nil {
		return MyTeam{}, err
	}
	return s.store.LeaveTeam(ctx, id, by)
}

// Invite makes a new code for the caller's team; the one before opens nothing
// from then on.
func (s *TeamSignup) Invite(ctx context.Context, p authz.Principal, id uuid.UUID) (TeamInvite, error) {
	person, err := ownID(p)
	if err != nil {
		return TeamInvite{}, err
	}
	code := newTeamInviteCode()
	expires, err := s.store.InviteToTeam(ctx, id, person, teamInviteHash(code), TeamInviteTTL)
	if err != nil {
		return TeamInvite{}, err
	}
	return TeamInvite{Code: code, ExpiresAt: expires}, nil
}

// DropInvite takes the code of the caller's team back; without one nothing
// changes.
func (s *TeamSignup) DropInvite(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	person, err := ownID(p)
	if err != nil {
		return err
	}
	return s.store.DropTeamInvite(ctx, id, person)
}

// inviteAlphabet is Crockford's base 32: no letter that is read as a digit.
const inviteAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var inviteEncoding = base32.NewEncoding(inviteAlphabet).WithPadding(base32.NoPadding)

// newTeamInviteCode is 80 random bits as four groups of four letters.
func newTeamInviteCode() string {
	var raw [10]byte
	// It never fails (crypto/rand).
	_, _ = rand.Read(raw[:])
	code := inviteEncoding.EncodeToString(raw[:])
	return code[:4] + "-" + code[4:8] + "-" + code[8:12] + "-" + code[12:]
}

// teamInviteHash is what is kept of a code, however a person typed it: case,
// blanks, dashes and the letters read as a digit do not count.
func teamInviteHash(code string) string {
	sum := sha256.Sum256([]byte(typedInvite.Replace(strings.ToUpper(strings.Join(strings.Fields(code), "")))))
	return hex.EncodeToString(sum[:])
}

var typedInvite = strings.NewReplacer("-", "", "O", "0", "I", "1", "L", "1")
