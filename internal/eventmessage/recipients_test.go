package eventmessage

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestSelectRecipientsAudience(t *testing.T) {
	eventID, sub := uuid.New(), uuid.New()
	owners := map[uuid.UUID]user.User{sub: {ID: sub, Email: "member@example.org", AccountState: user.AccountActive}}
	verified := map[string]commpref.VerifiedAddress{"member@example.org": {Holders: []uuid.UUID{sub}, Enabled: true, Kind: commpref.AddressPrimary}}
	active := ticket.Ticket{ID: uuid.New(), EventID: eventID, TicketType: ticket.Registered, OwnerID: &sub, Status: ticket.StatusActive}
	waiting := ticket.Ticket{ID: uuid.New(), EventID: eventID, TicketType: ticket.Guest, OwnerID: &sub, GuestEmail: "other@example.org", Status: ticket.StatusWaitlisted}
	guest := ticket.Ticket{ID: uuid.New(), EventID: eventID, TicketType: ticket.Guest, GuestEmail: " MeMber@example.org ", AccessKey: strings.Repeat("A", ticket.AccessKeyLength), Status: ticket.StatusActive}
	cancelled := active
	cancelled.ID, cancelled.Status = uuid.New(), ticket.StatusCancelled
	foreign := active
	foreign.ID, foreign.EventID = uuid.New(), uuid.New()
	tickets := []ticket.Ticket{guest, foreign, waiting, cancelled, active}
	for _, tc := range []struct {
		groups []Group
		count  int
	}{
		{[]Group{Active}, 2}, {[]Group{Waitlisted}, 1}, {[]Group{Waitlisted, Active}, 3},
	} {
		got := checkedRecipients(t, verified, eventID, tc.groups, tickets, owners)
		if len(got) != 1 || got[0].Sub != sub || got[0].Email != "" || got[0].AccessKey != "" || len(got[0].TicketIDs) != tc.count {
			t.Fatal("expected a single member without a guest link")
		}
		ids := got[0].TicketIDs
		if slices.Contains(ids, waiting.ID) != slices.Contains(tc.groups, Waitlisted) || slices.Contains(ids, active.ID) != slices.Contains(tc.groups, Active) || slices.Contains(ids, guest.ID) != slices.Contains(tc.groups, Active) {
			t.Fatal("wrong Ticket selection")
		}
	}
	if len(checkedRecipients(t, verified, eventID, []Group{"cancelled"}, tickets, owners)) != 0 {
		t.Fatal("cancelled audience")
	}
}

func TestSelectRecipientsGuest(t *testing.T) {
	eventID := uuid.New()
	a := ticket.Ticket{ID: uuid.UUID{1}, EventID: eventID, TicketType: ticket.Guest, GuestEmail: "guest@example.org", AccessKey: strings.Repeat("A", ticket.AccessKeyLength)}
	b := a
	b.ID, b.AccessKey, b.GuestEmail, b.Status = uuid.UUID{2}, strings.Repeat("B", ticket.AccessKeyLength), " GUEST@example.org ", ticket.StatusWaitlisted
	verified := map[string]commpref.VerifiedAddress{a.GuestEmail: {}}
	groups := []Group{Active, Waitlisted}
	got := checkedRecipients(t, verified, eventID, groups, []ticket.Ticket{b, a}, nil)
	want := []Recipient{{Email: a.GuestEmail, TicketIDs: []uuid.UUID{a.ID, b.ID}, AccessKey: a.AccessKey}}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(checkedRecipients(t, verified, eventID, groups, []ticket.Ticket{a, b}, nil), want) {
		t.Fatal("unstable guest Ticket and link")
	}
	for _, email := range []string{"", "bad", "name <guest@example.org>", "a@b.org,b@b.org", "a..b@example.org"} {
		a.GuestEmail = email
		if len(checkedRecipients(t, verified, eventID, groups, []ticket.Ticket{a}, nil)) != 0 {
			t.Fatal("invalid guest address")
		}
	}
	b.AccessKey = "bad"
	if len(checkedRecipients(t, verified, eventID, groups, []ticket.Ticket{b}, nil)) != 0 {
		t.Fatal("invalid guest link")
	}
}

func TestSelectRecipientsAccounts(t *testing.T) {
	eventID, a, b := uuid.New(), uuid.New(), uuid.New()
	guest := ticket.Ticket{ID: uuid.New(), EventID: eventID, TicketType: ticket.Guest, GuestEmail: "same@example.org", AccessKey: strings.Repeat("A", ticket.AccessKeyLength)}
	verified := map[string]commpref.VerifiedAddress{guest.GuestEmail: {}}
	linked := guest
	linked.ID, linked.OwnerID = uuid.New(), &a
	other := ticket.Ticket{ID: uuid.New(), EventID: eventID, TicketType: ticket.Registered, OwnerID: &b}
	owners := map[uuid.UUID]user.User{a: {ID: a, Email: guest.GuestEmail, AccountState: user.AccountActive}, b: {ID: b, Email: guest.GuestEmail, AccountState: user.AccountActive}}
	got := checkedRecipients(t, verified, eventID, []Group{Active}, []ticket.Ticket{guest, linked, other}, owners)
	if len(got) != 2 || got[0].Sub == got[1].Sub {
		t.Fatal("shared address merged subjects")
	}
	for _, r := range got {
		if r.Sub == uuid.Nil || len(r.TicketIDs) != 1 || r.AccessKey != "" || r.Email != "" {
			t.Fatal("shared address leaked a link or bypassed preferences")
		}
	}
	for _, u := range []user.User{{ID: a, AccountState: user.AccountDeletionPending}, {ID: a, AccountState: user.AccountAnonymized}, {ID: b, AccountState: user.AccountActive}, {}} {
		owners[a] = u
		if len(checkedRecipients(t, verified, eventID, []Group{Active}, []ticket.Ticket{guest, linked}, owners)) != 0 {
			t.Fatal("unavailable account fell back to guest mail")
		}
	}
}

func TestMemberBatches(t *testing.T) {
	recipients := []Recipient{{Email: "guest@example.org"}}
	for range 1001 {
		recipients = append(recipients, Recipient{Sub: uuid.New()})
	}
	batches := slices.Collect(MemberBatches(recipients))
	if len(batches) != 2 || len(batches[0]) != 1000 || len(batches[1]) != 1 {
		t.Fatal("unexpected preference batch sizes")
	}
	for i, sub := range slices.Concat(batches...) {
		if sub != recipients[i+1].Sub {
			t.Fatal("missing or repeated member")
		}
	}
}

func checkedRecipients(t *testing.T, verified map[string]commpref.VerifiedAddress, eventID uuid.UUID, groups []Group, tickets []ticket.Ticket, owners map[uuid.UUID]user.User) []Recipient {
	t.Helper()
	got, err := SelectRecipients(eventID, groups, tickets, owners, verified)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSelectRecipientsVerifiedAddresses(t *testing.T) {
	eventID, sub := uuid.New(), uuid.New()
	registered := ticket.Ticket{ID: uuid.New(), EventID: eventID, TicketType: ticket.Registered, OwnerID: &sub, Status: ticket.StatusActive}
	guest := ticket.Ticket{ID: uuid.New(), EventID: eventID, TicketType: ticket.Guest, GuestEmail: " School@example.org ", Status: ticket.StatusWaitlisted, AccessKey: strings.Repeat("A", ticket.AccessKeyLength)}
	other := guest
	other.ID, other.GuestEmail = uuid.New(), "personal@example.org"
	tickets := []ticket.Ticket{guest, registered, other}
	owners := map[uuid.UUID]user.User{sub: {ID: sub, AccountState: user.AccountActive, Email: "member@example.org", SchoolEmail: "school@example.org"}}
	verified := map[string]commpref.VerifiedAddress{
		"school@example.org": {Kind: commpref.AddressSchool, Holders: []uuid.UUID{sub}, Enabled: true},
		other.GuestEmail:     {Kind: commpref.AddressPersonal, Holders: []uuid.UUID{sub}, Enabled: true},
	}
	for _, groups := range [][]Group{{Waitlisted}, {Active, Waitlisted}} {
		got := checkedRecipients(t, verified, eventID, groups, tickets, owners)
		if len(got) != 1 || got[0].Sub != sub || got[0].Email != "" || got[0].AccessKey != "" || len(got[0].TicketIDs) != len(groups)+1 || slices.Contains(got[0].TicketIDs, registered.ID) != slices.Contains(groups, Active) {
			t.Fatal("verified aliases must use one member's preferences and only selected Tickets")
		}
	}
	got := checkedRecipients(t, verified, eventID, []Group{Waitlisted}, []ticket.Ticket{guest}, owners)
	if len(got) != 1 || got[0].Sub != sub || got[0].AccessKey != "" {
		t.Fatal("verified guest without registered Ticket bypassed member delivery")
	}
	// A raw SchoolEmail without the directory proof gives no member access.
	verified["school@example.org"] = commpref.VerifiedAddress{}
	got = checkedRecipients(t, verified, eventID, []Group{Waitlisted}, tickets, owners)
	if len(got) != 2 {
		t.Fatal("unverified school address was attributed to a member")
	}
	for _, r := range got {
		if r.Sub != uuid.Nil && (r.AccessKey != "" || slices.Contains(r.TicketIDs, guest.ID)) {
			t.Fatal("unverified address gave a member the guest Ticket")
		}
	}
	delete(verified, "school@example.org")
	if got, err := SelectRecipients(eventID, []Group{Active, Waitlisted}, tickets, owners, verified); err != commpref.ErrAddressDirectoryUnavailable || len(got) != 0 {
		t.Fatal("incomplete lookup allowed partial delivery")
	}
}

func TestSelectRecipientsBlockedFallback(t *testing.T) {
	eventID, sub := uuid.New(), uuid.New()
	registered := ticket.Ticket{ID: uuid.New(), EventID: eventID, TicketType: ticket.Registered, OwnerID: &sub, Status: ticket.StatusActive}
	guest := ticket.Ticket{ID: uuid.New(), EventID: eventID, TicketType: ticket.Guest, GuestEmail: "same@example.org", Status: ticket.StatusWaitlisted, AccessKey: strings.Repeat("A", ticket.AccessKeyLength)}
	owners := map[uuid.UUID]user.User{}
	verified := map[string]commpref.VerifiedAddress{guest.GuestEmail: {}}
	tickets := []ticket.Ticket{registered, guest}
	for _, state := range []user.AccountState{user.AccountDeletionPending, user.AccountAnonymized, user.AccountActive} {
		owners[sub] = user.User{ID: sub, AccountState: state, Email: " SAME@example.org "}
		if got := checkedRecipients(t, verified, eventID, []Group{Waitlisted}, tickets, owners); len(got) != 0 {
			t.Fatal("raw account address supplied guest fallback or unproven owner")
		}
		if state != user.AccountActive {
			if got := checkedRecipients(t, verified, eventID, []Group{Active, Waitlisted}, tickets, owners); len(got) != 0 {
				t.Fatal("closed account received a message")
			}
		}
	}
	for _, v := range []commpref.VerifiedAddress{
		{Holders: []uuid.UUID{sub}, Enabled: false},
		{Holders: []uuid.UUID{sub, uuid.New()}, Enabled: true},
		{Holders: []uuid.UUID{user.DeletedSubject}, Enabled: true},
		{Holders: []uuid.UUID{uuid.New()}, Enabled: true},
	} {
		verified[guest.GuestEmail] = v
		if got := checkedRecipients(t, verified, eventID, []Group{Waitlisted}, []ticket.Ticket{guest}, owners); len(got) != 0 {
			t.Fatal("ambiguous, disabled or unknown account received guest mail")
		}
	}
	verified[guest.GuestEmail] = commpref.VerifiedAddress{Holders: []uuid.UUID{sub}, Enabled: true}
	owners[sub] = user.User{ID: sub, AccountState: user.AccountDeletionPending}
	if got := checkedRecipients(t, verified, eventID, []Group{Waitlisted}, []ticket.Ticket{guest}, owners); len(got) != 0 {
		t.Fatal("verified address bypassed deletion request")
	}
}
