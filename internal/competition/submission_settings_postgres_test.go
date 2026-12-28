package competition_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// readLinks gives a link to whatever it is asked for, and keeps for whom.
type readLinks struct{ asked []string }

func (l *readLinks) IssueCoreReadLink(_ context.Context, id uuid.UUID, purpose string, onBehalfOf uuid.UUID) (media.ReadLink, error) {
	l.asked = append(l.asked, purpose+" "+onBehalfOf.String())
	return media.ReadLink{URL: "https://core.example.test/" + id.String()}, nil
}

// handingIn is a running Competition whose first Stage takes links and files.
type handingIn struct {
	several
	pool  *pgxpool.Pool
	subs  *competition.Submissions
	links *readLinks
}

func newHandingIn(t *testing.T, names ...string) handingIn {
	t.Helper()
	f, pool := postgresFixture(t)
	h := submissionsOf(f, pool)
	h.several = f.several(t, names...)
	h.set(t, h.first, openSettings())
	return h
}

// submissionsOf are the submissions of f's Competitions, of none yet.
func submissionsOf(f fixture, pool *pgxpool.Pool) handingIn {
	h := handingIn{pool: pool, links: &readLinks{}}
	store := media.NewPostgresStore(pool)
	h.subs = competition.NewSubmissions(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.NewPostgresSubmissions(pool),
		competition.SubmissionMedia{Store: store, Linker: media.NewLinker(store), Links: h.links, Types: []string{"application/pdf", "application/zip"}})
	return h
}

// openSettings take links and up to two PDFs of a MiB, for an hour more.
func openSettings() competition.SubmissionSettingsInput {
	return competition.SubmissionSettingsInput{ClosesAt: time.Now().Add(time.Hour).UTC().Truncate(time.Millisecond),
		AcceptsLinks: true, AcceptsFiles: true, MaxFiles: 2, MaxFileMiB: 1, FileTypes: []string{"application/pdf"}}
}

// set writes the Stage's settings over the ones it has.
func (h handingIn) set(t *testing.T, stage uuid.UUID, in competition.SubmissionSettingsInput) competition.SubmissionSettings {
	t.Helper()
	old, err := h.subs.Settings(t.Context(), agcLeader, h.id, stage)
	if err != nil {
		t.Fatal(err)
	}
	if old != nil {
		in.BasedOn = &old.UpdatedAt
	}
	got, err := h.subs.SetSettings(t.Context(), agcLeader, h.id, stage, in)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPostgresSubmissionSettings(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ctx := t.Context()
	settings, err := h.subs.Settings(ctx, agcLeader, h.id, h.first)
	if err != nil || settings == nil {
		t.Fatalf("settings: %+v, %v", settings, err)
	}
	if none, err := h.subs.Settings(ctx, agcLeader, h.id, h.final); err != nil || none != nil {
		t.Fatalf("a Stage without: %+v, %v", none, err)
	}
	if _, err := h.subs.Settings(ctx, agcLeader, h.id, uuid.New()); !errors.Is(err, competition.ErrStageNotFound) {
		t.Fatalf("no Stage: %v", err)
	}
	for name, p := range map[string]authz.Principal{"a member": agcMember, "a competitor": h.people["Ada"]} {
		if _, err := h.subs.Settings(ctx, p, h.id, h.first); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s reads: %v", name, err)
		}
		if _, err := h.subs.SetSettings(ctx, p, h.id, h.first, openSettings()); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s writes: %v", name, err)
		}
	}
	// On an older copy, or on none where there is one.
	if _, err := h.subs.SetSettings(ctx, agcLeader, h.id, h.first, openSettings()); !errors.Is(err, competition.ErrStageChanged) {
		t.Fatalf("written over unread: %v", err)
	}
	longer := openSettings()
	longer.ClosesAt = longer.ClosesAt.Add(time.Hour)
	changed := h.set(t, h.first, longer)
	if !changed.ClosesAt.Equal(longer.ClosesAt) || !changed.UpdatedAt.After(settings.UpdatedAt) {
		t.Fatalf("changed: %+v", changed)
	}
	if same := h.set(t, h.first, longer); !same.UpdatedAt.Equal(changed.UpdatedAt) {
		t.Fatalf("the same again wrote: %+v", same)
	}
	history, err := h.svc.History(ctx, agcLeader, h.id)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, record := range history {
		if record.Kind == audit.Updated && record.Data.StageID != nil && *record.Data.StageID == h.first {
			kept = append(kept, strings.Join(record.Data.Fields, ","))
		}
	}
	if !slices.Contains(kept, "submissions.closesAt") || len(kept) != 2 {
		t.Fatalf("history: %q", kept)
	}

	// An organizer who competes moves no deadline of their own.
	own := uuid.MustParse(agcLeader.ID)
	tk, err := h.tickets.Create(ctx, ticket.Ticket{EventID: h.event.ID, TicketType: ticket.Registered, OwnerID: &own})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AddEntrants(ctx, ykMember, h.id, []uuid.UUID{tk.ID}); err != nil {
		t.Fatal(err)
	}
	again := openSettings()
	again.BasedOn = &changed.UpdatedAt
	if _, err := h.subs.SetSettings(ctx, agcLeader, h.id, h.first, again); !errors.Is(err, competition.ErrCompetesHere) {
		t.Fatalf("an organizer who competes: %v", err)
	}
}
