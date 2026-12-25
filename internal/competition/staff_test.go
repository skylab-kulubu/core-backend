package competition_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// club is the people an organizer may assign: who each is, and what the
// search last asked.
type club struct {
	people []identity.ClubMemberStatus
	err    error
	asked  []string
}

func (c *club) Resolve(_ context.Context, subs []uuid.UUID) ([]identity.ClubMemberStatus, error) {
	if c.err != nil {
		return nil, c.err
	}
	out := make([]identity.ClubMemberStatus, len(subs))
	for i, sub := range subs {
		out[i] = identity.ClubMemberStatus{Sub: sub}
		if at := slices.IndexFunc(c.people, func(p identity.ClubMemberStatus) bool { return p.Sub == sub }); at >= 0 {
			out[i] = c.people[at]
		}
	}
	return out, nil
}

func (c *club) Search(_ context.Context, q string, limit int) ([]identity.ClubMemberStatus, error) {
	c.asked = append(c.asked, q)
	if c.err != nil {
		return nil, c.err
	}
	if !slices.ContainsFunc(strings.Fields(q), func(w string) bool { return len([]rune(w)) >= identity.MinClubMemberQuery }) {
		return nil, identity.ErrClubMembersInvalid
	}
	return c.people[:min(limit, len(c.people))], nil
}

// withClub is f with its organizers assigning from people.
func (f fixture) withClub(people *club) fixture {
	f.svc = competition.NewService(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.WithStaffPeople(people))
	return f
}

// member is a Member of WEBLAB with a core account, in the club.
func (f fixture) member(t *testing.T, people *club, first, last string) authz.Principal {
	t.Helper()
	u, _, err := f.users.Upsert(t.Context(), user.User{ID: uuid.New(), Email: uuid.NewString() + "@example.test", FirstName: first, LastName: last})
	if err != nil {
		t.Fatal(err)
	}
	people.people = append(people.people, identity.ClubMemberStatus{
		Sub: u.ID, Found: true, Member: true, Enabled: true, FirstName: first, LastName: last, SchoolEmail: "a***@std.yildiz.edu.tr",
	})
	return authz.Principal{ID: u.ID.String(), Groups: []string{"/UYELER/ARGE/WEBLAB"}}
}

func (f fixture) assign(t *testing.T, id uuid.UUID, p authz.Principal) competition.StaffMember {
	t.Helper()
	m, err := f.svc.GrantStaff(t.Context(), agcLeader, id, uuid.MustParse(p.ID))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// assigned writes the assignment itself, also where the service refuses it
// for the Event's age.
func (f fixture) assigned(t *testing.T, id uuid.UUID, p authz.Principal) {
	t.Helper()
	if err := f.store.GrantStaff(t.Context(), id, uuid.MustParse(p.ID), audit.Actor{}); err != nil {
		t.Fatal(err)
	}
}

// runStaff is an assignment's life in either store: who may be assigned, who
// is, taken back, assigned again, and what the lifecycle record keeps.
func runStaff(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	people := &club{}
	f = f.withClub(people)
	c := f.create(t)
	ada, grace := f.member(t, people, "Ada", "Lovelace"), f.member(t, people, "Grace", "Hopper")
	adaID := uuid.MustParse(ada.ID)

	list := func() []competition.StaffMember {
		t.Helper()
		out, err := f.svc.Staff(ctx, agcLeader, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := list(); got == nil || len(got) != 0 {
		t.Fatalf("nobody assigned: %#v, want an empty list", got)
	}
	first := f.assign(t, c.ID, ada)
	if first.UserID != adaID || first.Name != "Ada Lovelace" || first.GrantedAt.IsZero() {
		t.Fatalf("assigned %+v", first)
	}
	if _, err := f.svc.GrantStaff(ctx, agcLeader, c.ID, adaID); !errors.Is(err, competition.ErrStaffAssigned) {
		t.Fatalf("assigned twice: %v", err)
	}
	f.assign(t, c.ID, grace)
	if got := list(); len(got) != 2 || got[0].UserID != adaID || got[1].Name != "Grace Hopper" {
		t.Fatalf("staff %+v", got)
	}

	candidates, err := f.svc.StaffCandidates(ctx, agcLeader, c.ID, " love ")
	if err != nil || len(candidates) != 2 || !candidates[0].Staff || candidates[0].Name != "Ada Lovelace" || candidates[0].Email == "" || people.asked[0] != "love" {
		t.Fatalf("candidates %+v %v, asked %q", candidates, err, people.asked)
	}

	// Nobody but a Member with an account in core.
	stranger, noAccount, disabled := uuid.New(), uuid.New(), f.member(t, people, "Linus", "Torvalds")
	people.people[len(people.people)-1].Enabled = false
	people.people = append(people.people, identity.ClubMemberStatus{Sub: noAccount, Found: true, Member: true, Enabled: true})
	leaving := f.member(t, people, "Alan", "Turing")
	if _, err := f.users.RequestDeletion(ctx, uuid.MustParse(leaving.ID), nil); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		id   uuid.UUID
		want competition.InvalidReason
	}{
		{stranger, competition.ErrStaffNotMember},
		{uuid.MustParse(disabled.ID), competition.ErrStaffNotMember},
		{noAccount, competition.ErrStaffNoAccount},
		{uuid.MustParse(leaving.ID), competition.ErrStaffNoAccount},
	} {
		_, err := f.svc.GrantStaff(ctx, agcLeader, c.ID, tt.id)
		wantInvalidReason(t, err, tt.want)
	}

	// Taken back, the right ends at once; again, it is another assignment.
	if _, err := f.svc.Get(ctx, ada, c.ID); err != nil {
		t.Fatalf("staff read: %v", err)
	}
	if err := f.svc.RevokeStaff(ctx, agcLeader, c.ID, adaID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RevokeStaff(ctx, agcLeader, c.ID, adaID); !errors.Is(err, competition.ErrStaffNotFound) {
		t.Fatalf("taken back twice: %v", err)
	}
	if _, err := f.svc.Get(ctx, ada, c.ID); !errors.Is(err, competition.ErrForbidden) {
		t.Fatalf("read once taken back: %v", err)
	}
	if got := list(); len(got) != 1 || got[0].Name != "Grace Hopper" {
		t.Fatalf("staff %+v", got)
	}
	f.assign(t, c.ID, ada)
	if got := list(); len(got) != 2 || got[1].UserID != adaID {
		t.Fatalf("assigned again %+v", got)
	}

	history, err := f.svc.History(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, e := range history {
		if e.Kind == audit.StaffGranted || e.Kind == audit.StaffRevoked {
			rows = append(rows, string(e.Kind)+" "+e.PersonName)
		} else if e.PersonName != "" {
			t.Errorf("%s names %q", e.Kind, e.PersonName)
		}
	}
	slices.Sort(rows)
	if want := []string{"staff_granted Ada Lovelace", "staff_granted Ada Lovelace", "staff_granted Grace Hopper", "staff_revoked Ada Lovelace"}; !slices.Equal(rows, want) {
		t.Fatalf("history %q", rows)
	}

	// A cancelled Competition takes nobody new; who is there may be taken back.
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "Salon yok"); err != nil {
		t.Fatal(err)
	}
	extra := f.member(t, people, "Barbara", "Liskov")
	if _, err := f.svc.GrantStaff(ctx, agcLeader, c.ID, uuid.MustParse(extra.ID)); !errors.Is(err, competition.ErrStatus) {
		t.Fatalf("assigned to a cancelled one: %v", err)
	}
	if err := f.svc.RevokeStaff(ctx, agcLeader, c.ID, adaID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Archive(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RevokeStaff(ctx, agcLeader, c.ID, uuid.MustParse(grace.ID)); !errors.Is(err, competition.ErrNotFound) {
		t.Fatalf("archived: %v", err)
	}
}

func TestServiceStaff(t *testing.T) {
	t.Parallel()
	runStaff(t, newFixture(t, memoryStore))
}

// runMyStaffCompetitions is what a person manages as staff: in which order,
// and what is left out.
func runMyStaffCompetitions(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	people := &club{}
	f = f.withClub(people)
	ada := f.member(t, people, "Ada", "Lovelace")
	mine := func(p authz.Principal) []competition.MyStaffCompetition {
		t.Helper()
		list, err := f.svc.MyStaffCompetitions(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	if list := mine(ada); list == nil || len(list) != 0 {
		t.Fatalf("staff of nothing: %#v, want an empty list", list)
	}
	now := time.Now().UTC().Truncate(time.Second)
	at := func(days int) *time.Time { v := now.AddDate(0, 0, days); return &v }
	of := func(name string, ev event.Event) (competition.Competition, event.Event) {
		t.Helper()
		ev.Name, ev.Location, ev.OwnerTeam = name, "YTÜ", "AGC"
		ev, err := f.events.Create(ctx, ev)
		if err != nil {
			t.Fatal(err)
		}
		c, err := f.svc.Create(ctx, agcLeader, ev.ID, competition.CreateInput{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		f.assigned(t, c.ID, ada)
		return c, ev
	}
	undated, _ := of("Tarihsiz", event.Event{})
	old, _ := of("Eski", event.Event{StartDate: at(-20), EndDate: at(-20)})
	soon, soonEvent := of("Yakında", event.Event{StartDate: at(5), EndDate: at(6)})
	of("Süresi dolmuş", event.Event{StartDate: at(-40), EndDate: at(-40)})
	of("Taslak etkinlik", event.Event{Status: event.StatusDraft})
	archived, _ := of("Arşiv", event.Event{})
	if err := f.svc.Archive(ctx, agcLeader, archived.ID); err != nil {
		t.Fatal(err)
	}
	_, gone := of("Arşivli etkinlik", event.Event{})
	if err := f.events.Archive(ctx, gone.ID, nil); err != nil {
		t.Fatal(err)
	}
	revoked, _ := of("Geri alındı", event.Event{})
	if err := f.svc.RevokeStaff(ctx, agcLeader, revoked.ID, uuid.MustParse(ada.ID)); err != nil {
		t.Fatal(err)
	}

	list := mine(ada)
	var ids []uuid.UUID
	for _, m := range list {
		ids = append(ids, m.Competition.ID)
	}
	if want := []uuid.UUID{soon.ID, old.ID, undated.ID}; !slices.Equal(ids, want) {
		t.Fatalf("listed %+v", list)
	}
	if got := list[0]; got.Competition.Name != "Yakında" || got.Competition.Status != competition.StatusDraft || got.Event.ID != soonEvent.ID ||
		got.Event.Name != "Yakında" || got.Event.StartDate == nil || got.GrantedAt.IsZero() {
		t.Fatalf("row %+v", got)
	}

	if list := mine(authz.Principal{ID: ada.ID}); len(list) != 0 {
		t.Fatalf("who left the club: %+v", list)
	}
	if list := mine(agcLeader); len(list) != 0 {
		t.Fatalf("an organizer: %+v", list)
	}
	for _, p := range []authz.Principal{{}, {ID: ada.ID, ServiceAccount: true}} {
		if _, err := f.svc.MyStaffCompetitions(ctx, p); !errors.Is(err, competition.ErrForbidden) {
			t.Fatalf("%+v: %v", p, err)
		}
	}
}

func TestServiceMyStaffCompetitions(t *testing.T) {
	t.Parallel()
	runMyStaffCompetitions(t, newFixture(t, memoryStore))
}

// What staff may do of their Competition, and what they may not of it, of
// another of the same Event, and of the Event's list.
func TestServiceStaffRights(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	people := &club{}
	f := newFixture(t, memoryStore).withClub(people)
	c, other := f.create(t), f.create(t)
	staff := f.member(t, people, "Ada", "Lovelace")
	staffID := uuid.MustParse(staff.ID)
	f.assign(t, c.ID, staff)

	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s: %v, want forbidden", what, err)
		}
	}
	allowed := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	got, err := f.svc.Get(ctx, staff, c.ID)
	allowed("read", err)
	if !got.Can.Publish || got.Can.AssignStaff || got.Can.Archive || got.Can.AttachSeries {
		t.Errorf("can %+v", got.Can)
	}
	if led, err := f.svc.Get(ctx, agcLeader, c.ID); err != nil || !led.Can.AssignStaff || !led.Can.Archive {
		t.Errorf("the Leader can %+v %v", led.Can, err)
	}
	name := "AGC Hafta 3 (final)"
	_, err = f.svc.Update(ctx, staff, c.ID, competition.UpdateInput{Name: &name})
	allowed("rename", err)
	_, err = f.svc.Staff(ctx, staff, c.ID)
	allowed("list the staff", err)

	// Their own Ticket is in it: they do not write its score.
	own, theirs := f.owned(t, staff), f.registered(t, "Grace", "Hopper")
	added, err := f.svc.AddEntrants(ctx, staff, c.ID, []uuid.UUID{own.ID, theirs.ID})
	allowed("add Entrants", err)
	f.run(t, c)
	_, err = f.svc.SetScore(ctx, staff, c.ID, competition.ScoreInput{EntrantID: added[0].ID, Points: pts(10)})
	if !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("their own score: %v", err)
	}
	entry, err := f.svc.SetScore(ctx, staff, c.ID, competition.ScoreInput{EntrantID: added[1].ID, Points: pts(10)})
	allowed("write a score", err)
	if entry.Basis != string(authz.BasisStaff) {
		t.Errorf("written with the basis %q", entry.Basis)
	}
	_, err = f.svc.Close(ctx, staff, c.ID)
	allowed("close", err)
	preview, err := f.svc.PreviewResult(ctx, staff, c.ID)
	allowed("preview", err)
	_, err = f.svc.PublishResult(ctx, staff, c.ID, competition.PublishInput{BasedOn: preview.BasedOn})
	allowed("publish", err)

	// Not theirs of their own Competition.
	refused("archive", f.svc.Archive(ctx, staff, c.ID))
	_, err = f.svc.GrantStaff(ctx, staff, c.ID, staffID)
	refused("assign", err)
	refused("take back", f.svc.RevokeStaff(ctx, staff, c.ID, staffID))
	_, err = f.svc.StaffCandidates(ctx, staff, c.ID, "ada")
	refused("look for whom to assign", err)
	_, err = f.svc.SetSeries(ctx, staff, c.ID, nil)
	refused("take out of a Series", err)
	refused("hide a published name", f.svc.HideName(ctx, staff, c.ID, added[1].ID, "istedi"))

	// Nothing of the Event's list or of another Competition.
	_, err = f.svc.Create(ctx, staff, f.event.ID, competition.CreateInput{Name: "Yeni"})
	refused("create", err)
	_, err = f.svc.ListByEvent(ctx, staff, f.event.ID, lifecycle.CurrentOnly)
	refused("list the Event's", err)
	_, err = f.svc.Get(ctx, staff, other.ID)
	refused("read another", err)
	_, err = f.svc.Update(ctx, staff, other.ID, competition.UpdateInput{Name: &name})
	refused("rename another", err)
	_, err = f.svc.Staff(ctx, staff, other.ID)
	refused("list another's staff", err)

	// Archived it is the organizers' alone.
	allowed("the Leader archives", f.svc.Archive(ctx, agcLeader, c.ID))
	_, err = f.svc.Restore(ctx, staff, c.ID)
	refused("restore", err)
}

// Staff outlive neither their membership nor the thirty days after the
// Event, and see nothing of a draft Event.
func TestServiceStaffRightsEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	people := &club{}
	f := newFixture(t, memoryStore).withClub(people)
	staff := f.member(t, people, "Ada", "Lovelace")
	day := func(ago int) *time.Time { v := time.Now().UTC().AddDate(0, 0, -ago); return &v }
	for _, tt := range []struct {
		name string
		ev   event.Event
		p    authz.Principal
		want error
	}{
		{"29 days after", event.Event{StartDate: day(29), EndDate: day(29)}, staff, nil},
		{"31 days after", event.Event{StartDate: day(31), EndDate: day(31)}, staff, competition.ErrForbidden},
		{"no date", event.Event{}, staff, nil},
		{"left the club", event.Event{}, authz.Principal{ID: staff.ID}, competition.ErrForbidden},
		{"a service account", event.Event{}, authz.Principal{ID: staff.ID, Groups: staff.Groups, ServiceAccount: true}, competition.ErrForbidden},
		{"a draft Event", event.Event{Status: event.StatusDraft}, staff, competition.ErrNotFound},
	} {
		tt.ev.Name, tt.ev.Location, tt.ev.OwnerTeam = tt.name, "YTÜ", "AGC"
		ev, err := f.events.Create(ctx, tt.ev)
		if err != nil {
			t.Fatal(err)
		}
		c, err := f.svc.Create(ctx, agcLeader, ev.ID, competition.CreateInput{Name: tt.name})
		if err != nil {
			t.Fatal(err)
		}
		f.assigned(t, c.ID, staff)
		if _, err := f.svc.Get(ctx, tt.p, c.ID); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
}

// Each of the list says when the right ends and whether it holds, a club
// that cannot be read keeps nobody off it, and nobody is assigned once the
// rights have ended.
func TestServiceStaffStatus(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	people := &club{}
	plain := newFixture(t, memoryStore)
	f := plain.withClub(people)
	ada, grace := f.member(t, people, "Ada", "Lovelace"), f.member(t, people, "Grace", "Hopper")
	alan := f.member(t, people, "Alan", "Turing")
	end := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -29)
	ev, err := f.events.Create(ctx, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "AGC", StartDate: &end, EndDate: &end})
	if err != nil {
		t.Fatal(err)
	}
	dated, err := f.svc.Create(ctx, agcLeader, ev.ID, competition.CreateInput{Name: "Hafta 1"})
	if err != nil {
		t.Fatal(err)
	}
	undated := f.create(t)
	until := end.AddDate(0, 0, 30)
	if m := f.assign(t, dated.ID, ada); m.ExpiresAt == nil || !m.ExpiresAt.Equal(until) || m.Status != competition.StaffActive {
		t.Fatalf("assigned %+v", m)
	}
	if m := f.assign(t, undated.ID, ada); m.ExpiresAt != nil || m.Status != competition.StaffActive {
		t.Fatalf("assigned without a date %+v", m)
	}
	f.assign(t, dated.ID, grace)
	f.assign(t, dated.ID, alan)
	people.people[1].Member, people.people[2].Enabled = false, false

	statuses := func(svc competition.Service, id uuid.UUID, ends bool, want ...competition.StaffStatus) {
		t.Helper()
		staff, err := svc.Staff(ctx, agcLeader, id)
		if err != nil {
			t.Fatal(err)
		}
		var got []competition.StaffStatus
		for _, m := range staff {
			got = append(got, m.Status)
			if (m.ExpiresAt != nil) != ends {
				t.Errorf("%s ends at %v", m.Name, m.ExpiresAt)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("statuses %q, want %q", got, want)
		}
	}
	const active, left, unknown, expired = competition.StaffActive, competition.StaffLeft, competition.StaffUnknown, competition.StaffExpired
	statuses(f.svc, dated.ID, true, active, left, left)
	statuses(f.svc, undated.ID, false, active)
	statuses(plain.svc, dated.ID, true, unknown, unknown, unknown)
	people.err = identity.ErrClubMembersUnavailable
	statuses(f.svc, dated.ID, true, unknown, unknown, unknown)

	// Over: known without the club being read.
	over := end.AddDate(0, 0, -2)
	ev.StartDate, ev.EndDate = &over, &over
	if _, err := f.events.Update(ctx, ev); err != nil {
		t.Fatal(err)
	}
	statuses(f.svc, dated.ID, true, expired, expired, expired)
	if _, err := f.svc.GrantStaff(ctx, agcLeader, dated.ID, uuid.New()); !errors.Is(err, competition.ErrStaffExpired) {
		t.Fatalf("assigned once over: %v", err)
	}
	if err := f.svc.RevokeStaff(ctx, agcLeader, dated.ID, uuid.MustParse(ada.ID)); err != nil {
		t.Fatalf("taken back once over: %v", err)
	}
}

// The search's text, and a club that cannot be read or is not configured.
func TestServiceStaffCandidatesRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	people := &club{}
	plain := newFixture(t, memoryStore)
	f := plain.withClub(people)
	c := f.create(t)
	for q, want := range map[string]competition.InvalidReason{
		"":                      competition.ErrStaffQueryTooShort,
		" ad ":                  competition.ErrStaffQueryTooShort,
		"a b c":                 competition.ErrStaffQueryTooShort,
		strings.Repeat("ş", 65): competition.ErrStaffQueryTooLong,
	} {
		_, err := f.svc.StaffCandidates(ctx, agcLeader, c.ID, q)
		wantInvalidReason(t, err, want)
	}
	if list, err := f.svc.StaffCandidates(ctx, agcLeader, c.ID, "işı"); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("nobody: %#v %v", list, err)
	}
	if _, err := f.svc.StaffCandidates(ctx, agcMember, c.ID, "ada"); !errors.Is(err, competition.ErrForbidden) {
		t.Fatalf("a member: %v", err)
	}
	asked := len(people.asked)
	people.err = identity.ErrClubMembersUnavailable
	for _, svc := range []competition.Service{f.svc, plain.svc} {
		if _, err := svc.StaffCandidates(ctx, agcLeader, c.ID, "ada"); !errors.Is(err, identity.ErrClubMembersUnavailable) {
			t.Fatalf("search: %v", err)
		}
		if _, err := svc.GrantStaff(ctx, agcLeader, c.ID, uuid.New()); !errors.Is(err, identity.ErrClubMembersUnavailable) {
			t.Fatalf("assign: %v", err)
		}
	}
	if len(people.asked) != asked+1 {
		t.Fatalf("asked %q", people.asked)
	}
}

func TestPostgresStaff(t *testing.T) {
	f, _ := postgresFixture(t)
	runStaff(t, f)
}

func TestPostgresMyStaffCompetitions(t *testing.T) {
	f, _ := postgresFixture(t)
	runMyStaffCompetitions(t, f)
}
