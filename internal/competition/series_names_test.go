package competition_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestServiceSeriesHiddenNames(t *testing.T) {
	t.Parallel()
	runSeriesHiddenNames(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesHiddenNames(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesHiddenNames(t, f)
}

// publicSeriesTable is the public table of the Series agc as "rank name total
// rounds", and publicResult a Competition's public result as "rank name".
func publicSeriesTable(t *testing.T, public *competition.Public) []string {
	t.Helper()
	board, err := public.SeriesLeaderboard(t.Context(), "agc", competition.LeaderboardFilter{})
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, r := range board.Rows {
		out = append(out, fmt.Sprintf("%d %s %s %d", r.Rank, r.DisplayName, r.Total, r.Rounds))
	}
	return out
}

func publicResult(t *testing.T, public *competition.Public, slug string) []string {
	t.Helper()
	got, err := public.Result(t.Context(), slug)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, r := range got.Rows {
		out = append(out, fmt.Sprintf("%d %s", r.Rank, r.DisplayName))
	}
	return out
}

// A person objects once: every public result of the Series and its table hide
// the name, those published before and after, and the person stays one row
// with their total. The organizers see the name, marked. Showing it again
// brings it back everywhere but where it was taken off one result.
func runSeriesHiddenNames(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	public := f.public()
	f.store = public.Watch(f.store)
	f = f.withTeams()
	sr := f.series(t)
	if _, err := f.svc.UpdateSeries(ctx, agcLeader, sr.ID, competition.SeriesInput{Public: new(true)}); err != nil {
		t.Fatal(err)
	}
	ada, linus := f.person(t, "Ada", "Lovelace"), f.person(t, "Linus", "Torvalds")
	grace, graceAgain := player{first: "Grace", last: "Hopper", email: "grace@example.test"}, player{first: "Grace B.", last: "Hopper", email: " Grace@Example.TEST"}
	one, first := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{ada, 50}, weekScore{grace, 40}, weekScore{linus, 30})
	two, _ := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-08T18:00:00")}, weekScore{ada, 5}, weekScore{graceAgain, 4}, weekScore{linus, 3})
	table := func(what string, want ...string) {
		t.Helper()
		wantBoard(t, what, publicSeriesTable(t, public), want...)
	}
	result := func(what, slug string, want ...string) {
		t.Helper()
		wantBoard(t, what, publicResult(t, public, slug), want...)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	table("before", "1 Ada Lovelace 55 2", "2 Grace B. Hopper 44 2", "3 Linus Torvalds 33 2")

	must(f.svc.HideSeriesName(ctx, agcLeader, sr.ID, first[1].ID))
	table("a guest hidden", "1 Ada Lovelace 55 2", "2 Gizli yarışmacı 44 2", "3 Linus Torvalds 33 2")
	result("the first week", one.Slug, "1 Ada Lovelace", "2 Gizli yarışmacı", "3 Linus Torvalds")
	result("the second week", two.Slug, "1 Ada Lovelace", "2 Gizli yarışmacı", "3 Linus Torvalds")

	// Two hidden people are two rows, and a week to come hides both.
	must(f.svc.HideSeriesName(ctx, agcLeader, sr.ID, first[2].ID))
	three, third := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-15T18:00:00")}, weekScore{linus, 20}, weekScore{ada, 10}, weekScore{grace, 1})
	result("a week published later", three.Slug, "1 Gizli yarışmacı", "2 Ada Lovelace", "3 Gizli yarışmacı")
	table("two hidden", "1 Ada Lovelace 65 3", "2 Gizli yarışmacı 53 3", "3 Gizli yarışmacı 45 3")

	board, got := f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "the organizers' table", got, "1 Ada Lovelace 65 3", "2 Linus Torvalds 53 3", "3 Grace Hopper 45 3")
	for i, want := range []competition.SeriesRow{{EntrantID: third[1].ID}, {EntrantID: third[0].ID, NameHiddenInSeries: true}, {EntrantID: third[2].ID, NameHiddenInSeries: true}} {
		if r := board.Rows[i]; r.EntrantID != want.EntrantID || r.NameHiddenInSeries != want.NameHiddenInSeries || r.NameState != competition.NameShown {
			t.Errorf("row %d of the organizers' table: %+v", i, r)
		}
	}
	inside, err := f.svc.Result(ctx, agcLeader, one.ID, 1)
	must(err)
	preview, err := f.svc.PreviewResult(ctx, agcLeader, one.ID)
	must(err)
	for what, rows := range map[string][]competition.ResultRow{"result": inside.Rows, "preview": preview.Rows} {
		if rows[0].NameHiddenInSeries || !rows[1].NameHiddenInSeries || rows[1].DisplayName != "Grace Hopper" || rows[1].NameState != competition.NameShown {
			t.Errorf("the organizers' %s: %+v", what, rows)
		}
	}
	entrants, err := f.svc.Entrants(ctx, agcLeader, two.ID)
	must(err)
	for _, e := range entrants {
		if e.NameHiddenInSeries != (e.DisplayName != "Ada Lovelace") || e.NameHidden {
			t.Errorf("entrant %+v", e)
		}
	}

	// Taken off one result as well: still one row, and still off it after
	// the Series shows the name again.
	must(f.svc.HideName(ctx, agcLeader, one.ID, first[2].ID, "İtiraz"))
	table("hidden both ways", "1 Ada Lovelace 65 3", "2 Gizli yarışmacı 53 3", "3 Gizli yarışmacı 45 3")
	if _, got := f.board(t, sr.ID, competition.LeaderboardFilter{}); got[1] != "2 Linus Torvalds 53 3" {
		t.Errorf("the organizers' row, hidden both ways: %v", got)
	}
	must(f.svc.ShowSeriesName(ctx, agcLeader, sr.ID, third[0].ID))
	table("shown again", "1 Ada Lovelace 65 3", "2 Gizli yarışmacı 45 3", "3 Gizli yarışmacı 30 1", "4 Linus Torvalds 23 2")
	result("shown again", three.Slug, "1 Linus Torvalds", "2 Ada Lovelace", "3 Gizli yarışmacı")

	// Saying it twice is one row in the record, which names nobody.
	must(f.svc.ShowSeriesName(ctx, agcLeader, sr.ID, first[2].ID))
	must(f.svc.HideSeriesName(ctx, agcLeader, sr.ID, third[2].ID))
	history, err := f.svc.SeriesHistory(ctx, agcLeader, sr.ID)
	must(err)
	kinds := []string{}
	for _, h := range history {
		if h.Kind == audit.NameHidden || h.Kind == audit.NameShown {
			kinds = append(kinds, fmt.Sprintf("%s %s", h.Kind, h.Data.EntrantID))
		}
		if h.Data.Reason != "" {
			t.Errorf("a reason in the record: %+v", h)
		}
	}
	if want := []string{"name_shown " + third[0].ID.String(), "name_hidden " + first[2].ID.String(), "name_hidden " + first[1].ID.String()}; !slices.Equal(kinds, want) {
		t.Errorf("record %v, want %v", kinds, want)
	}

	// The name stays hidden in a Competition that leaves the Series, one that
	// came into it after its publication included.
	four, _ := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-22T18:00:00")}, weekScore{ada, 1})
	_, err = f.svc.SetSeries(ctx, agcLeader, four.ID, nil)
	must(err)
	_, err = f.svc.SetSeries(ctx, agcLeader, two.ID, nil)
	must(err)
	result("out of the series", two.Slug, "1 Ada Lovelace", "2 Gizli yarışmacı", "3 Linus Torvalds")
	table("without the round", "1 Ada Lovelace 60 2", "2 Gizli yarışmacı 41 2", "3 Gizli yarışmacı 30 1", "4 Linus Torvalds 20 1")
	must(f.svc.HideSeriesName(ctx, agcLeader, sr.ID, first[0].ID))
	_, err = f.svc.SetSeries(ctx, agcLeader, four.ID, &sr.ID)
	must(err)
	result("into the series", four.Slug, "1 Gizli yarışmacı")
	_, err = f.svc.SetSeries(ctx, agcLeader, four.ID, nil)
	must(err)
	result("in and out", four.Slug, "1 Gizli yarışmacı")

	// Who may, and whom.
	weblab := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	if err := f.svc.HideSeriesName(ctx, weblab, sr.ID, first[0].ID); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("another team's leader: %v", err)
	}
	if err := f.svc.ShowSeriesName(ctx, weblab, sr.ID, first[0].ID); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("another team's leader, showing: %v", err)
	}
	// A member publishes the results by the Team's setting, but neither hides
	// a name nor shows one.
	if err := f.svc.HideSeriesName(ctx, agcMember, sr.ID, first[0].ID); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member: %v", err)
	}
	if err := f.svc.ShowSeriesName(ctx, agcMember, sr.ID, first[0].ID); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member, showing: %v", err)
	}
	for p, want := range map[*authz.Principal]bool{&agcLeader: true, &agcMember: false} {
		if got, err := f.svc.GetSeries(ctx, *p, sr.ID); err != nil || !got.Can.Attach || got.Can.HideNames != want {
			t.Errorf("can of %v: %+v %v, want hideNames %t", p.Groups, got.Can, err, want)
		}
	}
	if err := f.svc.HideSeriesName(ctx, agcLeader, sr.ID, uuid.New()); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("nobody's entrant: %v", err)
	}
	if err := f.svc.HideSeriesName(ctx, agcLeader, uuid.New(), first[0].ID); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("an unknown series: %v", err)
	}
	_, strangers := f.week(t, sr.ID, event.Event{}, weekScore{player{first: "Adsız", last: "Misafir"}, 1})
	err = f.svc.HideSeriesName(ctx, agcLeader, sr.ID, strangers[0].ID)
	wantInvalidReason(t, err, competition.ErrPersonUnknown)
	if err := f.svc.ShowSeriesName(ctx, agcLeader, sr.ID, strangers[0].ID); err != nil {
		t.Errorf("showing a name nobody hid: %v", err)
	}
	// An objection does not wait for an archived Series.
	must(f.svc.ArchiveSeries(ctx, agcLeader, sr.ID))
	must(f.svc.ShowSeriesName(ctx, agcLeader, sr.ID, first[0].ID))
	result("shown while the series is archived", one.Slug, "1 Ada Lovelace", "2 Gizli yarışmacı", "3 Gizli yarışmacı")
}

// linkTicket gives the guest Ticket of an Entrant to an account, as linking a
// guest's Tickets does; the e-mail stays on it.
func linkTicket(t *testing.T, pool *pgxpool.Pool, entrant, owner uuid.UUID) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `
		UPDATE tickets SET owner_id = $2, owner_link_source = 'bulk', owner_linked_at = now()
		WHERE id = (SELECT ticket_id FROM competition_entrant_members WHERE entrant_id = $1)`, entrant, owner)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("linking: %v", err)
	}
}

// teamWeek is a published round of the Series with one team, 5 points, of the
// people the tickets name.
func (f fixture) teamWeek(t *testing.T, seriesID uuid.UUID, start *time.Time, name string, tickets ...ticket.Ticket) competition.Competition {
	t.Helper()
	ctx := t.Context()
	ev := f.publishedEvent(t, "AGC", start)
	c, err := f.svc.CreateInSeries(ctx, ykMember, seriesID, ev.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(ctx, ykMember, c.ID, competition.UpdateInput{EntrantMode: new(competition.ModeTeam)}); err != nil {
		t.Fatal(err)
	}
	var members []uuid.UUID
	for _, tk := range tickets {
		tk.EventID = ev.ID
		made, err := f.tickets.Create(ctx, tk)
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, made.ID)
	}
	squad, err := f.svc.AddTeam(ctx, ykMember, c.ID, name, members)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, ykMember, c.ID, competition.ScoreInput{EntrantID: squad.ID, Points: pts(5)}); err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	f.publish(t, c.ID, "")
	return c
}

func TestServiceSeriesRowKind(t *testing.T) {
	t.Parallel()
	runSeriesRowKind(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesRowKind(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesRowKind(t, f)
}

// A row of the Series' table says whether it is a person's or a team's.
func runSeriesRowKind(t *testing.T, f fixture) {
	t.Helper()
	f = f.withTeams()
	sr := f.series(t)
	ada := f.person(t, "Ada", "Lovelace")
	f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{ada, 7})
	f.teamWeek(t, sr.ID, istanbulTime(t, "2026-10-08T18:00:00"), "Kediler", ticket.Ticket{TicketType: ticket.Registered, OwnerID: ada.owner})
	board, got := f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "a person and a team", got, "1 Ada Lovelace 7 1", "2 Kediler 5 1")
	if a, b := board.Rows[0].Kind, board.Rows[1].Kind; a != competition.KindIndividual || b != competition.KindTeam {
		t.Errorf("kinds %q and %q", a, b)
	}
}

func TestServiceSeriesHiddenTeamMember(t *testing.T) {
	t.Parallel()
	runSeriesHiddenTeamMember(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesHiddenTeamMember(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesHiddenTeamMember(t, f)
}

// A person hidden in the Series is hidden among a team's members in its public
// results too, published before or after, by their account or their e-mail. The
// team and its other members are shown, and the organizers see every name.
func runSeriesHiddenTeamMember(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	public := f.public()
	f.store = public.Watch(f.store)
	f = f.withTeams()
	sr := f.series(t)
	ada := f.person(t, "Ada", "Lovelace")
	grace := player{first: "Grace", last: "Hopper", email: "grace@example.test"}
	_, alone := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{ada, 5}, weekScore{grace, 4})

	c := f.teamWeek(t, sr.ID, istanbulTime(t, "2026-10-08T18:00:00"), "Kediler",
		ticket.Ticket{TicketType: ticket.Registered, OwnerID: ada.owner},
		ticket.Ticket{TicketType: ticket.Guest, GuestFirstName: "Grace", GuestLastName: "Hopper", GuestEmail: " Grace@Example.TEST"},
		ticket.Ticket{TicketType: ticket.Guest, GuestFirstName: "Alan", GuestLastName: "Turing"},
	)

	shown := func(what string, want ...string) {
		t.Helper()
		got, err := public.Result(ctx, c.Slug)
		if err != nil {
			t.Fatal(err)
		}
		row := got.Rows[0]
		slices.Sort(row.Members)
		slices.Sort(want)
		if row.DisplayName != "Kediler" || row.TeamName != "Kediler" || !slices.Equal(row.Members, want) {
			t.Errorf("%s: %+v, want %v", what, row, want)
		}
	}
	shown("before", "Ada Lovelace", "Grace Hopper", "Alan Turing")
	for _, e := range alone {
		if err := f.svc.HideSeriesName(ctx, agcLeader, sr.ID, e.ID); err != nil {
			t.Fatal(err)
		}
	}
	shown("both hidden", competition.HiddenDisplayName, competition.HiddenDisplayName, "Alan Turing")
	for _, m := range f.result(t, c.ID, 1).Rows[0].Members {
		if m.NameState != competition.NameShown || m.DisplayName == competition.HiddenDisplayName {
			t.Errorf("the organizers' member %+v", m)
		}
	}
	if err := f.svc.ShowSeriesName(ctx, agcLeader, sr.ID, alone[1].ID); err != nil {
		t.Fatal(err)
	}
	shown("one shown again", competition.HiddenDisplayName, "Grace Hopper", "Alan Turing")
}

// A guest whose Ticket is linked to their account is one person with it: the
// name hidden for the guest is hidden for the account, and shown again for
// both.
func TestPostgresSeriesHiddenNameOfALinkedGuest(t *testing.T) {
	f, pool := postgresFixture(t)
	f = f.withTeams()
	ctx := t.Context()
	sr := f.series(t)
	account := f.person(t, "Grace", "Hopper")
	guest := player{first: "Grace", last: "Hopper", email: "grace@example.test"}
	_, first := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{guest, 40})
	_, second := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-08T18:00:00")}, weekScore{account, 4})
	_, third := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-15T18:00:00")}, weekScore{guest, 1})
	hidden := func(what string, want ...bool) {
		t.Helper()
		for i, e := range []competition.Entrant{first[0], second[0], third[0]} {
			got, err := f.svc.Entrants(ctx, agcLeader, e.CompetitionID)
			if err != nil || got[0].NameHiddenInSeries != want[i] {
				t.Errorf("%s, week %d: %+v %v", what, i+1, got, err)
			}
		}
	}
	if err := f.svc.HideSeriesName(ctx, agcLeader, sr.ID, first[0].ID); err != nil {
		t.Fatal(err)
	}
	hidden("the guest", true, false, true)
	linkTicket(t, pool, first[0].ID, *account.owner)
	hidden("linked", true, true, true)
	if err := f.svc.ShowSeriesName(ctx, agcLeader, sr.ID, third[0].ID); err != nil {
		t.Fatal(err)
	}
	hidden("shown again", false, false, false)
	if err := f.svc.HideSeriesName(ctx, agcLeader, sr.ID, second[0].ID); err != nil {
		t.Fatal(err)
	}
	hidden("the account", true, true, true)
}

// The mark goes on with the person when the Ticket it was first put on no
// longer names them, and names nobody once their account is gone.
func TestPostgresSeriesHiddenNameOutlivesItsTicket(t *testing.T) {
	f, pool := postgresFixture(t)
	f = f.withTeams()
	ctx := t.Context()
	sr := f.series(t)
	public := f.public()
	ada := f.person(t, "Ada", "Lovelace")
	guest := player{first: "Grace", last: "Hopper", email: "grace@example.test"}
	_, first := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{guest, 40}, weekScore{ada, 30})
	for _, e := range first {
		if err := f.svc.HideSeriesName(ctx, agcLeader, sr.ID, e.ID); err != nil {
			t.Fatal(err)
		}
	}
	two, _ := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-08T18:00:00")}, weekScore{guest, 4}, weekScore{ada, 3})
	// The retention sweep empties a guest's Ticket.
	if _, err := pool.Exec(ctx, `
		UPDATE tickets SET guest_first_name = '', guest_last_name = '', guest_email = ''
		WHERE id = (SELECT ticket_id FROM competition_entrant_members WHERE entrant_id = $1)`, first[0].ID); err != nil {
		t.Fatal(err)
	}
	wantBoard(t, "the first ticket emptied", publicResult(t, public, two.Slug), "1 Gizli yarışmacı", "2 Gizli yarışmacı")

	if _, err := f.users.RequestDeletion(ctx, *ada.owner, nil); err != nil {
		t.Fatal(err)
	}
	if err := user.NewPostgresStore(pool).AnonymizeAccount(ctx, *ada.owner, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	public.Forget()
	wantBoard(t, "the account erased", publicResult(t, public, two.Slug), "1 Gizli yarışmacı", "2 Silinmiş kullanıcı")
	history, err := f.svc.SeriesHistory(ctx, agcLeader, sr.ID)
	if err != nil || strings.Contains(fmt.Sprintf("%+v", history), ada.owner.String()) {
		t.Errorf("the record names the account: %+v %v", history, err)
	}
}
