package recordnotice_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/recordnotice"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// results are the notices of published results. SkyNotify takes a notice
// once under a key, and answers whom answers names with that status.
type results struct {
	*outbox
	store   *competition.PostgresStore
	svc     competition.Service
	tickets *ticket.PostgresStore
	lead    authz.Principal
	event   event.Event
	keys    map[string]bool
	answers map[string]int
	// site is the club site's root, "" with the public pages off; url is
	// where the next notices must link.
	site, url string
}

func newResults(t *testing.T) *results {
	o := newOutbox(t)
	events := event.NewPostgresStore(o.pool)
	ev, err := events.Create(t.Context(), event.Event{Name: "AGC Buluşması", Location: "YTÜ", OwnerTeam: "AGC"})
	if err != nil {
		t.Fatal(err)
	}
	store := competition.NewPostgresStore(o.pool)
	return &results{
		outbox: o, store: store, tickets: ticket.NewPostgresStore(o.pool), event: ev,
		svc:  competition.NewService(store, events, authz.NewAuthorizer(authz.DefaultPolicy())),
		lead: authz.Principal{ID: o.person("Leyla", "Test").String(), Groups: []string{"/UYELER/ARGE/ALGOLAB/AGC/LIDERLER"}},
		keys: map[string]bool{}, answers: map[string]int{},
	}
}

func (r *results) take(key, who string, n notice) error {
	if status := r.answers[who]; status != 0 {
		return &mail.SendError{Status: status}
	}
	if !r.keys[key] {
		r.keys[key] = true
		r.sent = append(r.sent, n)
	}
	return nil
}

func (r *results) RecordNotice(_ context.Context, typ, key string, person uuid.UUID, vars map[string]any) error {
	return r.take(key, person.String(), notice{typ: typ, person: person, vars: vars})
}

func (r *results) RecordMail(_ context.Context, typ, key, email, fullName string, vars map[string]string) error {
	n := notice{typ: typ, email: email, name: fullName, vars: map[string]any{}}
	for k, v := range vars {
		n.vars[k] = v
	}
	return r.take(key, email, n)
}

func (r *results) ticket(tk ticket.Ticket) uuid.UUID {
	r.t.Helper()
	tk.EventID = r.event.ID
	created, err := r.tickets.Create(r.t.Context(), tk)
	if err != nil {
		r.t.Fatal(err)
	}
	return created.ID
}

func (r *results) member(person uuid.UUID) uuid.UUID {
	return r.ticket(ticket.Ticket{TicketType: ticket.Registered, OwnerID: &person})
}

func (r *results) guest(first, last, email string) uuid.UUID {
	return r.ticket(ticket.Ticket{TicketType: ticket.Guest, GuestFirstName: first, GuestLastName: last, GuestEmail: email})
}

func (r *results) score(c, entrant uuid.UUID, points int64) {
	r.t.Helper()
	list, err := r.svc.Entries(r.t.Context(), r.lead, c)
	if err != nil {
		r.t.Fatal(err)
	}
	in := competition.ScoreInput{EntrantID: entrant, Points: scoring.Points(points * scoring.Scale)}
	for _, e := range list {
		if e.EntrantID == entrant && e.RevokedAt == nil {
			in.ReplacesID, in.Reason = &e.ID, "Düzeltme"
		}
	}
	if _, err := r.svc.SetScore(r.t.Context(), r.lead, c, in); err != nil {
		r.t.Fatal(err)
	}
}

// running is a running individual Competition with a scored Entrant of each
// Ticket.
func (r *results) running(name string, tickets ...uuid.UUID) (uuid.UUID, []uuid.UUID) {
	r.t.Helper()
	ctx := r.t.Context()
	c, err := r.svc.Create(ctx, r.lead, r.event.ID, competition.CreateInput{Name: name})
	if err != nil {
		r.t.Fatal(err)
	}
	added, err := r.svc.AddEntrants(ctx, r.lead, c.ID, tickets)
	if err != nil {
		r.t.Fatal(err)
	}
	entrants := make([]uuid.UUID, len(added))
	for i, e := range added {
		entrants[i] = e.ID
		r.score(c.ID, e.ID, int64(100-i))
	}
	r.start(c.ID)
	return c.ID, entrants
}

func (r *results) start(id uuid.UUID) {
	r.t.Helper()
	if _, err := r.svc.Open(r.t.Context(), r.lead, id); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.svc.Start(r.t.Context(), r.lead, id); err != nil {
		r.t.Fatal(err)
	}
}

func (r *results) publish(id uuid.UUID, reason string) {
	r.t.Helper()
	preview, err := r.svc.PreviewResult(r.t.Context(), r.lead, id)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.svc.PublishResult(r.t.Context(), r.lead, id, competition.PublishInput{BasedOn: preview.BasedOn, Reason: reason}); err != nil {
		r.t.Fatal(err)
	}
}

// told runs the queue once its delay is over and checks who heard of the
// result of the Competition id (a person's id or a guest's address), what
// they were told and what still waits.
func (r *results) told(when string, id uuid.UUID, name string, waiting int, want ...string) {
	r.t.Helper()
	ctx := r.t.Context()
	sender, err := recordnotice.NewResults(r.pool, r, r.site)
	if err != nil {
		r.t.Fatal(err)
	}
	var early int
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM mail_outbox WHERE attempts = 0 AND next_attempt_at <= now()`).Scan(&early); err != nil || early != 0 {
		r.t.Fatalf("%s: %d due before their delay: %v", when, early, err)
	}
	r.exec(`UPDATE mail_outbox SET next_attempt_at = now() WHERE done_at IS NULL`)
	r.sent = nil
	worker := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(r.pool), map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindCompetitionResultPublished: sender}, r.t.Logf)
	if _, err := worker.Pass(ctx, 100); err != nil {
		r.t.Fatal(err)
	}
	vars := map[string]any{"CompetitionId": id.String(), "CompetitionName": name, "EventId": r.event.ID.String(), "EventName": "AGC Buluşması",
		"OwnerTeam": "AGC", "ResultUrl": r.url, "Theme": "", "EventBannerUrl": ""}
	var got []string
	for _, n := range r.sent {
		who := n.email
		if n.person != uuid.Nil {
			who = n.person.String()
		}
		got = append(got, who)
		if n.typ != mail.CompetitionResultPublishedType || len(n.vars) != len(vars) {
			r.t.Fatalf("%s: told %+v", when, n)
		}
		for k, v := range vars {
			if n.vars[k] != v {
				r.t.Fatalf("%s: %s is %v, want %v", when, k, n.vars[k], v)
			}
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.t.Fatalf("%s: told %v, want %v", when, got, want)
	}
	var left int
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM mail_outbox WHERE done_at IS NULL`).Scan(&left); err != nil || left != waiting {
		r.t.Fatalf("%s: %d wait, want %d: %v", when, left, waiting, err)
	}
}

// Only the first published version is told, to everyone in it, a hidden name
// too, and never what it says. Off, nothing is queued.
func TestResultPublished(t *testing.T) {
	r := newResults(t)
	ctx := t.Context()
	ada, linus, grace := r.person("Ada", "Lovelace"), r.person("Linus", "Torvalds"), r.person("Grace", "Hopper")
	adaIn, linusIn, graceIn := r.member(ada), r.member(linus), r.member(grace)
	const konuk = "konuk@example.test"
	konukIn := r.guest(" Can ", "Konuk", konuk)

	off, _ := r.running("Kapalıyken", adaIn)
	r.publish(off, "")
	r.told("off", off, "", 0)

	r.store.NotifyResults(true)
	id, entrants := r.running("AGC 7. Hafta", adaIn, linusIn, konukIn)
	// Grace has no score, so she is not in the result.
	if _, err := r.svc.AddEntrants(ctx, r.lead, id, []uuid.UUID{graceIn}); err != nil {
		t.Fatal(err)
	}
	r.told("before a publication", id, "", 0)
	if err := r.svc.HideName(ctx, r.lead, id, entrants[1], "İtiraz"); err != nil {
		t.Fatal(err)
	}
	r.publish(id, "")
	r.told("published", id, "AGC 7. Hafta", 0, ada.String(), linus.String(), konuk)
	for _, n := range r.sent {
		if n.email == konuk && (n.person != uuid.Nil || n.name != "Can Konuk") {
			t.Errorf("guest told %+v", n)
		}
	}

	r.score(id, entrants[2], 500)
	r.publish(id, "Puan düzeltildi")
	r.told("corrected", id, "", 0)
	r.score(off, latestEntrant(t, r, off), 7)
	r.publish(off, "Puan düzeltildi")
	r.told("corrected, published while off", off, "", 0)
}

func latestEntrant(t *testing.T, r *results, id uuid.UUID) uuid.UUID {
	t.Helper()
	list, err := r.svc.Entrants(t.Context(), r.lead, id)
	if err != nil || len(list) == 0 {
		t.Fatalf("entrants %v %v", list, err)
	}
	return list[0].ID
}

// Each member of a published team is told on their own; whom SkyNotify
// refuses or cannot take now keeps nobody else from it, and nobody is told
// twice when the notice is tried again.
func TestResultPublishedToATeam(t *testing.T) {
	r := newResults(t)
	ctx := t.Context()
	r.store.NotifyResults(true)
	ada, linus := r.person("Ada", "Lovelace"), r.person("Linus", "Torvalds")
	const konuk, bozuk = "konuk@example.test", "bozuk@example.test"
	tickets := []uuid.UUID{r.member(ada), r.member(linus), r.guest("Can", "Konuk", konuk), r.guest("Bora", "Konuk", bozuk)}
	c, err := r.svc.Create(ctx, r.lead, r.event.ID, competition.CreateInput{Name: "Hackathon", EntrantMode: competition.ModeTeam})
	if err != nil {
		t.Fatal(err)
	}
	team, err := r.svc.AddTeam(ctx, r.lead, c.ID, "Kediler", tickets)
	if err != nil {
		t.Fatal(err)
	}
	r.score(c.ID, team.ID, 10)
	r.start(c.ID)
	r.publish(c.ID, "")
	r.answers[linus.String()], r.answers[bozuk] = 503, 400
	r.told("one not taken, one refused", c.ID, "Hackathon", 1, ada.String(), konuk)
	delete(r.answers, linus.String())
	r.told("tried again", c.ID, "Hackathon", 0, linus.String())
	var outcome, code string
	if err := r.pool.QueryRow(ctx, `SELECT outcome, error_code FROM mail_outbox`).Scan(&outcome, &code); err != nil || outcome != string(mailoutbox.Refused) || !strings.HasSuffix(code, "400") {
		t.Errorf("settled %s %s: %v", outcome, code, err)
	}
}

// Who has nothing to read of the result any more is not told.
func TestResultPublishedToNobody(t *testing.T) {
	r := newResults(t)
	ctx := t.Context()
	r.store.NotifyResults(true)
	ada, linus, grace := r.person("Ada", "Lovelace"), r.person("Linus", "Torvalds"), r.person("Grace", "Hopper")
	adaIn, linusIn, graceIn := r.member(ada), r.member(linus), r.member(grace)

	id, entrants := r.running("Erken çıkan", adaIn, linusIn, graceIn)
	r.publish(id, "")
	if _, err := user.NewPostgresStore(r.pool).RequestDeletion(ctx, ada, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Withdraw(ctx, r.lead, id, entrants[1], "Çekildi"); err != nil {
		t.Fatal(err)
	}
	r.told("one is being erased, one withdrew", id, "Erken çıkan", 0, grace.String())

	id, _ = r.running("İptal", graceIn)
	r.publish(id, "")
	r.exec(`UPDATE competitions SET status = 'cancelled', cancel_reason = 'x' WHERE id = $1`, id)
	r.told("cancelled meanwhile", id, "", 0)

	id, _ = r.running("Arşiv", graceIn)
	r.publish(id, "")
	if err := r.svc.Archive(ctx, r.lead, id); err != nil {
		t.Fatal(err)
	}
	r.told("archived meanwhile", id, "", 0)

	id, _ = r.running("Gizli etkinlik", graceIn)
	r.publish(id, "")
	r.exec(`UPDATE events SET status = 'draft' WHERE id = $1`, r.event.ID)
	r.told("the Event is a draft", id, "", 0)
	if _, err := recordnotice.NewResults(r.pool, nil, ""); err == nil || errors.Is(err, mailoutbox.ErrNothingToSend) {
		t.Errorf("without SkyNotify: %v", err)
	}
}

// The notice links to the public page only while the pages are on and the
// Competition's own result is public, as it is when the notice is sent.
func TestResultPublishedLink(t *testing.T) {
	r := newResults(t)
	r.store.NotifyResults(true)
	ada := r.person("Ada", "Lovelace")
	adaIn := r.member(ada)
	const site = "https://site.example.test"
	for _, tc := range []struct {
		name                  string
		pages, public, linked bool
	}{
		{"both on", true, true, true},
		{"the Competition not public", true, false, false},
		{"the pages off", false, true, false},
		{"both off", false, false, false},
	} {
		id, _ := r.running(tc.name, adaIn)
		c, err := r.svc.Get(t.Context(), r.lead, id)
		if err != nil {
			t.Fatal(err)
		}
		if !c.PublicResults || c.Slug == "" {
			t.Fatalf("%s: public %v, slug %q", tc.name, c.PublicResults, c.Slug)
		}
		r.publish(id, "")
		// Hidden only after the publication: the sending reads it.
		if !tc.public {
			if _, err := r.svc.Update(t.Context(), r.lead, id, competition.UpdateInput{PublicResults: new(false)}); err != nil {
				t.Fatal(err)
			}
		}
		r.site, r.url = "", ""
		if tc.pages {
			r.site = site
		}
		if tc.linked {
			r.url = site + "/yarisma/" + c.Slug
		}
		r.told(tc.name, id, tc.name, 0, ada.String())
	}
}

// printer renders the certificates and mails nobody.
type printer struct{}

func (printer) PDF(context.Context, string) ([]byte, error) { return []byte("%PDF-1.4"), nil }

func (printer) Certificate(context.Context, string, string, map[string]string) {}

// The result of several Stages goes where any other does: its notice, its
// Awards' certificates and the Series are of whom it ranks, by the places and
// scores the rule gives, and never of who stayed in the first Stage.
func TestResultOfSeveralStages(t *testing.T) {
	r := newResults(t)
	ctx := t.Context()
	r.store.NotifyResults(true)
	ada, linus, grace := r.person("Ada", "Lovelace"), r.person("Linus", "Torvalds"), r.person("Grace", "Hopper")
	c, err := r.svc.Create(ctx, r.lead, r.event.ID, competition.CreateInput{Name: "AGC Finali"})
	if err != nil {
		t.Fatal(err)
	}
	added, err := r.svc.AddEntrants(ctx, r.lead, c.ID, []uuid.UUID{r.member(ada), r.member(linus), r.member(grace)})
	if err != nil {
		t.Fatal(err)
	}
	entrant := map[string]uuid.UUID{}
	for _, e := range added {
		entrant[e.DisplayName] = e.ID
	}
	c, err = r.svc.AddStage(ctx, r.lead, c.ID, competition.AddStageInput{Name: "Final"})
	if err != nil {
		t.Fatal(err)
	}
	qualifier, final := c.Stages[0].ID, c.Stages[1].ID
	r.start(c.ID)
	score := func(stage uuid.UUID, name string, points int64) {
		t.Helper()
		in := competition.ScoreInput{EntrantID: entrant[name], StageID: &stage, Points: scoring.Points(points * scoring.Scale)}
		if _, err := r.svc.SetScore(ctx, r.lead, c.ID, in); err != nil {
			t.Fatal(err)
		}
	}
	score(qualifier, "Ada Lovelace", 100)
	score(qualifier, "Linus Torvalds", 90)
	score(qualifier, "Grace Hopper", 80)
	if _, err := r.svc.Advance(ctx, r.lead, c.ID, qualifier, competition.AdvanceInput{Rule: competition.AdvanceTopN, N: new(2), Reason: "İlk 2"}); err != nil {
		t.Fatal(err)
	}
	score(final, "Ada Lovelace", 5)
	score(final, "Linus Torvalds", 10)
	if _, err := r.svc.SetComposite(ctx, r.lead, c.ID, competition.CompositeInput{
		Composite: competition.Composite{Kind: scoring.WeightedSum, Normalization: scoring.NormalizeMax}, Reason: "Duyurudaki oranlar",
		Weights: []competition.StageWeight{{StageID: qualifier, Weight: 40 * scoring.Scale}, {StageID: final, Weight: 60 * scoring.Scale}},
	}); err != nil {
		t.Fatal(err)
	}
	for i, title := range []string{"Birincilik", "İkincilik", "Üçüncülük"} {
		if _, err := r.svc.CreateAward(ctx, r.lead, c.ID, competition.AwardRankRange, competition.AwardInput{Title: &title, RankFrom: new(i + 1), RankTo: new(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	series, err := r.svc.CreateSeries(ctx, r.lead, competition.SeriesInput{OwnerTeam: "AGC", Name: new("AGC")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SetSeries(ctx, r.lead, c.ID, &series.ID); err != nil {
		t.Fatal(err)
	}
	r.publish(c.ID, "")
	r.told("published", c.ID, "AGC Finali", 0, ada.String(), linus.String())

	table, err := r.svc.SeriesLeaderboard(ctx, r.lead, series.ID, competition.LeaderboardFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, row := range table.Rows {
		rows = append(rows, fmt.Sprintf("%d %s %s", row.Rank, row.DisplayName, row.Total))
	}
	if want := []string{"1 Linus Torvalds 96", "2 Ada Lovelace 70"}; !slices.Equal(rows, want) {
		t.Errorf("the Series has %q", rows)
	}

	certificates := certificate.NewServiceWithOptions(certificate.NewPostgresStore(r.pool), r.tickets, event.NewPostgresStore(r.pool), user.NewPostgresStore(r.pool),
		authz.NewAuthorizer(authz.DefaultPolicy()), printer{}, printer{}, certificate.Options{PublicAPIOrigin: "https://api.example.test"})
	issued, err := certificates.IssueAwards(ctx, r.lead, c.ID, 1)
	if err != nil || issued.Queued != 2 {
		t.Fatalf("issued %+v, %v", issued, err)
	}
	for {
		n, err := certificates.ProcessNext(ctx, 2)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	for person, want := range map[uuid.UUID]string{linus: "Birincilik", ada: "İkincilik", grace: ""} {
		mine, err := certificates.Mine(ctx, authz.Principal{ID: person.String()})
		if err != nil {
			t.Fatal(err)
		}
		var got string
		for _, one := range mine {
			got += one.Award.Title
		}
		if got != want {
			t.Errorf("%s has the certificates %q, want %q", person, got, want)
		}
	}
}
