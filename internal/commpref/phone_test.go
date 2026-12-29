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
)

var phoneSwitches = []Category{Account(KindMembership), Account(KindSecurity), Team("g-weblab", KindTeamWork)}

func (f *fixture) channels(kind Kind) []string {
	f.t.Helper()
	got, err := f.svc.NotificationChannels(context.Background(), string(kind), []uuid.UUID{f.person})
	if err != nil {
		f.t.Fatal(err)
	}
	return got[f.person]
}

// Off, the screen, its changes, the send decision and the recipient question
// know nothing of the phone's switches, also for somebody whose choices were
// written while they were on.
func TestPhoneSwitchesOff(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	before, _ := json.Marshal(f.mine())
	var rows []Change
	for _, c := range phoneSwitches {
		rows = append(rows, push(c, false))
	}
	if err := f.store.Apply(context.Background(), f.person, rows, SourceAccountCenter, f.svc.now()); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(f.mine())
	if string(before) != string(after) {
		t.Errorf("the screen changed:\n%s\n%s", before, after)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(after, &keys); err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(keys)), []string{"channels", "club", "events", "followable", "following", "master", "teams", "tracking"}; !slices.Equal(got, want) {
		t.Errorf("keys %v, want %v", got, want)
	}
	for _, c := range phoneSwitches {
		if _, err := f.update(push(c, true)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s written: %v", c, err)
		}
		if _, err := f.update(Change{Channel: ChannelPush, Category: c}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s forgotten: %v", c, err)
		}
		if _, _, err := f.svc.ParseSwitch(c.String(), "push"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s read: %v", c, err)
		}
		if f.svc.pushSwitch(ChannelPush, c) {
			t.Errorf("a recipient question takes %s", c)
		}
	}
	if got := f.teamWork("g-weblab"); !slices.Equal(got, []string{"email"}) {
		t.Errorf("a Team's work goes on %v", got)
	}
}

func TestPhoneSwitchesOn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.SetPhone(true)
	on := ChannelCells{ChannelPush: {Enabled: true, Origin: OriginDefault, Effective: true}}
	s := f.mine()
	if s.Account == nil || !maps.Equal(s.Account.Membership, on) || !maps.Equal(s.Account.Security, on) {
		t.Fatalf("defaults %+v", s.Account)
	}
	weblab, _ := find(s.Teams, "g-weblab")
	front, _ := find(s.Teams, "g-front")
	if len(weblab.Kinds.Calisma) != 2 || !weblab.Kinds.Calisma[ChannelPush].Effective || front.Kinds.Calisma != nil || len(weblab.Kinds.Duyuru) != 1 || s.Club.Calisma != nil {
		t.Fatalf("teams %+v", s.Teams)
	}
	s, err := f.update(push(phoneSwitches[0], false), push(phoneSwitches[2], false))
	if err != nil {
		t.Fatal(err)
	}
	weblab, _ = find(s.Teams, "g-weblab")
	if s.Account.Membership[ChannelPush].Enabled || !s.Account.Security[ChannelPush].Effective ||
		weblab.Kinds.Calisma[ChannelPush].Enabled || !weblab.Kinds.Calisma[ChannelEmail].Effective {
		t.Fatalf("turned off: %+v %+v", s.Account, weblab.Kinds.Calisma)
	}
	if got := f.channels(KindMembership); !slices.Equal(got, []string{"email"}) {
		t.Errorf("membership goes on %v", got)
	}
	if got := f.channels(KindSecurity); !slices.Equal(got, []string{"email", "push"}) {
		t.Errorf("security goes on %v", got)
	}
	if got := f.teamWork("g-weblab"); !slices.Equal(got, []string{"email"}) {
		t.Errorf("the Team's work goes on %v", got)
	}
	// The e-mail switch of a Team's work leaves its push alone.
	if _, err = f.update(Change{Channel: ChannelPush, Category: phoneSwitches[2]}, set(phoneSwitches[2], false)); err != nil {
		t.Fatal(err)
	}
	if got := f.teamWork("g-weblab"); !slices.Equal(got, []string{"push"}) {
		t.Errorf("e-mail off: the Team's work goes on %v", got)
	}
	// Push's master switch turns every one off and keeps the choices.
	if s, err = f.update(push(Master(), false)); err != nil {
		t.Fatal(err)
	}
	if c := s.Account.Security[ChannelPush]; !c.Enabled || c.Effective || slices.Contains(f.channels(KindSecurity), "push") || len(f.teamWork("g-weblab")) != 0 {
		t.Errorf("master off: %+v", s.Account)
	}
}

// Only the switches of the table are taken, and a Team's only by its own
// people, as its e-mail's is.
func TestPhoneSwitchCombinations(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.SetPhone(true)
	for _, c := range []struct {
		category, channel string
		ok                bool
	}{
		{"account:membership", "push", true}, {"account:security", "push", true}, {"team:g-weblab:calisma", "push", true},
		{"account:membership", "email", false}, {"account:security", "inbox", false}, {"account:updates", "push", false},
		{"account:", "push", false}, {"account", "push", false}, {"event:membership", "push", false}, {"club:security", "push", false},
		{"team::calisma", "push", false}, {"team:g-weblab:haber", "push", false}, {"club:calisma", "push", false},
		{"team:g-weblab:calisma", "email", true}, {"event:updates", "push", true}, {"event:updates", "email", false}, {"all", "push", true},
	} {
		category, channel, err := f.svc.ParseSwitch(c.category, c.channel)
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrInvalid)) || (c.ok && (category.String() != c.category || string(channel) != c.channel)) {
			t.Errorf("%s on %q: %s on %q, %v", c.category, c.channel, category, channel, err)
		}
	}
	for _, bad := range []Change{set(Account(KindSecurity), false), push(Event(KindSecurity), false), push(Account(KindUpdates), false),
		{Channel: ChannelPush, Category: Category{Scope: ScopeAccount, GroupID: "g-weblab", Kind: KindSecurity}}} {
		if _, err := f.update(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	for _, id := range []string{"g-airlab", "g-front", "g-gizli", "missing"} {
		if _, err := f.update(push(Team(id, KindTeamWork), true)); !errors.Is(err, ErrUnknownTeam) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if Account(KindSecurity).Valid() {
		t.Error("an account category is a News one")
	}
	if _, err := f.svc.NotificationChannels(context.Background(), string(KindSecurity), make([]uuid.UUID, MaxEventRecipients+1)); !errors.Is(err, ErrInvalid) {
		t.Errorf("too many people: %v", err)
	}
}

// The recipient question on push answers what the send decided, without
// Keycloak's team tree.
func TestRecipientsPhonePushIsAllowedChannels(t *testing.T) {
	f := newRecipientsFixture(t)
	guest := f.p["guest"]
	ask := func(c Category) (RecipientDecision, error) {
		out, err := f.recipients.Resolve(context.Background(), ChannelPush, c, []RecipientQuery{sub(guest)})
		if err != nil {
			return RecipientDecision{}, err
		}
		return out[0], nil
	}
	f.one(Club(KindNews), sub(guest)) // reads the directory
	f.kc.mu.Lock()
	f.kc.fail = errKeycloakDown
	f.kc.mu.Unlock()
	for _, c := range phoneSwitches {
		if _, err := ask(c); !errors.Is(err, ErrInvalid) {
			t.Errorf("off, %s: %v", c, err)
		}
	}
	f.prefs.SetPhone(true)
	for _, choices := range [][]Change{nil, {push(Master(), false)}, {push(phoneSwitches[0], false)}, {push(phoneSwitches[1], false)},
		{push(phoneSwitches[2], false)}, {set(phoneSwitches[2], false), set(Master(), false)}} {
		f.store = NewMemoryStore()
		f.prefs.store = f.store
		if err := f.store.Apply(context.Background(), guest, choices, SourceAccountCenter, f.now()); err != nil {
			t.Fatal(err)
		}
		for _, c := range phoneSwitches {
			var allowed map[uuid.UUID][]string
			var err error
			if c.Scope == ScopeTeam {
				allowed, err = f.prefs.TeamWorkChannels(context.Background(), c.GroupID, []uuid.UUID{guest})
			} else {
				allowed, err = f.prefs.NotificationChannels(context.Background(), string(c.Kind), []uuid.UUID{guest})
			}
			if err != nil {
				t.Fatal(err)
			}
			want := slices.Contains(allowed[guest], "push")
			if d, err := ask(c); err != nil || d.Allowed != want || (d.Reason == RecipientOptedOut) == want || d.UnsubscribeURL != "" {
				t.Errorf("%+v, %s: %+v %v, allowed_channels %v", choices, c, d, err, allowed[guest])
			}
		}
	}
}

// The account's switches need no Keycloak, as the Events': the choice is
// written and answered on a partial screen. A Team's tasks need its tree.
func TestAccountSwitchesNeedNoKeycloak(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	down := NewService(f.svc.Config(), f.store, failingDirectory{}, authz.DefaultPrivilegedRoots())
	down.SetPhone(true)
	if _, err := down.Update(ctx, f.person, []Change{push(phoneSwitches[0], false), push(phoneSwitches[2], false)}); !errors.Is(err, ErrTeamsUnavailable) {
		t.Fatalf("with a Team's tasks: %v", err)
	}
	if rows, _ := f.store.List(ctx, f.person); len(rows) != 0 {
		t.Fatalf("with a Team's tasks: wrote %+v", rows)
	}
	s, err := down.Update(ctx, f.person, []Change{push(phoneSwitches[0], false)})
	if err != nil || !s.Partial || s.Account == nil || s.Account.Membership[ChannelPush].Enabled || !s.Account.Security[ChannelPush].Effective || len(s.Teams) != 0 {
		t.Fatalf("Keycloak down: %+v %v", s, err)
	}
	if rows, _ := f.store.List(ctx, f.person); len(rows) != 1 {
		t.Fatalf("Keycloak down: rows %+v", rows)
	}
	// The whole screen has the teams on it: it waits for Keycloak, as before.
	if _, err := down.Mine(ctx, f.person); !errors.Is(err, ErrTeamsUnavailable) {
		t.Fatalf("read: %v", err)
	}
	down.SetPhone(false)
	if s, err := down.Update(ctx, f.person, []Change{push(Event(KindUpdates), false)}); err != nil || !s.Partial || s.Account != nil {
		t.Fatalf("off: %+v %v", s, err)
	}
}
