package accessreview_test

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// take is who was mailed since the last take, by name.
func (f *fixture) take(t *testing.T) map[string]mail.AccessReview {
	t.Helper()
	if err := f.svc.Send(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.post.mu.Lock()
	defer f.post.mu.Unlock()
	out := map[string]mail.AccessReview{}
	for _, m := range f.post.sent {
		if _, twice := out[f.name(m.Person)]; twice {
			t.Fatalf("two mails to %s", f.name(m.Person))
		}
		out[f.name(m.Person)] = m
	}
	clear(f.post.sent)
	return out
}

func sent(mails map[string]mail.AccessReview) []string {
	return slices.Sorted(maps.Keys(mails))
}

// A yearly review's mails, day by day: each notice once, to whoever still
// has something to answer.
func TestNoticesOfAYearlyReview(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	r := f.opened(t)
	day := func(days int, hour time.Duration) {
		t.Helper()
		f.setNow(lastMoment.Add(time.Second).AddDate(0, 0, -days-1).Add(hour * time.Hour))
		f.run(t)
	}

	// The day it opened: the nearest who may answer. leyla, WEBLAB's only
	// Leader, is in it too: YK is asked about her.
	f.run(t)
	opened := f.take(t)
	if got := sent(opened); !slices.Equal(got, []string{"ada", "ali", "deniz", "leyla", "sena", "yekta"}) {
		t.Fatalf("opened: %q", got)
	}
	want := mail.AccessReview{Person: f.people["leyla"], Notice: "opened", ClosesAt: "30.06.2027", URL: "https://panel.example.test/access-reviews",
		AccessReviewCounts: mail.AccessReviewCounts{Pending: 2, Teams: 1}}
	if got := opened["leyla"]; got.Person != want.Person || got.Notice != want.Notice || got.ClosesAt != want.ClosesAt || got.URL != want.URL ||
		got.Pending != 2 || got.Teams != 1 || len(got.Items) != 0 {
		t.Errorf("leyla %+v", got)
	}
	// yekta's are not all a Team's.
	if got := opened["yekta"]; got.Pending != 3 || got.Teams != 0 {
		t.Errorf("yekta %+v", got)
	}
	f.run(t)
	if got := f.take(t); len(got) != 0 {
		t.Fatalf("again: %q", sent(got))
	}

	// leyla answers everything: no reminder.
	f.say(t, "leyla", r.ID, accessreview.Keep, weblab+" mert", weblab+" can")
	day(15, 12)
	if got := f.take(t); len(got) != 0 {
		t.Fatalf("a day early: %q", sent(got))
	}
	day(14, 9)
	if got := f.take(t); !slices.Equal(sent(got), []string{"ada", "ali", "deniz", "sena", "yekta"}) || got["sena"].Notice != "reminder" {
		t.Fatalf("reminder: %q", sent(got))
	}

	// A week before: whoever comes next. Of AI WEBLAB's Leader, of GAMELAB
	// YK, of the packages and apps ADMIN.
	day(7, 9)
	escalated := f.take(t)
	if got := sent(escalated); !slices.Equal(got, []string{"ada", "ali", "leyla", "yekta"}) {
		t.Fatalf("escalated: %q", got)
	}
	if got := escalated["leyla"]; got.Notice != "escalated" || len(got.Items) != 1 || got.Items[0] != (mail.AccessReviewLine{Name: "WEBLAB/AI", Pending: 1}) {
		t.Errorf("leyla %+v", got)
	}
	// Of leyla YK is the first and the last.
	if got := escalated["yekta"]; got.Pending != 2 || got.Teams != 2 || len(got.Items) != 2 {
		t.Errorf("yekta %+v", got)
	}
	if got := escalated["ada"]; got.Pending != 2 || got.Teams != 0 || len(got.Items) != 2 || got.Items[0].Name != "Rol grupları" || got.Items[1].Name != "Uygulama atamaları" {
		t.Errorf("ada %+v", got)
	}

	day(3, 9)
	if got := f.take(t); !slices.Equal(sent(got), []string{"ada", "ali", "deniz", "leyla", "sena", "yekta"}) || got["deniz"].Notice != "closing" {
		t.Fatalf("closing: %q", sent(got))
	}

	// The summary goes the morning after, to ADMIN and YK, naming nobody.
	f.say(t, "deniz", r.ID, accessreview.Remove, gamelab+" gul")
	f.setNow(lastMoment.Add(time.Minute))
	f.run(t)
	if got := f.take(t); len(got) != 0 || !f.closed(t, r.ID) {
		t.Fatalf("at night: %q", sent(got))
	}
	f.setNow(lastMoment.Add(9*time.Hour + time.Second))
	f.run(t)
	summary := f.take(t)
	if got := sent(summary); !slices.Equal(got, []string{"ada", "ali", "yekta"}) {
		t.Fatalf("summary: %q", got)
	}
	got := summary["yekta"]
	if got.Notice != "summary" || got.ClosesAt != "30.06.2027" || got.Kept != 2 || got.Removed != 1 || got.Pending != 6 || got.NotApplied != 0 || got.Teams != 3 || len(got.Items) != 6 {
		t.Fatalf("%+v", got)
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_review_mails`); n != 0 {
		t.Fatalf("%d mails left", n)
	}
}

// A mail SkyNotify does not take goes again under its key; a refused one,
// one too old and one the review overtook do not.
func TestNoticeRetries(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	r := f.opened(t)
	f.run(t)
	queued := f.scalar(t, `SELECT count(*) FROM access_review_mails`)
	f.post.down = &mail.SendError{}
	if got := f.take(t); len(got) != 0 || f.scalar(t, `SELECT count(*) FROM access_review_mails WHERE attempts = 1`) != queued {
		t.Fatalf("%d mailed of %d", len(got), queued)
	}
	// Someone who leaves meanwhile gets none.
	if _, err := f.users.RequestDeletion(t.Context(), f.people["leyla"], nil); err != nil {
		t.Fatal(err)
	}
	if err := f.users.AnonymizeAccount(t.Context(), f.people["leyla"], f.clock(), nil); err != nil {
		t.Fatal(err)
	}
	f.post.down = nil
	f.setNow(f.clock().Add(2 * time.Minute))
	if got := f.take(t); len(got) != queued-1 || got["leyla"].Notice != "" {
		t.Fatalf("%q", sent(got))
	}

	f.setNow(lastMoment.AddDate(0, 0, -14))
	f.run(t)
	f.post.down = &mail.SendError{Status: http.StatusUnprocessableEntity}
	f.take(t)
	if n := f.scalar(t, `SELECT count(*) FROM access_review_mails`); n != 0 {
		t.Fatalf("%d refused mails wait", n)
	}

	f.setNow(lastMoment.AddDate(0, 0, -7))
	f.run(t)
	f.post.down = errors.New("down")
	f.take(t)
	if n := f.scalar(t, `SELECT count(*) FROM access_review_mails`); n == 0 {
		t.Fatal("nothing waits")
	}
	f.post.down = nil
	if _, err := f.svc.Close(t.Context(), f.as(t, "yekta"), r.ID); err != nil {
		t.Fatal(err)
	}
	f.setNow(f.clock().Add(time.Hour))
	if got := f.take(t); len(got) != 0 {
		t.Fatalf("asks for answers after the close: %q", sent(got))
	}
	f.run(t)
	f.setNow(f.clock().Add(72 * time.Hour))
	if got := f.take(t); len(got) != 0 || f.scalar(t, `SELECT count(*) FROM access_review_mails`) != 0 {
		t.Fatalf("three days late: %q", sent(got))
	}
}

// A Team that had unanswered items in the review before too is marked in the
// summary; a trial between the two does not count.
func TestSummaryMarksWhatWaitedTwice(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	f.setNow(time.Date(2027, 2, 1, 9, 0, 0, 0, time.UTC))
	round := func(answered ...string) uuid.UUID {
		t.Helper()
		if _, err := f.svc.Start(t.Context(), f.as(t, "yekta"), accessreview.StartInput{Opens: f.clock(), Closes: f.clock().Add(72 * time.Hour),
			Scopes: []accessreview.Scope{accessreview.ScopeTeamMember}}); err != nil {
			t.Fatal(err)
		}
		r := f.opened(t)
		if len(answered) > 0 {
			f.say(t, "yekta", r.ID, accessreview.Keep, answered...)
		}
		if _, err := f.svc.Close(t.Context(), f.as(t, "yekta"), r.ID); err != nil {
			t.Fatal(err)
		}
		f.run(t)
		f.setNow(f.clock().Add(48 * time.Hour))
		return r.ID
	}
	round(gamelab + " gul")
	f.svc = f.replica(t, accessreview.ModeDryRun)
	round()
	f.svc = f.replica(t, accessreview.ModeApply)
	last := round(weblab+" mert", weblab+" can", weblab+" leyla")
	twice := func(path string) int {
		return f.scalar(t, `SELECT count(*) FROM access_reviews, jsonb_array_elements(summary->'targets') AS target
			WHERE id = $1 AND target->>'groupPath' = $2 AND (target->>'undecidedTwice')::boolean`, last, path)
	}
	// AI waited in both; GAMELAB was answered in the first, WEBLAB now.
	if twice(ai) != 1 || twice(gamelab) != 0 || twice(weblab) != 0 {
		t.Fatalf("AI %d, GAMELAB %d, WEBLAB %d", twice(ai), twice(gamelab), twice(weblab))
	}
}
