package commpref

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

var (
	thisYear = uuid.MustParse("20260000-0000-4000-8000-000000000001")
	nextYear = uuid.MustParse("20270000-0000-4000-8000-000000000001")
)

// fakeYears are the club memberships: today's year (none: uuid.Nil), its
// members' accounts, and the addresses of those without one.
type fakeYears struct {
	today     uuid.UUID
	accounts  map[uuid.UUID][]uuid.UUID
	addresses map[uuid.UUID][]string
	// others are more of today's members without an account.
	others []membership.WithoutAccount
	// held are the addresses in core's rows of the accounts.
	held  []string
	fail  error
	asked []string
}

func (y *fakeYears) CurrentYear(context.Context) (membership.Year, bool, error) {
	if y.fail != nil {
		return membership.Year{}, false, y.fail
	}
	year := membership.Year{SeasonID: y.today, StartsOn: "2026-09-01", EndsOn: "2027-08-31"}
	if y.today == nextYear {
		year.StartsOn, year.EndsOn = "2027-09-01", "2028-08-31"
	}
	return year, y.today != uuid.Nil, nil
}

func (y *fakeYears) YearAccounts(_ context.Context, season uuid.UUID) ([]uuid.UUID, []membership.WithoutAccount, error) {
	var others []membership.WithoutAccount
	for _, a := range y.addresses[season] {
		others = append(others, membership.WithoutAccount{ID: uuid.NewSHA1(season, []byte(a)), Name: "Hesapsız Üye", Email: a})
	}
	return slices.Clone(y.accounts[season]), append(others, y.others...), y.fail
}

func (y *fakeYears) YearMembers(_ context.Context, season uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		if slices.Contains(y.accounts[season], id) {
			out[id] = true
		}
	}
	return out, y.fail
}

func (y *fakeYears) YearAddresses(_ context.Context, season uuid.UUID, addresses []string) (map[string]bool, error) {
	y.asked = append(y.asked, addresses...)
	out := map[string]bool{}
	for _, a := range addresses {
		if slices.Contains(y.addresses[season], a) || slices.ContainsFunc(y.others, func(m membership.WithoutAccount) bool { return normalizeAddress(m.Email) == normalizeAddress(a) }) {
			out[a] = true
		}
	}
	return out, y.fail
}

func (y *fakeYears) AccountAddresses(_ context.Context, addresses []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, a := range addresses {
		if slices.Contains(y.held, a) {
			out[a] = true
		}
	}
	return out, y.fail
}

func yearMembers(season uuid.UUID) AudienceRequest {
	return AudienceRequest{Type: AudienceYearMembers, SeasonID: season, Kind: KindAnnouncement}
}

// withYear makes some people the year's members, and two more people who
// have no account.
func (f *audienceFixture) withYear(names ...string) *fakeYears {
	years := &fakeYears{today: thisYear, accounts: map[uuid.UUID][]uuid.UUID{}, addresses: map[uuid.UUID][]string{thisYear: {"elif@example.test", "ece@example.test"}}}
	for _, n := range names {
		years.accounts[thisYear] = append(years.accounts[thisYear], f.p[n])
	}
	years.accounts[nextYear] = []uuid.UUID{f.p["drone"]}
	f.audience.SetYearMembership(years)
	return years
}

// The year's members with an account, each through the filters every send
// has: whoever turned the club's announcements off is left out though they
// paid, and the members without an account are counted, not mailed.
func TestAudienceYearMembers(t *testing.T) {
	f := newAudienceFixture(t, false)
	f.withYear("front", "air", "clubOff", "masterOff", "disabled", "unverified", "outsider")

	page := f.resolve(yearMembers(thisYear))
	if got, want := f.names(page.Items), sorted("front", "air"); !slices.Equal(got, want) {
		t.Fatalf("the year's members = %v, want %v", got, want)
	}
	if page.Counts != (AudienceCounts{Members: 2, Total: 2}) {
		t.Fatalf("counts = %+v", page.Counts)
	}
	if want := (AudienceSkipped{NotMember: 1, Disabled: 1, Unverified: 1, OptedOut: 2, NoAccount: 2}); page.Skipped != want {
		t.Fatalf("skipped = %+v, want %+v", page.Skipped, want)
	}
	if page.Year == nil || *page.Year != (AudienceYear{SeasonID: thisYear, Label: "2026–2027"}) {
		t.Fatalf("year = %+v", page.Year)
	}
	front, _ := f.item(page, "front")
	if front.Reason != "2026–2027 yılı üyesi olduğun için" || front.Via != ViaMember || !slices.Equal(front.Categories, []string{"club:duyuru"}) ||
		front.CategoryLabel != "Kulüp geneli · Duyurular" || !strings.HasPrefix(front.UnsubscribeURL, "https://api.example.test/") {
		t.Fatalf("front = %+v", front)
	}
	// Its link turns the same category off as a send to everyone's.
	members := f.resolve(AudienceRequest{Type: AudienceMembers, Kind: KindAnnouncement})
	if other, _ := f.item(members, "front"); !slices.Equal(other.Categories, front.Categories) || other.Reason != MembersReason {
		t.Fatalf("front as a member = %+v", other)
	}
}

// The send to everyone registered goes to the same people whether there is a
// year or not, and names none.
func TestAudienceMembersDoNotDependOnTheYear(t *testing.T) {
	f := newAudienceFixture(t, false)
	before := f.resolve(AudienceRequest{Type: AudienceMembers, Kind: KindAnnouncement})
	f.withYear("front")
	after := f.resolve(AudienceRequest{Type: AudienceMembers, Kind: KindAnnouncement})
	if !slices.Equal(f.names(before.Items), f.names(after.Items)) || before.Counts != after.Counts || before.Skipped != after.Skipped || after.Year != nil {
		t.Fatalf("members before = %v %+v, after = %v %+v", f.names(before.Items), before.Skipped, f.names(after.Items), after.Skipped)
	}
}

// Whatever keeps the year from being read refuses the send: it never goes to
// everyone, to another year's members or to nobody in silence.
func TestAudienceYearMembersAreRefusedNotWidened(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		change func(f *audienceFixture, y *fakeYears)
		req    AudienceRequest
		want   error
	}{
		"off":               {func(f *audienceFixture, _ *fakeYears) { f.audience.SetYearMembership(nil) }, yearMembers(thisYear), ErrYearMembersOff},
		"no year":           {func(_ *audienceFixture, y *fakeYears) { y.today = uuid.Nil }, yearMembers(thisYear), ErrYearNotSet},
		"the year is over":  {func(_ *audienceFixture, y *fakeYears) { y.today = nextYear }, yearMembers(thisYear), ErrYearChanged},
		"unread":            {func(_ *audienceFixture, y *fakeYears) { y.fail = errors.New("postgres is down") }, yearMembers(thisYear), ErrYearMembersUnavailable},
		"no year named":     {nil, yearMembers(uuid.Nil), ErrInvalid},
		"with teams":        {nil, AudienceRequest{Type: AudienceYearMembers, SeasonID: thisYear, Teams: []string{"g-front"}, Kind: KindAnnouncement}, ErrInvalid},
		"members of a year": {nil, AudienceRequest{Type: AudienceMembers, SeasonID: thisYear, Kind: KindAnnouncement}, ErrInvalid},
		"teams of a year":   {nil, AudienceRequest{Type: AudienceTeams, SeasonID: thisYear, Teams: []string{"g-front"}, Kind: KindAnnouncement}, ErrInvalid},
	} {
		f := newAudienceFixture(t, false)
		years := f.withYear("front")
		if tc.change != nil {
			tc.change(f, years)
		}
		page, err := f.audience.Resolve(ctx, tc.req, uuid.Nil, MaxAudiencePage, false)
		if !errors.Is(err, tc.want) || len(page.Items) != 0 || page.Counts.Total != 0 {
			t.Errorf("%s: %+v, %v; want %v", name, page, err, tc.want)
		}
	}
}

// A count may ask for today's year without naming it; the answer does.
func TestAudienceYearMembersCount(t *testing.T) {
	f := newAudienceFixture(t, false)
	f.withYear("front", "air")
	page, err := f.audience.Resolve(context.Background(), yearMembers(uuid.Nil), uuid.Nil, MaxAudiencePage, true)
	if err != nil || page.Counts.Total != 2 || page.Items != nil || page.Year == nil || page.Year.SeasonID != thisYear {
		t.Fatalf("count = %+v, %v", page, err)
	}
	if year, err := f.audience.CurrentYear(context.Background()); err != nil || year != *page.Year {
		t.Fatalf("current year = %+v, %v", year, err)
	}
}

// A year that ends between two pages ends the send: the second page is not
// the next year's members.
func TestAudienceYearMembersPagesAreOfOneYear(t *testing.T) {
	f := newAudienceFixture(t, false)
	years := f.withYear("front", "air")
	first, err := f.audience.Resolve(context.Background(), yearMembers(thisYear), uuid.Nil, 1, false)
	if err != nil || len(first.Items) != 1 || first.Next == uuid.Nil {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	years.today = nextYear
	if second, err := f.audience.Resolve(context.Background(), yearMembers(thisYear), first.Next, 1, false); !errors.Is(err, ErrYearChanged) || len(second.Items) != 0 {
		t.Fatalf("second page = %+v, %v", second, err)
	}
}

// Who is a year member, by account and by address: the team member who did
// not pay, the one who paid and is in no team, the one who paid and has no
// account, the account that did neither, and a stranger.
func TestRecipientsSayWhoIsAYearMember(t *testing.T) {
	f := newRecipientsFixture(t)
	years := &fakeYears{today: thisYear,
		accounts:  map[uuid.UUID][]uuid.UUID{thisYear: {f.p["personal"], f.p["disabled"]}},
		addresses: map[uuid.UUID][]string{thisYear: {"elif@example.test", "ytu@example.test", "ortak@example.test"}, nextYear: {"stranger@example.test"}},
	}
	f.recipients.SetYearMembership(years)
	club := Club(KindAnnouncement)

	for name, tc := range map[string]struct {
		q                           RecipientQuery
		matched, member, yearMember bool
	}{
		"in a team, did not pay":                    {email("member@example.test"), true, true, false},
		"paid, in no team":                          {email("personal@example.test"), true, false, true},
		"paid, by another of their addresses":       {email("Kisisel@Example.org"), true, false, true},
		"paid, by id":                               {sub(f.p["personal"]), true, false, true},
		"paid, no account":                          {email(" Elif@Example.test "), false, false, true},
		"paid before their account, not linked yet": {email("ytu@example.test"), true, false, true},
		"the same account by id":                    {sub(f.p["ytu"]), true, false, false},
		"an account only":                           {email("guest@example.test"), true, false, false},
		"a stranger, a member of another year":      {email("stranger@example.test"), false, false, false},
		"an id nobody has":                          {sub(uuid.New()), false, false, false},
		"an address of two accounts":                {email("ortak@example.test"), true, false, false},
		"paid, disabled":                            {email("disabled@example.test"), true, false, true},
	} {
		if got := f.one(club, tc.q); got.Matched != tc.matched || got.Member != tc.member || got.YearMember != tc.yearMember {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// It is no permission: the choice still decides.
	f.choose("personal", club, false)
	if got := f.one(club, email("personal@example.test")); got.Allowed || got.Reason != RecipientOptedOut || !got.YearMember {
		t.Fatalf("paid, turned the announcements off: %+v", got)
	}
	// An ambiguous address is not even asked about.
	if slices.Contains(years.asked, "ortak@example.test") {
		t.Fatalf("asked about %v", years.asked)
	}
}

// An address an account has without having verified it is no Year member's,
// though a record waits with it: the account may have turned the
// announcements off, and the answer cannot say so. So with an account the
// directory does not have yet. Once the account verified it, it is the
// account's, with its choice.
func TestRecipientsAnUnprovenAddressIsNoYearMembers(t *testing.T) {
	f := newRecipientsFixture(t)
	addresses := []string{"unverified@example.test", "unlinked@std.yildiz.edu.tr", "damgasiz@example.org", "bozuk@example.org", "yeni@example.test"}
	f.recipients.SetYearMembership(&fakeYears{today: thisYear, addresses: map[uuid.UUID][]string{thisYear: append(slices.Clone(addresses), "elif@example.test")},
		held: []string{"yeni@example.test"}})
	club := Club(KindAnnouncement)
	for _, address := range addresses {
		if got := f.one(club, email(address)); got.Matched || got.YearMember || got.Unproven != (address != "yeni@example.test") {
			t.Errorf("%s: %+v", address, got)
		}
	}
	if got := f.one(club, email("elif@example.test")); got.Matched || !got.YearMember || got.Unproven {
		t.Errorf("no account at all: %+v", got)
	}

	f.choose("unverified", club, false)
	f.edit("unverified", func(h *identity.AddressHolder) { h.EmailVerified = true })
	f.advance(AddressDirectoryMaxAge)
	if got := f.one(club, email("unverified@example.test")); !got.Matched || !got.YearMember || got.Allowed || got.Reason != RecipientOptedOut {
		t.Errorf("verified since: %+v", got)
	}
}

// The year is read at every question, unlike the directory: a cancelled
// record and the year's end show in the next answer.
func TestRecipientsYearMemberIsReadNow(t *testing.T) {
	f := newRecipientsFixture(t)
	paid := map[uuid.UUID][]uuid.UUID{thisYear: {f.p["personal"]}}
	unlinked := map[uuid.UUID][]string{thisYear: {"elif@example.test"}}
	years := &fakeYears{today: thisYear, accounts: maps.Clone(paid), addresses: maps.Clone(unlinked)}
	f.recipients.SetYearMembership(years)
	club := Club(KindAnnouncement)
	ask := func(when string, want bool) {
		t.Helper()
		for _, d := range f.ask(club, email("personal@example.test"), email("elif@example.test")) {
			if d.YearMember != want {
				t.Fatalf("%s: %+v, want %v", when, d, want)
			}
		}
	}
	ask("while the records stand", true)
	years.accounts, years.addresses = nil, nil
	ask("the records cancelled", false)
	years.accounts, years.addresses = paid, unlinked
	ask("entered again", true)
	years.today = nextYear
	ask("in the next year", false)
	years.today = uuid.Nil
	ask("between two years", false)
	years.today = thisYear
	f.recipients.SetYearMembership(nil)
	ask("switched off", false)
}

// A year that cannot be read fails the question: "no" would be a guess, and
// "yes" a mail nobody consented to.
func TestRecipientsYearUnreadFailsTheQuestion(t *testing.T) {
	f := newRecipientsFixture(t)
	f.recipients.SetYearMembership(&fakeYears{today: thisYear, fail: errors.New("postgres is down")})
	for _, q := range []RecipientQuery{email("personal@example.test"), email("elif@example.test")} {
		if out, err := f.recipients.Resolve(context.Background(), ChannelEmail, Club(KindAnnouncement), []RecipientQuery{q}); !errors.Is(err, ErrYearMembersUnavailable) || out != nil {
			t.Fatalf("%+v = %+v, %v", q, out, err)
		}
	}
}
