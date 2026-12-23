package commpref

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

func push(c Category, v bool) Change { return Change{Channel: ChannelPush, Category: c, Enabled: &v} }

func (f *fixture) eventChannels(k Kind, people ...uuid.UUID) map[uuid.UUID][]Channel {
	f.t.Helper()
	got, err := f.svc.EventChannels(context.Background(), k, people)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

// Nothing chosen: every Event notification is on, each with its own
// channels, and push's master switch is on. The News switches and their
// channels are as before.
func TestEventNotificationDefaults(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.mine()
	on := Cell{Enabled: true, Origin: OriginDefault, Effective: true}
	for name, c := range map[string]struct {
		got  ChannelCells
		want ChannelCells
	}{
		"updates":   {s.Events.Updates, ChannelCells{ChannelPush: on}},
		"reminders": {s.Events.Reminders, ChannelCells{ChannelPush: on}},
		"messages":  {s.Events.Messages, ChannelCells{ChannelEmail: on, ChannelPush: on}},
		"master":    {s.Master, ChannelCells{ChannelEmail: on, ChannelPush: on}},
	} {
		if !maps.Equal(c.got, c.want) {
			t.Errorf("%s = %+v, want %+v", name, c.got, c.want)
		}
	}
	if !slices.Equal(s.Channels, []Channel{ChannelEmail}) || len(s.Club.Duyuru) != 1 {
		t.Errorf("News channels %v, club %+v", s.Channels, s.Club)
	}
}

// The e-mail master switch is News': an organizer's message still goes by
// mail. Push's turns every push off and keeps the choices for when it is on
// again.
func TestMasterSwitchesOfEventNotifications(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s, err := f.update(set(Master(), false), push(Event(KindReminders), false))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Events.Messages[ChannelEmail].Effective || s.Club.Duyuru[ChannelEmail].Effective {
		t.Fatalf("e-mail master off: messages %+v club %+v", s.Events.Messages, s.Club)
	}
	if got := f.eventChannels(KindMessages, f.person)[f.person]; !slices.Equal(got, []Channel{ChannelEmail, ChannelPush}) {
		t.Fatalf("e-mail master off: a message goes on %v", got)
	}

	if s, err = f.update(push(Master(), false)); err != nil {
		t.Fatal(err)
	}
	if u := s.Events.Updates[ChannelPush]; u.Effective || !u.Enabled || u.Explicit != nil || s.Master[ChannelPush].Effective || !s.Events.Messages[ChannelEmail].Effective {
		t.Fatalf("push master off: %+v", s.Events)
	}
	for k, want := range map[Kind][]Channel{KindUpdates: {ChannelEmail}, KindReminders: {ChannelEmail}, KindMessages: {ChannelEmail}} {
		if got := f.eventChannels(k, f.person)[f.person]; !slices.Equal(got, want) {
			t.Errorf("push master off: %s on %v, want %v", k, got, want)
		}
	}

	if s, err = f.update(push(Master(), true)); err != nil {
		t.Fatal(err)
	}
	if r := s.Events.Reminders[ChannelPush]; r.Effective || r.Explicit == nil || *r.Explicit || !s.Events.Updates[ChannelPush].Effective {
		t.Fatalf("push master on again: %+v", s.Events)
	}
}

// A switch is a category on one of its own channels; anything else is
// refused, in the text form and in a change.
func TestEventSwitchCombinations(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, c := range []struct {
		category string
		channel  string
		ok       bool
	}{
		{"event:updates", "push", true}, {"event:updates", "email", false},
		{"event:reminders", "push", true}, {"event:reminders", "email", false},
		{"event:messages", "push", true}, {"event:messages", "email", true},
		{"event:messages", "inbox", false}, {"event:messages", "", false},
		{"event:duyuru", "push", false}, {"event:", "push", false}, {"event", "push", false},
		{"all", "email", true}, {"all", "push", true}, {"all", "sms", false},
		{"club:haber", "email", true}, {"club:haber", "push", false}, {"club:updates", "push", false},
		{"team:g-weblab:haber", "email", true}, {"team:g-weblab:haber", "push", false}, {"team:g-weblab:updates", "email", false},
		{"tracking", "email", false},
	} {
		category, channel, err := ParseSwitch(c.category, c.channel)
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrInvalid)) {
			t.Errorf("%s on %q: %v", c.category, c.channel, err)
			continue
		}
		if c.ok && (category.String() != c.category || string(channel) != c.channel) {
			t.Errorf("%s on %q read as %s on %q", c.category, c.channel, category, channel)
		}
	}
	for _, change := range []Change{set(Event(KindUpdates), false), push(Club(KindNews), false), push(Event(KindNews), false),
		{Channel: ChannelPush, Category: Category{Scope: ScopeEvent, GroupID: "g-weblab", Kind: KindUpdates}}} {
		if _, err := f.update(change); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want ErrInvalid", change, err)
		}
	}
	if rows, _ := f.store.List(context.Background(), f.person); len(rows) != 0 {
		t.Errorf("a refused change wrote %+v", rows)
	}
	// No News question takes an Event category or push.
	if _, err := ParseCategory("event:messages"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a News category: %v", err)
	}
	if _, err := ParseChannel("push"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a News channel: %v", err)
	}
	if _, err := f.svc.UnsubscribeURL(f.person, ChannelEmail, []Category{Event(KindMessages)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unsubscribe link: %v", err)
	}
}

// Someone in no club Group chooses too, and while Keycloak does not answer
// the choice is written and answered on a partial screen. With a News item
// beside it nothing is written.
func TestEventNotificationsNeedNoKeycloak(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	guest := uuid.New()
	f.dir.PutUser(identity.Person{ID: guest, Email: "misafir@example.test"})
	if s, err := f.svc.Update(ctx, guest, []Change{push(Event(KindUpdates), false)}); err != nil || s.Partial || s.Events.Updates[ChannelPush].Effective {
		t.Fatalf("no Member: %+v %v", s.Events, err)
	}

	down := NewService(f.svc.Config(), f.store, failingDirectory{}, authz.DefaultPrivilegedRoots())
	if _, err := down.Update(ctx, f.person, []Change{push(Event(KindUpdates), false), set(Club(KindNews), false)}); !errors.Is(err, ErrTeamsUnavailable) {
		t.Fatalf("with a News item: %v", err)
	}
	if rows, _ := f.store.List(ctx, f.person); len(rows) != 0 {
		t.Fatalf("with a News item: wrote %+v", rows)
	}
	s, err := down.Update(ctx, f.person, []Change{set(Event(KindMessages), false), push(Master(), false)})
	if err != nil || !s.Partial || s.Events.Messages[ChannelEmail].Effective || s.Events.Updates[ChannelPush].Effective ||
		s.Master[ChannelPush].Effective || len(s.Master) != 1 || len(s.Teams) != 0 {
		t.Fatalf("Keycloak down: %+v %v", s, err)
	}
	if rows, _ := f.store.List(ctx, f.person); len(rows) != 2 {
		t.Fatalf("Keycloak down: rows %+v", rows)
	}
	// A failed write is a failure, whatever Keycloak says.
	f.store.MarkInactive(f.person)
	if _, err := down.Update(ctx, f.person, []Change{push(Event(KindUpdates), false)}); !errors.Is(err, ErrSubjectInactive) {
		t.Fatalf("inactive: %v", err)
	}
}

// failingStore is a store whose database does not answer.
type failingStore struct{ Store }

func (failingStore) ListPeople(context.Context, []uuid.UUID) (map[uuid.UUID][]Setting, error) {
	return nil, errors.New("database down")
}

// EventChannels answers for everyone asked, off or on, with the preferences
// themselves off, and guesses nobody's answer.
func TestEventChannels(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	quiet, silent := uuid.New(), uuid.New()
	if err := f.store.Apply(ctx, quiet, []Change{push(Event(KindUpdates), false), set(Event(KindMessages), false)}, SourceAccountCenter, f.svc.now()); err != nil {
		t.Fatal(err)
	}
	f.svc = NewService(Config{}, f.store, failingDirectory{}, nil)
	for k, want := range map[Kind][]Channel{
		KindUpdates:   {ChannelEmail},
		KindReminders: {ChannelEmail, ChannelPush},
		KindMessages:  {ChannelPush},
	} {
		got := f.eventChannels(k, quiet, silent)
		if len(got) != 2 || !slices.Equal(got[quiet], want) || !slices.Equal(got[silent], []Channel{ChannelEmail, ChannelPush}) {
			t.Errorf("%s: %v, want %v and every channel", k, got, want)
		}
	}
	if got, err := f.svc.EventChannels(ctx, KindUpdates, nil); err != nil || len(got) != 0 {
		t.Errorf("nobody asked: %v %v", got, err)
	}
	if _, err := f.svc.EventChannels(ctx, KindNews, []uuid.UUID{quiet}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no Event kind: %v", err)
	}
	if _, err := f.svc.EventChannels(ctx, KindUpdates, make([]uuid.UUID, MaxEventRecipients+1)); !errors.Is(err, ErrInvalid) {
		t.Errorf("too many: %v", err)
	}
	if got, err := NewService(Config{}, failingStore{f.store}, nil, nil).EventChannels(ctx, KindUpdates, []uuid.UUID{quiet}); err == nil {
		t.Errorf("database down: answered %v", got)
	}
}

// SkyNotify needs [] for an optional notification with no allowed channel.
func TestNotificationChannelsKeepsAnEmptyList(t *testing.T) {
	f := newFixture(t)
	if _, err := f.update(set(Event(KindMessages), false), push(Master(), false)); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.NotificationChannels(t.Context(), "messages", []uuid.UUID{f.person})
	if err != nil || got[f.person] == nil || len(got[f.person]) != 0 {
		t.Fatalf("got %v, %v, want an explicit empty list", got, err)
	}
}

// The Event choices change nothing an older Account center, or the News
// reads the release before shares, see: without the new keys the screen is
// the one of a person who made no such choice.
func TestEventChoicesLeaveTheNewsAsTheyWere(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old := func() map[string]any {
		t.Helper()
		raw, err := json.Marshal(f.mine())
		if err != nil {
			t.Fatal(err)
		}
		var screen map[string]any
		if err := json.Unmarshal(raw, &screen); err != nil {
			t.Fatal(err)
		}
		if keys := slices.Sorted(maps.Keys(screen)); !slices.Equal(keys, []string{"channels", "club", "events", "followable", "following", "master", "teams", "tracking"}) {
			t.Fatalf("keys %v", keys)
		}
		delete(screen, "events")
		delete(screen["master"].(map[string]any), "push")
		return screen
	}
	if _, err := f.update(set(Team("g-airlab", KindAnnouncement), true), set(Club(KindNews), false)); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(old())
	if _, err := f.update(push(Master(), false), push(Event(KindUpdates), false), set(Event(KindMessages), false)); err != nil {
		t.Fatal(err)
	}
	if after, _ := json.Marshal(old()); string(after) != string(before) {
		t.Errorf("the News changed:\n%s\n%s", before, after)
	}
	tree := NewTree(testGroups(), authz.DefaultPrivilegedRoots())
	rows, err := f.store.ListPeople(context.Background(), []uuid.UUID{f.person})
	if err != nil {
		t.Fatal(err)
	}
	if !tree.ResolveChosen(ExplicitOf(rows[f.person], ChannelEmail), Club(KindAnnouncement)).Effective {
		t.Error("an Event choice holds News mail back")
	}
}
