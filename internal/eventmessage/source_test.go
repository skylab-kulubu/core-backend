package eventmessage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func sourceFixture(t *testing.T) (*deliverySource, *workerFixture, *deliveryCheck) {
	t.Helper()
	f, w := newWorkerFixture(t)
	check := &deliveryCheck{event: event.Event{ID: f.job.EventID, Name: "Atölye", OwnerTeam: "YK", Status: event.StatusPublished}, allowed: true}
	cfg := commpref.Config{AccountCenterURL: "https://example.org/preferences"}
	s := &deliverySource{page: w.Page, now: w.Now, preferencesURL: cfg.EventMessageLink(),
		event: func(context.Context, uuid.UUID) (event.Event, error) { return check.event, nil },
		tickets: func(_ context.Context, id uuid.UUID, statuses []ticket.Status) ([]ticket.Ticket, error) {
			if id != f.job.EventID || statuses != nil {
				t.Fatal("expected all Event Tickets")
			}
			return f.snap.Tickets, nil
		},
		accounts: func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error) {
			a := make(map[uuid.UUID]user.Account)
			for _, id := range ids {
				if u, ok := f.snap.Owners[id]; ok {
					a[id] = user.Account{Stored: true, User: u}
				}
			}
			return a, nil
		},
		address: func(_ context.Context, email string) (commpref.VerifiedAddress, bool, error) {
			v := f.snap.Verified[email]
			return v, len(v.Holders) > 0, nil
		},
		current: func(_ context.Context, id uuid.UUID, r Recipient) (deliveryCheck, error) {
			if id != f.job.EventID {
				t.Error("wrong Event")
			}
			c := *check
			for _, row := range f.snap.Tickets {
				if slices.Contains(r.TicketIDs, row.ID) {
					c.tickets = append(c.tickets, row)
				}
			}
			return c, nil
		},
	}
	return s, f, check
}

func TestSourceSnapshot(t *testing.T) {
	s, f, _ := sourceFixture(t)
	member := *f.snap.Tickets[0].OwnerID
	f.snap.Owners[member] = user.User{ID: member, FirstName: "private", AccountState: user.AccountActive}
	f.snap.Tickets[0].AccessKey = "private"
	guest := f.snap.Tickets[1]
	guest.ID, guest.GuestEmail, guest.GuestFirstName = uuid.New(), " GUEST@example.org ", "private"
	f.snap.Tickets = append(f.snap.Tickets, guest)
	alias := uuid.New()
	f.snap.Owners[alias] = user.User{ID: alias, AccountState: user.AccountActive}
	f.snap.Verified["guest@example.org"] = commpref.VerifiedAddress{Enabled: true, Holders: []uuid.UUID{alias}, Kind: commpref.AddressPersonal}
	calls := 0
	lookup := s.address
	s.address = func(ctx context.Context, email string) (commpref.VerifiedAddress, bool, error) {
		calls++
		return lookup(ctx, email)
	}
	snap, err := s.Snapshot(t.Context(), f.job)
	if err != nil || calls != 1 || len(snap.Owners) != 2 || snap.Owners[alias].ID != alias {
		t.Fatal("verified owners not batched or addresses read twice")
	}
	if snap.Template.OrganizerName != organizer.ClubName || snap.Template.PreferencesURL != s.preferencesURL || snap.Template.TicketURL != "" || snap.Template.EventName != "Atölye" {
		t.Fatal("wrong template data")
	}
	if snap.Tickets[0].AccessKey != "" || snap.Tickets[1].AccessKey != "" || snap.Tickets[2].GuestFirstName != "" || snap.Owners[member].FirstName != "" {
		t.Fatal("retained unrelated private fields")
	}
	recipients, _, err := snap.audience(f.job)
	if err != nil || len(recipients) != 2 {
		t.Fatal("wrong recipients")
	}
	for _, r := range recipients {
		if r.Sub == uuid.Nil || r.AccessKey != "" || r.Email != "" {
			t.Fatal("verified guest bypassed account")
		}
	}
}

func TestSourceBlockedOwner(t *testing.T) {
	s, f, _ := sourceFixture(t)
	f.snap.Tickets[0].Status = ticket.StatusWaitlisted
	id := *f.snap.Tickets[0].OwnerID
	s.accounts = func(context.Context, []uuid.UUID) (map[uuid.UUID]user.Account, error) {
		return map[uuid.UUID]user.Account{id: {Stored: true, Blocked: true, User: user.User{ID: id, AccountState: user.AccountActive, Email: f.snap.Tickets[1].GuestEmail}}}, nil
	}
	snap, err := s.Snapshot(t.Context(), f.job)
	if err != nil || snap.Owners[id].AccountState == user.AccountActive {
		t.Fatal("deletion marker ignored")
	}
	if selected, _, err := snap.audience(f.job); err != nil || len(selected) != 0 {
		t.Fatal("blocked owner received guest fallback")
	}
}

func TestSourceBatch(t *testing.T) {
	s, f, _ := sourceFixture(t)
	f.snap.Tickets = nil
	for range 1001 {
		sub := uuid.New()
		f.snap.Tickets = append(f.snap.Tickets, ticket.Ticket{ID: uuid.New(), EventID: f.job.EventID, OwnerID: &sub, TicketType: ticket.Registered})
	}
	var calls []int
	s.accounts = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error) {
		calls = append(calls, len(ids))
		return nil, nil
	}
	if _, err := s.Snapshot(t.Context(), f.job); err != nil || !slices.Equal(calls, []int{1000, 1}) {
		t.Fatal("account reads not bounded")
	}
}

func TestSourceVerify(t *testing.T) {
	for _, tc := range []string{"valid", "owner", "link", "address", "late", "cancelled", "waitlisted", "deleted", "closed", "no page", "wrong event", "ambiguous", "verified", "disabled", "archived", "draft", "missing ticket", "cancelled event", "blocked"} {
		t.Run(tc, func(t *testing.T) {
			s, f, c := sourceFixture(t)
			g := &f.snap.Tickets[1]
			r := Recipient{Email: g.GuestEmail, AccessKey: g.AccessKey, TicketIDs: []uuid.UUID{g.ID}}
			_, versions, _ := f.snap.audience(f.job)
			switch tc {
			case "owner":
				g.OwnerID = f.snap.Tickets[0].OwnerID
			case "link":
				g.AccessKey = strings.Repeat("B", ticket.AccessKeyLength)
			case "address":
				g.GuestEmail = "other@example.org"
			case "late":
				g.CreatedAt = f.now.Add(time.Second)
			case "cancelled":
				g.Status = ticket.StatusCancelled
			case "waitlisted":
				g.Status = ticket.StatusWaitlisted
			case "deleted":
				g.GuestEmail = ""
			case "closed":
				c.event.EndDate = &f.now
			case "no page":
				s.page.URL = ""
			case "wrong event":
				g.EventID = uuid.New()
			case "ambiguous":
				f.snap.Verified[g.GuestEmail] = commpref.VerifiedAddress{Enabled: true, Holders: []uuid.UUID{uuid.New(), uuid.New()}}
			case "verified":
				f.snap.Verified[g.GuestEmail] = commpref.VerifiedAddress{Enabled: true, Holders: []uuid.UUID{uuid.New()}}
			case "disabled":
				f.snap.Verified[g.GuestEmail] = commpref.VerifiedAddress{Holders: []uuid.UUID{uuid.New()}}
			case "archived":
				c.event.ArchivedAt = &f.now
			case "draft":
				c.event.Status = event.StatusDraft
			case "missing ticket":
				f.snap.Tickets = f.snap.Tickets[:1]
			case "cancelled event":
				c.event.CancelledAt = &f.now
			case "blocked":
				c.allowed = false
			}
			if _, ok, err := s.Verify(t.Context(), f.job, r, versions); err != nil || ok != (tc == "valid") {
				t.Fatal("unexpected delivery permission")
			}
		})
	}
}

func TestSourceVerifyAccount(t *testing.T) {
	s, f, c := sourceFixture(t)
	member, guest := f.snap.Tickets[0], f.snap.Tickets[1]
	r := Recipient{Sub: *member.OwnerID, TicketIDs: []uuid.UUID{member.ID, guest.ID}}
	f.snap.Verified[guest.GuestEmail] = commpref.VerifiedAddress{Enabled: true, Holders: []uuid.UUID{r.Sub}}
	_, versions, _ := f.snap.audience(f.job)
	if _, ok, err := s.Verify(t.Context(), f.job, r, versions); err != nil || !ok {
		t.Fatal("verified ownership not recognized")
	}
	c.allowed = false
	if _, ok, err := s.Verify(t.Context(), f.job, r, versions); err != nil || ok {
		t.Fatal("revoked account received a message")
	}
	c.allowed = true
	f.snap.Verified[guest.GuestEmail] = commpref.VerifiedAddress{Enabled: true, Holders: []uuid.UUID{uuid.New()}}
	if _, ok, err := s.Verify(t.Context(), f.job, r, versions); err != nil || ok {
		t.Fatal("proof change preserved prior permission")
	}
	r.TicketIDs = r.TicketIDs[:1]
	sub := uuid.New()
	f.snap.Tickets[0].OwnerID = &sub
	if _, ok, err := s.Verify(t.Context(), f.job, r, versions); err != nil || ok {
		t.Fatal("former holder still eligible")
	}
}

func TestSourceUnavailable(t *testing.T) {
	s, f, _ := sourceFixture(t)
	s.address = func(context.Context, string) (commpref.VerifiedAddress, bool, error) {
		return commpref.VerifiedAddress{}, false, errors.New("private")
	}
	if _, err := s.Snapshot(t.Context(), f.job); err != commpref.ErrAddressDirectoryUnavailable {
		t.Fatal("unknown address converted to guest")
	}
	g := f.snap.Tickets[1]
	_, versions, _ := f.snap.audience(f.job)
	if _, ok, err := s.Verify(t.Context(), f.job, Recipient{Email: g.GuestEmail, AccessKey: g.AccessKey, TicketIDs: []uuid.UUID{g.ID}}, versions); err != commpref.ErrAddressDirectoryUnavailable || ok {
		t.Fatal("directory failure not retried")
	}
	s.event = func(context.Context, uuid.UUID) (event.Event, error) { return event.Event{}, event.ErrNotFound }
	if _, err := s.Snapshot(t.Context(), f.job); err != ErrNotFound {
		t.Fatal("deleted Event not terminal")
	}
}

func TestSourcePage(t *testing.T) {
	for _, raw := range []string{"", "http://example.org/{key}", "https://{key}.example.org/", "https://user@example.org/{key}", "https://example.org/?key={key}", "https://example.org/{key}/{key}", "https://example.org/no-key"} {
		if validPage(ticket.PageConfig{URL: raw}) {
			t.Fatal("unsafe guest link")
		}
	}
}

func TestSourceOwnershipChange(t *testing.T) {
	for _, tc := range []string{"unlink", "link same subject", "replace owner", "version", "missing"} {
		t.Run(tc, func(t *testing.T) {
			s, f, _ := sourceFixture(t)
			sub := *f.snap.Tickets[0].OwnerID
			f.snap.Tickets = f.snap.Tickets[1:]
			guest := &f.snap.Tickets[0]
			if tc != "link same subject" {
				guest.OwnerID = &sub
			}
			f.snap.Verified[guest.GuestEmail] = commpref.VerifiedAddress{Enabled: true, Holders: []uuid.UUID{sub}}
			snapshot, err := s.Snapshot(t.Context(), f.job)
			if err != nil {
				t.Fatal(err)
			}
			selected, versions, err := snapshot.audience(f.job)
			if err != nil || len(selected) != 1 || selected[0].Sub != sub {
				t.Fatal("missing original account")
			}
			if _, ok, err := s.Verify(t.Context(), f.job, selected[0], versions); err != nil || !ok {
				t.Fatal("stable ownership refused")
			}
			switch tc {
			case "unlink":
				guest.OwnerID = nil
			case "link same subject":
				guest.OwnerID = &sub
			case "replace owner":
				*guest.OwnerID = uuid.New()
			case "version":
				guest.UpdatedAt = guest.UpdatedAt.Add(time.Second)
			case "missing":
				delete(versions, guest.ID)
			}
			_, ok, err := s.Verify(t.Context(), f.job, selected[0], versions)
			if ok || (tc == "version" && err != ErrTicketChanged) || (tc != "version" && err != nil) {
				t.Fatal("stale Ticket version admitted")
			}
		})
	}
}
