package accessreview_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const (
	weblab  = "/UYELER/ARGE/WEBLAB"
	ai      = "/UYELER/ARGE/WEBLAB/AI"
	gamelab = "/UYELER/ARGE/GAMELAB"
	haber   = "/ROLLER/HABER"
)

// everything are the items of the fixture's club: no Leader group, no YK
// or DK, no app role given to a Team, no service account.
var everything = []string{
	"/ADMIN ada", "/ADMIN ali", haber + " can", gamelab + " gul", weblab + " can", weblab + " leyla", weblab + " mert", ai + " mert",
	"skyforms:access can",
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

// The yearly review opens on its first day, once: two replicas at a time,
// the day after and after it is closed, there is still one.
func TestYearlyReviewOpensOnce(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	f.setNow(firstDay.Add(-time.Second))
	f.run(t)
	if n := f.scalar(t, `SELECT count(*) FROM access_reviews`); n != 0 {
		t.Fatalf("%d reviews before the first day", n)
	}

	f.setNow(firstDay)
	other := f.replica(t, accessreview.ModeDryRun)
	var wg sync.WaitGroup
	for _, svc := range []*accessreview.Service{f.svc, other, f.svc, other} {
		wg.Go(func() {
			if err := svc.Run(t.Context()); err != nil && !errors.Is(err, accessreview.ErrLocked) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	r := f.running(t)
	if r.Kind != accessreview.KindYearly || r.SeasonID == nil || *r.SeasonID != f.season || r.Status != accessreview.StatusOpen || !r.DryRun ||
		!r.OpensAt.Equal(firstDay) || !r.ClosesAt.Equal(lastMoment) {
		t.Fatalf("review %+v", r)
	}
	if got := labels(f.items(t, "yekta", r.ID, accessreview.ItemFilter{})); !slices.Equal(got, sortedCopy(everything)) {
		t.Fatalf("items %q", got)
	}
	f.setNow(firstDay.Add(24 * time.Hour))
	f.run(t)
	if _, err := f.svc.Close(t.Context(), f.as(t, "yekta"), r.ID); err != nil {
		t.Fatal(err)
	}
	f.run(t)
	f.run(t)
	if n := f.scalar(t, `SELECT count(*) FROM access_reviews WHERE status = 'closed'`); n != 1 {
		t.Fatalf("%d closed reviews", n)
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_reviews`); n != 1 {
		t.Fatalf("%d reviews", n)
	}
}

// Off, no active season, two of them, or one that ends too soon: nothing.
func TestNoYearlyReview(t *testing.T) {
	f := newFixture(t, accessreview.ModeOff)
	none := func(why string) {
		t.Helper()
		f.run(t)
		if n := f.scalar(t, `SELECT count(*) FROM access_reviews`); n != 0 {
			t.Fatalf("%s: %d reviews", why, n)
		}
	}
	none("off")
	f.svc = f.replica(t, accessreview.ModeDryRun)
	f.setNow(time.Date(2027, 6, 28, 21, 0, 0, 0, time.UTC))
	none("the season ends tomorrow")
	f.setNow(firstDay)
	second, err := f.seasons.Get(t.Context(), f.season)
	if err != nil {
		t.Fatal(err)
	}
	second.ID = uuid.New()
	if _, err := f.seasons.Create(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	none("two active seasons")
	for _, id := range []uuid.UUID{f.season, second.ID} {
		if err := f.seasons.Archive(t.Context(), id, nil); err != nil {
			t.Fatal(err)
		}
	}
	none("no season")
}

// A read cut short writes no item: the review stays opening, answers
// nothing, and opens whole once Keycloak answers.
func TestHalfReadDoesNotOpen(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	for name, broken := range map[string]func(){
		"a branch is missing": func() { f.dir.lost = true },
		"a Group fails":       func() { f.dir.broken = f.groups[gamelab].String() },
		"an app role fails":   func() { f.dir.noRoles = true },
		"an app is not shown": func() { f.dir.noClient = true },
	} {
		f.dir.fail(broken)
		if err := f.svc.Run(t.Context()); err == nil {
			t.Fatalf("%s: the run is ok", name)
		}
		if r := f.running(t); r.Status != accessreview.StatusOpening || r.OpenedAt != nil {
			t.Fatalf("%s: %+v", name, r)
		}
		if n := f.scalar(t, `SELECT count(*) FROM access_review_items`); n != 0 {
			t.Fatalf("%s: %d items", name, n)
		}
		f.dir.fail(func() { f.dir.lost, f.dir.broken, f.dir.noRoles, f.dir.noClient = false, "", false, false })
	}
	id := f.running(t).ID
	_, err := f.svc.Decide(t.Context(), f.as(t, "yekta"), id, []accessreview.Answer{{ItemID: uuid.New(), Decision: accessreview.Keep}})
	refusal(t, err, 409, accessreview.CodeNotOpen)
	if r := f.opened(t); r.ID != id {
		t.Fatal("another review opened")
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_review_items`); n != len(everything) {
		t.Fatalf("%d items", n)
	}
}

// A review whose Keycloak never answered is closed without having opened.
func TestReviewThatNeverOpened(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	f.dir.fail(func() { f.dir.lost = true })
	if err := f.svc.Run(t.Context()); err == nil {
		t.Fatal("the run is ok")
	}
	f.setNow(lastMoment.Add(time.Minute))
	f.run(t)
	if n := f.scalar(t, `SELECT count(*) FROM access_reviews WHERE status = 'closed' AND opened_at IS NULL AND summary IS NULL`); n != 1 {
		t.Fatalf("%d", n)
	}
}

// A yearly review closed before it opened is not the season's: the next
// look starts another. One that opened is.
func TestUnopenedYearlyReviewDoesNotCount(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	f.dir.fail(func() { f.dir.lost = true })
	if err := f.svc.Run(t.Context()); err == nil {
		t.Fatal("the run is ok")
	}
	first := f.running(t).ID
	if v, err := f.svc.Close(t.Context(), f.as(t, "yekta"), first); err != nil || v.Status != accessreview.StatusClosed || v.OpenedAt != nil {
		t.Fatalf("%+v %v", v, err)
	}
	f.dir.fail(func() { f.dir.lost = false })
	second := f.opened(t)
	if second.ID == first || second.Kind != accessreview.KindYearly || second.SeasonID == nil || *second.SeasonID != f.season {
		t.Fatalf("%+v", second)
	}
	if _, err := f.svc.Close(t.Context(), f.as(t, "yekta"), second.ID); err != nil {
		t.Fatal(err)
	}
	f.run(t)
	f.run(t)
	if n := f.scalar(t, `SELECT count(*) FROM access_reviews`); n != 2 {
		t.Fatalf("%d reviews", n)
	}
}

// Who sees what: a reader everything, a Leader the Teams they manage and
// their own membership among them, anyone else nothing.
func TestEachReviewerSeesTheirOwn(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	for name, want := range map[string][]string{
		"ada": everything, "deniz": everything,
		"leyla": {weblab + " can", weblab + " leyla", weblab + " mert", ai + " mert"},
		"sena":  {ai + " mert"},
	} {
		if got := labels(f.items(t, name, r.ID, accessreview.ItemFilter{})); !slices.Equal(got, sortedCopy(want)) {
			t.Errorf("%s sees %q", name, got)
		}
	}
	for _, name := range []string{"mert", "nur"} {
		if _, err := f.svc.Items(t.Context(), f.as(t, name), r.ID, accessreview.ItemFilter{}); !errors.Is(err, identity.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := f.svc.List(t.Context(), f.as(t, name)); !errors.Is(err, identity.ErrForbidden) {
			t.Errorf("%s lists: %v", name, err)
		}
	}
	robot := f.as(t, "yekta")
	robot.ServiceAccount = true
	if _, err := f.svc.List(t.Context(), robot); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("a service account: %v", err)
	}
	if _, err := f.svc.Items(t.Context(), f.as(t, "ada"), uuid.New(), accessreview.ItemFilter{}); !errors.Is(err, accessreview.ErrNotFound) {
		t.Errorf("another review: %v", err)
	}

	// The filters narrow the same view, and never widen it.
	group := f.groups[gamelab]
	if got := f.items(t, "leyla", r.ID, accessreview.ItemFilter{GroupID: &group}); len(got) != 0 {
		t.Errorf("another Team's items: %q", labels(got))
	}
	if got := labels(f.items(t, "ada", r.ID, accessreview.ItemFilter{Scope: accessreview.ScopeAdmin})); !slices.Equal(got, []string{"/ADMIN ada", "/ADMIN ali"}) {
		t.Errorf("admin items: %q", got)
	}

	// What waits for each: never their own, and nothing for a reader.
	for name, want := range map[string]int{
		// YK: all but ADMIN's two, whose members answer for each other.
		"yekta": 7,
		// ADMIN: all but their own.
		"ada": 8, "leyla": 3, "sena": 1,
		// DK reads; deniz answers for GAMELAB alone, as its Leader.
		"deniz": 1,
	} {
		pending, err := f.svc.PendingFor(t.Context(), f.as(t, name))
		if err != nil || pending == nil || pending.PendingItems != want || pending.ID != r.ID || !pending.ClosesAt.Equal(lastMoment) {
			t.Errorf("%s: %+v %v, want %d", name, pending, err, want)
		}
		views, err := f.svc.List(t.Context(), f.as(t, name))
		if err != nil || len(views) != 1 || views[0].Pending != want {
			t.Errorf("%s: list %+v %v", name, views, err)
		}
		can := 0
		for _, item := range f.items(t, name, r.ID, accessreview.ItemFilter{}) {
			if item.CanDecide {
				can++
			}
		}
		if can != want {
			t.Errorf("%s: canDecide on %d items, want %d", name, can, want)
		}
	}
	for _, name := range []string{"mert", "nur"} {
		if pending, err := f.svc.PendingFor(t.Context(), f.as(t, name)); err != nil || pending != nil {
			t.Errorf("%s: %+v %v", name, pending, err)
		}
	}
}

// The items' pages follow each other without a gap or a repeat.
func TestItemPages(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	var got []string
	cursor := ""
	for range len(everything) + 1 {
		page, err := f.svc.Items(t.Context(), f.as(t, "yekta"), r.ID, accessreview.ItemFilter{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			got = append(got, f.label(item))
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if len(got) != len(everything) || !slices.Equal(sortedCopy(got), sortedCopy(everything)) {
		t.Fatalf("pages %q", got)
	}
	// By scope, then by Group: a Team's items are side by side.
	if !strings.HasPrefix(got[0], gamelab) || got[len(got)-1][:6] != "/ADMIN" {
		t.Fatalf("order %q", got)
	}
}

// What an item shows of the person: their name, a masked address and since
// when core knows them there.
func TestItemShowsThePerson(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	added := firstDay.Add(-100 * 24 * time.Hour)
	f.setNow(added)
	actor := teamaudit.Actor{ID: f.people["leyla"], Basis: teamaudit.BasisLeader, ViaGroupID: f.groups[weblab].String(), CorrelationID: "test", Client: "panel"}
	record := func(action teamaudit.Action, name string) {
		t.Helper()
		id, err := f.audit.Begin(t.Context(), teamaudit.Record{Actor: actor, Action: action, GroupID: f.groups[weblab].String(), GroupPath: weblab,
			TargetUserID: f.people[name]})
		if err == nil {
			err = f.audit.Finish(t.Context(), id, teamaudit.OutcomeOK, "", nil)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	record(teamaudit.ActionMemberAdd, "mert")
	record(teamaudit.ActionMemberAdd, "can")
	f.setNow(added.Add(time.Hour))
	record(teamaudit.ActionMemberRemove, "can")
	// A member who never signed in to core has no row there.
	stranger := uuid.New()
	f.dir.PutUser(identity.Person{ID: stranger, Username: "yabanci", Email: "yabanci@example.test", FirstName: "Yabancı", LastName: "Kişi"})
	f.join(t, stranger, weblab)
	f.setNow(firstDay)
	r := f.opened(t)
	items := f.items(t, "leyla", r.ID, accessreview.ItemFilter{})
	mert := items[weblab+" mert"]
	if mert.FirstName != "mert" || mert.LastName != "Test" || mert.Email == "" || strings.Contains(mert.Email, "mert") || mert.Since == nil || !mert.Since.Equal(added) ||
		mert.Decision != nil || mert.Self || !mert.CanDecide || mert.Gone {
		t.Fatalf("mert %+v", mert)
	}
	if can := items[weblab+" can"]; can.Since != nil {
		t.Fatalf("someone put back outside core has a since: %+v", can)
	}
	if other := items[weblab+" ?"]; other.FirstName != "Yabancı" || other.Email == "" || !other.CanDecide {
		t.Fatalf("without a core row: %+v", other)
	}
	if own := items[weblab+" leyla"]; !own.Self || own.CanDecide {
		t.Fatalf("own item %+v", own)
	}
	if n := f.scalar(t, `SELECT count(*) FROM information_schema.columns WHERE table_name IN ('access_review_items', 'access_reviews')
		AND (column_name LIKE '%name%' AND column_name <> 'role_name' OR column_name LIKE '%mail%')`); n != 0 {
		t.Fatalf("%d personal columns", n)
	}
}

// Nobody answers for themselves, a reader answers nothing, a Leader only
// their Teams'; one item refused writes none of the request.
func TestWhoAnswers(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	all := f.items(t, "ada", r.ID, accessreview.ItemFilter{})
	decide := func(name string, items ...string) (accessreview.Receipt, error) {
		var views []accessreview.ItemView
		for _, label := range items {
			views = append(views, all[label])
		}
		return f.svc.Decide(t.Context(), f.as(t, name), r.ID, answer(accessreview.Remove, views...))
	}
	for _, c := range []struct {
		name  string
		code  string
		items []string
	}{
		{"leyla", accessreview.CodeSelfReview, []string{weblab + " leyla"}},
		{"leyla", accessreview.CodeSelfReview, []string{weblab + " mert", weblab + " leyla"}},
		{"ada", accessreview.CodeSelfReview, []string{"/ADMIN ada"}},
		{"leyla", accessreview.CodeForbidden, []string{weblab + " mert", gamelab + " gul"}},
		{"leyla", accessreview.CodeForbidden, []string{haber + " can"}},
		{"leyla", accessreview.CodeForbidden, []string{"skyforms:access can"}},
		{"sena", accessreview.CodeForbidden, []string{weblab + " mert"}},
		{"deniz", accessreview.CodeForbidden, []string{weblab + " mert"}},
		{"deniz", accessreview.CodeForbidden, []string{"/ADMIN ada"}},
		{"mert", accessreview.CodeForbidden, []string{gamelab + " gul"}},
		// ADMIN has two members: YK does not answer for either.
		{"yekta", accessreview.CodeForbidden, []string{"/ADMIN ada"}},
	} {
		_, err := decide(c.name, c.items...)
		refused := refusal(t, err, 403, c.code)
		if len(refused.Items) != 1 || refused.Items[0].ItemID != all[c.items[len(c.items)-1]].ID || refused.Items[0].Code != c.code {
			t.Errorf("%s %q: %+v", c.name, c.items, refused.Items)
		}
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_review_items WHERE decision IS NOT NULL`); n != 0 {
		t.Fatalf("%d answers of refused requests", n)
	}
	for _, c := range []struct {
		name  string
		items []string
	}{
		{"leyla", []string{weblab + " mert", weblab + " can", ai + " mert"}},
		{"sena", []string{ai + " mert"}},
		{"deniz", []string{gamelab + " gul"}},
		{"yekta", []string{weblab + " leyla", haber + " can", "skyforms:access can"}},
		{"ada", []string{"/ADMIN ali", gamelab + " gul"}},
	} {
		if receipt, err := decide(c.name, c.items...); err != nil || receipt.Saved != len(c.items) || len(receipt.Gone) != 0 {
			t.Errorf("%s %q: %+v %v", c.name, c.items, receipt, err)
		}
	}

	// ada is ADMIN's only member left: YK answers for her.
	f.leave(t, f.people["ali"], "/ADMIN")
	if receipt, err := decide("yekta", "/ADMIN ada"); err != nil || receipt.Saved != 1 {
		t.Errorf("the only ADMIN member: %+v %v", receipt, err)
	}
	// A Leader taken out of the Leader group answers no more, at once.
	f.leave(t, f.people["leyla"], weblab+"/LIDERLER")
	_, err := decide("leyla", weblab+" mert")
	refusal(t, err, 403, accessreview.CodeForbidden)
	if n := f.scalar(t, `SELECT count(*) FROM access_review_items WHERE decided_by = $1`, f.people["leyla"]); n == 0 {
		t.Error("the answers they gave are gone")
	}
}

// A request is 1 to 200 answers, each item once, keep or remove.
func TestDecisionRequestLimits(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	item := f.items(t, "ada", r.ID, accessreview.ItemFilter{})[gamelab+" gul"]
	many := make([]accessreview.Answer, accessreview.MaxDecisions+1)
	for i := range many {
		many[i] = accessreview.Answer{ItemID: uuid.New(), Decision: accessreview.Keep}
	}
	yekta := f.as(t, "yekta")
	for name, answers := range map[string][]accessreview.Answer{
		"none": nil, "201": many, "twice": answer(accessreview.Keep, item, item), "unknown": answer("maybe", item),
		"no id": {{Decision: accessreview.Keep}},
	} {
		if _, err := f.svc.Decide(t.Context(), yekta, r.ID, answers); !errors.Is(err, accessreview.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// 200 with one that is there: the rest are nothing to answer.
	many[0].ItemID = item.ID
	receipt, err := f.svc.Decide(t.Context(), yekta, r.ID, many[:accessreview.MaxDecisions])
	if err != nil || receipt.Saved != 1 || len(receipt.Gone) != accessreview.MaxDecisions-1 {
		t.Fatalf("200: %d saved, %d gone, %v", receipt.Saved, len(receipt.Gone), err)
	}
}

// Two reviewers at once: neither request is lost or half written, and the
// later answer stays with who gave it.
func TestTwoReviewersAnswerAtOnce(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	all := f.items(t, "ada", r.ID, accessreview.ItemFilter{})
	team := []accessreview.ItemView{all[weblab+" mert"], all[weblab+" can"], all[ai+" mert"]}
	backwards := slices.Clone(team)
	slices.Reverse(backwards)
	for range 10 {
		var wg sync.WaitGroup
		for name, answers := range map[string][]accessreview.Answer{
			"leyla": answer(accessreview.Keep, team...), "yekta": answer(accessreview.Remove, backwards...),
		} {
			p := f.as(t, name)
			wg.Go(func() {
				if receipt, err := f.svc.Decide(t.Context(), p, r.ID, answers); err != nil || receipt.Saved != len(team) {
					t.Errorf("%s: %+v %v", name, receipt, err)
				}
			})
		}
		wg.Wait()
		// Whole requests follow each other: one reviewer's answers are all
		// there, never a mix.
		if n := f.scalar(t, `SELECT count(DISTINCT (decided_by, decision)) FROM access_review_items WHERE decision IS NOT NULL`); n != 1 {
			t.Fatalf("%d reviewers' answers are mixed", n)
		}
	}
	f.setNow(f.clock().Add(time.Hour))
	if _, err := f.svc.Decide(t.Context(), f.as(t, "sena"), r.ID, answer(accessreview.Keep, all[ai+" mert"])); err != nil {
		t.Fatal(err)
	}
	last := f.items(t, "leyla", r.ID, accessreview.ItemFilter{})[ai+" mert"]
	if last.Decision == nil || *last.Decision != accessreview.Keep || last.DecidedBy == nil || last.DecidedBy.ID != f.people["sena"] ||
		last.DecidedBy.Name != "sena Test" || last.DecidedAt == nil || !last.DecidedAt.Equal(f.clock()) {
		t.Fatalf("the last answer %+v", last)
	}
}

// What becomes of an item: the membership ends, the person comes back, the
// Team moves or is deleted.
func TestItemsFollowKeycloak(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	all := f.items(t, "ada", r.ID, accessreview.ItemFilter{})

	// Read again with the page; and the person who comes back waits for the
	// next review.
	f.leave(t, f.people["mert"], weblab)
	f.setNow(f.clock().Add(time.Hour))
	if item := f.items(t, "leyla", r.ID, accessreview.ItemFilter{})[weblab+" mert"]; !item.Gone || item.CanDecide {
		t.Fatalf("gone %+v", item)
	}
	f.join(t, f.people["mert"], weblab)
	f.addPerson(t, "yeni", weblab)
	got := f.items(t, "leyla", r.ID, accessreview.ItemFilter{})
	if !got[weblab+" mert"].Gone {
		t.Fatal("a person added again is back in this review")
	}
	if _, there := got[weblab+" yeni"]; there {
		t.Fatal("a person added since is in this review")
	}
	receipt, err := f.svc.Decide(t.Context(), f.as(t, "leyla"), r.ID, answer(accessreview.Keep, all[weblab+" mert"], all[weblab+" can"]))
	if err != nil || receipt.Saved != 1 || !slices.Equal(receipt.Gone, []uuid.UUID{all[weblab+" mert"].ID}) {
		t.Fatalf("an answer to one gone: %+v %v", receipt, err)
	}

	// An app role taken back.
	if err := f.dir.RemoveUserExtraRole(t.Context(), f.people["can"], identity.ClientRole{ClientID: "forms", Role: "skyforms:access"}); err != nil {
		t.Fatal(err)
	}
	// A Team moved: its items keep their answers and follow it.
	if _, err := f.dir.CreateGroup(t.Context(), "/UYELER", "SOSYAL"); err != nil {
		t.Fatal(err)
	}
	social, err := f.dir.GetGroup(t.Context(), "/UYELER/SOSYAL")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.dir.MoveGroup(t.Context(), f.groups[weblab].String(), social.ID); err != nil {
		t.Fatal(err)
	}
	// A Team deleted.
	for _, path := range []string{gamelab + "/LIDERLER", gamelab} {
		if err := f.dir.DeleteGroup(t.Context(), f.groups[path].String()); err != nil {
			t.Fatal(err)
		}
	}
	// Answering a deleted Team's item, before the job sees it.
	receipt, err = f.svc.Decide(t.Context(), f.as(t, "yekta"), r.ID, answer(accessreview.Remove, all[gamelab+" gul"]))
	if err != nil || receipt.Saved != 0 || len(receipt.Gone) != 1 {
		t.Fatalf("a deleted Team: %+v %v", receipt, err)
	}
	// A comparison that could not read everything changes nothing.
	f.setNow(f.clock().Add(24 * time.Hour))
	f.dir.fail(func() { f.dir.lost = true })
	if err := f.svc.Run(t.Context()); err == nil {
		t.Fatal("the run is ok")
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_review_items WHERE gone_at IS NOT NULL`); n != 1 {
		t.Fatalf("%d gone after a half read", n)
	}
	f.dir.fail(func() { f.dir.lost = false })
	f.run(t)
	gone := labels(f.items(t, "ada", r.ID, accessreview.ItemFilter{State: accessreview.StateGone}))
	if want := []string{"/UYELER/ARGE/GAMELAB gul", "/UYELER/SOSYAL/WEBLAB mert", "skyforms:access can"}; !slices.Equal(gone, want) {
		t.Fatalf("gone %q", gone)
	}
	moved := f.items(t, "leyla", r.ID, accessreview.ItemFilter{State: accessreview.StateDecided})
	if got := labels(moved); !slices.Equal(got, []string{"/UYELER/SOSYAL/WEBLAB can"}) {
		t.Fatalf("after the move leyla's answers are %q", got)
	}
	if got := labels(f.items(t, "leyla", r.ID, accessreview.ItemFilter{State: accessreview.StateUndecided})); !slices.Equal(got,
		[]string{"/UYELER/SOSYAL/WEBLAB leyla", "/UYELER/SOSYAL/WEBLAB/AI mert"}) {
		t.Fatalf("undecided %q", got)
	}
}

// Closing: at the last moment, whether or not the job has run, and early by
// hand. A trial ends with its counts; one for acting on waits.
func TestClosing(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	all := f.items(t, "ada", r.ID, accessreview.ItemFilter{})
	yekta := f.as(t, "yekta")
	decide := func(d accessreview.Decision, label string) error {
		_, err := f.svc.Decide(t.Context(), yekta, r.ID, answer(d, all[label]))
		return err
	}
	if err := errors.Join(decide(accessreview.Remove, weblab+" mert"), decide(accessreview.Keep, weblab+" can")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"leyla", "deniz"} {
		if _, err := f.svc.Close(t.Context(), f.as(t, name), r.ID); !errors.Is(err, identity.ErrForbidden) {
			t.Fatalf("%s closes: %v", name, err)
		}
	}
	f.setNow(lastMoment.Add(time.Second))
	refusal(t, decide(accessreview.Keep, weblab+" mert"), 409, accessreview.CodeClosed)
	f.setNow(lastMoment.Add(time.Hour))
	f.run(t)
	f.run(t)
	views, err := f.svc.List(t.Context(), yekta)
	if err != nil || len(views) != 1 {
		t.Fatalf("%+v %v", views, err)
	}
	v := views[0]
	// While the items are there the summary is not shown: against the counts
	// it would say what was answered about the caller.
	if v.Status != accessreview.StatusClosed || v.ClosedAt == nil || v.Pending != 0 || v.Summary != nil || !v.ClosesAt.Equal(lastMoment) ||
		v.Counts != (accessreview.Counts{Keep: 1, Remove: 1, Undecided: 7}) {
		t.Fatalf("closed %+v", v)
	}
	var summary string
	if err := f.pool.QueryRow(t.Context(), `SELECT summary::text FROM access_reviews WHERE id = $1`, r.ID).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	for name, id := range f.people {
		if strings.Contains(summary, id.String()) || strings.Contains(summary, name+"@") {
			t.Fatalf("the summary names %s: %s", name, summary)
		}
	}
	// A Leader reads their Teams' counts, not the club's summary.
	if views, err := f.svc.List(t.Context(), f.as(t, "sena")); err != nil || len(views) != 1 || views[0].Summary != nil || len(views[0].Targets) != 1 {
		t.Fatalf("sena %+v %v", views, err)
	}
	refusal(t, decide(accessreview.Keep, weblab+" mert"), 409, accessreview.CodeClosed)
	_, err = f.svc.Close(t.Context(), yekta, r.ID)
	refusal(t, err, 409, accessreview.CodeClosed)
	if n := f.scalar(t, `SELECT count(*) FROM team_audit_records`); n != 0 {
		t.Fatalf("%d Team audit rows: something was changed", n)
	}
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM access_review_items`); err != nil {
		t.Fatal(err)
	}
	if views, err = f.svc.List(t.Context(), yekta); err != nil || len(views) != 1 || views[0].Summary == nil || len(views[0].Targets) != 0 {
		t.Fatalf("without its items %+v %v", views, err)
	}
	kept := views[0].Summary.Targets
	i := slices.IndexFunc(kept, func(t accessreview.SummaryTarget) bool { return t.GroupPath == weblab })
	if i < 0 || kept[i].Counts != (accessreview.Counts{Keep: 1, Remove: 1, Undecided: 1}) {
		t.Fatalf("summary %+v", kept)
	}
	if views, err := f.svc.List(t.Context(), f.as(t, "sena")); err != nil || views[0].Summary != nil {
		t.Fatalf("sena without the items %+v %v", views, err)
	}
	if members, err := f.dir.Members(t.Context(), f.groups[weblab].String()); err != nil || len(members) != 3 {
		t.Fatalf("WEBLAB has %d members, %v", len(members), err)
	}
}

// A review started in dry-run is a trial whatever the mode becomes, and one
// started in apply takes nobody out while the mode is dry-run.
func TestDryRunIsFixedWhenAReviewStarts(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	r := f.opened(t)
	if r.DryRun {
		t.Fatal("apply started a trial")
	}
	remove := func(r accessreview.Review) {
		t.Helper()
		if _, err := f.svc.Decide(t.Context(), f.as(t, "leyla"), r.ID, answer(accessreview.Remove, f.items(t, "leyla", r.ID, accessreview.ItemFilter{})[weblab+" mert"])); err != nil {
			t.Fatal(err)
		}
	}
	remove(r)
	f.svc = f.replica(t, accessreview.ModeDryRun)
	f.setNow(lastMoment.Add(time.Hour))
	f.run(t)
	if n := f.scalar(t, `SELECT count(*) FROM access_reviews WHERE id = $1 AND status = 'closed' AND NOT dry_run`, r.ID); n != 1 {
		t.Fatal("it did not close")
	}
	if _, err := f.pool.Exec(t.Context(), `TRUNCATE access_reviews CASCADE`); err != nil {
		t.Fatal(err)
	}
	f.setNow(firstDay)
	trial := f.opened(t)
	remove(trial)
	f.svc = f.replica(t, accessreview.ModeApply)
	f.setNow(lastMoment.Add(time.Hour))
	f.run(t)
	if !f.isIn(t, "mert", weblab) || len(f.post.sent) != 0 || f.scalar(t, `SELECT count(*) FROM access_review_mails`) != 0 {
		t.Fatal("a trial, or a mode of dry-run, took someone out or mailed")
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_reviews WHERE id = $1 AND status = 'closed' AND dry_run`, trial.ID); n != 1 {
		t.Fatal("the trial did not close")
	}
}

// An answer and an early close at once: the answer is in before the close,
// or refused.
func TestAnswerAgainstClose(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	item := f.items(t, "ada", r.ID, accessreview.ItemFilter{})[weblab+" mert"]
	yekta, leyla := f.as(t, "yekta"), f.as(t, "leyla")
	var wg sync.WaitGroup
	var decided error
	wg.Go(func() {
		_, decided = f.svc.Decide(t.Context(), leyla, r.ID, answer(accessreview.Remove, item))
	})
	wg.Go(func() {
		if _, err := f.svc.Close(t.Context(), yekta, r.ID); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	written := f.scalar(t, `SELECT count(*) FROM access_review_items WHERE decision = 'remove'`)
	if decided == nil && written != 1 || decided != nil && written != 0 {
		t.Fatalf("answer %v, %d written", decided, written)
	}
	if decided != nil {
		refusal(t, decided, 409, accessreview.CodeClosed)
	}
}

// Manual reviews: a Privileged writer's, 3 to 60 days, one at a time, of the
// scopes asked for.
func TestManualReview(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	f.setNow(time.Date(2027, 2, 1, 9, 0, 0, 0, time.UTC))
	input := func(opens, closes string, scopes ...accessreview.Scope) accessreview.StartInput {
		t.Helper()
		first, err := accessreview.ParseDay(opens)
		last, err2 := accessreview.ParseDay(closes)
		if err := errors.Join(err, err2); err != nil {
			t.Fatal(err)
		}
		return accessreview.StartInput{Opens: first, Closes: last, Scopes: scopes}
	}
	team := accessreview.ScopeTeamMember
	yekta := f.as(t, "yekta")
	for _, days := range [][2]string{{"2027-02-01", "2027-02-02"}, {"2027-02-01", "2027-04-02"}, {"2027-01-31", "2027-02-10"}, {"2027-02-10", "2027-02-01"},
		// 31 days ahead: every other review would wait for it.
		{"2027-03-04", "2027-03-10"}} {
		_, err := f.svc.Start(t.Context(), yekta, input(days[0], days[1], team))
		refusal(t, err, 400, accessreview.CodePeriod)
	}
	for _, scopes := range [][]accessreview.Scope{nil, {"everything"}, {team, team}} {
		if _, err := f.svc.Start(t.Context(), yekta, input("2027-02-01", "2027-02-03", scopes...)); !errors.Is(err, accessreview.ErrInvalid) {
			t.Fatalf("scopes %q: %v", scopes, err)
		}
	}
	for _, name := range []string{"leyla", "deniz", "mert"} {
		if _, err := f.svc.Start(t.Context(), f.as(t, name), input("2027-02-01", "2027-02-03", team)); !errors.Is(err, identity.ErrForbidden) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	started, err := f.svc.Start(t.Context(), yekta, input("2027-02-01", "2027-02-03", team, accessreview.ScopeRoleGroup))
	if err != nil || started.Status != accessreview.StatusOpening || started.Kind != accessreview.KindManual || !started.DryRun ||
		!started.ClosesAt.Equal(time.Date(2027, 2, 3, 20, 59, 59, 0, time.UTC)) {
		t.Fatalf("%+v %v", started, err)
	}
	_, err = f.svc.Start(t.Context(), yekta, input("2027-02-01", "2027-02-03", team))
	refusal(t, err, 409, accessreview.CodeRunning)
	r := f.opened(t)
	want := slices.DeleteFunc(sortedCopy(everything), func(l string) bool { return strings.HasPrefix(l, "/ADMIN") || strings.HasPrefix(l, "skyforms") })
	if got := labels(f.items(t, "yekta", r.ID, accessreview.ItemFilter{})); !slices.Equal(got, want) {
		t.Fatalf("items %q", got)
	}
	// Closed early: answers end now, and another may start.
	closed, err := f.svc.Close(t.Context(), f.as(t, "ada"), r.ID)
	if err != nil || closed.Status != accessreview.StatusClosing || !closed.ClosesAt.Equal(f.clock()) {
		t.Fatalf("%+v %v", closed, err)
	}
	f.run(t)

	// One for later waits for its first day, and is dropped unopened.
	later, err := f.svc.Start(t.Context(), yekta, input("2027-03-03", "2027-03-10", team))
	if err != nil {
		t.Fatal(err)
	}
	f.run(t)
	if r := f.running(t); r.Status != accessreview.StatusOpening || r.ID != later.ID {
		t.Fatalf("before its first day: %+v", r)
	}
	if dropped, err := f.svc.Close(t.Context(), yekta, later.ID); err != nil || dropped.Status != accessreview.StatusClosed || dropped.OpenedAt != nil {
		t.Fatalf("%+v %v", dropped, err)
	}
}

// A manual review over the yearly one's first day: the yearly one waits,
// then opens for what is left of its days.
func TestYearlyWaitsForAManualReview(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	first, _ := accessreview.ParseDay("2027-05-31")
	last, _ := accessreview.ParseDay("2027-06-02")
	manual, err := f.svc.Start(t.Context(), f.as(t, "yekta"), accessreview.StartInput{Opens: first, Closes: last, Scopes: []accessreview.Scope{accessreview.ScopeAdmin}})
	if err != nil {
		t.Fatal(err)
	}
	f.run(t)
	f.run(t)
	if r := f.running(t); r.ID != manual.ID || f.scalar(t, `SELECT count(*) FROM access_reviews`) != 1 {
		t.Fatalf("%+v", r)
	}
	f.setNow(last.Add(24 * time.Hour))
	f.run(t)
	if r := f.opened(t); r.Kind != accessreview.KindYearly || !r.ClosesAt.Equal(lastMoment) {
		t.Fatalf("%+v", r)
	}
}

// Account erasure: the person's items go, an answer they gave stays without
// them, and someone being erased is in no new review.
func TestErasure(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	leaving := func(name string) {
		t.Helper()
		if _, err := f.users.RequestDeletion(t.Context(), f.people[name], nil); err != nil {
			t.Fatal(err)
		}
	}
	leaving("gul")
	r := f.opened(t)
	all := f.items(t, "ada", r.ID, accessreview.ItemFilter{})
	if _, there := all[gamelab+" gul"]; there || len(all) != len(everything)-1 {
		t.Fatalf("items %q", labels(all))
	}
	if _, err := f.svc.Decide(t.Context(), f.as(t, "leyla"), r.ID, answer(accessreview.Remove, all[ai+" mert"])); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"leyla", "can"} {
		leaving(name)
		if err := f.users.AnonymizeAccount(t.Context(), f.people[name], f.clock(), nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_review_items WHERE user_id = ANY($1) OR decided_by = ANY($1)`,
		[]uuid.UUID{f.people["leyla"], f.people["can"], f.people["gul"]}); n != 0 {
		t.Fatalf("%d rows still name them", n)
	}
	item := f.items(t, "ada", r.ID, accessreview.ItemFilter{})[ai+" mert"]
	if item.Decision == nil || *item.Decision != accessreview.Remove || item.DecidedBy != nil || item.DecidedAt == nil {
		t.Fatalf("their answer %+v", item)
	}
	// Someone erased between the page and the save blocks nobody.
	receipt, err := f.svc.Decide(t.Context(), f.as(t, "yekta"), r.ID, answer(accessreview.Keep, all[weblab+" can"], all[weblab+" mert"]))
	if err != nil || receipt.Saved != 1 || !slices.Equal(receipt.Gone, []uuid.UUID{all[weblab+" can"].ID}) {
		t.Fatalf("%+v %v", receipt, err)
	}
	// An erased reviewer's token writes nothing.
	erased := authz.Principal{ID: f.people["leyla"].String(), Groups: []string{"/UYELER/YK"}}
	if _, err := f.svc.Decide(t.Context(), erased, r.ID, answer(accessreview.Keep, all[ai+" mert"])); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an erased reviewer: %v", err)
	}
}

// Keycloak down while someone answers: nothing is written.
func TestAnswerWhileKeycloakIsDown(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	all := f.items(t, "ada", r.ID, accessreview.ItemFilter{})
	f.dir.fail(func() { f.dir.broken = f.groups[weblab].String() })
	if _, err := f.svc.Items(t.Context(), f.as(t, "ada"), r.ID, accessreview.ItemFilter{}); !errors.Is(err, accessreview.ErrDirectory) {
		t.Fatalf("a page: %v", err)
	}
	f.dir.fail(func() { f.dir.broken = f.groups["/ADMIN"].String() })
	if _, err := f.svc.Decide(t.Context(), f.as(t, "yekta"), r.ID, answer(accessreview.Keep, all[weblab+" mert"], all["/ADMIN ada"])); !errors.Is(err, accessreview.ErrDirectory) {
		t.Fatalf("an answer: %v", err)
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_review_items WHERE decision IS NOT NULL`); n != 0 {
		t.Fatalf("%d answers", n)
	}
}

func TestMetrics(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	f.opened(t)
	f.svc.Refresh(t.Context())
	text := f.svc.Prometheus()
	for _, want := range []string{`skylab_access_reviews_mode{mode="dry-run"} 1`, `skylab_access_review_status{status="open"} 1`,
		"skylab_access_review_undecided_items 9\n", `skylab_access_review_missing_app{app="forms"} 0` + "\n", "skylab_access_review_late_seconds 0\n", "skylab_access_review_run_failures_total 0\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	var off *accessreview.Service
	if text := off.Prometheus(); !strings.Contains(text, `skylab_access_reviews_mode{mode="off"} 1`) || strings.Contains(text, "status") {
		t.Errorf("off:\n%s", text)
	}
}

var _ accessreview.Accounts = (*user.PostgresStore)(nil)
