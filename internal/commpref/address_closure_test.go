package commpref

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// closedAddresses is the sender's record: since when News mail is closed to
// whoever asks, and what they asked with.
type closedAddresses struct {
	mu    sync.Mutex
	at    time.Time
	err   error
	hang  bool
	asked []string
}

func (c *closedAddresses) NewsAddressClosure(ctx context.Context, primary string, others []string) (time.Time, error) {
	c.mu.Lock()
	c.asked = append(c.asked, primary+" "+strings.Join(others, ","))
	at, err, hang := c.at, c.err, c.hang
	c.mu.Unlock()
	if hang {
		<-ctx.Done()
		return time.Time{}, ctx.Err()
	}
	return at, err
}

type closureFixture struct {
	*fixture
	accounts *identity.MemoryAccounts
	sender   *closedAddresses
	now      time.Time
	logs     []string
}

// newClosureFixture is newFixture's Member, whose address closed the
// announcements an hour ago, before they opened the account.
func newClosureFixture(t *testing.T) *closureFixture {
	t.Helper()
	f := &closureFixture{fixture: newFixture(t), accounts: identity.NewMemoryAccounts(), now: time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)}
	f.sender = &closedAddresses{at: f.now.Add(-time.Hour)}
	f.svc.SetClock(func() time.Time { return f.now })
	f.accounts.PutAccount(identity.AccountUser{ID: f.person, Email: "Uye@Example.test", EmailVerified: true, Enabled: true})
	f.svc.SetAddressClosures(f.accounts, f.sender, "OBS", func(format string, args ...any) { f.logs = append(f.logs, fmt.Sprintf(format, args...)) })
	return f
}

// newsOn are the News switches the screen shows on, in its order.
func newsOn(s Screen) []string {
	var out []string
	add := func(name string, k KindCells) {
		if k.Duyuru[ChannelEmail].Enabled {
			out = append(out, name+":duyuru")
		}
		if k.Haber[ChannelEmail].Enabled {
			out = append(out, name+":haber")
		}
	}
	add("club", s.Club)
	var rows func([]TeamRow)
	rows = func(list []TeamRow) {
		for _, r := range list {
			add(r.GroupID, r.Kinds)
			rows(r.Children)
		}
	}
	rows(s.Teams)
	rows(s.Following)
	return out
}

// Someone closed the announcements from a mail's link, then opened an account
// with the address: every News switch shows off, as no News reaches them. What
// is not News stays as it is.
func TestScreenShowsAClosedAddress(t *testing.T) {
	f := newClosureFixture(t)
	s := f.mine()
	if on := newsOn(s); len(on) != 0 {
		t.Errorf("News switches on for a closed address: %v", on)
	}
	club := s.Club.Duyuru[ChannelEmail]
	if club.Explicit != nil || club.Effective || club.Origin != OriginDefault || club.From != "" {
		t.Errorf("club = %+v", club)
	}
	if back, _ := find(s.Teams, "g-back"); back.Kinds.Duyuru[ChannelEmail].From != "" {
		t.Errorf("a switch off by the address names a team: %+v", back.Kinds)
	}
	weblab, _ := find(s.Teams, "g-weblab")
	if !s.Master[ChannelEmail].Effective || !weblab.Kinds.Calisma[ChannelEmail].Effective || !s.Events.Messages[ChannelEmail].Effective {
		t.Errorf("not News: master=%+v calisma=%+v events=%+v", s.Master, weblab.Kinds.Calisma, s.Events)
	}
	if len(f.logs) != 0 {
		t.Errorf("logged: %v", f.logs)
	}

	// Open at the sender: the person's choices alone.
	f.sender.at = time.Time{}
	if on := newsOn(f.mine()); len(on) != 8 {
		t.Errorf("open: %v", on)
	}
}

// The person turns a switch on: that one is on, in the answer to the change
// too, and their News goes again (turnedOnAt); a team below it is a category of
// its own and still closed. Closing the address later, or forgetting the
// choice, turns it off again.
func TestTurningOnEndsTheClosure(t *testing.T) {
	f := newClosureFixture(t)
	want := []string{"club:duyuru", "g-weblab:haber"}
	s, err := f.update(set(Club(KindAnnouncement), true), set(Team("g-weblab", KindNews), true))
	if err != nil || !slices.Equal(newsOn(s), want) {
		t.Fatalf("turned on: %v %v", newsOn(s), err)
	}
	if cell := s.Club.Duyuru[ChannelEmail]; !cell.Effective || cell.Explicit == nil || !*cell.Explicit {
		t.Errorf("club = %+v", cell)
	}
	if on := newsOn(f.mine()); !slices.Equal(on, want) {
		t.Errorf("read again: %v", on)
	}
	// The Event notifications' own change answers the same screen.
	off := false
	if s, err := f.update(Change{Channel: ChannelPush, Category: Event(KindReminders), Enabled: &off}); err != nil || !slices.Equal(newsOn(s), want) {
		t.Errorf("an Event switch: %v %v", newsOn(s), err)
	}

	f.sender.at = f.now.Add(time.Minute)
	s = f.mine()
	if on := newsOn(s); len(on) != 0 {
		t.Errorf("closed after it: %v", on)
	}
	if cell := s.Club.Duyuru[ChannelEmail]; cell.Explicit == nil || !*cell.Explicit || cell.Origin != OriginExplicit {
		t.Errorf("the choice is gone: %+v", cell)
	}
	f.now = f.now.Add(time.Hour)
	if s, err := f.update(set(Club(KindAnnouncement), true)); err != nil || !slices.Equal(newsOn(s), []string{"club:duyuru"}) {
		t.Errorf("turned on again: %v %v", newsOn(s), err)
	}
	if s, err := f.update(forget(Club(KindAnnouncement))); err != nil || len(newsOn(s)) != 0 {
		t.Errorf("forgotten: %v %v", newsOn(s), err)
	}
}

// Only the caller's own proven addresses are asked about; without a proven
// Primary e-mail, which gets no News, nothing is.
func TestClosureAsksOwnProvenAddresses(t *testing.T) {
	f := newClosureFixture(t)
	other := uuid.New()
	f.accounts.PutAccount(identity.AccountUser{ID: other, Email: "baska@example.test", EmailVerified: true, Enabled: true})
	account := identity.AccountUser{ID: f.person, Email: "Uye@Example.test", EmailVerified: true, Enabled: true, Attributes: map[string][]string{
		"schoolEmail": {"uye@std.example.test"}, "personalEmail": {"yeni@example.test"},
	}}
	f.accounts.PutAccount(account)
	f.mine()
	f.accounts.PutLinks(f.person, identity.LinkedIdentity{Provider: "OBS"})
	f.mine()
	if want := []string{"uye@example.test ", "uye@example.test uye@std.example.test"}; !slices.Equal(f.sender.asked, want) {
		t.Errorf("asked %q, want %q", f.sender.asked, want)
	}
	f.sender.asked = nil
	account.EmailVerified = false
	f.accounts.PutAccount(account)
	if on := newsOn(f.mine()); len(f.sender.asked) != 0 || len(on) != 8 {
		t.Errorf("unproven: asked %q, on %v", f.sender.asked, on)
	}
}

// slowGroups answers a person's Groups after delay.
type slowGroups struct {
	*identity.Memory
	delay time.Duration
}

func (d slowGroups) GroupsForUser(ctx context.Context, id uuid.UUID) ([]identity.Group, error) {
	time.Sleep(d.delay)
	return d.Memory.GroupsForUser(ctx, id)
}

// A sender that refuses, or does not answer in time, leaves the screen as the
// person's choices are, with one log line that names nobody.
func TestClosureUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newClosureFixture(t)
		f.sender.err = errors.New("uye@example.test: 503")
		if on := newsOn(f.mine()); len(on) != 8 {
			t.Errorf("refused: %v", on)
		}
		f.sender.hang = true
		began := time.Now()
		if on := newsOn(f.mine()); len(on) != 8 {
			t.Errorf("no answer: %v", on)
		}
		if took := time.Since(began); took != AddressClosureTimeout {
			t.Errorf("waited %s", took)
		}
		synctest.Wait()
		// It is asked beside the Groups, not after them.
		f.svc = NewService(TestConfig(testKey(), "https://api.example.test"), f.store, slowGroups{f.dir, AddressClosureTimeout}, authz.DefaultPrivilegedRoots())
		f.svc.SetAddressClosures(f.accounts, f.sender, "OBS", func(format string, args ...any) { f.logs = append(f.logs, fmt.Sprintf(format, args...)) })
		began = time.Now()
		f.mine()
		if took := time.Since(began); took != AddressClosureTimeout {
			t.Errorf("one after the other: %s", took)
		}
		synctest.Wait()
		if len(f.logs) != 3 {
			t.Errorf("logs: %q", f.logs)
		}
		for _, line := range f.logs {
			if strings.Contains(line, "example.test") || strings.Contains(line, f.person.String()) {
				t.Errorf("the log names somebody: %s", line)
			}
		}
	})
}
