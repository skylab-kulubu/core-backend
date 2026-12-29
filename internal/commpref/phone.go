package commpref

import (
	"context"
	"slices"

	"github.com/google/uuid"
)

// The phone's switches beyond the Events (docs/communication-preferences.md
// "Phone notifications"): a person's memberships and permissions, the
// security of their account, and a Team's tasks. Off (PhoneEnv), nothing of
// them is in an answer, a request that names one is refused and no
// notification carries push for them.

// PhoneEnv turns the switches on: on or off, off when unset.
const PhoneEnv = "COMMUNICATION_PREFERENCE_PHONE"

// ScopeAccount is a category of the notifications about the person's own
// account, its Kind one of AccountKinds. Like ScopeEvent it is no News
// category: Category.Valid refuses it.
const ScopeAccount Scope = "account"

const (
	// KindMembership: a Team, Group or management membership, the end of the
	// person's own term, a role in an app.
	KindMembership Kind = "membership"
	// KindSecurity: a password, a key or an e-mail address changed.
	KindSecurity Kind = "security"
)

// AccountKinds are the kinds in the order screens show them.
var AccountKinds = []Kind{KindMembership, KindSecurity}

// Account is the category of the account notifications of kind k.
func Account(k Kind) Category { return Category{Scope: ScopeAccount, Kind: k} }

// AccountCells are the switches of the account notifications. Push alone:
// their e-mail and inbox item always go.
type AccountCells struct {
	Membership ChannelCells `json:"membership"`
	Security   ChannelCells `json:"security"`
}

// SetPhone turns the phone's switches beyond the Events on (PhoneEnv). Call it
// before the service is used.
func (s *Service) SetPhone(on bool) { s.phone = on }

// Phone reports whether they are on: what the mail side goes by too.
func (s *Service) Phone() bool { return s.phone }

// accountSwitch reports whether c on ch is an account notification's switch.
func (s *Service) accountSwitch(ch Channel, c Category) bool {
	return s.phone && ch == ChannelPush && c.Scope == ScopeAccount && c.GroupID == "" && slices.Contains(AccountKinds, c.Kind)
}

// teamTaskSwitch reports whether c on ch is the switch of a Team's tasks on
// the phone.
func (s *Service) teamTaskSwitch(ch Channel, c Category) bool {
	return s.phone && ch == ChannelPush && teamWorkSwitch(ChannelEmail, c)
}

// pushSwitch reports whether c on ch is a switch a push follows, push's master
// switch aside.
func (s *Service) pushSwitch(ch Channel, c Category) bool {
	return eventPush(ch, c) || s.accountSwitch(ch, c) || s.teamTaskSwitch(ch, c)
}

// ParseSwitch is ParseSwitch with the phone's switches while they are on.
func (s *Service) ParseSwitch(category, channel string) (Category, Channel, error) {
	ch := Channel(channel)
	for _, k := range AccountKinds {
		if c := Account(k); c.String() == category && s.accountSwitch(ch, c) {
			return c, ch, nil
		}
	}
	if c, ok := parseTeamWork(category); ok && s.teamTaskSwitch(ch, c) {
		return c, ch, nil
	}
	return ParseSwitch(category, channel)
}

// ParseSwitch is Service.ParseSwitch.
func (r *Recipients) ParseSwitch(category, channel string) (Category, Channel, error) {
	return r.prefs.ParseSwitch(category, channel)
}

// pushCell is the switch of c on push, which push's master switch turns off
// with every other.
func pushCell(settings []Setting, c Category) Cell {
	out := onUnlessOff(ExplicitOf(settings, ChannelPush), c)
	out.Effective = out.Enabled && pushMaster(settings).Effective
	return out
}

// addPhone puts the phone's switches on the screen while they are on.
func (s *Service) addPhone(out *Screen, settings []Setting) {
	if !s.phone {
		return
	}
	cells := func(k Kind) ChannelCells { return ChannelCells{ChannelPush: pushCell(settings, Account(k))} }
	out.Account = &AccountCells{Membership: cells(KindMembership), Security: cells(KindSecurity)}
	for _, team := range out.Teams {
		if team.Kinds.Calisma != nil {
			team.Kinds.Calisma[ChannelPush] = pushCell(settings, Team(team.GroupID, KindTeamWork))
		}
	}
}

// accountChannels are the channels each of people lets an account notification
// of kind k reach them on: e-mail always, push by their switch. Everyone asked
// is in the answer; when it cannot be read nobody's answer is guessed.
func (s *Service) accountChannels(ctx context.Context, k Kind, people []uuid.UUID) (map[uuid.UUID][]Channel, error) {
	if len(people) > MaxEventRecipients {
		return nil, ErrInvalid
	}
	settings, err := s.store.ListPeople(ctx, people)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID][]Channel, len(people))
	for _, person := range people {
		out[person] = []Channel{ChannelEmail}
		if s.phone && pushCell(settings[person], Account(k)).Effective {
			out[person] = append(out[person], ChannelPush)
		}
	}
	return out, nil
}
