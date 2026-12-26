package commpref

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

// withoutAccounts is the audience fixture with its year (withYear) and the
// recipient question over the same people. book are the accounts the question's
// directory holds beside them.
func (f *audienceFixture) withoutAccounts(years *fakeYears, book ...identity.AddressHolder) *fakeAddressBook {
	f.t.Helper()
	addresses := &fakeAddressBook{failAt: -1, holders: book}
	for _, p := range f.kc.people {
		addresses.holders = append(addresses.holders, identity.AddressHolder{ID: p.ID, Enabled: p.Enabled, Email: p.Email, EmailVerified: p.EmailVerified, ServiceAccount: p.ServiceAccount})
	}
	recipients := NewRecipients(f.prefs, addresses, f.kc, f.accounts, testYTUAlias)
	recipients.SetClock(func() time.Time { return f.clock })
	recipients.SetLogf(f.t.Logf)
	recipients.SetYearMembership(years)
	f.audience.SetRecipients(recipients)
	return addresses
}

// asking is req with the members who have no account.
func asking(req AudienceRequest) AudienceRequest {
	req.WithoutAccount = true
	return req
}

func everyone() AudienceRequest {
	return AudienceRequest{Type: AudienceMembers, Kind: KindAnnouncement}
}

// addressed are the addresses of the recipients without an account, sorted.
func addressed(page AudiencePage) []string {
	var out []string
	for _, r := range page.Items {
		if r.UserID == uuid.Nil {
			out = append(out, r.Email)
		}
	}
	slices.Sort(out)
	return out
}

// Whoever paid and has no account is mailed at the address of their record, in
// both audiences and for the same reason, beside the same accounts as before.
func TestAudienceMembersWithoutAccount(t *testing.T) {
	f := newAudienceFixture(t, false)
	f.withoutAccounts(f.withYear("front", "clubOff"))
	for name, req := range map[string]AudienceRequest{"everyone": everyone(), "the year's": yearMembers(thisYear)} {
		before, page := f.resolve(req), f.resolve(asking(req))
		if got := addressed(page); !slices.Equal(got, []string{"ece@example.test", "elif@example.test"}) {
			t.Fatalf("%s: without an account %v", name, got)
		}
		want := before.Counts
		want.WithoutAccount, want.Total = 2, want.Total+2
		skipped := before.Skipped
		skipped.NoAccount = 0
		if page.Counts != want || page.Skipped != skipped {
			t.Errorf("%s: %+v %+v, want %+v %+v", name, page.Counts, page.Skipped, want, skipped)
		}
		for _, r := range page.Items {
			if r.UserID != uuid.Nil {
				if was := slices.IndexFunc(before.Items, func(b Recipient) bool { return b.UserID == r.UserID && b.Reason == r.Reason }); was < 0 {
					t.Errorf("%s: %+v was not in it", name, r)
				}
				continue
			}
			if r.Reason != "2026–2027 yılı üyesi olduğun için" || r.Via != ViaMember || r.CategoryLabel != "Kulüp geneli · Duyurular" ||
				!slices.Equal(r.Categories, []string{"club:duyuru"}) || !slices.Equal(r.AllowedChannels, []Channel{ChannelEmail}) || !strings.HasPrefix(r.Name, "Hesapsız ") {
				t.Errorf("%s: %+v", name, r)
			}
			// An asker never reads an account or a link of theirs.
			raw, err := json.Marshal(r)
			if err != nil || strings.Contains(string(raw), "userId") || strings.Contains(string(raw), "unsubscribeUrl") {
				t.Errorf("%s: %s, %v", name, raw, err)
			}
		}
		if count, err := f.audience.Resolve(context.Background(), asking(req), uuid.Nil, 1, true); err != nil || count.Counts != page.Counts || count.Skipped != page.Skipped || count.Items != nil {
			t.Errorf("%s: counted %+v, %v", name, count, err)
		}
	}
}

// Whoever does not ask, a sender from before, gets the audience it always had:
// the members without an account are counted for the year, and nowhere else.
func TestAudienceWithoutAccountIsAsked(t *testing.T) {
	f := newAudienceFixture(t, false)
	years := f.withYear("front")
	before, ofYear := f.resolve(everyone()), f.resolve(yearMembers(thisYear))
	f.withoutAccounts(years)
	after, ofYearAfter := f.resolve(everyone()), f.resolve(yearMembers(thisYear))
	if before.Counts != after.Counts || before.Skipped != after.Skipped || len(addressed(after)) != 0 || after.Skipped.NoAccount != 0 {
		t.Errorf("everyone: %+v %+v, was %+v %+v", after.Counts, after.Skipped, before.Counts, before.Skipped)
	}
	if ofYear.Counts != ofYearAfter.Counts || ofYear.Skipped != ofYearAfter.Skipped || len(addressed(ofYearAfter)) != 0 || ofYearAfter.Skipped.NoAccount != 2 {
		t.Errorf("the year's: %+v %+v, was %+v %+v", ofYearAfter.Counts, ofYearAfter.Skipped, ofYear.Counts, ofYear.Skipped)
	}
	// A team's News is its team's.
	if page := f.resolve(asking(duyuruTo("g-front"))); len(addressed(page)) != 0 || page.Counts.WithoutAccount != 0 {
		t.Errorf("a team's: %+v", page.Counts)
	}
	// Memberships off: the send to everyone is as it was.
	f.audience.SetYearMembership(nil)
	if page := f.resolve(asking(everyone())); page.Counts != before.Counts {
		t.Errorf("memberships off: %+v", page.Counts)
	}
}

// A record that waits with an address of an account is no second recipient.
// The one who verified it is the member, at their own address and with their
// own choice; one nobody verified, or two accounts have, is not mailed.
func TestAudienceWithoutAccountIsNobodysAddress(t *testing.T) {
	f := newAudienceFixture(t, false)
	years := f.withYear("weblab")
	years.held = []string{"yeni@example.test"}
	outside := func(n byte, change func(*identity.AddressHolder)) identity.AddressHolder {
		h := identity.AddressHolder{ID: uuid.UUID{15: n, 0: 0xff}, Enabled: true, EmailVerified: true}
		change(&h)
		return h
	}
	f.withoutAccounts(years,
		// A second verified address of somebody in the club.
		identity.AddressHolder{ID: f.p["air"], Enabled: true, Email: "air@example.test", EmailVerified: true, PersonalEmail: "kisisel@example.org", PersonalEmailVerifiedAt: "2026-09-21T14:13:20Z"},
		outside(1, func(h *identity.AddressHolder) { h.Email, h.EmailVerified = "kanitsiz@example.test", false }),
		outside(2, func(h *identity.AddressHolder) { h.Email = "ortak@example.test" }),
		outside(3, func(h *identity.AddressHolder) {
			h.Email, h.PersonalEmail, h.PersonalEmailVerifiedAt = "uc@example.test", "ortak@example.test", "2026-10-01T08:00:00Z"
		}),
	)
	years.addresses[thisYear] = []string{
		"elif@example.test",    // nobody's
		"back@example.test",    // verified, a member's
		"kisisel@example.org",  // verified, another address of air
		"weblab@example.test",  // has a record on the account too
		"cluboff@example.test", // turned the announcements off
		// Not verified, or two accounts'.
		"unverified@example.test", "kanitsiz@example.test", "yeni@example.test", "ortak@example.test", "front@example.test",
	}

	page := f.resolve(asking(yearMembers(thisYear)))
	if got := addressed(page); !slices.Equal(got, []string{"elif@example.test"}) {
		t.Errorf("the year's, without an account: %v", got)
	}
	page.Items = slices.DeleteFunc(page.Items, func(r Recipient) bool { return r.UserID == uuid.Nil })
	if got, want := f.names(page.Items), sorted("weblab", "back", "air"); !slices.Equal(got, want) {
		t.Errorf("the year's accounts %v, want %v", got, want)
	}
	if back, _ := f.item(page, "back"); back.Email != "back@example.test" || back.UnsubscribeURL == "" {
		t.Errorf("back = %+v", back)
	}
	if want := (AudienceSkipped{OptedOut: 1, Unverified: 5}); page.Skipped != want {
		t.Errorf("the year's skipped %+v, want %+v", page.Skipped, want)
	}

	// Everyone: the same accounts as without the records, each once.
	before, all := f.resolve(everyone()), f.resolve(asking(everyone()))
	if got := addressed(all); !slices.Equal(got, []string{"elif@example.test"}) || all.Counts.Members != before.Counts.Members || all.Skipped != before.Skipped {
		t.Errorf("everyone: %v %+v %+v, was %+v %+v", got, all.Counts, all.Skipped, before.Counts, before.Skipped)
	}
	seen := map[string]bool{}
	for _, r := range all.Items {
		if address := strings.ToLower(r.Email); seen[address] {
			t.Errorf("twice: %+v", r)
		} else {
			seen[address] = true
		}
	}
}

// The audience and the recipient question, which the sender asks again as the
// mail goes, agree on who a member without an account is.
func TestAudienceWithoutAccountAgreesWithTheQuestion(t *testing.T) {
	f := newAudienceFixture(t, false)
	years := f.withYear("front")
	f.withoutAccounts(years)
	years.addresses[thisYear] = append(years.addresses[thisYear], "back@example.test", "unverified@example.test")
	free := addressed(f.resolve(asking(yearMembers(thisYear))))
	for _, address := range years.addresses[thisYear] {
		out, err := f.audience.recipients.Resolve(context.Background(), ChannelEmail, Club(KindAnnouncement), []RecipientQuery{{Email: address}})
		if err != nil || slices.Contains(free, address) != (!out[0].Matched && out[0].YearMember) {
			t.Errorf("%s: %+v, %v; in the audience %v", address, out, err, free)
		}
	}
}

// Two records with one address are one recipient, and one whose address went
// with its retention none.
func TestAudienceWithoutAccountOnce(t *testing.T) {
	f := newAudienceFixture(t, false)
	years := f.withYear("front")
	f.withoutAccounts(years)
	years.others = []membership.WithoutAccount{{ID: uuid.New(), Name: "Elif Bir", Email: " ELIF@example.test"}, {ID: uuid.New()}}
	for _, req := range []AudienceRequest{everyone(), yearMembers(thisYear)} {
		page := f.resolve(asking(req))
		if got := addressed(page); len(got) != 2 || page.Counts.WithoutAccount != 2 || page.Skipped.NoAccount != 1 {
			t.Errorf("%s: %v %+v %+v", req.Type, got, page.Counts, page.Skipped)
		}
	}
}

// Another year's member, a cancelled record and a day between two years add
// nobody; the send to everyone goes on without them.
func TestAudienceWithoutAccountIsOfToday(t *testing.T) {
	for name, change := range map[string]func(*fakeYears){
		"cancelled":        func(y *fakeYears) { y.addresses[thisYear] = nil },
		"between years":    func(y *fakeYears) { y.today = uuid.Nil },
		"the year is over": func(y *fakeYears) { y.today = nextYear },
	} {
		f := newAudienceFixture(t, false)
		years := f.withYear("front")
		f.withoutAccounts(years)
		before := f.resolve(everyone())
		if page := f.resolve(asking(everyone())); page.Counts.WithoutAccount != 2 {
			t.Fatalf("before %s: %+v", name, page.Counts)
		}
		change(years)
		if page := f.resolve(asking(everyone())); page.Counts != before.Counts || len(addressed(page)) != 0 {
			t.Errorf("%s: %+v", name, page.Counts)
		}
	}
}

// Whose the addresses are cannot be read, or who paid: the question is
// refused, never answered without them or with a guess.
func TestAudienceWithoutAccountUnreadIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*fakeAddressBook, *fakeYears)
		want   error
	}{
		"Keycloak": {func(b *fakeAddressBook, _ *fakeYears) { b.failLinks = true }, ErrAddressDirectoryUnavailable},
		"the year": {func(_ *fakeAddressBook, y *fakeYears) { y.fail = errors.New("postgres is down") }, ErrYearMembersUnavailable},
	} {
		for _, req := range []AudienceRequest{everyone(), yearMembers(thisYear)} {
			f := newAudienceFixture(t, false)
			years := f.withYear("front")
			tc.change(f.withoutAccounts(years), years)
			if page, err := f.audience.Resolve(context.Background(), asking(req), uuid.Nil, MaxAudiencePage, false); !errors.Is(err, tc.want) || len(page.Items) != 0 {
				t.Errorf("%s, %s: %+v, %v", name, req.Type, page, err)
			}
		}
	}
}

// The pages hold everybody once, whoever has an account and whoever has none
// in one order.
func TestAudienceWithoutAccountPages(t *testing.T) {
	f := newAudienceFixture(t, false)
	years := f.withYear("front", "air")
	f.withoutAccounts(years)
	// Before, between and after the accounts' ids.
	years.others = []membership.WithoutAccount{
		{ID: uuid.MustParse("00000000-0000-4000-7000-000000000001"), Name: "Hesapsız Bir", Email: "bir@example.test"},
		{ID: uuid.MustParse("ffffffff-0000-4000-8000-000000000001"), Name: "Hesapsız İki", Email: "iki@example.test"},
	}
	for _, req := range []AudienceRequest{asking(everyone()), asking(yearMembers(thisYear))} {
		whole := f.resolve(req)
		for _, limit := range []int{1, 3} {
			var got []string
			after := uuid.Nil
			for {
				page, err := f.audience.Resolve(context.Background(), req, after, limit, false)
				if err != nil || len(page.Items) > limit || page.Counts != whole.Counts {
					t.Fatalf("%s after %s: %+v, %v", req.Type, after, page, err)
				}
				for _, r := range page.Items {
					got = append(got, r.Email)
				}
				if after = page.Next; after == uuid.Nil {
					break
				}
			}
			var want []string
			for _, r := range whole.Items {
				want = append(want, r.Email)
			}
			if !slices.Equal(got, want) || len(got) != whole.Counts.Total {
				t.Errorf("%s by %d: %v, want %v", req.Type, limit, got, want)
			}
		}
	}
}

// A private record is read with an account: nobody without one is told of it.
func TestAudienceWithoutAccountPrivateRecord(t *testing.T) {
	f := newAudienceFixture(t, true)
	f.withoutAccounts(f.withYear("front"))
	for _, visibility := range []Visibility{VisibilityMembers, VisibilityTeams} {
		req := asking(everyone())
		if req.Visibility = visibility; visibility == VisibilityTeams {
			req.VisibilityTeams = []string{"g-front"}
		}
		if page := f.resolve(req); len(addressed(page)) != 0 || page.Counts.WithoutAccount != 0 || page.Skipped.NotVisible < 2 {
			t.Errorf("%s: %+v %+v", visibility, page.Counts, page.Skipped)
		}
	}
}
