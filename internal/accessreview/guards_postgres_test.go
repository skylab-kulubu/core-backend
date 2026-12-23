package accessreview_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
)

// Nobody learns what was answered about them, or by whom: not from the item,
// not from a filter, not from the counts.
func TestOwnItemHidesItsAnswer(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	all := f.items(t, "ada", r.ID, accessreview.ItemFilter{})
	counts := func(name string) accessreview.Counts {
		t.Helper()
		views, err := f.svc.List(t.Context(), f.as(t, name))
		if err != nil || len(views) != 1 {
			t.Fatalf("%+v %v", views, err)
		}
		return views[0].Counts
	}
	before := counts("leyla")
	if _, err := f.svc.Decide(t.Context(), f.as(t, "yekta"), r.ID, answer(accessreview.Remove, all[weblab+" leyla"])); err != nil {
		t.Fatal(err)
	}
	own, there := f.items(t, "leyla", r.ID, accessreview.ItemFilter{State: accessreview.StateUndecided})[weblab+" leyla"]
	if !there || !own.Self || own.CanDecide || own.Decision != nil || own.DecidedBy != nil || own.DecidedAt != nil {
		t.Fatalf("own item %v %+v", there, own)
	}
	raw, err := json.Marshal(own)
	if err != nil || strings.Contains(string(raw), "remove") || strings.Contains(string(raw), f.people["yekta"].String()) {
		t.Fatalf("own item %s %v", raw, err)
	}
	if got := f.items(t, "leyla", r.ID, accessreview.ItemFilter{State: accessreview.StateDecided}); len(got) != 0 {
		t.Fatalf("decided, for the person: %q", labels(got))
	}
	if after := counts("leyla"); after != before {
		t.Fatalf("their counts went from %+v to %+v", before, after)
	}
	if pending, err := f.svc.PendingFor(t.Context(), f.as(t, "leyla")); err != nil || pending == nil || pending.PendingItems != 3 {
		t.Fatalf("pending %+v %v", pending, err)
	}
	// Everyone else who reviews sees it.
	if item := f.items(t, "ada", r.ID, accessreview.ItemFilter{State: accessreview.StateDecided})[weblab+" leyla"]; item.Decision == nil ||
		*item.Decision != accessreview.Remove || item.DecidedBy == nil || item.DecidedBy.ID != f.people["yekta"] {
		t.Fatalf("for ADMIN %+v", item)
	}
	if got := counts("ada"); got != (accessreview.Counts{Remove: 1, Undecided: len(everything) - 1}) {
		t.Fatalf("ADMIN's counts %+v", got)
	}
}

// ADMIN that answers 404 is not an ADMIN without members: a Privileged
// writer outside it answers none of its items, even with one member left.
func TestUnreadAdminIsAnsweredByNoOutsider(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	all := f.items(t, "ada", r.ID, accessreview.ItemFilter{})
	f.leave(t, f.people["ali"], "/ADMIN")
	f.dir.fail(func() { f.dir.noGroup = "/ADMIN" })
	yekta := f.as(t, "yekta")
	check := func(name string, can bool) {
		t.Helper()
		if item := f.items(t, "yekta", r.ID, accessreview.ItemFilter{})["/ADMIN ada"]; item.CanDecide != can {
			t.Errorf("%s: canDecide %v", name, item.CanDecide)
		}
		views, err := f.svc.List(t.Context(), yekta)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(views[0].Targets, func(t accessreview.ReviewTarget) bool { return t.Scope == accessreview.ScopeAdmin })
		if (views[0].Targets[i].Pending > 0) != can {
			t.Errorf("%s: pending %d", name, views[0].Targets[i].Pending)
		}
	}
	check("ADMIN answers 404", false)
	if _, err := f.svc.Decide(t.Context(), yekta, r.ID, answer(accessreview.Remove, all["/ADMIN ada"])); !errors.Is(err, accessreview.ErrDirectory) {
		t.Fatalf("an answer: %v", err)
	}
	// Its own members, whose token says so, still answer for each other.
	if _, err := f.svc.Decide(t.Context(), f.as(t, "ada"), r.ID, answer(accessreview.Keep, all["/ADMIN ali"])); err != nil {
		t.Fatal(err)
	}
	f.dir.fail(func() { f.dir.noGroup = "" })
	f.setNow(f.clock().Add(time.Minute))
	check("read again", true)
	if receipt, err := f.svc.Decide(t.Context(), yekta, r.ID, answer(accessreview.Keep, all["/ADMIN ada"])); err != nil || receipt.Saved != 1 {
		t.Fatalf("%+v %v", receipt, err)
	}
}

// An app whose client Keycloak does not show loses no item of an open
// review.
func TestUnshownAppKeepsItsItems(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	r := f.opened(t)
	f.dir.fail(func() { f.dir.noClient = true })
	if item := f.items(t, "ada", r.ID, accessreview.ItemFilter{})["skyforms:access can"]; item.ID == uuid.Nil || item.Gone {
		t.Fatalf("a page: %+v", item)
	}
	f.setNow(f.clock().Add(24 * time.Hour))
	f.run(t)
	if n := f.scalar(t, `SELECT count(*) FROM access_review_items WHERE gone_at IS NOT NULL`); n != 0 {
		t.Fatalf("%d gone", n)
	}
}

// The badge waits for Keycloak three seconds at most, and then not at all
// for a moment.
func TestPendingIsBounded(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	f.opened(t)
	yekta := f.as(t, "yekta")
	f.dir.fail(func() { f.dir.hangs = "/ADMIN" })
	begin := time.Now()
	if pending, err := f.svc.PendingFor(t.Context(), yekta); !errors.Is(err, context.DeadlineExceeded) || pending != nil {
		t.Fatalf("%+v %v", pending, err)
	}
	if took := time.Since(begin); took > 10*time.Second {
		t.Fatalf("took %s", took)
	}
	begin = time.Now()
	if pending, err := f.svc.PendingFor(t.Context(), yekta); err != nil || pending != nil || time.Since(begin) > time.Second {
		t.Fatalf("right after: %+v %v, %s", pending, err, time.Since(begin))
	}
	f.dir.fail(func() { f.dir.hangs = "" })
	f.setNow(f.clock().Add(time.Minute))
	if pending, err := f.svc.PendingFor(t.Context(), yekta); err != nil || pending == nil || pending.PendingItems != 7 {
		t.Fatalf("a minute later: %+v %v", pending, err)
	}
	// A caller who went away turns it off for nobody.
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.svc.PendingFor(gone, yekta); err == nil {
		t.Fatal("a cancelled request is answered")
	}
	if pending, err := f.svc.PendingFor(t.Context(), yekta); err != nil || pending == nil {
		t.Fatalf("after a cancelled one: %+v %v", pending, err)
	}
}

// A review started by hand while another replica's job holds the lock opens
// soon after it, not an hour later; and so after a look that failed.
func TestWakeIsNotLost(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	f.setNow(time.Date(2027, 2, 1, 9, 0, 0, 0, time.UTC))
	f.config.RetryAfter = 20 * time.Millisecond
	svc := f.replica(t, accessreview.ModeDryRun)
	release, locked, err := f.config.Store.Lock(t.Context())
	if err != nil || !locked {
		t.Fatalf("%v %v", locked, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := svc.Maintain(ctx, time.Hour)
	defer func() { cancel(); <-done }()
	started, err := svc.Start(t.Context(), f.as(t, "yekta"), accessreview.StartInput{Opens: f.clock(), Closes: f.clock().Add(72 * time.Hour),
		Scopes: []accessreview.Scope{accessreview.ScopeTeamMember}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	f.dir.fail(func() { f.dir.lost = true })
	release()
	time.Sleep(200 * time.Millisecond)
	if r := f.running(t); r.ID != started.ID || r.Status != accessreview.StatusOpening {
		t.Fatalf("%+v", r)
	}
	f.dir.fail(func() { f.dir.lost = false })
	for deadline := time.Now().Add(30 * time.Second); f.running(t).Status != accessreview.StatusOpen; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it did not open")
		}
	}
}

// Erasure takes the review's row before its items, as an answer does: while
// it waits for the row it holds no item an answer may be waiting for.
func TestErasureLocksInTheAnswersOrder(t *testing.T) {
	f := newFixture(t, accessreview.ModeDryRun)
	f.setNow(time.Date(2027, 2, 1, 9, 0, 0, 0, time.UTC))
	// can starts one as YK, and is in it.
	f.join(t, f.people["can"], "/UYELER/YK")
	if _, err := f.svc.Start(t.Context(), f.as(t, "can"), accessreview.StartInput{Opens: f.clock(), Closes: f.clock().Add(72 * time.Hour),
		Scopes: []accessreview.Scope{accessreview.ScopeTeamMember}}); err != nil {
		t.Fatal(err)
	}
	r := f.opened(t)
	if _, err := f.users.RequestDeletion(t.Context(), f.people["can"], nil); err != nil {
		t.Fatal(err)
	}
	answering, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answering.Rollback(context.Background()) }()
	if _, err := answering.Exec(t.Context(), `SELECT 1 FROM access_reviews WHERE id = $1 FOR SHARE`, r.ID); err != nil {
		t.Fatal(err)
	}
	erased := make(chan error, 1)
	go func() { erased <- f.users.AnonymizeAccount(t.Context(), f.people["can"], f.clock(), nil) }()
	for deadline := time.Now().Add(30 * time.Second); f.scalar(t, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND query LIKE 'UPDATE access_reviews SET created_by%'`) == 0; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-erased:
			t.Fatalf("the erasure did not wait: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the erasure does not wait for the review's row")
		}
	}
	if _, err := answering.Exec(t.Context(), `SELECT id FROM access_review_items WHERE review_id = $1 ORDER BY id FOR UPDATE NOWAIT`, r.ID); err != nil {
		t.Fatalf("the erasure holds an item: %v", err)
	}
	if err := answering.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-erased; err != nil {
		t.Fatal(err)
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_review_items WHERE user_id = $1`, f.people["can"]); n != 0 {
		t.Fatalf("%d items left", n)
	}
}
