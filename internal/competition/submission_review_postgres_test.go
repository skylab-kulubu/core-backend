package competition_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func (h handingIn) sent(t *testing.T, p authz.Principal, in competition.SubmissionInput) competition.StageSubmission {
	t.Helper()
	sub, created, err := h.submit(p, in)
	if err != nil || !created {
		t.Fatalf("submit: %v, %v", created, err)
	}
	return sub
}

func TestPostgresAnOrganizerDecidesOnTheLastVersion(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ctx := t.Context()
	ada := h.people["Ada"]
	file := h.upload(t, ada, "application/pdf", 8)
	first := h.sent(t, ada, competition.SubmissionInput{Files: []uuid.UUID{file}})
	last := h.sent(t, ada, link("https://example.com/2"))
	graces := h.sent(t, h.people["Grace"], link("https://example.com/g"))

	list, err := h.subs.List(ctx, agcLeader, h.id, h.first, nil)
	if err != nil || len(list) != 2 || list[0].ID != graces.ID || list[1].ID != last.ID {
		t.Fatalf("the last ones: %+v, %v", list, err)
	}
	entrant := h.entrants["Ada"]
	if list, err = h.subs.List(ctx, agcLeader, h.id, h.first, &entrant); err != nil || len(list) != 2 || list[1].ID != first.ID || len(list[1].Files) != 1 {
		t.Fatalf("Ada's: %+v, %v", list, err)
	}
	if _, err := h.subs.FileLink(ctx, agcLeader, h.id, h.first, first.ID, file); err != nil {
		t.Fatalf("an earlier version's file: %v", err)
	}
	if _, err := h.subs.FileLink(ctx, agcLeader, h.id, h.final, first.ID, file); !errors.Is(err, competition.ErrNotFound) {
		t.Fatalf("by another Stage: %v", err)
	}

	decide := func(id uuid.UUID, status, reason string) (competition.StageSubmission, error) {
		return h.subs.SetStatus(ctx, agcLeader, h.id, h.first, id, competition.SubmissionStatusInput{Status: status, Reason: reason})
	}
	for name, refused := range map[string]struct {
		id             uuid.UUID
		status, reason string
		want           error
	}{
		"an earlier version": {first.ID, competition.SubmissionAccepted, "", competition.ErrSubmissionChanged},
		"none":               {uuid.New(), competition.SubmissionAccepted, "", competition.ErrSubmissionNotFound},
		"without a reason":   {last.ID, competition.SubmissionRejected, " ", competition.ErrReasonRequired},
		"no status":          {last.ID, "won", "x", competition.ErrSubmissionStatus},
	} {
		if _, err := decide(refused.id, refused.status, refused.reason); !errors.Is(err, refused.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	got, err := decide(last.ID, competition.SubmissionDisqualified, "Başkasının oyunu")
	if err != nil || got.Status != competition.SubmissionDisqualified || got.StatusAt == nil {
		t.Fatalf("disqualified: %+v, %v", got, err)
	}
	mine := h.mine(t, ada)
	if mine.SubmitRefusal != competition.RefusedDisqualified || mine.Submissions[0].StatusReason != "Başkasının oyunu" {
		t.Fatalf("the Entrant reads: %+v", mine)
	}
	if _, err := decide(last.ID, competition.SubmissionPending, ""); err != nil {
		t.Fatal(err)
	}
	if again, err := decide(last.ID, competition.SubmissionPending, ""); err != nil || again.StatusAt == nil {
		t.Fatalf("the same again: %+v, %v", again, err)
	}
	if mine := h.mine(t, ada); !mine.CanSubmit {
		t.Fatalf("put back: %+v", mine)
	}
	history, err := h.svc.History(ctx, agcLeader, h.id)
	if err != nil {
		t.Fatal(err)
	}
	kept := 0
	for _, record := range history {
		if record.Kind != audit.SubmissionStatus {
			continue
		}
		kept++
		// What was said of the person stays with the submission alone.
		if record.Data.Reason != "" || record.Data.Version != 2 || *record.Data.EntrantID != entrant || *record.Data.StageID != h.first {
			t.Errorf("history: %+v", record.Data)
		}
	}
	if kept != 2 {
		t.Errorf("%d decisions in the history, want 2", kept)
	}
	if _, err := h.pool.Exec(ctx, `UPDATE competition_submission_versions SET links = '{}', content_removed_at = now() WHERE id = $1`, last.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := decide(last.ID, competition.SubmissionAccepted, ""); !errors.Is(err, competition.ErrSubmissionChanged) {
		t.Errorf("one whose content is gone: %v", err)
	}
}

func TestPostgresAnOrganizerSendsForAnEntrant(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ctx := t.Context()
	// A guest has no account to hand in with.
	guests, err := h.svc.AddEntrants(ctx, agcLeader, h.id, []uuid.UUID{h.guest(t, "Alan", "Turing").ID})
	if err != nil {
		t.Fatal(err)
	}
	guest := guests[0].ID
	send := func(p authz.Principal, stage, entrant uuid.UUID, address string) (competition.StageSubmission, error) {
		in := link(address)
		in.EntrantID = &entrant
		sub, _, err := h.subs.Submit(ctx, p, h.id, stage, in)
		return sub, err
	}
	if sub, err := send(agcLeader, h.first, guest, "https://example.com/1"); err != nil || sub.EntrantID != guest || sub.Late ||
		sub.SubmittedAs != competition.SubmittedByOrganizer {
		t.Fatalf("for a guest: %+v, %v", sub, err)
	}
	late := openSettings()
	late.ClosesAt = time.Now().Add(-time.Minute)
	h.set(t, h.first, late)
	if sub, err := send(agcLeader, h.first, h.entrants["Ada"], "https://example.com/2"); err != nil || !sub.Late {
		t.Fatalf("after the close: %+v, %v", sub, err)
	}
	if mine := h.mine(t, h.people["Ada"]); len(mine.Submissions) != 1 || !mine.Submissions[0].Late {
		t.Fatalf("Ada sees what was sent for her: %+v", mine)
	}
	for name, refused := range map[string]struct {
		p              authz.Principal
		stage, entrant uuid.UUID
		want           error
	}{
		"nobody's Entrant":       {agcLeader, h.first, uuid.New(), competition.ErrUnknownEntrant},
		"who did not advance":    {agcLeader, h.final, guest, competition.ErrUnknownEntrant},
		"no Stage":               {agcLeader, uuid.New(), guest, competition.ErrStageNotFound},
		"an Entrant for another": {h.people["Ada"], h.first, guest, competition.ErrForbidden},
	} {
		if _, err := send(refused.p, refused.stage, refused.entrant, "https://example.com"); !errors.Is(err, refused.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := h.svc.Cancel(ctx, agcLeader, h.id, "Ertelendi"); err != nil {
		t.Fatal(err)
	}
	if _, err := send(agcLeader, h.first, guest, "https://example.com/3"); !errors.Is(err, competition.RefusedStatus) {
		t.Errorf("a cancelled Competition: %v", err)
	}
}

// Others' submissions are not for a competitor, whatever else they may do in
// the Competition.
func TestPostgresAnOrganizerWhoCompetesSeesTheirOwnOnly(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ctx := t.Context()
	ada := h.people["Ada"]
	file := h.upload(t, ada, "application/pdf", 8)
	sub := h.sent(t, ada, competition.SubmissionInput{Files: []uuid.UUID{file}})
	own := uuid.MustParse(agcLeader.ID)
	tk, err := h.tickets.Create(ctx, ticket.Ticket{EventID: h.event.ID, TicketType: ticket.Registered, OwnerID: &own})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AddEntrants(ctx, ykMember, h.id, []uuid.UUID{tk.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.subs.List(ctx, agcLeader, h.id, h.first, nil); !errors.Is(err, competition.ErrCompetesHere) {
		t.Errorf("list: %v", err)
	}
	if _, err := h.subs.SetStatus(ctx, agcLeader, h.id, h.first, sub.ID, competition.SubmissionStatusInput{Status: competition.SubmissionAccepted}); !errors.Is(err, competition.ErrCompetesHere) {
		t.Errorf("decide: %v", err)
	}
	if _, err := h.subs.FileLink(ctx, agcLeader, h.id, h.first, sub.ID, file); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("open: %v", err)
	}
	in := link("https://example.com")
	entrant := h.entrants["Ada"]
	in.EntrantID = &entrant
	if _, _, err := h.subs.Submit(ctx, agcLeader, h.id, h.first, in); !errors.Is(err, competition.ErrCompetesHere) {
		t.Errorf("send for another: %v", err)
	}
	h.sent(t, agcLeader, link("https://example.com/own"))
	if list, err := h.subs.List(ctx, ykMember, h.id, h.first, nil); err != nil || len(list) != 2 {
		t.Errorf("who does not compete: %d, %v", len(list), err)
	}
	for name, p := range map[string]authz.Principal{"a competitor": ada, "a member": agcMember} {
		if _, err := h.subs.List(ctx, p, h.id, h.first, nil); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s lists: %v", name, err)
		}
	}
}
