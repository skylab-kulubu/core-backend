package membership_test

import (
	"bytes"
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

// A record that is linked keeps its person a member, and tells them nothing
// they were told: once at the address, or, linked before that mail went, once
// on the account.
func TestALinkedRecordIsToldOnceAndStaysAMember(t *testing.T) {
	c := newClub(t)
	ctx := t.Context()
	yk, told, early, twice := c.person("yekta"), c.person("ayse"), c.person("mert"), c.person("elif")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	p := newPost(c)
	record := func(address string) uuid.UUID {
		t.Helper()
		return c.record(membership.Entry{SeasonID: year, Name: "Hesapsız Üye", Email: address, RecordedBy: yk}).ID
	}
	link := func(id, owner uuid.UUID, address string, want membership.LinkOutcome) {
		t.Helper()
		if got, err := c.store.Link(ctx, id, owner, address); err != nil || got != want {
			t.Fatalf("%s: %v, %v, want %v", address, got, err, want)
		}
	}
	isMember := func(when string, account uuid.UUID, address string, onAccount bool) {
		t.Helper()
		accounts, err := c.store.YearMembers(ctx, year, []uuid.UUID{account})
		if err != nil {
			t.Fatal(err)
		}
		addresses, err := c.store.YearAddresses(ctx, year, []string{address})
		if err != nil {
			t.Fatal(err)
		}
		if accounts[account] != onAccount || addresses[address] == onAccount {
			t.Fatalf("%s: on the account %v, at the address %v", when, accounts[account], addresses[address])
		}
	}
	recorded := map[string]string{"YearLabel": "2026–2027", "Amount": "20 TL", "ReceivedOn": "24.12.2026", "EndedOn": ""}
	invite := maps.Clone(recorded)
	invite["RegisterURL"] = registerPage

	first := record("ayse@kisisel.org")
	p.told("recorded", letter{typ: mail.ClubMembershipInviteType, email: "ayse@kisisel.org", name: "Hesapsız Üye", vars: invite})
	isMember("not linked", told, "ayse@kisisel.org", false)
	link(first, told, "ayse@kisisel.org", membership.Linked)
	link(first, told, "ayse@kisisel.org", membership.NotLinkedChanged)
	p.told("linked after its mail")
	isMember("linked", told, "ayse@kisisel.org", true)

	before := record("mert@kisisel.org")
	link(before, early, "mert@kisisel.org", membership.Linked)
	p.told("linked before its mail", letter{typ: mail.ClubMembershipRecordedType, person: early, vars: recorded})
	p.told("nothing twice")
	isMember("linked before its mail", early, "mert@kisisel.org", true)

	// Its account's own record was the mistake: the other takes its place, and
	// the person, who was told of the first, hears nothing.
	own := c.record(membership.Entry{SeasonID: year, UserID: twice, RecordedBy: yk})
	second := record("elif@kisisel.org")
	link(second, twice, "elif@kisisel.org", membership.NotLinkedDuplicate)
	p.told("a duplicate", letter{typ: mail.ClubMembershipRecordedType, person: twice, vars: recorded})
	if _, err := c.store.Cancel(ctx, own.ID, yk); err != nil {
		t.Fatal(err)
	}
	link(second, twice, "elif@kisisel.org", membership.Linked)
	p.told("the other record in its place")
	isMember("the other record in its place", twice, "elif@kisisel.org", true)
	if y := c.summary(year); y.Members != 3 || y.Unlinked != 0 || y.Duplicates != 0 || y.Cancelled != 1 {
		t.Fatalf("the year %+v", y)
	}
}

// The year's audience (YearAccounts) has a person once, by a record made on
// their account or by one that was linked to it, with a second record too, and
// by a cancelled one never. A member is an account in it or one of those
// without: never both.
func TestALinkedRecordIsOnceInTheAudience(t *testing.T) {
	t.Parallel()
	c := newClub(t)
	ctx := t.Context()
	yk, member, linked, twice := c.person("yekta"), c.person("ayse"), c.person("mert"), c.person("elif")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	waits := func(address string) uuid.UUID {
		t.Helper()
		return c.record(membership.Entry{SeasonID: year, Name: "Hesapsız Üye", Email: address, RecordedBy: yk}).ID
	}
	link := func(id, owner uuid.UUID, address string, want membership.LinkOutcome) {
		t.Helper()
		if got, err := c.store.Link(ctx, id, owner, address); err != nil || got != want {
			t.Fatalf("%s: %v, %v, want %v", address, got, err, want)
		}
	}
	cancel := func(id uuid.UUID) {
		t.Helper()
		if _, err := c.store.Cancel(ctx, id, yk); err != nil {
			t.Fatal(err)
		}
	}
	sorted := func(ids []uuid.UUID) []uuid.UUID {
		slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
		return ids
	}
	audience := func(when string, wantNoAccount int, want ...uuid.UUID) {
		t.Helper()
		ids, noAccount, err := c.store.YearAccounts(ctx, year)
		if err != nil || !slices.Equal(sorted(ids), sorted(want)) || noAccount != wantNoAccount {
			t.Errorf("%s: %v and %d without an account, %v; want %v and %d", when, ids, noAccount, err, want, wantNoAccount)
		}
	}

	c.record(membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk})
	first := waits("mert@kisisel.org")
	audience("one waits", 1, member)
	link(first, linked, "mert@kisisel.org", membership.Linked)
	audience("linked", 0, member, linked)

	own := c.record(membership.Entry{SeasonID: year, UserID: twice, RecordedBy: yk}).ID
	second := waits("elif@kisisel.org")
	audience("recorded twice, not known yet", 1, member, linked, twice)
	link(second, twice, "elif@kisisel.org", membership.NotLinkedDuplicate)
	audience("recorded twice", 0, member, linked, twice)

	// The one on the account was the mistake: the person is out until the next
	// pass links the other.
	cancel(own)
	audience("the account's own is cancelled", 1, member, linked)
	link(second, twice, "elif@kisisel.org", membership.Linked)
	audience("the other in its place", 0, member, linked, twice)

	cancel(second)
	cancel(first)
	cancel(waits("bekleyen@kisisel.org"))
	audience("cancelled", 0, member)
}
