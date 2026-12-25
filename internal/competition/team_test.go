package competition_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestServiceEntrantMode(t *testing.T) {
	t.Parallel()
	runEntrantMode(t, newFixture(t, memoryStore))
}

func TestPostgresEntrantMode(t *testing.T) {
	f, _ := postgresFixture(t)
	runEntrantMode(t, f)
}

func TestServiceTeams(t *testing.T) {
	t.Parallel()
	runTeams(t, newFixture(t, memoryStore))
}

func TestPostgresTeams(t *testing.T) {
	f, _ := postgresFixture(t)
	runTeams(t, f)
}

func TestServiceLastMember(t *testing.T) {
	t.Parallel()
	runLastMember(t, newFixture(t, memoryStore))
}

func TestPostgresLastMember(t *testing.T) {
	f, _ := postgresFixture(t)
	runLastMember(t, f)
}

func TestServicePublishedTeamIsMine(t *testing.T) {
	t.Parallel()
	runPublishedTeamIsMine(t, newFixture(t, memoryStore))
}

func TestPostgresPublishedTeamIsMine(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublishedTeamIsMine(t, f)
}

func TestServiceOwnTeam(t *testing.T) {
	t.Parallel()
	runOwnTeam(t, newFixture(t, memoryStore))
}

func TestPostgresOwnTeam(t *testing.T) {
	f, _ := postgresFixture(t)
	runOwnTeam(t, f)
}

func TestServiceTeamResult(t *testing.T) {
	t.Parallel()
	runTeamResult(t, newFixture(t, memoryStore))
}

func TestPostgresTeamResult(t *testing.T) {
	f, _ := postgresFixture(t)
	runTeamResult(t, f)
}

func (f fixture) createMode(t *testing.T, in competition.CreateInput) competition.Competition {
	t.Helper()
	in.Name = "Hackathon"
	c, err := f.svc.Create(t.Context(), agcLeader, f.event.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f fixture) team(t *testing.T, id uuid.UUID, name string, tickets ...uuid.UUID) competition.Entrant {
	t.Helper()
	e, err := f.svc.AddTeam(t.Context(), agcLeader, id, name, tickets)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func ids(list ...uuid.UUID) []uuid.UUID { return list }

func memberTickets(e competition.Entrant) []uuid.UUID {
	out := make([]uuid.UUID, len(e.Members))
	for i, m := range e.Members {
		out[i] = m.TicketID
	}
	return out
}

// The mode says whom the Competition takes. It and the limits change while
// Entrants may still come, the mode only while there is none.
func runEntrantMode(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ada, linus := f.guest(t, "Ada", "Lovelace"), f.guest(t, "Linus", "Torvalds")
	update := func(id uuid.UUID, mode string, least, most int) (competition.Competition, error) {
		return f.svc.Update(ctx, agcLeader, id, competition.UpdateInput{EntrantMode: &mode, TeamMin: &least, TeamMax: &most})
	}

	c := f.create(t)
	if c.TeamMin != nil || c.TeamMax != nil {
		t.Fatalf("limits of nobody's asking: %+v", c)
	}
	if _, err := f.svc.AddTeam(ctx, agcLeader, c.ID, "Kediler", ids(ada.ID)); !errors.Is(err, competition.ErrEntrantMode) {
		t.Errorf("a team in a Competition of people: %v", err)
	}
	_, err := update(c.ID, "pairs", 0, 0)
	wantInvalidReason(t, err, competition.ErrEntrantModeInvalid)
	_, err = update(c.ID, competition.ModeTeam, 3, 2)
	wantInvalidReason(t, err, competition.ErrTeamSize)
	_, err = update(c.ID, competition.ModeTeam, -1, 2)
	wantInvalidReason(t, err, competition.ErrTeamSize)
	c, err = update(c.ID, competition.ModeTeam, 2, 3)
	if err != nil || c.EntrantMode != competition.ModeTeam || c.TeamMin == nil || *c.TeamMin != 2 || c.TeamMax == nil || *c.TeamMax != 3 {
		t.Fatalf("to teams: %+v %v", c, err)
	}
	history, err := f.svc.History(ctx, agcLeader, c.ID)
	if err != nil || !slices.Equal(history[0].Data.Fields, []string{"entrantMode", "teamMin", "teamMax"}) {
		t.Errorf("history %+v %v", history, err)
	}
	// One limit alone is checked against the other there already.
	one := 1
	_, err = f.svc.Update(ctx, agcLeader, c.ID, competition.UpdateInput{TeamMax: &one})
	wantInvalidReason(t, err, competition.ErrTeamSize)

	if _, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, ids(ada.ID)); !errors.Is(err, competition.ErrEntrantMode) {
		t.Errorf("a person in a Competition of teams: %v", err)
	}
	if _, err := f.svc.AddEntrantsFromAttendance(ctx, agcLeader, c.ID, competition.AttendanceAll); !errors.Is(err, competition.ErrEntrantMode) {
		t.Errorf("who came in a Competition of teams: %v", err)
	}
	team := f.team(t, c.ID, "Kediler", ada.ID)
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, team.ID, "Gelmedi"); err != nil {
		t.Fatal(err)
	}
	if _, err := update(c.ID, competition.ModeBoth, 2, 3); !errors.Is(err, competition.ErrEntrantsExist) {
		t.Errorf("the mode with a team that is out: %v", err)
	}
	if c, err = update(c.ID, competition.ModeTeam, 0, 5); err != nil || c.TeamMin != nil || *c.TeamMax != 5 {
		t.Errorf("limits with a team: %+v %v", c, err)
	}
	f.run(t, c)
	if _, err := update(c.ID, competition.ModeTeam, 0, 4); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("a limit while running: %v", err)
	}
	if _, err := update(c.ID, competition.ModeTeam, 0, 5); err != nil {
		t.Errorf("the same values while running: %v", err)
	}

	both := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeBoth})
	f.team(t, both.ID, "Kediler", ada.ID)
	if _, err := f.svc.AddEntrants(ctx, agcLeader, both.ID, ids(linus.ID)); err != nil {
		t.Errorf("a person beside a team: %v", err)
	}
}

// A team has a name of its own and Tickets nobody else has; who comes and
// goes stays in the history.
func runTeams(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ada, linus, grace := f.guest(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds"), f.guest(t, "Grace", "Hopper")
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeBoth})

	cats := f.team(t, c.ID, "  Kara   Kediler ", linus.ID, ada.ID)
	if cats.Kind != competition.KindTeam || cats.TeamName != "Kara Kediler" || cats.DisplayName != "Kara Kediler" ||
		!slices.Equal(memberTickets(cats), ids(linus.ID, ada.ID)) || cats.Members[1].DisplayName != "Ada Lovelace" {
		t.Fatalf("team %+v", cats)
	}
	for name, want := range map[string]competition.InvalidReason{
		" ":                      competition.ErrTeamNameRequired,
		strings.Repeat("ş", 101): competition.ErrTeamNameTooLong,
		"a\x00b":                 competition.ErrTeamNameInvalid,
	} {
		_, err := f.svc.AddTeam(ctx, agcLeader, c.ID, name, ids(grace.ID))
		wantInvalidReason(t, err, want)
	}
	_, err := f.svc.AddTeam(ctx, agcLeader, c.ID, "Boş", nil)
	wantInvalidReason(t, err, competition.ErrTicketListEmpty)
	if _, err := f.svc.AddTeam(ctx, agcLeader, c.ID, "kara kediler", ids(grace.ID)); !errors.Is(err, competition.ErrTeamNameTaken) {
		t.Errorf("the name twice: %v", err)
	}
	if _, err := f.svc.AddTeam(ctx, agcLeader, c.ID, "Köpekler", ids(grace.ID, ada.ID)); !errors.Is(err, competition.ErrTicketTaken) {
		t.Errorf("a Ticket in a second team: %v", err)
	}
	if _, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, ids(ada.ID)); !errors.Is(err, competition.ErrTicketTaken) {
		t.Errorf("a member on their own: %v", err)
	}
	dogs := f.team(t, c.ID, "Köpekler", grace.ID)

	change := func(id uuid.UUID, in competition.TeamInput) (competition.Entrant, error) {
		return f.svc.ChangeTeam(ctx, agcLeader, c.ID, id, in)
	}
	for _, tc := range []struct {
		in   competition.TeamInput
		want competition.InvalidReason
	}{
		{competition.TeamInput{RemoveTicketIDs: ids(ada.ID, linus.ID)}, competition.ErrTeamEmpty},
		{competition.TeamInput{RemoveTicketIDs: ids(grace.ID)}, competition.ErrTicketNotMember},
		{competition.TeamInput{RemoveTicketIDs: ids(ada.ID), AddTicketIDs: ids(ada.ID)}, competition.ErrDuplicateTicket},
		{competition.TeamInput{AddTicketIDs: ids(uuid.New())}, competition.ErrTicketInvalid},
		{competition.TeamInput{RemoveTicketIDs: ids(ada.ID), Reason: strings.Repeat("ş", 1001)}, competition.ErrReasonTooLong},
	} {
		_, err := change(cats.ID, tc.in)
		wantInvalidReason(t, err, tc.want)
	}
	if _, err := change(dogs.ID, competition.TeamInput{AddTicketIDs: ids(ada.ID)}); !errors.Is(err, competition.ErrTicketTaken) {
		t.Errorf("a member of another team: %v", err)
	}
	taken := "KARA KEDİLER"
	if _, err := change(dogs.ID, competition.TeamInput{Name: &cats.TeamName}); !errors.Is(err, competition.ErrTeamNameTaken) {
		t.Errorf("another team's name: %v", err)
	}
	if _, err := change(cats.ID, competition.TeamInput{Name: &taken}); err != nil {
		t.Errorf("its own name in capitals: %v", err)
	}
	// Refused all or none: nothing above moved a member.
	history, err := f.svc.History(ctx, agcLeader, c.ID)
	if err != nil || history[0].Kind != audit.EntrantRenamed || history[1].Kind != audit.Created {
		t.Fatalf("history %+v %v", history, err)
	}

	left, err := change(cats.ID, competition.TeamInput{RemoveTicketIDs: ids(ada.ID), Reason: " Takım değiştirdi "})
	if err != nil || !slices.Equal(memberTickets(left), ids(linus.ID)) {
		t.Fatalf("leave %+v %v", left, err)
	}
	f.run(t, c)
	name := "Köpekler ve Ada"
	joined, err := change(dogs.ID, competition.TeamInput{Name: &name, AddTicketIDs: ids(ada.ID)})
	if err != nil || joined.TeamName != name || !slices.Equal(memberTickets(joined), ids(grace.ID, ada.ID)) {
		t.Fatalf("join %+v %v", joined, err)
	}
	history, err = f.svc.History(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	find := func(kind audit.Kind, team uuid.UUID) *audit.Data {
		at := slices.IndexFunc(history, func(e competition.HistoryEvent) bool {
			return e.Kind == kind && e.Data.EntrantID != nil && *e.Data.EntrantID == team
		})
		if at < 0 {
			t.Fatalf("no %s of %s in %+v", kind, team, history)
		}
		return &history[at].Data
	}
	if d := find(audit.MemberLeft, cats.ID); d.TicketID == nil || *d.TicketID != ada.ID || d.Reason != "Takım değiştirdi" {
		t.Errorf("left %+v", d)
	}
	if d := find(audit.MemberJoined, dogs.ID); d.TicketID == nil || *d.TicketID != ada.ID || d.Reason != "" {
		t.Errorf("joined %+v", d)
	}
	if d := find(audit.EntrantRenamed, dogs.ID); d.TicketID != nil {
		t.Errorf("renamed %+v", d)
	}

	if _, err := f.svc.Close(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := change(dogs.ID, competition.TeamInput{RemoveTicketIDs: ids(ada.ID)}); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("a member once closed: %v", err)
	}
	if _, err := change(dogs.ID, competition.TeamInput{Name: &dogs.TeamName}); err != nil {
		t.Errorf("a name once closed: %v", err)
	}

	people := f.create(t)
	added, err := f.svc.AddEntrants(ctx, agcLeader, people.ID, ids(ada.ID))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.ChangeTeam(ctx, agcLeader, people.ID, added[0].ID, competition.TeamInput{Name: &name})
	wantInvalidReason(t, err, competition.ErrNotTeam)
	if _, err := change(added[0].ID, competition.TeamInput{Name: &name}); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("another Competition's Entrant: %v", err)
	}
	if _, err := f.svc.ChangeTeam(ctx, agcMember, c.ID, dogs.ID, competition.TeamInput{Name: &name}); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member of the club: %v", err)
	}
}

// The one member of a misspelled team goes to the right one: once the team is
// withdrawn, which then does not come back empty.
func runLastMember(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ayse, grace := f.guest(t, "Ayşe", "Işık"), f.guest(t, "Grace", "Hopper")
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	wrong, right := f.team(t, c.ID, "Kedler", ayse.ID), f.team(t, c.ID, "Kediler", grace.ID)
	out := competition.TeamInput{RemoveTicketIDs: ids(ayse.ID)}
	_, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, wrong.ID, out)
	wantInvalidReason(t, err, competition.ErrTeamEmpty)
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, wrong.ID, "Adı yanlış"); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, wrong.ID, out); err != nil || got.Members == nil || len(got.Members) != 0 {
		t.Fatalf("the last member of a withdrawn team: %+v %v", got, err)
	}
	got, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, right.ID, competition.TeamInput{AddTicketIDs: ids(ayse.ID)})
	if err != nil || !slices.Equal(memberTickets(got), ids(grace.ID, ayse.ID)) {
		t.Fatalf("into the right team: %+v %v", got, err)
	}
	_, err = f.svc.Reinstate(ctx, agcLeader, c.ID, wrong.ID, "Geri")
	wantInvalidReason(t, err, competition.ErrTeamEmpty)

	// One name in every case of a Turkish i.
	name := "KEDİLER"
	if _, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, wrong.ID, competition.TeamInput{Name: &name}); !errors.Is(err, competition.ErrTeamNameTaken) {
		t.Errorf("KEDİLER beside Kediler: %v", err)
	}
	if _, err := f.svc.AddTeam(ctx, agcLeader, c.ID, name, ids(f.guest(t, "Ada", "Lovelace").ID)); !errors.Is(err, competition.ErrTeamNameTaken) {
		t.Errorf("a new KEDİLER beside Kediler: %v", err)
	}
	if _, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, right.ID, competition.TeamInput{Name: &name}); err != nil {
		t.Errorf("its own name in capitals: %v", err)
	}
	// Another letter is another name.
	for _, name := range []string{"Şahin", "Sahin"} {
		f.team(t, c.ID, name, f.guest(t, "Alan", "Turing").ID)
	}
}

// A person's published place is their team's of that version, not the one of
// the team they joined after it.
func runPublishedTeamIsMine(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ada, linus, grace := f.registered(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds"), f.registered(t, "Grace", "Hopper")
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	a, b := f.team(t, c.ID, "A", ada.ID, linus.ID), f.team(t, c.ID, "B", grace.ID)
	for id, points := range map[uuid.UUID]float64{a.ID: 10, b.ID: 90} {
		if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: id, Points: pts(points)}); err != nil {
			t.Fatal(err)
		}
	}
	f.run(t, c)
	f.publish(t, c.ID, "")
	mine := func(owner *uuid.UUID, team uuid.UUID, rank int) {
		t.Helper()
		list, err := f.svc.Mine(ctx, authz.Principal{ID: owner.String()})
		if err != nil || len(list) != 1 || list[0].Entrant.ID != team {
			t.Fatalf("mine %+v %v", list, err)
		}
		if got := list[0].Result; (got == nil) != (rank == 0) || got != nil && got.Rank != rank {
			t.Errorf("result %+v, want rank %d", got, rank)
		}
	}
	mine(ada.OwnerID, a.ID, 2)
	if _, err := f.svc.Reopen(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	late := f.registered(t, "Alan", "Turing")
	if _, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, a.ID, competition.TeamInput{RemoveTicketIDs: ids(ada.ID)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, b.ID, competition.TeamInput{AddTicketIDs: ids(ada.ID, late.ID)}); err != nil {
		t.Fatal(err)
	}
	mine(ada.OwnerID, a.ID, 2)
	mine(linus.OwnerID, a.ID, 2)
	mine(grace.OwnerID, b.ID, 1)
	mine(late.OwnerID, b.ID, 0)
	f.publish(t, c.ID, "Takım düzeltildi")
	mine(ada.OwnerID, b.ID, 1)
	mine(late.OwnerID, b.ID, 1)
	// Out of the Competition, the published team is nobody's in this list.
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, b.ID, "Çekildi"); err != nil {
		t.Fatal(err)
	}
	if list, err := f.svc.Mine(ctx, authz.Principal{ID: ada.OwnerID.String()}); err != nil || len(list) != 0 {
		t.Errorf("a withdrawn team: %+v %v", list, err)
	}
}

// An organizer in a team neither scores nor changes it, and does not put
// themselves into one.
func runOwnTeam(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	organizer := f.registered(t, "Org", "Anizer")
	me := authz.Principal{ID: organizer.OwnerID.String(), Groups: agcLeader.Groups}
	ada, grace := f.guest(t, "Ada", "Lovelace"), f.guest(t, "Grace", "Hopper")
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	mine, other := f.team(t, c.ID, "Benim", organizer.ID, ada.ID), f.team(t, c.ID, "Öteki", grace.ID)
	name := "Yeni"
	if _, err := f.svc.SetScore(ctx, me, c.ID, competition.ScoreInput{EntrantID: mine.ID, Points: pts(10)}); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("scores their team: %v", err)
	}
	for what, in := range map[string]competition.TeamInput{
		"renames": {Name: &name}, "takes out": {RemoveTicketIDs: ids(ada.ID)}, "takes themselves out": {RemoveTicketIDs: ids(organizer.ID)},
	} {
		if _, err := f.svc.ChangeTeam(ctx, me, c.ID, mine.ID, in); !errors.Is(err, competition.ErrOwnEntrant) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, mine.ID, competition.TeamInput{RemoveTicketIDs: ids(organizer.ID)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ChangeTeam(ctx, me, c.ID, other.ID, competition.TeamInput{AddTicketIDs: ids(organizer.ID)}); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("joins a team: %v", err)
	}
	if _, err := f.svc.ChangeTeam(ctx, me, c.ID, other.ID, competition.TeamInput{Name: &name}); err != nil {
		t.Errorf("renames another team: %v", err)
	}
}

// A version keeps who was in the team with the names of the moment; the
// limits only warn; a member's name goes alone, for good.
func runTeamResult(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ada, linus, grace := f.guest(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds"), f.guest(t, "Grace", "Hopper")
	alan := f.guest(t, "Alan", "Turing")
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam, TeamMin: 2, TeamMax: 2})
	big, small := f.team(t, c.ID, "Üçlü", ada.ID, linus.ID, grace.ID), f.team(t, c.ID, "Tekli", alan.ID)
	for id, points := range map[uuid.UUID]float64{big.ID: 90, small.ID: 40} {
		if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: id, Points: pts(points)}); err != nil {
			t.Fatal(err)
		}
	}
	// An Award is the team's, beside its members in the row.
	f.ranged(t, c.ID, "Birincilik", 1, 1)
	f.run(t, c)
	before := f.preview(t, c.ID)
	if !slices.Equal(warned(before, competition.WarningTeamTooSmall), ids(small.ID)) || !slices.Equal(warned(before, competition.WarningTeamTooLarge), ids(big.ID)) {
		t.Errorf("warnings %+v", before.Warnings)
	}
	if _, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, big.ID, competition.TeamInput{RemoveTicketIDs: ids(grace.ID)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: before.BasedOn}); !errors.Is(err, competition.ErrResultChanged) {
		t.Errorf("a preview from before a member left: %v", err)
	}
	first := f.publish(t, c.ID, "")
	row := first.Rows[0]
	if row.TeamName != "Üçlü" || len(row.Awards) != 1 || row.Awards[0].Title != "Birincilik" || len(row.Members) != 2 || row.Members[0].TicketID != ada.ID || row.Members[0].DisplayName != "Ada Lovelace" ||
		row.Members[1].NameState != competition.NameShown || first.Rows[1].Members[0].DisplayName != "Alan Turing" {
		t.Fatalf("published %+v", first.Rows)
	}

	// Who is in the team is part of the result.
	if f.get(t, c.ID).UnpublishedChanges {
		t.Error("a change right after the publication")
	}
	if _, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, big.ID, competition.TeamInput{AddTicketIDs: ids(grace.ID)}); err == nil {
		t.Error("a member joins a closed Competition")
	}

	if err := f.svc.HideMemberName(ctx, agcLeader, c.ID, big.ID, alan.ID, "İtiraz"); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("another team's member: %v", err)
	}
	for range 2 { // the second time changes nothing
		if err := f.svc.HideMemberName(ctx, agcLeader, c.ID, big.ID, ada.ID, "İtiraz"); err != nil {
			t.Fatal(err)
		}
	}
	row = f.result(t, c.ID, 1).Rows[0]
	if row.NameState != competition.NameShown || row.TeamName != "Üçlü" || row.Members[0].NameState != competition.NameHidden ||
		row.Members[0].DisplayName != competition.HiddenDisplayName || row.Members[1].DisplayName != "Linus Torvalds" {
		t.Errorf("one member hidden: %+v", row)
	}
	if preview := f.preview(t, c.ID); !preview.NothingToPublish || preview.Rows[0].Members[0].DisplayName != competition.HiddenDisplayName {
		t.Errorf("a hidden member is a change: %+v", preview)
	}
	history, err := f.svc.History(ctx, agcLeader, c.ID)
	if err != nil || history[0].Kind != audit.NameHidden || history[0].Data.TicketID == nil || *history[0].Data.TicketID != ada.ID ||
		history[1].Kind == audit.NameHidden {
		t.Errorf("history %+v %v", history, err)
	}
	entrants, err := f.svc.Entrants(ctx, agcLeader, c.ID)
	if err != nil || !entrants[0].Members[0].NameHidden || entrants[0].Members[1].NameHidden || entrants[0].NameHidden {
		t.Errorf("entrants %+v %v", entrants, err)
	}

	if err := f.svc.HideName(ctx, agcLeader, c.ID, small.ID, "İtiraz"); err != nil {
		t.Fatal(err)
	}
	row = f.result(t, c.ID, 1).Rows[1]
	if row.TeamName != "" || row.DisplayName != competition.HiddenDisplayName || row.Members[0].DisplayName != "Alan Turing" {
		t.Errorf("a team's own name hidden: %+v", row)
	}

	// A member whose deletion is asked for goes; their team's name stays.
	if _, err := f.users.RequestDeletion(ctx, *linus.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	row = f.result(t, c.ID, 1).Rows[0]
	if row.TeamName != "Üçlü" || row.NameState != competition.NameShown || row.Members[1].NameState != competition.NameErased ||
		row.Members[1].DisplayName != user.DeletedDisplayName {
		t.Errorf("a member being deleted: %+v", row)
	}
	if f.get(t, c.ID).UnpublishedChanges {
		t.Error("an erased member is an unpublished change")
	}
}

// Account erasure takes the member's name out of every version in the
// database, and leaves the team its name.
func TestPostgresAnonymizationErasesATeamMembersName(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	ada, grace := f.registered(t, "Ada", "Lovelace"), f.guest(t, "Grace", "Hopper")
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	team := f.team(t, c.ID, "Kediler", ada.ID, grace.ID)
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: team.ID, Points: pts(80)}); err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	f.publish(t, c.ID, "")
	users := user.NewPostgresStore(pool)
	if _, err := users.RequestDeletion(ctx, *ada.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, *ada.OwnerID, time.Now().UTC(), nil); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	var erased, shown int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE name_state = 'erased' AND display_name IS NULL AND ticket_id = $1),
		count(*) FILTER (WHERE display_name = 'Grace Hopper') FROM competition_result_members`, ada.ID).Scan(&erased, &shown); err != nil || erased != 1 || shown != 1 {
		t.Errorf("erased %d, shown %d, %v", erased, shown, err)
	}
	if row := f.result(t, c.ID, 1).Rows[0]; row.TeamName != "Kediler" || row.DisplayName != "Kediler" || row.Members[0].DisplayName != user.DeletedDisplayName {
		t.Errorf("row %+v", row)
	}
}

// Two requests that put one Ticket into two teams at once: one is written.
func TestPostgresConcurrentTeamsOneWins(t *testing.T) {
	f, _ := postgresFixture(t)
	ada := f.guest(t, "Ada", "Lovelace")
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	done := make(chan error)
	for _, name := range []string{"Kediler", "Köpekler"} {
		go func() {
			_, err := f.svc.AddTeam(t.Context(), agcLeader, c.ID, name, ids(ada.ID))
			done <- err
		}()
	}
	a, b := <-done, <-done
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), competition.ErrTicketTaken) {
		t.Errorf("both: %v, %v", a, b)
	}
}
