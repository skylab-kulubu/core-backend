package competition_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

const holdEntrant = `SELECT 1 FROM competition_entrants WHERE id = $1 FOR UPDATE`

// aboutSubmissions are the history's rows of submissions as p reads it, and
// how many others there are.
func (h handingIn) aboutSubmissions(t *testing.T, p authz.Principal) (kinds []audit.Kind, others int) {
	t.Helper()
	history, err := h.svc.History(t.Context(), p, h.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range history {
		if slices.Contains([]audit.Kind{audit.SubmissionSent, audit.SubmissionStatus, audit.SubmissionRemoved}, record.Kind) {
			kinds = append(kinds, record.Kind)
		} else {
			others++
		}
	}
	return kinds, others
}

// Two organizers decide on what they both read as pending: the second learns
// of the first's decision, whose reason stays.
func TestPostgresTwoOrganizersDecideAtOnce(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ada := h.people["Ada"]
	sub := h.sent(t, ada, link("https://example.com/1"))
	decide := func(p authz.Principal, status, reason, basedOn string) error {
		_, err := h.subs.SetStatus(t.Context(), p, h.id, h.first, sub.ID, competition.SubmissionStatusInput{Status: status, Reason: reason, BasedOnStatus: basedOn})
		return err
	}
	const reason = "Oyun açılmıyor"
	first, second := inTurn(t, h.pool, holdCompetition, h.id, func() error {
		return decide(agcLeader, competition.SubmissionRejected, reason, competition.SubmissionPending)
	}, func() error {
		return decide(ykMember, competition.SubmissionAccepted, "", competition.SubmissionPending)
	})
	if first != nil {
		t.Fatalf("the first: %v", first)
	}
	if want := (competition.SubmissionChanged{Version: 1, Status: competition.SubmissionRejected}); !errors.Is(second, want) || !errors.Is(second, competition.ErrSubmissionChanged) {
		t.Errorf("the second: %v, want %+v", second, want)
	}
	is := func(status, reason string, decisions int) {
		t.Helper()
		if got := h.mine(t, ada).Submissions[0]; got.Status != status || got.StatusReason != reason {
			t.Errorf("it is %s %q, want %s %q", got.Status, got.StatusReason, status, reason)
		}
		if kinds, _ := h.aboutSubmissions(t, ykMember); len(kinds) != decisions {
			t.Errorf("%d decisions in the history, want %d", len(kinds), decisions)
		}
	}
	is(competition.SubmissionRejected, reason, 1)
	// The first's again, its answer lost.
	if err := decide(agcLeader, competition.SubmissionRejected, reason, competition.SubmissionPending); err != nil {
		t.Errorf("the same again: %v", err)
	}
	if err := decide(ykMember, competition.SubmissionRejected, "Başka neden", competition.SubmissionPending); !errors.Is(err, competition.ErrSubmissionChanged) {
		t.Errorf("another reason on what was read as pending: %v", err)
	}
	if err := decide(ykMember, competition.SubmissionAccepted, "", "won"); !errors.Is(err, competition.ErrSubmissionStatus) {
		t.Errorf("based on no status: %v", err)
	}
	is(competition.SubmissionRejected, reason, 1)
	if err := decide(ykMember, competition.SubmissionAccepted, "", competition.SubmissionRejected); err != nil {
		t.Errorf("based on what it is: %v", err)
	}
	is(competition.SubmissionAccepted, "", 2)
	if err := decide(agcLeader, competition.SubmissionPending, "", ""); err != nil {
		t.Errorf("based on nothing: %v", err)
	}
	is(competition.SubmissionPending, "", 3)
}

// An organizer sends for an Entrant over the version they read: not over one
// the Entrant sent meanwhile, which would no longer count.
func TestPostgresAnOrganizerSendsOverWhatTheyRead(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ada := h.people["Ada"]
	send := func(name, address string, basedOn *int) (competition.StageSubmission, bool, error) {
		in, entrant := link(address), h.entrants[name]
		in.EntrantID, in.BasedOnVersion = &entrant, basedOn
		return h.submit(agcLeader, in)
	}
	h.sent(t, ada, link("https://example.com/1"))
	adas, organizers := inTurn(t, h.pool, holdEntrant, h.entrants["Ada"], func() error {
		_, _, err := h.submit(ada, link("https://example.com/2"))
		return err
	}, func() error {
		_, _, err := send("Ada", "https://example.com/old", new(1))
		return err
	})
	if adas != nil {
		t.Fatalf("Ada's: %v", adas)
	}
	if want := (competition.SubmissionChanged{Version: 2, Status: competition.SubmissionPending}); !errors.Is(organizers, want) {
		t.Errorf("the organizer's: %v, want %+v", organizers, want)
	}
	if mine := h.mine(t, ada).Submissions; len(mine) != 2 || mine[0].Links[0] != "https://example.com/2" {
		t.Errorf("Ada's versions: %+v", mine)
	}
	for _, again := range []bool{false, true} {
		if sub, created, err := send("Ada", "https://example.com/3", new(2)); err != nil || sub.Version != 3 || created == again {
			t.Errorf("over the last one (again %v): %+v, %v, %v", again, sub, created, err)
		}
	}
	if sub, _, err := send("Ada", "https://example.com/4", nil); err != nil || sub.Version != 4 {
		t.Errorf("over whatever there is: %+v, %v", sub, err)
	}
	if _, _, err := send("Grace", "https://example.com/g", new(1)); !errors.Is(err, competition.SubmissionChanged{}) {
		t.Errorf("over one that is not there: %v", err)
	}
	if sub, _, err := send("Grace", "https://example.com/g", new(0)); err != nil || sub.Version != 1 {
		t.Errorf("over none: %+v, %v", sub, err)
	}
}

// Who edits the Competition and competes in it reads nothing about the
// submissions in its history either, only the rest of it.
func TestPostgresACompetitorsHistoryTellsNoSubmission(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ctx := t.Context()
	in, ada := link("https://example.com/1"), h.entrants["Ada"]
	in.EntrantID = &ada
	sub := h.sent(t, ykMember, in)
	if _, err := h.subs.SetStatus(ctx, ykMember, h.id, h.first, sub.ID, competition.SubmissionStatusInput{Status: competition.SubmissionRejected, Reason: "Oyun açılmıyor"}); err != nil {
		t.Fatal(err)
	}
	if err := h.remove(ykMember, sub); err != nil {
		t.Fatal(err)
	}
	all := []audit.Kind{audit.SubmissionRemoved, audit.SubmissionStatus, audit.SubmissionSent}
	reads := func(when string, p authz.Principal, want []audit.Kind) (others int) {
		t.Helper()
		kinds, others := h.aboutSubmissions(t, p)
		if !slices.Equal(kinds, want) || others == 0 {
			t.Errorf("%s: %v and %d others, want %v", when, kinds, others, want)
		}
		return others
	}
	reads("before competing", agcLeader, all)

	leader := uuid.MustParse(agcLeader.ID)
	tk, err := h.tickets.Create(ctx, ticket.Ticket{EventID: h.event.ID, TicketType: ticket.Registered, OwnerID: &leader})
	if err != nil {
		t.Fatal(err)
	}
	own, err := h.svc.AddEntrants(ctx, ykMember, h.id, []uuid.UUID{tk.ID})
	if err != nil {
		t.Fatal(err)
	}
	if competes, does := reads("competing", agcLeader, nil), reads("another organizer", ykMember, all); competes != does {
		t.Errorf("%d other rows, want %d", competes, does)
	}
	if _, err := h.svc.Withdraw(ctx, ykMember, h.id, own[0].ID, "Yönetmeye döndü"); err != nil {
		t.Fatal(err)
	}
	reads("once out", agcLeader, all)
}
