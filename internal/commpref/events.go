package commpref

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The notifications of the Events a person has to do with
// (docs/communication-preferences.md "Event notifications"). They are no
// News: no team, no membership and no Keycloak read decides them, no
// unsubscribe link names them, and the e-mail master switch, which is for
// News, leaves them alone. Every switch is on until the person turns it off.

// ScopeEvent is a category of Event notifications, its Kind one of
// EventKinds. Like ScopeTracking it is no News category: Category.Valid
// refuses it, so no link or audience takes one; the recipient question takes
// one for push alone.
const ScopeEvent Scope = "event"

const (
	// KindUpdates: the Ticket, its cancellation, a place off the waiting
	// list, a changed or cancelled Event, door duty, Co-organizers.
	KindUpdates Kind = "updates"
	// KindReminders: the Event's reminder and its feedback request.
	KindReminders Kind = "reminders"
	// KindMessages: what the Event's organizers write to its Ticket holders.
	KindMessages Kind = "messages"
)

// EventKinds are the kinds in the order screens show them.
var EventKinds = []Kind{KindUpdates, KindReminders, KindMessages}

// Event is the category of Event notifications of kind k.
func Event(k Kind) Category { return Category{Scope: ScopeEvent, Kind: k} }

// eventChannels are the channels a person may turn kind k off on, in order;
// nil for no Event kind. The updates and the reminders have no e-mail
// switch: their mail always goes.
func eventChannels(k Kind) []Channel {
	switch k {
	case KindUpdates, KindReminders:
		return []Channel{ChannelPush}
	case KindMessages:
		return []Channel{ChannelEmail, ChannelPush}
	}
	return nil
}

// eventSwitch reports whether c on ch is one of the Event notifications'
// switches, push's master switch included.
func eventSwitch(ch Channel, c Category) bool {
	if c.Scope == ScopeEvent {
		return c.GroupID == "" && slices.Contains(eventChannels(c.Kind), ch)
	}
	return ch == ChannelPush && c == Master()
}

// ParseSwitch reads the category and the channel of one switch a person may
// change: a News category on a News channel, an Event notification's, or a
// Team's work.
func ParseSwitch(category, channel string) (Category, Channel, error) {
	for _, k := range EventKinds {
		if c := Event(k); c.String() == category {
			if ch := Channel(channel); eventSwitch(ch, c) {
				return c, ch, nil
			}
			return Category{}, "", ErrInvalid
		}
	}
	if c, ok := parseTeamWork(category); ok {
		if ch := Channel(channel); teamWorkSwitch(ch, c) {
			return c, ch, nil
		}
		return Category{}, "", ErrInvalid
	}
	c, err := ParseCategory(category)
	if err != nil {
		return Category{}, "", err
	}
	if eventSwitch(Channel(channel), c) {
		return c, Channel(channel), nil
	}
	ch, err := ParseChannel(channel)
	if err != nil {
		return Category{}, "", err
	}
	return c, ch, nil
}

// EventCells are the switches of the Event notifications, each with the
// channels it may be turned off on.
type EventCells struct {
	Updates   ChannelCells `json:"updates"`
	Reminders ChannelCells `json:"reminders"`
	Messages  ChannelCells `json:"messages"`
}

// pushMaster is push's master switch: on until the person turns it off.
func pushMaster(settings []Setting) Cell {
	return onUnlessOff(ExplicitOf(settings, ChannelPush), Master())
}

// eventCell is the switch of kind k on ch. Push's master switch turns every
// push off; the e-mail one is News' and turns no Event notification off.
func eventCell(settings []Setting, ch Channel, k Kind) Cell {
	if ch == ChannelPush {
		return pushCell(settings, Event(k))
	}
	return onUnlessOff(ExplicitOf(settings, ch), Event(k))
}

func onUnlessOff(e Explicit, c Category) Cell {
	out := Cell{Enabled: true, Origin: OriginDefault, Effective: true}
	if on, ok := e[c]; ok {
		out = Cell{Explicit: &on, Enabled: on, Origin: OriginExplicit, Effective: on}
	}
	return out
}

func eventCells(settings []Setting) EventCells {
	cells := func(k Kind) ChannelCells {
		out := ChannelCells{}
		for _, ch := range eventChannels(k) {
			out[ch] = eventCell(settings, ch, k)
		}
		return out
	}
	return EventCells{Updates: cells(KindUpdates), Reminders: cells(KindReminders), Messages: cells(KindMessages)}
}

// MaxEventRecipients is the most people EventChannels answers at once.
const MaxEventRecipients = 1000

// EventChannels are the channels each of people lets an Event notification of
// kind k reach them on, e-mail first; everyone asked is in the answer, who
// turned nothing off with every channel. E-mail is always there for a kind
// without an e-mail switch. The inbox is not: it has no switch. One query,
// no Keycloak read, whether preferences are on or off. When it cannot be
// read nobody's answer is guessed: the caller tries the notification again
// later.
func (s *Service) EventChannels(ctx context.Context, k Kind, people []uuid.UUID) (map[uuid.UUID][]Channel, error) {
	switches := eventChannels(k)
	if switches == nil || len(people) > MaxEventRecipients {
		return nil, ErrInvalid
	}
	settings, err := s.store.ListPeople(ctx, people)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID][]Channel, len(people))
	for _, person := range people {
		channels := []Channel{}
		for _, ch := range []Channel{ChannelEmail, ChannelPush} {
			if !slices.Contains(switches, ch) || eventCell(settings[person], ch, k).Effective {
				channels = append(channels, ch)
			}
		}
		out[person] = channels
	}
	return out, nil
}

// NotificationChannels adapts EventChannels, and the account notifications'
// channels (phone.go), to SkyNotify's string keys.
// Keep an explicit empty list when a person turned every channel off.
func (s *Service) NotificationChannels(ctx context.Context, kind string, people []uuid.UUID) (map[uuid.UUID][]string, error) {
	channelsOf := s.EventChannels
	if slices.Contains(AccountKinds, Kind(kind)) {
		channelsOf = s.accountChannels
	}
	allowed, err := channelsOf(ctx, Kind(kind), people)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID][]string, len(allowed))
	for person, channels := range allowed {
		names := make([]string, len(channels))
		for i, channel := range channels {
			names[i] = string(channel)
		}
		out[person] = names
	}
	return out, nil
}

// readOrPartial is the screen after a write that needed no team tree; while
// Keycloak does not answer it is the partial one, since the write stands.
func (s *Service) readOrPartial(ctx context.Context, person uuid.UUID) (Screen, error) {
	closed := s.addressClosed(ctx, person)
	settings, err := s.store.List(ctx, person)
	if err != nil {
		return Screen{}, err
	}
	tree, err := s.tree(ctx)
	if err == nil {
		var groups []identity.Group
		if groups, err = s.dir.GroupsForUser(ctx, person); err == nil {
			return s.screen(tree, tree.Membership(identity.GroupPaths(groups)), settings, closed()), nil
		}
	}
	out := partialScreen(s.TrackingMode(), settings)
	s.addPhone(&out, settings)
	return out, nil
}
