package competition_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

func TestServiceAwards(t *testing.T) {
	t.Parallel()
	runAwards(t, newFixture(t, memoryStore))
}

func TestPostgresAwards(t *testing.T) {
	f, _ := postgresFixture(t)
	runAwards(t, f)
}

func TestServiceAwardList(t *testing.T) {
	t.Parallel()
	runAwardList(t, newFixture(t, memoryStore))
}

func TestPostgresAwardList(t *testing.T) {
	f, _ := postgresFixture(t)
	runAwardList(t, f)
}

func TestServiceAwardRefusals(t *testing.T) {
	t.Parallel()
	runAwardRefusals(t, newFixture(t, memoryStore))
}

func TestPostgresAwardRefusals(t *testing.T) {
	f, _ := postgresFixture(t)
	runAwardRefusals(t, f)
}

func TestServiceOrganizerAwards(t *testing.T) {
	t.Parallel()
	runOrganizerAwards(t, newFixture(t, memoryStore))
}

func TestPostgresOrganizerAwards(t *testing.T) {
	f, _ := postgresFixture(t)
	runOrganizerAwards(t, f)
}

// ranged is an Award for the places from first to last.
func (f fixture) ranged(t *testing.T, id uuid.UUID, title string, first, last int) competition.Award {
	t.Helper()
	a, err := f.svc.CreateAward(t.Context(), agcLeader, id, competition.AwardRankRange,
		competition.AwardInput{Title: &title, RankFrom: &first, RankTo: &last})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (f fixture) manual(t *testing.T, id uuid.UUID, title string) competition.Award {
	t.Helper()
	a, err := f.svc.CreateAward(t.Context(), agcLeader, id, competition.AwardManual, competition.AwardInput{Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (f fixture) give(t *testing.T, id, awardID, entrantID uuid.UUID) competition.Award {
	t.Helper()
	a, err := f.svc.GiveAward(t.Context(), agcLeader, id, awardID, entrantID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// won is each Entrant's Awards in rows, their titles joined.
func won(rows []competition.ResultRow, entrants []uuid.UUID) []string {
	out := make([]string, len(entrants))
	for _, r := range rows {
		titles := make([]string, len(r.Awards))
		for i, a := range r.Awards {
			titles[i] = a.Title
		}
		if at := slices.Index(entrants, r.EntrantID); at >= 0 {
			out[at] = strings.Join(titles, ", ")
		}
	}
	return out
}

func wantWon(t *testing.T, what string, rows []competition.ResultRow, entrants []uuid.UUID, want ...string) {
	t.Helper()
	if got := won(rows, entrants); !slices.Equal(got, want) {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// A range goes to each of its places, shared ones to everyone on them; a
// manual one to whom it is given. A version keeps what it gave: a change
// after it is published in the next one.
func runAwards(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 80, 80, 60, 50)
	f.run(t, c)
	plain := f.preview(t, c.ID)
	if len(plain.Warnings) != 1 || plain.Rows[0].Awards == nil {
		t.Errorf("without an award: %+v %+v", plain.Warnings, plain.Rows[0])
	}

	first := f.ranged(t, c.ID, "Birincilik", 1, 1)
	second := f.ranged(t, c.ID, "İkincilik", 2, 2)
	f.ranged(t, c.ID, "Mansiyon", 4, 10)
	design := f.manual(t, c.ID, "En iyi tasarım")
	f.give(t, c.ID, design.ID, e[3])
	if got := f.give(t, c.ID, design.ID, e[3]); !slices.Equal(got.Recipients, []uuid.UUID{e[3]}) {
		t.Errorf("given twice: %v", got.Recipients)
	}
	if _, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: plain.BasedOn}); !errors.Is(err, competition.ErrResultChanged) {
		t.Errorf("publishing what had no awards: %v", err)
	}
	preview := f.preview(t, c.ID)
	ofFirst := []string{"Birincilik", "Birincilik", "", "Mansiyon, En iyi tasarım"}
	wantWon(t, "preview", preview.Rows, e, ofFirst...)
	if got := warned(preview, competition.WarningRanksWithoutAward); !slices.Equal(got, []uuid.UUID{e[2]}) {
		t.Errorf("places without an award: %v", got)
	}
	at := slices.IndexFunc(preview.Warnings, func(w competition.ResultWarning) bool { return w.Code == competition.WarningAwardsWithoutEntrant })
	if at < 0 || !slices.Equal(preview.Warnings[at].AwardIDs, []uuid.UUID{second.ID}) || preview.Warnings[at].EntrantIDs == nil {
		t.Errorf("awards nobody gets: %+v", preview.Warnings)
	}
	if got := warned(preview, competition.WarningOrganizerAwards); got != nil {
		t.Errorf("no organizer competes: %v", got)
	}
	f.publish(t, c.ID, "")
	if got := f.get(t, c.ID); got.UnpublishedChanges || !f.preview(t, c.ID).NothingToPublish {
		t.Error("published awards are no change")
	}

	if _, err := f.svc.UpdateAward(ctx, agcLeader, c.ID, first.ID, competition.AwardInput{Title: new("Şampiyon")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.TakeAward(ctx, agcLeader, c.ID, design.ID, e[3]); err != nil {
		t.Fatal(err)
	}
	f.give(t, c.ID, design.ID, e[2])
	if got := f.get(t, c.ID); !got.UnpublishedChanges {
		t.Error("changed awards are unpublished")
	}
	wantWon(t, "the first version", f.result(t, c.ID, 1).Rows, e, ofFirst...)
	if err := f.svc.DeleteAward(ctx, agcLeader, c.ID, first.ID); !errors.Is(err, competition.ErrAwardPublished) {
		t.Errorf("deleting a published award: %v", err)
	}
	f.publish(t, c.ID, "Ödüller düzeltildi")
	wantWon(t, "the second version", f.result(t, c.ID, 2).Rows, e, "Şampiyon", "Şampiyon", "En iyi tasarım", "Mansiyon")

	if a, err := f.svc.ArchiveAward(ctx, agcLeader, c.ID, first.ID); err != nil || a.ArchivedAt == nil || !a.Published {
		t.Fatalf("archived %+v %v", a, err)
	}
	f.publish(t, c.ID, "Birincilik kalktı")
	wantWon(t, "without the archived one", f.result(t, c.ID, 3).Rows, e, "", "", "En iyi tasarım", "Mansiyon")
	wantWon(t, "the first version still", f.result(t, c.ID, 1).Rows, e, ofFirst...)

	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, e[2], "Çekildi"); err != nil {
		t.Fatal(err)
	}
	if got := warned(f.preview(t, c.ID), competition.WarningRecipientsNotInResult); !slices.Equal(got, []uuid.UUID{e[2]}) {
		t.Errorf("given to one who is out: %v", got)
	}
	if _, err := f.events.Publish(ctx, f.event.ID, nil, false); err != nil {
		t.Fatal(err)
	}
	public, err := f.public().Result(ctx, f.get(t, c.ID).Slug)
	if err != nil || len(public.Rows) != 4 {
		t.Fatalf("public %+v %v", public, err)
	}
	if !slices.Equal(public.Rows[2].Awards, []string{"En iyi tasarım"}) || public.Rows[0].Awards == nil || len(public.Rows[0].Awards) != 0 {
		t.Errorf("public awards %+v", public.Rows)
	}
}

// The list keeps its order, an unpublished Award goes for good, and each
// change leaves its row in the history.
func runAwardList(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 10)
	list := func() string {
		t.Helper()
		awards, err := f.svc.Awards(ctx, agcLeader, c.ID)
		if err != nil || awards == nil {
			t.Fatalf("%v %v", awards, err)
		}
		titles := make([]string, len(awards))
		for i, a := range awards {
			titles[i] = a.Title
			if a.Position != i+1 || a.Recipients == nil {
				t.Errorf("%s: %+v", a.Title, a)
			}
		}
		return strings.Join(titles, " ")
	}
	if got := list(); got != "" {
		t.Errorf("a new competition's: %q", got)
	}
	a := f.ranged(t, c.ID, "A", 1, 3)
	f.ranged(t, c.ID, "B", 1, 1)
	d := f.manual(t, c.ID, "D")
	if _, err := f.svc.CreateAward(ctx, agcLeader, c.ID, competition.AwardRankRange,
		competition.AwardInput{Title: new(" C "), RankFrom: new(2), Position: new(1)}); err != nil {
		t.Fatal(err)
	}
	if got := list(); got != "C A B D" {
		t.Errorf("order %q", got)
	}
	moved, err := f.svc.UpdateAward(ctx, agcLeader, c.ID, a.ID, competition.AwardInput{Position: new(4), RankTo: new(2)})
	if err != nil || moved.Position != 4 || *moved.RankFrom != 1 || *moved.RankTo != 2 {
		t.Fatalf("moved %+v %v", moved, err)
	}
	if got := list(); got != "C B D A" {
		t.Errorf("after the move %q", got)
	}
	if _, err := f.svc.UpdateAward(ctx, agcLeader, c.ID, a.ID, competition.AwardInput{Title: new("A"), Position: new(4)}); err != nil {
		t.Fatal(err)
	}
	f.give(t, c.ID, d.ID, e[0])
	for range 2 {
		if _, err := f.svc.ArchiveAward(ctx, agcLeader, c.ID, d.ID); err != nil {
			t.Fatal(err)
		}
	}
	if back, err := f.svc.RestoreAward(ctx, agcLeader, c.ID, d.ID); err != nil || back.ArchivedAt != nil || len(back.Recipients) != 1 {
		t.Fatalf("restored %+v %v", back, err)
	}
	if err := f.svc.DeleteAward(ctx, agcLeader, c.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if got := list(); got != "C B A" {
		t.Errorf("after the deletion %q", got)
	}

	history, err := f.svc.History(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []audit.Kind
	for _, h := range history {
		if h.Data.AwardID == nil {
			continue
		}
		kinds = append(kinds, h.Kind)
		switch h.Kind {
		case audit.AwardUpdated:
			if h.Data.Award != "A" || !slices.Equal(h.Data.Fields, []string{"rankTo", "position"}) {
				t.Errorf("updated %+v", h.Data)
			}
		case audit.AwardGiven:
			if h.Data.EntrantID == nil || *h.Data.EntrantID != e[0] {
				t.Errorf("given %+v", h.Data)
			}
		case audit.AwardDeleted:
			if h.Data.Award != "D" || h.Basis != string(authz.BasisLeader) {
				t.Errorf("deleted %+v", h)
			}
		}
	}
	want := []audit.Kind{
		audit.AwardDeleted, audit.AwardRestored, audit.AwardArchived, audit.AwardGiven, audit.AwardUpdated,
		audit.AwardCreated, audit.AwardCreated, audit.AwardCreated, audit.AwardCreated,
	}
	if !slices.Equal(kinds, want) {
		t.Errorf("history %v, want %v", kinds, want)
	}
}

func runAwardRefusals(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 10, 5)
	first, design := f.ranged(t, c.ID, "Birincilik", 1, 1), f.manual(t, c.ID, "En iyi tasarım")
	for _, tt := range []struct {
		kind string
		in   competition.AwardInput
		want competition.InvalidReason
	}{
		{competition.AwardManual, competition.AwardInput{}, competition.ErrAwardTitleRequired},
		{competition.AwardManual, competition.AwardInput{Title: new(" ")}, competition.ErrAwardTitleRequired},
		{competition.AwardManual, competition.AwardInput{Title: new(strings.Repeat("ş", 201))}, competition.ErrAwardTitleTooLong},
		{"random", competition.AwardInput{Title: new("x")}, competition.ErrAwardKind},
		{competition.AwardManual, competition.AwardInput{Title: new("x"), RankFrom: new(1)}, competition.ErrAwardRanks},
		{competition.AwardRankRange, competition.AwardInput{Title: new("x")}, competition.ErrAwardRanks},
		{competition.AwardRankRange, competition.AwardInput{Title: new("x"), RankTo: new(3)}, competition.ErrAwardRanks},
		{competition.AwardRankRange, competition.AwardInput{Title: new("x"), RankFrom: new(0)}, competition.ErrAwardRanks},
		{competition.AwardRankRange, competition.AwardInput{Title: new("x"), RankFrom: new(3), RankTo: new(2)}, competition.ErrAwardRanks},
		{competition.AwardManual, competition.AwardInput{Title: new("x"), Position: new(4)}, competition.ErrAwardPosition},
	} {
		_, err := f.svc.CreateAward(ctx, agcLeader, c.ID, tt.kind, tt.in)
		wantInvalidReason(t, err, tt.want)
	}
	_, err := f.svc.UpdateAward(ctx, agcLeader, c.ID, first.ID, competition.AwardInput{RankFrom: new(2)})
	wantInvalidReason(t, err, competition.ErrAwardRanks)
	_, err = f.svc.GiveAward(ctx, agcLeader, c.ID, first.ID, e[0])
	wantInvalidReason(t, err, competition.ErrAwardNotManual)

	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, e[1], "Çekildi"); err != nil {
		t.Fatal(err)
	}
	other := f.create(t)
	refused := map[string]struct{ err, want error }{}
	try := func(what string, want error, call func() error) {
		refused[what] = struct{ err, want error }{call(), want}
	}
	give := func(p authz.Principal, id, award, entrant uuid.UUID) func() error {
		return func() error { _, err := f.svc.GiveAward(ctx, p, id, award, entrant); return err }
	}
	try("one who is out", competition.ErrUnknownEntrant, give(agcLeader, c.ID, design.ID, e[1]))
	try("nobody", competition.ErrUnknownEntrant, give(agcLeader, c.ID, design.ID, uuid.New()))
	try("no award", competition.ErrAwardNotFound, give(agcLeader, c.ID, uuid.New(), e[0]))
	try("a member", competition.ErrForbidden, give(agcMember, c.ID, design.ID, e[0]))
	try("another competition's", competition.ErrAwardNotFound, func() error { return f.svc.DeleteAward(ctx, agcLeader, other.ID, design.ID) })
	try("a member's list", competition.ErrForbidden, func() error { _, err := f.svc.Awards(ctx, agcMember, c.ID); return err })
	try("a member's award", competition.ErrForbidden, func() error {
		_, err := f.svc.CreateAward(ctx, agcMember, c.ID, competition.AwardManual, competition.AwardInput{Title: new("x")})
		return err
	})
	if _, err := f.svc.ArchiveAward(ctx, agcLeader, c.ID, design.ID); err != nil {
		t.Fatal(err)
	}
	try("an archived one", competition.ErrAwardNotFound, give(agcLeader, c.ID, design.ID, e[0]))
	try("editing an archived one", competition.ErrAwardNotFound, func() error {
		_, err := f.svc.UpdateAward(ctx, agcLeader, c.ID, design.ID, competition.AwardInput{Title: new("x")})
		return err
	})
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "İptal"); err != nil {
		t.Fatal(err)
	}
	try("a cancelled competition", competition.ErrStatus, func() error { return f.svc.DeleteAward(ctx, agcLeader, c.ID, first.ID) })
	if err := f.svc.Archive(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	try("an archived competition", competition.ErrNotFound, func() error { return f.svc.DeleteAward(ctx, agcLeader, c.ID, first.ID) })
	for what, got := range refused {
		if !errors.Is(got.err, got.want) {
			t.Errorf("%s: %v, want %v", what, got.err, got.want)
		}
	}
}

// Whoever ran the Competition may win, the preview says so; they do not give
// it to themselves.
func runOrganizerAwards(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c := f.create(t)
	leaders, someone, coOrganizer := f.owned(t, agcLeader), f.registered(t, "Ada", "Lovelace"), f.registered(t, "Grace", "Hopper")
	if _, err := f.events.SetCoOrganizers(ctx, event.CoOrganizersWrite{
		EventID: f.event.ID, OwnerTeam: f.event.OwnerTeam, People: []uuid.UUID{*coOrganizer.OwnerID},
	}); err != nil {
		t.Fatal(err)
	}
	entrants, err := f.svc.AddEntrants(ctx, ykMember, c.ID, []uuid.UUID{leaders.ID, someone.ID, coOrganizer.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entrants {
		if _, err := f.svc.SetScore(ctx, ykMember, c.ID, competition.ScoreInput{EntrantID: e.ID, Points: pts(5)}); err != nil {
			t.Fatal(err)
		}
	}
	design := f.manual(t, c.ID, "En iyi tasarım")
	if _, err := f.svc.GiveAward(ctx, agcLeader, c.ID, design.ID, entrants[0].ID); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Errorf("giving it to oneself: %v", err)
	}
	f.give(t, c.ID, design.ID, entrants[1].ID)
	if got := warned(f.preview(t, c.ID), competition.WarningOrganizerAwards); got != nil {
		t.Errorf("an award of someone who ran nothing: %v", got)
	}
	f.ranged(t, c.ID, "Birincilik", 1, 1)
	got := warned(f.preview(t, c.ID), competition.WarningOrganizerAwards)
	if want := []uuid.UUID{entrants[0].ID, entrants[2].ID}; len(got) != 2 || !slices.Contains(got, want[0]) || !slices.Contains(got, want[1]) {
		t.Errorf("organizers' awards: %v, want %v", got, want)
	}

	// Who only added the Entrants ran it too; another person wrote the score.
	added := f.create(t)
	own, err := f.svc.AddEntrants(ctx, ykMember, added.ID, []uuid.UUID{f.owned(t, ykMember).ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, added.ID, competition.ScoreInput{EntrantID: own[0].ID, Points: pts(5)}); err != nil {
		t.Fatal(err)
	}
	f.ranged(t, added.ID, "Birincilik", 1, 1)
	if got := warned(f.preview(t, added.ID), competition.WarningOrganizerAwards); len(got) != 1 || got[0] != own[0].ID {
		t.Errorf("the award of who added the Entrants: %v, want %v", got, own[0].ID)
	}

	// So did who only added a team they are in.
	teams := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	squad, err := f.svc.AddTeam(ctx, ykMember, teams.ID, "Kediler", memberTickets(own[0]))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, teams.ID, competition.ScoreInput{EntrantID: squad.ID, Points: pts(5)}); err != nil {
		t.Fatal(err)
	}
	f.ranged(t, teams.ID, "Birincilik", 1, 1)
	if got := warned(f.preview(t, teams.ID), competition.WarningOrganizerAwards); len(got) != 1 || got[0] != squad.ID {
		t.Errorf("the award of who added the team: %v, want %v", got, squad.ID)
	}

	// The Competition's staff run it before they write anything.
	helped := f.create(t)
	helper := f.registered(t, "Katherine", "Johnson")
	theirs, err := f.svc.AddEntrants(ctx, ykMember, helped.ID, []uuid.UUID{helper.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, helped.ID, competition.ScoreInput{EntrantID: theirs[0].ID, Points: pts(5)}); err != nil {
		t.Fatal(err)
	}
	f.ranged(t, helped.ID, "Birincilik", 1, 1)
	if got := warned(f.preview(t, helped.ID), competition.WarningOrganizerAwards); got != nil {
		t.Errorf("before they are staff: %v", got)
	}
	f.assigned(t, helped.ID, authz.Principal{ID: helper.OwnerID.String()})
	if got := warned(f.preview(t, helped.ID), competition.WarningOrganizerAwards); len(got) != 1 || got[0] != theirs[0].ID {
		t.Errorf("the award of the staff: %v, want %v", got, theirs[0].ID)
	}
}

func TestServiceSeriesCountsAwards(t *testing.T) {
	t.Parallel()
	runSeriesCountsAwards(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesCountsAwards(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesCountsAwards(t, f)
}

// count_awards counts each Award of the last published versions.
func runSeriesCountsAwards(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	sr := f.series(t)
	if _, err := f.svc.UpdateSeries(ctx, agcLeader, sr.ID, competition.SeriesInput{Aggregation: new(competition.AggregateCountAwards)}); err != nil {
		t.Fatal(err)
	}
	ada, linus := f.person(t, "Ada", "Lovelace"), f.person(t, "Linus", "Torvalds")
	one, entrants := f.week(t, sr.ID, event.Event{}, weekScore{ada, 50}, weekScore{linus, 40})
	two, _ := f.week(t, sr.ID, event.Event{}, weekScore{ada, 50}, weekScore{linus, 60})
	for _, c := range []uuid.UUID{one.ID, two.ID} {
		f.ranged(t, c, "Birincilik", 1, 1)
		f.ranged(t, c, "İlk üç", 1, 3)
	}
	f.give(t, one.ID, f.manual(t, one.ID, "En iyi tasarım").ID, entrants[1].ID)
	_, got := f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "before they are published", got, "1 Ada Lovelace 0 2", "1 Linus Torvalds 0 2")
	f.publish(t, one.ID, "Ödüller")
	f.publish(t, two.ID, "Ödüller")
	_, got = f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "published", got, "1 Linus Torvalds 4 2", "2 Ada Lovelace 3 2")
}
