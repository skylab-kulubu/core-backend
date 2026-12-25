package competition_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestServiceHistory(t *testing.T) {
	t.Parallel()
	runHistory(t, newFixture(t, memoryStore))
}

func TestPostgresHistory(t *testing.T) {
	f, _ := postgresFixture(t)
	runHistory(t, f)
}

// lines are the history as "kind basis detail", latest first.
func lines(t *testing.T, f fixture, id uuid.UUID) []string {
	t.Helper()
	history, err := f.svc.History(t.Context(), ykMember, id)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(history))
	for _, e := range history {
		if e.ID == uuid.Nil || e.At.IsZero() {
			t.Errorf("row %+v", e)
		}
		detail := strings.Join(e.Data.Fields, ",")
		if e.Data.To != "" {
			detail = e.Data.From + ">" + e.Data.To
		}
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %s %s", e.Kind, e.Basis, detail, e.Data.Reason)))
	}
	return out
}

// Every change to a Competition leaves one row, with who and on what right;
// what changes nothing, or is refused, leaves none.
func runHistory(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamSettings(allMembers{})))
	creator, _, err := f.users.Upsert(ctx, user.User{ID: uuid.MustParse(agcLeader.ID), Email: agcLeader.ID + "@example.test", FirstName: "Ayşe", LastName: "Işık"})
	if err != nil || creator.FirstName == "" {
		t.Fatalf("creator %+v %v", creator, err)
	}
	c := f.create(t)
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	name, description := "AGC Hafta 5", "Yeni açıklama"
	must(f.svc.Update(ctx, agcMember, c.ID, competition.UpdateInput{Name: &name, Description: &description}))
	must(f.svc.Update(ctx, agcMember, c.ID, competition.UpdateInput{Name: &name}))
	must(f.svc.Open(ctx, agcLeader, c.ID))
	if _, err := f.svc.Open(ctx, agcLeader, c.ID); !errors.Is(err, competition.ErrStatus) {
		t.Fatalf("open twice: %v", err)
	}
	must(nil, f.svc.Archive(ctx, agcLeader, c.ID))
	must(nil, f.svc.Archive(ctx, agcLeader, c.ID))
	if _, err := f.svc.History(ctx, agcLeader, c.ID); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("history of an archived competition: %v", err)
	}
	must(f.svc.Restore(ctx, agcLeader, c.ID))
	must(f.svc.Restore(ctx, agcLeader, c.ID))
	must(f.svc.Cancel(ctx, ykMember, c.ID, "Yağmur"))

	want := []string{
		"status privileged open>cancelled Yağmur",
		"restored leader",
		"archived leader",
		"status leader draft>open",
		"updated member_setting name,description,slug",
		"created leader",
	}
	if got := lines(t, f, c.ID); !slices.Equal(got, want) {
		t.Fatalf("history\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	history, err := f.svc.History(ctx, agcMember, c.ID)
	if err != nil {
		t.Fatalf("a member with the setting on reads it: %v", err)
	}
	first := history[len(history)-1]
	if first.ActorName != strings.TrimSpace(creator.FirstName+" "+creator.LastName) || first.ActorID == nil || first.ActorID.String() != agcLeader.ID {
		t.Errorf("created by %q %v", first.ActorName, first.ActorID)
	}

	// An account being deleted is no longer named.
	if _, err := f.users.RequestDeletion(ctx, uuid.MustParse(agcLeader.ID), nil); err != nil {
		t.Fatal(err)
	}
	if history, err = f.svc.History(ctx, ykMember, c.ID); err != nil {
		t.Fatal(err)
	}
	if first := history[len(history)-1]; first.ActorName != user.DeletedDisplayName || first.ActorID != nil || first.Basis != "leader" {
		t.Errorf("a deleted actor is shown as %q %v %q", first.ActorName, first.ActorID, first.Basis)
	}
}

// With the setting off (the default) a member does not read it, nor does
// another Team's Leader.
func TestServiceHistoryIsTheOrganizers(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	c := f.create(t)
	for name, p := range map[string]authz.Principal{
		"a member":              agcMember,
		"another Team's Leader": {ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}},
	} {
		if _, err := f.svc.History(t.Context(), p, c.ID); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A change and its row are one write: when the row is refused (the actor's
// account is being deleted), nothing changed.
func TestPostgresChangeWithoutItsHistoryIsUndone(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c := f.create(t)
	archived := f.create(t)
	if err := f.svc.Archive(ctx, ykMember, archived.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.users.RequestDeletion(ctx, uuid.MustParse(agcLeader.ID), nil); err != nil {
		t.Fatal(err)
	}
	name := "Değişmez"
	for step, change := range map[string]func() error{
		"create": func() error {
			_, err := f.svc.Create(ctx, agcLeader, f.event.ID, competition.CreateInput{Name: name})
			return err
		},
		"update": func() error {
			_, err := f.svc.Update(ctx, agcLeader, c.ID, competition.UpdateInput{Name: &name})
			return err
		},
		"open":    func() error { _, err := f.svc.Open(ctx, agcLeader, c.ID); return err },
		"archive": func() error { return f.svc.Archive(ctx, agcLeader, c.ID) },
		"restore": func() error { _, err := f.svc.Restore(ctx, agcLeader, archived.ID); return err },
	} {
		if err := change(); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s: %v, want ErrForbidden", step, err)
		}
	}
	got, err := f.svc.Get(ctx, ykMember, c.ID)
	if err != nil || got.Name != c.Name || got.Status != competition.StatusDraft || !got.UpdatedAt.Equal(c.UpdatedAt) {
		t.Errorf("after the refusals %+v %v", got, err)
	}
	var competitions, rows int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM competitions WHERE archived_at IS NULL OR id = $1),
		(SELECT count(*) FROM competition_audit_events)`, archived.ID).Scan(&competitions, &rows); err != nil {
		t.Fatal(err)
	}
	if competitions != 2 || rows != 3 {
		t.Errorf("%d competitions and %d audit rows, want 2 and 3", competitions, rows)
	}
}
