package competition_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func (h handingIn) remove(p authz.Principal, sub competition.StageSubmission) error {
	return h.subs.RemoveContent(context.Background(), p, h.id, h.first, sub.ID)
}

// version is the Entrant's version for the first Stage, as the table has it.
type version struct {
	status         string
	content, named bool
	files          int
}

func (h handingIn) version(t *testing.T, sub competition.StageSubmission) (v version) {
	t.Helper()
	if err := h.pool.QueryRow(t.Context(), `SELECT status, links <> '{}' OR status_reason <> '' OR content_removed_at IS NULL,
		submitted_by IS NOT NULL OR status_by IS NOT NULL, (SELECT count(*) FROM competition_submission_files f WHERE f.version_id = v.id)
		FROM competition_submission_versions v WHERE id = $1`, sub.ID).Scan(&v.status, &v.content, &v.named, &v.files); err != nil {
		t.Fatal(err)
	}
	return v
}

// removals are the versions the history says were emptied, the latest first.
func (h handingIn) removals(t *testing.T) (out []int) {
	t.Helper()
	history, err := h.svc.History(t.Context(), agcLeader, h.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range history {
		if record.Kind != audit.SubmissionRemoved {
			continue
		}
		if record.ActorID == nil || record.ActorID.String() != agcLeader.ID || *record.Data.StageID != h.first || *record.Data.EntrantID != h.entrants["Ada"] || record.Data.Reason != "" {
			t.Errorf("history: %+v", record)
		}
		out = append(out, record.Data.Version)
	}
	return out
}

// An organizer empties one version, on its people's request: an earlier one or
// the last, whatever became of the Competition. Its place, status and time
// stay, and the other versions with what they hold.
func TestPostgresAnOrganizerRemovesWhatWasHandedIn(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ctx := t.Context()
	ada := h.people["Ada"]
	file := h.upload(t, ada, "application/pdf", 8)
	first := h.sent(t, ada, competition.SubmissionInput{Files: []uuid.UUID{file}})
	last := h.sent(t, ada, competition.SubmissionInput{Links: []string{"https://example.com/2"}, Files: []uuid.UUID{file}})
	if _, err := h.subs.SetStatus(ctx, agcLeader, h.id, h.first, last.ID, competition.SubmissionStatusInput{Status: competition.SubmissionRejected, Reason: "Açılmıyor"}); err != nil {
		t.Fatal(err)
	}
	attached := func() (n int) {
		t.Helper()
		if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM media_attachments WHERE media_id = $1`, file).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if err := h.remove(agcLeader, first); err != nil {
		t.Fatal(err)
	}
	if v := h.version(t, first); v != (version{status: competition.SubmissionPending}) {
		t.Errorf("an earlier one: %+v", v)
	}
	if v := h.version(t, last); v != (version{status: competition.SubmissionRejected, content: true, named: true, files: 1}) || attached() != 1 {
		t.Errorf("the last one, with the same file: %+v, in %d", v, attached())
	}
	if err := h.remove(agcLeader, last); err != nil {
		t.Fatal(err)
	}
	if v := h.version(t, last); v != (version{status: competition.SubmissionRejected}) || attached() != 0 {
		t.Errorf("the last one: %+v, its file in %d", v, attached())
	}
	if err := h.remove(agcLeader, last); err != nil {
		t.Errorf("again: %v", err)
	}
	if got := h.removals(t); len(got) != 2 || got[0] != 2 || got[1] != 1 {
		t.Errorf("the history has %v", got)
	}
	mine := h.mine(t, ada)
	if len(mine.Submissions) != 2 || !mine.Submissions[0].ContentRemoved || !mine.CanSubmit {
		t.Errorf("the Entrant sees: %+v", mine)
	}
	if again := h.sent(t, ada, link("https://example.com/3")); again.Version != 3 {
		t.Errorf("handed in again: %+v", again)
	}

	// What somebody asked to have taken out does not wait for the Competition,
	// its close or its Stage.
	third := h.mine(t, ada).Submissions[0]
	graces := h.sent(t, h.people["Grace"], link("https://example.com/g"))
	if _, err := h.svc.Cancel(ctx, agcLeader, h.id, "Ertelendi"); err != nil {
		t.Fatal(err)
	}
	if err := h.remove(agcLeader, third); err != nil {
		t.Errorf("of a cancelled Competition: %v", err)
	}
	for _, sql := range []string{`UPDATE competition_submission_versions SET stage_id = $2 WHERE id = $1`,
		`UPDATE competition_stages SET archived_at = now() WHERE id = $2 AND $1::uuid IS NOT NULL`} {
		if _, err := h.pool.Exec(ctx, sql, graces.ID, h.final); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.svc.Archive(ctx, agcLeader, h.id); err != nil {
		t.Fatal(err)
	}
	if err := h.subs.RemoveContent(ctx, agcLeader, h.id, h.final, graces.ID); err != nil {
		t.Errorf("of an archived Competition and Stage: %v", err)
	}
	if v := h.version(t, graces); v.content {
		t.Errorf("of an archived Competition and Stage: %+v", v)
	}
}

func TestPostgresOnlyWhoDecidesOnASubmissionRemovesIt(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ctx := t.Context()
	sub := h.sent(t, h.people["Ada"], link("https://example.com"))
	own := uuid.MustParse(agcLeader.ID)
	tk, err := h.tickets.Create(ctx, ticket.Ticket{EventID: h.event.ID, TicketType: ticket.Registered, OwnerID: &own})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AddEntrants(ctx, ykMember, h.id, []uuid.UUID{tk.ID}); err != nil {
		t.Fatal(err)
	}
	service := ykMember
	service.ID, service.ServiceAccount = uuid.NewString(), true
	for name, refused := range map[string]struct {
		p         authz.Principal
		stage, id uuid.UUID
		want      error
	}{
		"its own Entrant":           {h.people["Ada"], h.first, sub.ID, competition.ErrForbidden},
		"another Entrant":           {h.people["Grace"], h.first, sub.ID, competition.ErrForbidden},
		"a member":                  {agcMember, h.first, sub.ID, competition.ErrForbidden},
		"an organizer who competes": {agcLeader, h.first, sub.ID, competition.ErrCompetesHere},
		"a service account":         {service, h.first, sub.ID, competition.ErrForbidden},
		"another Stage's":           {ykMember, h.final, sub.ID, competition.ErrSubmissionNotFound},
		"none":                      {ykMember, h.first, uuid.New(), competition.ErrSubmissionNotFound},
	} {
		if err := h.subs.RemoveContent(ctx, refused.p, h.id, refused.stage, refused.id); !errors.Is(err, refused.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if v := h.version(t, sub); !v.content {
		t.Errorf("emptied by one of them: %+v", v)
	}
	if err := h.remove(ykMember, sub); err != nil {
		t.Errorf("who does not compete: %v", err)
	}
}

// A submission that carries the file on is there first or comes after: either
// way the removal takes the file out of its own version alone.
func TestPostgresARemovalAndASubmissionAtOnce(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ada := h.people["Ada"]
	file := h.upload(t, ada, "application/pdf", 8)
	first := h.sent(t, ada, competition.SubmissionInput{Files: []uuid.UUID{file}})
	in := link("https://example.com/2")
	in.Files = []uuid.UUID{file}
	removed := make(chan error, 1)
	waited(t, h.pool, h.id, holdCompetition, "", func() error {
		go func() { removed <- h.remove(agcLeader, first) }()
		_, _, err := h.submit(ada, in)
		return err
	})
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if v := h.version(t, first); v.content || v.files != 0 {
		t.Errorf("the removed one: %+v", v)
	}
	if mine := h.mine(t, ada); len(mine.Submissions) != 2 || len(mine.Submissions[0].Files) != 1 {
		t.Errorf("the new one: %+v", mine)
	}
}

// With the account's erasure, in either order: emptied, and at most one row in
// the history.
func TestPostgresARemovalAndAnErasureAtOnce(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ctx := t.Context()
	ada := h.people["Ada"]
	sub := h.sent(t, ada, competition.SubmissionInput{Files: []uuid.UUID{h.upload(t, ada, "application/pdf", 8)}})
	id := uuid.MustParse(ada.ID)
	if _, err := h.users.RequestDeletion(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	removed := make(chan error, 1)
	waited(t, h.pool, h.id, holdCompetition, "", func() error {
		go func() { removed <- h.remove(agcLeader, sub) }()
		return user.NewPostgresStore(h.pool).AnonymizeAccount(ctx, id, time.Now().UTC(), nil)
	})
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if v := h.version(t, sub); v != (version{status: competition.SubmissionPending}) {
		t.Errorf("afterwards: %+v", v)
	}
	if got := h.removals(t); len(got) > 1 {
		t.Errorf("the history has %v", got)
	}
}
