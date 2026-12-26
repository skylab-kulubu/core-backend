package competition_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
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
	for _, status := range []string{competition.SubmissionAccepted, competition.SubmissionPending} {
		if _, err := decide(last.ID, status, ""); !errors.Is(err, competition.ErrSubmissionChanged) {
			t.Errorf("one whose content is gone, %s: %v", status, err)
		}
	}
	// A disqualified one may still be put back, or the Entrant could never
	// hand in again. Nothing is written on it but that.
	if _, err := h.pool.Exec(ctx, `UPDATE competition_submission_versions SET status = 'disqualified', status_by = NULL WHERE id = $1`, last.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := decide(last.ID, competition.SubmissionAccepted, ""); !errors.Is(err, competition.ErrSubmissionChanged) {
		t.Errorf("a disqualified one whose content is gone, accepted: %v", err)
	}
	if back, err := decide(last.ID, competition.SubmissionPending, "İtiraz kabul"); err != nil || back.Status != competition.SubmissionPending || back.StatusReason != "" || !back.ContentRemoved {
		t.Errorf("a disqualified one whose content is gone, put back: %+v, %v", back, err)
	}
	var named bool
	if err := h.pool.QueryRow(ctx, `SELECT status_by IS NOT NULL FROM competition_submission_versions WHERE id = $1`, last.ID).Scan(&named); err != nil || named {
		t.Errorf("an emptied version names who put it back: %v (%v)", named, err)
	}
	h.sent(t, ada, link("https://example.com/3"))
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
	// Again, its answer lost: no version, and no other row in the history.
	if sub, err := send(agcLeader, h.first, h.entrants["Ada"], "https://example.com/2"); err != nil || sub.Version != 1 {
		t.Fatalf("sent again: %+v, %v", sub, err)
	}
	history, err := h.svc.History(ctx, agcLeader, h.id)
	if err != nil {
		t.Fatal(err)
	}
	var sent []uuid.UUID
	for _, record := range history {
		if record.Kind != audit.SubmissionSent {
			continue
		}
		if record.ActorID == nil || record.ActorID.String() != agcLeader.ID || record.Basis != "leader" || record.Data.Version != 1 || *record.Data.StageID != h.first {
			t.Errorf("history: %+v", record)
		}
		sent = append(sent, *record.Data.EntrantID)
	}
	if want := []uuid.UUID{h.entrants["Ada"], guest}; !slices.Equal(sent, want) {
		t.Errorf("sent for %v in the history, want %v", sent, want)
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

// An organizer's version goes on from the Entrant's: with a file they handed
// in, past the most versions they may send, and back again.
func TestPostgresAnOrganizerCarriesTheEntrantsFile(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ada, entrant := h.people["Ada"], h.entrants["Ada"]
	file, own := h.upload(t, ada, "application/pdf", 8), h.upload(t, agcLeader, "application/pdf", 8)
	h.sent(t, ada, competition.SubmissionInput{Files: []uuid.UUID{file}})
	if sub := h.sent(t, agcLeader, competition.SubmissionInput{EntrantID: &entrant, Files: []uuid.UUID{file, own}}); len(sub.Files) != 2 {
		t.Fatalf("carried by an organizer: %+v", sub)
	}
	h.sent(t, ada, competition.SubmissionInput{Files: []uuid.UUID{own}})
	grace := h.entrants["Grace"]
	for name, in := range map[string]competition.SubmissionInput{
		"for another Entrant":           {EntrantID: &grace, Files: []uuid.UUID{file}},
		"the organizer's, for another":  {EntrantID: &grace, Files: []uuid.UUID{own}},
		"what the Entrant never handed": {EntrantID: &entrant, Files: []uuid.UUID{h.upload(t, ada, "application/pdf", 8)}},
	} {
		if _, _, err := h.submit(agcLeader, in); !errors.Is(err, competition.ErrFileInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := h.pool.Exec(t.Context(), `UPDATE competition_submission_versions SET version = $1 WHERE version = 3`, competition.MaxSubmissionVersions); err != nil {
		t.Fatal(err)
	}
	in := link("https://example.com")
	if _, _, err := h.submit(ada, in); !errors.Is(err, competition.RefusedLimit) {
		t.Fatalf("Ada past the last version: %v", err)
	}
	in.EntrantID = &entrant
	if sub := h.sent(t, agcLeader, in); sub.Version != competition.MaxSubmissionVersions+1 {
		t.Fatalf("an organizer past the last version: %+v", sub)
	}
}

// Once nobody is left behind an Entrant an organizer sends nothing for it: no
// erasure would come to take that out. One teammate still there is enough.
func TestPostgresNothingIsSentForWhoIsGone(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ctx := t.Context()
	jam, err := h.svc.Create(ctx, agcLeader, h.event.ID, competition.CreateInput{Name: "Jam", EntrantMode: competition.ModeTeam})
	if err != nil {
		t.Fatal(err)
	}
	var tickets []uuid.UUID
	if err := h.pool.QueryRow(ctx, `SELECT array_agg(ticket_id) FROM competition_entrant_members WHERE entrant_id = ANY($1)`, h.ids("Ada", "Grace")).Scan(&tickets); err != nil {
		t.Fatal(err)
	}
	team := h.team(t, jam.ID, "Oyuncular", tickets...).ID
	h.run(t, jam)
	alan := h.guest(t, "Alan", "Turing")
	guests, err := h.svc.AddEntrants(ctx, agcLeader, h.id, []uuid.UUID{alan.ID})
	if err != nil {
		t.Fatal(err)
	}
	ada, guest, jams := h.entrants["Ada"], guests[0].ID, jam.Stages[0].ID
	settings := openSettings()
	if _, err := h.subs.SetSettings(ctx, agcLeader, jam.ID, jams, settings); err != nil {
		t.Fatal(err)
	}
	n := 0
	send := func(when string, id, stage, entrant uuid.UUID, want error) {
		t.Helper()
		n++
		in := link(fmt.Sprintf("https://example.com/%d", n))
		in.EntrantID = &entrant
		if _, created, err := h.subs.Submit(ctx, agcLeader, id, stage, in); !errors.Is(err, want) || created != (want == nil) {
			t.Errorf("%s: %v, %v; want %v", when, created, err, want)
		}
	}
	erase := func(name string) {
		t.Helper()
		id := uuid.MustParse(h.people[name].ID)
		if _, err := h.users.RequestDeletion(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		if err := user.NewPostgresStore(h.pool).AnonymizeAccount(ctx, id, time.Now().UTC(), nil); err != nil {
			t.Fatal(err)
		}
	}

	send("a guest", h.id, h.first, guest, nil)
	// The retention sweep empties a guest's Ticket.
	if _, err := h.pool.Exec(ctx, `UPDATE tickets SET guest_first_name = '', guest_last_name = '', guest_email = '' WHERE id = $1`, alan.ID); err != nil {
		t.Fatal(err)
	}
	send("a guest whose data is gone", h.id, h.first, guest, competition.ErrUnknownEntrant)
	send("Ada", h.id, h.first, ada, nil)
	erase("Ada")
	send("Ada, once erased", h.id, h.first, ada, competition.ErrUnknownEntrant)
	send("Ada's team", jam.ID, jams, team, nil)
	// The day after, the Stage closed.
	settings.ClosesAt = time.Now().Add(-24 * time.Hour)
	h.set(t, h.first, settings)
	send("Ada, a day later", h.id, h.first, ada, competition.ErrUnknownEntrant)
	erase("Grace")
	send("a team nobody is left in", jam.ID, jams, team, competition.ErrUnknownEntrant)

	var held int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM competition_submission_versions WHERE entrant_id = ANY($1) AND content_removed_at IS NULL`,
		[]uuid.UUID{ada, team}).Scan(&held); err != nil || held != 0 {
		t.Errorf("%d submissions left of who is gone (%v)", held, err)
	}
}

// What an organizer is sending for somebody as their account goes is emptied
// with the rest: the erasure waits for it.
func TestPostgresAnErasureWaitsForWhatAnOrganizerSends(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ctx := t.Context()
	id, entrant := uuid.MustParse(h.people["Ada"].ID), h.entrants["Ada"]
	hold, err := h.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background()) //nolint:errcheck // committed below
	if _, err := hold.Exec(ctx, `SELECT 1 FROM competition_entrants WHERE id = $1 FOR UPDATE`, entrant); err != nil {
		t.Fatal(err)
	}
	waiting := func(want int) {
		t.Helper()
		for deadline, got := time.Now().Add(20*time.Second), 0; got < want; time.Sleep(5 * time.Millisecond) {
			if err := h.pool.QueryRow(ctx, `SELECT count(DISTINCT l.pid) FROM pg_locks l JOIN pg_stat_activity a USING (pid)
				WHERE NOT l.granted AND a.datname = current_database()`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got < want && time.Now().After(deadline) {
				t.Fatalf("%d wait for a lock, want %d", got, want)
			}
		}
	}
	sent, erased := make(chan error, 1), make(chan error, 1)
	// The submission holds the Competition and waits for the Entrant.
	go func() {
		in := link("https://example.com/ada")
		in.EntrantID = &entrant
		_, _, err := h.submit(agcLeader, in)
		sent <- err
	}()
	waiting(1)
	if _, err := h.users.RequestDeletion(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	go func() { erased <- user.NewPostgresStore(h.pool).AnonymizeAccount(ctx, id, time.Now().UTC(), nil) }()
	waiting(2)
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-sent; err != nil {
		t.Fatalf("submit: %v", err)
	}
	if err := <-erased; err != nil {
		t.Fatalf("erase: %v", err)
	}
	var emptied bool
	if err := h.pool.QueryRow(ctx, `SELECT links = '{}' AND content_removed_at IS NOT NULL FROM competition_submission_versions WHERE entrant_id = $1`, entrant).Scan(&emptied); err != nil || !emptied {
		t.Fatalf("emptied: %v (%v)", emptied, err)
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
