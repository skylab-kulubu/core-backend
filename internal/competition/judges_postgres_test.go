package competition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// jury is a running Competition whose first Stage judges score by two
// criteria, on what its Entrants hand in.
type jury struct {
	handingIn
	judging *competition.Judging
	club    *club
	// design counts 3, 1 to 5, and code 1, 0 to 10.
	design, code competition.Item
}

func newJury(t *testing.T, names ...string) jury {
	t.Helper()
	return juryOf(t, newHandingIn(t, names...))
}

// juryOf has judges score h's first Stage.
func juryOf(t *testing.T, h handingIn) jury {
	t.Helper()
	j := jury{handingIn: h, club: &club{}}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	j.svc = competition.NewService(j.store, j.events, az, competition.WithStaffPeople(j.club), competition.WithJudging(competition.NewPostgresJudging(j.pool)))
	j.judging = competition.NewJudging(j.subs, competition.NewPostgresJudging(j.pool), j.club, user.NewPostgresStore(j.pool))
	j.score(t, j.first, `{"preset":"weighted"}`)
	item := func(key, config string) competition.Item {
		created, err := j.svc.CreateItem(t.Context(), agcLeader, j.id, j.first, competition.ItemInput{Key: &key, Name: &key, Config: json.RawMessage(config), Reason: "Kriter"})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	j.design, j.code = item("tasarim", `{"weight":3,"scale":[1,5]}`), item("kod", `{"scale":[0,10]}`)
	return j
}

// score has judges score the Stage by config.
func (j jury) score(t *testing.T, stage uuid.UUID, config string) {
	t.Helper()
	if _, err := j.svc.UpdateStage(t.Context(), agcLeader, j.id, stage, competition.StageInput{Strategy: new("rubric"), Config: json.RawMessage(config), Reason: "Jüri puanlıyor"}); err != nil {
		t.Fatal(err)
	}
}

// person has an account and no more.
func (j jury) person(t *testing.T, first string) authz.Principal {
	t.Helper()
	u, _, err := j.users.Upsert(t.Context(), user.User{ID: uuid.New(), Email: strings.ToLower(first) + "@example.test", FirstName: first, LastName: "Jüri"})
	if err != nil {
		t.Fatal(err)
	}
	return authz.Principal{ID: u.ID.String()}
}

func (j jury) assign(p authz.Principal, stages ...uuid.UUID) (competition.Judge, error) {
	return j.judging.Assign(context.Background(), agcLeader, j.id, competition.JudgeInput{UserID: uuid.MustParse(p.ID), StageIDs: stages})
}

func (j jury) assigned(t *testing.T, p authz.Principal, stages ...uuid.UUID) competition.Judge {
	t.Helper()
	judge, err := j.assign(p, stages...)
	if err != nil {
		t.Fatal(err)
	}
	return judge
}

func (j jury) list(t *testing.T) []competition.Judge {
	t.Helper()
	judges, err := j.judging.Judges(t.Context(), agcLeader, j.id)
	if err != nil {
		t.Fatal(err)
	}
	return judges
}

// told are the history's rows of kinds, the first one first, with whom each
// was about.
func (j jury) told(t *testing.T) []string {
	t.Helper()
	events, err := j.svc.History(t.Context(), agcLeader, j.id)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range slices.Backward(events) {
		if e.Data.JudgeID != nil {
			out = append(out, fmt.Sprintf("%s %s %s", e.Kind, e.PersonName, e.Basis))
		}
	}
	return out
}

func TestPostgresJudges(t *testing.T) {
	j := newJury(t, "Ada")
	ctx := t.Context()
	if got := j.list(t); got == nil || len(got) != 0 {
		t.Fatalf("nobody yet: %#v", got)
	}
	grace, linus := j.person(t, "Grace"), j.person(t, "Linus")
	first := j.assigned(t, grace)
	if first.UserID.String() != grace.ID || first.Name != "Grace Jüri" || first.AssignedByName != "Org" || first.StageIDs == nil || len(first.StageIDs) != 0 || first.RevokedAt != nil {
		t.Fatalf("assigned: %+v", first)
	}
	j.assigned(t, linus, j.final)
	if _, err := j.assign(grace); !errors.Is(err, competition.ErrJudgeAssigned) {
		t.Errorf("twice: %v", err)
	}
	for name, stages := range map[string][]uuid.UUID{"another's Stage": {uuid.New()}, "a Stage twice": {j.first, j.first}} {
		_, err := j.assign(j.person(t, uuid.NewString()), stages...)
		wantInvalidReason(t, err, competition.ErrJudgeStages)
		if err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	leaving := j.person(t, "Alan")
	if _, err := j.users.RequestDeletion(ctx, uuid.MustParse(leaving.ID), nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []authz.Principal{leaving, {ID: uuid.NewString()}} {
		_, err := j.assign(p)
		wantInvalidReason(t, err, competition.ErrJudgeNoAccount)
	}

	// Taken off, and back on for one Stage: the same judge.
	if err := j.judging.Revoke(ctx, agcLeader, j.id, first.ID); err != nil {
		t.Fatal(err)
	}
	if got := j.list(t); len(got) != 1 || got[0].UserID.String() != linus.ID || !slices.Equal(got[0].StageIDs, []uuid.UUID{j.final}) {
		t.Fatalf("after one was taken off: %+v", got)
	}
	for name, id := range map[string]uuid.UUID{"twice": first.ID, "nobody": uuid.New()} {
		if err := j.judging.Revoke(ctx, agcLeader, j.id, id); !errors.Is(err, competition.ErrJudgeNotFound) {
			t.Errorf("taken off %s: %v", name, err)
		}
	}
	if again := j.assigned(t, grace, j.first); again.ID != first.ID || !slices.Equal(again.StageIDs, []uuid.UUID{j.first}) {
		t.Fatalf("again: %+v", again)
	}
	if got, want := j.told(t), []string{"judge_assigned Grace Jüri leader", "judge_assigned Linus Jüri leader", "judge_revoked Grace Jüri leader",
		"judge_assigned Grace Jüri leader"}; !slices.Equal(got, want) {
		t.Fatalf("history %q, want %q", got, want)
	}

	// An erased account leaves the row without a name, and nobody to judge.
	if _, err := j.pool.Exec(ctx, `UPDATE competition_judges SET user_id = NULL WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if got := j.list(t); len(got) != 2 || got[1].UserID != nil || got[1].Name != user.DeletedDisplayName {
		t.Fatalf("without the account: %+v", got)
	}

	if _, err := j.svc.Cancel(ctx, agcLeader, j.id, "Katılım yok"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.assign(j.person(t, "Barbara")); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("to a cancelled one: %v", err)
	}
}

// Taking a judge off waits for a publication of the result, which counts their
// scores, and a publication for it.
func TestPostgresTakingAJudgeOffWaitsForTheCompetition(t *testing.T) {
	j := newJury(t, "Ada")
	judge := j.assigned(t, j.person(t, "Grace"))
	waited(t, j.pool, j.id, holdCompetition, "", func() error { return j.judging.Revoke(context.Background(), agcLeader, j.id, judge.ID) })
	if got := j.list(t); len(got) != 0 {
		t.Errorf("after: %+v", got)
	}
}

// Who assigns the staff assigns the judges; a judge does not, nor sees who
// else judges.
func TestPostgresWhoAssignsJudges(t *testing.T) {
	j := newJury(t, "Ada")
	ctx := t.Context()
	judge := j.person(t, "Grace")
	assigned := j.assigned(t, judge)
	staff := j.member(t, j.club, "Linus", "Torvalds")
	if _, err := j.svc.GrantStaff(ctx, agcLeader, j.id, uuid.MustParse(staff.ID)); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		p              authz.Principal
		reads, assigns bool
	}{
		"a Leader":       {agcLeader, true, true},
		"YK":             {ykMember, true, true},
		"staff":          {staff, true, false},
		"a Team member":  {agcMember, false, false},
		"the judge":      {judge, false, false},
		"an Entrant":     {j.people["Ada"], false, false},
		"somebody":       {authz.Principal{ID: uuid.NewString()}, false, false},
		"another Leader": {authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}, false, false},
	} {
		want := func(ok bool) error {
			if ok {
				return nil
			}
			return competition.ErrForbidden
		}
		if _, err := j.judging.Judges(ctx, tc.p, j.id); !errors.Is(err, want(tc.reads)) {
			t.Errorf("%s reads: %v", name, err)
		}
		if _, err := j.judging.Candidates(ctx, tc.p, j.id, "torvalds"); !errors.Is(err, want(tc.assigns)) {
			t.Errorf("%s searches: %v", name, err)
		}
		if tc.assigns {
			continue
		}
		if _, err := j.judging.Assign(ctx, tc.p, j.id, competition.JudgeInput{UserID: uuid.MustParse(judge.ID)}); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s assigns: %v", name, err)
		}
		if err := j.judging.Revoke(ctx, tc.p, j.id, assigned.ID); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s takes off: %v", name, err)
		}
	}
	if c, err := j.svc.Get(ctx, agcLeader, j.id); err != nil || !c.Can.AssignJudges {
		t.Errorf("a Leader's can: %+v, %v", c.Can, err)
	}
	if c, err := j.svc.Get(ctx, staff, j.id); err != nil || c.Can.AssignJudges {
		t.Errorf("staff's can: %+v, %v", c.Can, err)
	}
	// Judging off: nothing to offer.
	off := competition.NewService(j.store, j.events, authz.NewAuthorizer(authz.DefaultPolicy()))
	if c, err := off.Get(ctx, agcLeader, j.id); err != nil || c.Can.AssignJudges {
		t.Errorf("can while off: %+v, %v", c.Can, err)
	}

	start := time.Now().AddDate(0, 0, -40)
	if _, err := j.pool.Exec(ctx, `UPDATE events SET start_date = $1, end_date = $1`, start); err != nil {
		t.Fatal(err)
	}
	if _, err := j.assign(j.person(t, "Barbara")); !errors.Is(err, competition.ErrJudgingEnded) {
		t.Errorf("40 days after the Event: %v", err)
	}
	if err := j.judging.Revoke(ctx, agcLeader, j.id, assigned.ID); err != nil {
		t.Errorf("taken off then: %v", err)
	}
}

// A Member is found by name, anybody else only by their whole address.
func TestPostgresJudgeCandidates(t *testing.T) {
	j := newJury(t, "Bob")
	ctx := t.Context()
	member := j.member(t, j.club, "Ada", "Lovelace")
	guest := j.person(t, "Grace")
	j.assigned(t, guest)
	find := func(q string) []competition.JudgeCandidate {
		t.Helper()
		found, err := j.judging.Candidates(ctx, agcLeader, j.id, q)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if got := find(" love "); len(got) != 1 || got[0].UserID.String() != member.ID || got[0].Name != "Ada Lovelace" || got[0].Email != "a***@std.yildiz.edu.tr" || got[0].Judge {
		t.Errorf("by name: %+v", got)
	}
	if got := find(" GRACE@example.test"); len(got) != 1 || got[0].UserID.String() != guest.ID || got[0].Email != "g***@example.test" || !got[0].Judge {
		t.Errorf("by address: %+v", got)
	}
	for _, q := range []string{"grace@", "@example.test", "grace@example.te"} {
		if got := find(q); got == nil || len(got) != 0 {
			t.Errorf("by a part of an address %q: %+v", q, got)
		}
	}
	_, err := j.judging.Candidates(ctx, agcLeader, j.id, "ad")
	wantInvalidReason(t, err, competition.ErrStaffQueryTooShort)
}
