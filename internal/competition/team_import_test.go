package competition_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func TestServiceTeamImport(t *testing.T) {
	t.Parallel()
	runTeamImport(t, newFixture(t, memoryStore))
}

func TestPostgresTeamImport(t *testing.T) {
	f, _ := postgresFixture(t)
	runTeamImport(t, f)
}

// A list makes whole teams or nothing; a dry run says which rows stop it. No
// answer repeats an e-mail.
func runTeamImport(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ada, linus, grace, alan := f.guest(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds"), f.guest(t, "Grace", "Hopper"), f.guest(t, "Alan", "Turing")
	owner, err := f.users.Get(ctx, *linus.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	owner.SchoolEmail = uuid.NewString() + "@std.example.test"
	if _, _, err := f.users.Upsert(ctx, owner); err != nil {
		t.Fatal(err)
	}
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	f.team(t, c.ID, "Eski", alan.ID)
	before, err := f.svc.Entrants(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}

	bad := strings.Join([]string{
		"Takım Adı;E-posta;Not",
		"Kediler;" + strings.ToUpper(ada.GuestEmail) + ";kaptan",
		"KEDİLER;" + owner.SchoolEmail,
		"Kediler;kimse@example.test",
		";" + grace.GuestEmail,
		"ESKI;" + grace.GuestEmail,
		"Köpekler;" + alan.GuestEmail,
		"Köpekler;" + ada.GuestEmail,
		"Köpekler;",
	}, "\r\n")
	preview, err := f.svc.ImportTeams(ctx, agcLeader, c.ID, bad, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []competition.TeamImportError{
		{Line: 4, Code: "ticket_invalid"}, {Line: 5, Code: "team_name_required"}, {Line: 6, Code: "team_name_taken"},
		{Line: 7, Code: "ticket_taken"}, {Line: 8, Code: "duplicate_ticket"}, {Line: 9, Code: "ticket_invalid"},
	}
	if !preview.DryRun || !slices.Equal(preview.Errors, want) {
		t.Errorf("errors %+v", preview.Errors)
	}
	if len(preview.Teams) != 1 || preview.Teams[0].TeamName != "Kediler" || preview.Teams[0].EntrantID != nil ||
		!slices.Equal(preview.Teams[0].Members, []competition.ImportedMember{
			{Line: 2, TicketID: ada.ID, DisplayName: "Ada Lovelace"}, {Line: 3, TicketID: linus.ID, DisplayName: "Linus Torvalds"},
		}) {
		t.Errorf("teams %+v", preview.Teams)
	}
	if raw, err := json.Marshal(preview); err != nil || strings.Contains(string(raw), "@") {
		t.Errorf("an e-mail in the answer: %s %v", raw, err)
	}
	_, err = f.svc.ImportTeams(ctx, agcLeader, c.ID, bad, false)
	var refused *competition.TeamImportRefusedError
	if !errors.As(err, &refused) || !slices.Equal(refused.Rows, want) || strings.Contains(err.Error(), "@") {
		t.Errorf("written with bad rows: %v", err)
	}
	if after, err := f.svc.Entrants(ctx, agcLeader, c.ID); err != nil || len(after) != len(before) {
		t.Errorf("a refused list wrote: %+v %v", after, err)
	}

	good := "ticketId,takım,eposta\n" + ada.ID.String() + ",Kediler,x\n" + grace.ID.String() + ",Köpekler,\n" + linus.ID.String() + ",Kediler,"
	made, err := f.svc.ImportTeams(ctx, agcLeader, c.ID, good, false)
	if err != nil || made.DryRun || len(made.Errors) != 0 || len(made.Teams) != 2 {
		t.Fatalf("import %+v %v", made, err)
	}
	after, err := f.svc.Entrants(ctx, agcLeader, c.ID)
	if err != nil || len(after) != 3 || made.Teams[0].EntrantID == nil || after[1].ID != *made.Teams[0].EntrantID || after[1].TeamName != "Kediler" ||
		!slices.Equal(memberTickets(after[1]), ids(ada.ID, linus.ID)) || !slices.Equal(memberTickets(after[2]), ids(grace.ID)) {
		t.Errorf("entrants %+v %v", after, err)
	}

	for text, want := range map[string]error{
		"takim,ad\nKediler,Ada":  competition.ErrImportColumns,
		"eposta\na@example.test": competition.ErrImportColumns,
		"takim,ticketId":         ticket.ErrImportEmpty,
		" \n":                    ticket.ErrImportEmpty,
	} {
		if _, err := f.svc.ImportTeams(ctx, agcLeader, c.ID, text, true); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", text, err, want)
		}
	}
	if _, err := f.svc.ImportTeams(ctx, agcMember, c.ID, good, true); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member: %v", err)
	}
	if _, err := f.svc.ImportTeams(ctx, agcLeader, f.create(t).ID, good, true); !errors.Is(err, competition.ErrEntrantMode) {
		t.Errorf("a Competition of people: %v", err)
	}
	if _, err := f.svc.ImportTeams(ctx, agcLeader, uuid.New(), good, true); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("no Competition: %v", err)
	}

	// An address with two Tickets is nobody's in particular.
	twin, err := f.tickets.Create(ctx, ticket.Ticket{EventID: f.event.ID, TicketType: ticket.Guest, GuestFirstName: "Linus", GuestLastName: "T", GuestEmail: owner.Email})
	if err != nil {
		t.Fatal(err)
	}
	empty := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	preview, err = f.svc.ImportTeams(ctx, agcLeader, empty.ID, "team\temail\nKediler\t"+owner.Email, true)
	if err != nil || len(preview.Errors) != 1 || preview.Errors[0].Code != "email_ambiguous" {
		t.Errorf("two Tickets, one of them %s: %+v %v", twin.ID, preview, err)
	}
}
