package dashboard_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/dashboard"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/testjson"
)

// fakeDues are the club memberships: years with their numbers, and who paid.
type fakeDues struct {
	clock *testClock
	years []membership.YearSummary
	paid  map[uuid.UUID]bool
	fail  error
	reads int
}

func (d *fakeDues) Years(context.Context) ([]membership.YearSummary, error) {
	d.reads++
	out := slices.Clone(d.years)
	for i := range out {
		out[i].State = out[i].StateOn(membership.DayOf(d.clock.now()))
	}
	return out, d.fail
}

func (d *fakeDues) YearMembers(_ context.Context, _ uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	d.reads++
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		if d.paid[id] {
			out[id] = true
		}
	}
	return out, d.fail
}

type fakeTeams struct {
	people []uuid.UUID
	fail   error
}

func (f *fakeTeams) TeamMembers(context.Context) ([]uuid.UUID, error) { return f.people, f.fail }

func clubYear(startsOn, endsOn membership.Day, members int) membership.YearSummary {
	return membership.YearSummary{Year: membership.Year{SeasonID: uuid.New(), StartsOn: startsOn, EndsOn: endsOn, FeeKurus: 2000}, Members: members, AmountKurus: 987654}
}

// duesService is the summary with the club memberships on.
func (f *homeFixture) duesService(t *testing.T, mode authz.RoleMode, dues *fakeDues, teams *fakeTeams) (dashboard.Service, *logLines) {
	t.Helper()
	policy := authz.DefaultPolicy()
	policy.RoleMode, policy.ClubMembership = mode, true
	logs := &logLines{}
	svc, err := dashboard.NewService(dashboard.Options{
		Events: f.events, Store: f.store, Home: f.home, Authz: authz.NewAuthorizer(policy),
		Directory: f.dir, Now: f.clock.now, Logf: logs.logf, ClubMembership: dues, TeamMembers: teams,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, logs
}

func summaryOf(t *testing.T, svc dashboard.Service, p authz.Principal) dashboard.Summary {
	t.Helper()
	got, err := svc.Summary(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

var (
	board    = authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}}
	auditors = authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/DK"}}
)

// The year's numbers stand beside the number of the people with an account
// and change nothing of it: the same before the memberships open, while the
// year has no member, and after.
func TestSummaryYearMembers(t *testing.T) {
	t.Parallel()
	f := newHomeFixture(t)
	ada, bob, cem, _, eda := seedMembers(t, f.fixture)
	before := summaryOf(t, f.svc, board).Members
	if before == nil || before.Active != 3 || before.YearMembers != nil {
		t.Fatalf("before %+v", before)
	}

	dues := &fakeDues{clock: f.clock, years: []membership.YearSummary{clubYear("2026-10-01", "2027-09-30", 0), clubYear("2025-10-01", "2026-09-30", 80)}}
	// Eda is being erased: counted nowhere.
	teams := &fakeTeams{people: []uuid.UUID{ada, bob, eda}}
	svc, logs := f.duesService(t, authz.RoleModeGroups, dues, teams)
	check := func(when string, p authz.Principal, count, without int) {
		t.Helper()
		got := summaryOf(t, svc, p).Members
		if got == nil || got.YearMembers == nil || got.YearMembers.TeamNotMembers == nil {
			t.Fatalf("%s: %+v", when, got)
		}
		if y := got.YearMembers; y.SeasonID != dues.years[0].SeasonID || y.Label != "2026–2027" || y.Count != count || *y.TeamNotMembers != without {
			t.Errorf("%s: %+v, %d in teams without", when, y, *y.TeamNotMembers)
		}
		if got.Active != before.Active || !slices.Equal(got.NewByMonth, before.NewByMonth) || !slices.Equal(joinerIDs(got), joinerIDs(before)) {
			t.Errorf("%s: the people with an account became %+v", when, got)
		}
	}
	check("just opened", board, 0, 2)
	// Cem is in no team, and two more have no account.
	dues.paid = map[uuid.UUID]bool{ada: true, cem: true}
	dues.years[0].Members = 4
	check("some paid", board, 4, 1)
	check("the auditors", auditors, 4, 1)

	raw, err := json.Marshal(summaryOf(t, svc, board))
	if err != nil {
		t.Fatal(err)
	}
	if testjson.HasNumber(t, raw, 987654) || strings.Contains(string(raw), "mountKurus") {
		t.Errorf("the summary tells the money: %s", raw)
	}

	// Who is in a team could not be read: the rest stands.
	teams.fail = errors.New("keycloak is down")
	got := summaryOf(t, svc, board).Members
	if got.YearMembers == nil || got.YearMembers.Count != 4 || got.YearMembers.TeamNotMembers != nil {
		t.Errorf("without the teams: %+v", got.YearMembers)
	}
	if raw, _ := json.Marshal(got.YearMembers); !strings.Contains(string(raw), `"teamNotMembers":null`) {
		t.Errorf("without the teams: %s", raw)
	}
	// Nor the memberships.
	dues.fail = errors.New("postgres is down")
	whole := summaryOf(t, svc, board)
	if whole.Members == nil || whole.Members.YearMembers != nil || whole.Members.Active != before.Active || whole.Home == nil || whole.Home.Todo.MembershipYear != nil {
		t.Errorf("without the memberships: %+v", whole.Members)
	}
	if lines := logs.all(); len(lines) != 2 || !strings.Contains(lines[0], `"outcome":"no_teams"`) || !strings.Contains(lines[1], `"outcome":"unavailable"`) {
		t.Errorf("logs %q", lines)
	}
}

// Without a year today, off, or for a caller who may not read the
// memberships, there are no numbers, and the key says so.
func TestSummaryYearMembersNull(t *testing.T) {
	t.Parallel()
	f := newHomeFixture(t)
	ada, _, _, _, _ := seedMembers(t, f.fixture)
	null := func(what string, svc dashboard.Service, p authz.Principal) {
		t.Helper()
		got := summaryOf(t, svc, p)
		if got.Members == nil {
			t.Fatalf("%s: no Members", what)
		}
		raw, err := json.Marshal(got.Members)
		if err != nil || !strings.Contains(string(raw), `"yearMembers":null`) {
			t.Errorf("%s: %s %v", what, raw, err)
		}
	}
	null("off", f.svc, board)
	dues := &fakeDues{clock: f.clock, years: []membership.YearSummary{clubYear("2027-10-01", "2028-09-30", 0), clubYear("2025-10-01", "2026-09-30", 80)}}
	teams := &fakeTeams{people: []uuid.UUID{ada}}
	svc, _ := f.duesService(t, authz.RoleModeBoth, dues, teams)
	null("no year today", svc, board)

	dues.years = []membership.YearSummary{clubYear("2026-10-01", "2027-09-30", 5)}
	reads := dues.reads
	reader := authz.Principal{ID: uuid.NewString(), Roles: []string{"users:read"}}
	null("who may read people only", svc, reader)
	// A Leader and a member have no Members section at all.
	for _, groups := range [][]string{{"/UYELER/ARGE/WEBLAB/LIDERLER"}, {"/UYELER/ARGE/WEBLAB"}} {
		raw, err := json.Marshal(summaryOf(t, svc, authz.Principal{ID: uuid.NewString(), Groups: groups}))
		if err != nil || strings.Contains(string(raw), "yearMembers") || strings.Contains(string(raw), `"membershipYear":{`) {
			t.Errorf("%v: %s %v", groups, raw, err)
		}
	}
	if dues.reads != reads {
		t.Errorf("the memberships were read for who may not")
	}
}

// Whoever sets the years, and nobody else, is told that the next one is not
// set: when today is in none, and in the last 30 days of one.
func TestTodoMembershipYear(t *testing.T) {
	t.Parallel()
	f := newHomeFixture(t)
	past, current, next := clubYear("2025-10-01", "2026-09-30", 80), clubYear("2026-10-01", "2027-09-30", 5), clubYear("2027-10-01", "2028-09-30", 0)
	ending := func(on string) *string { return &on }
	manager := authz.Principal{ID: uuid.NewString(), Roles: []string{authz.RoleMembershipManage}}
	recorder := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB"}, Roles: []string{authz.RoleMembershipRecord}}
	for name, tc := range map[string]struct {
		today string
		years []membership.YearSummary
		want  *dashboard.MembershipYear
	}{
		"no year was ever set":           {"2026-12-24", nil, &dashboard.MembershipYear{State: dashboard.MembershipYearMissing}},
		"the year is over":               {"2026-10-01", []membership.YearSummary{past}, &dashboard.MembershipYear{State: dashboard.MembershipYearMissing, Label: "2026–2027"}},
		"it is over long since":          {"2028-02-01", []membership.YearSummary{past}, &dashboard.MembershipYear{State: dashboard.MembershipYearMissing, Label: "2027–2028"}},
		"the year goes on":               {"2027-08-30", []membership.YearSummary{current, past}, nil},
		"30 days before its last day":    {"2027-08-31", []membership.YearSummary{current, past}, &dashboard.MembershipYear{State: dashboard.MembershipYearEnding, Label: "2027–2028", EndsOn: ending("2027-09-30")}},
		"on its last day":                {"2027-09-30", []membership.YearSummary{current, past}, &dashboard.MembershipYear{State: dashboard.MembershipYearEnding, Label: "2027–2028", EndsOn: ending("2027-09-30")}},
		"its last days, the next is set": {"2027-09-30", []membership.YearSummary{next, current, past}, nil},
		"between two years":              {"2026-10-01", []membership.YearSummary{next, past}, nil},
	} {
		at, err := time.Parse(time.RFC3339, tc.today+"T00:30:00+03:00")
		if err != nil {
			t.Fatal(err)
		}
		f.clock.set(at)
		for _, mode := range []authz.RoleMode{authz.RoleModeGroups, authz.RoleModeBoth} {
			svc, _ := f.duesService(t, mode, &fakeDues{clock: f.clock, years: tc.years}, &fakeTeams{})
			who := []authz.Principal{board}
			if mode == authz.RoleModeBoth {
				who = append(who, manager)
			}
			for _, p := range who {
				todo := summaryOf(t, svc, p).Home.Todo
				if todo == nil {
					t.Fatalf("%s: no todo", name)
				}
				got, _ := json.Marshal(todo.MembershipYear)
				if want, _ := json.Marshal(tc.want); string(got) != string(want) {
					t.Errorf("%s: %s, want %s", name, got, want)
				}
			}
			for _, p := range []authz.Principal{auditors, recorder} {
				if todo := summaryOf(t, svc, p).Home.Todo; todo != nil {
					t.Errorf("%s: %v is told %+v", name, p.Groups, todo.MembershipYear)
				}
			}
		}
	}
	if todo := summaryOf(t, f.svc, board).Home.Todo; todo == nil || todo.MembershipYear != nil {
		t.Errorf("off: %+v", todo)
	}
}
