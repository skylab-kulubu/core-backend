package competitor_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

func setup(t *testing.T) (event.Store, competitor.Service) {
	t.Helper()
	events := event.NewMemoryStore()
	svc := competitor.NewService(competitor.NewMemoryStore(events), events, authz.NewAuthorizer(authz.DefaultPolicy()))
	return events, svc
}

func seedEvent(t *testing.T, events event.Store, owner string, status event.Status) event.Event {
	t.Helper()
	ev, err := events.Create(context.Background(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: owner, Status: status})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestService_SelfRegisterThenListMine(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	userID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	score := 40.0
	p := authz.Principal{ID: userID.String()}

	created, err := svc.Create(ctx, p, competitor.CreateInput{UserID: userID, EventID: ev.ID, Score: &score})
	if err != nil {
		t.Fatal(err)
	}
	if created.UserID != userID || created.Score != nil {
		t.Fatalf("created %+v", created)
	}

	mine, err := svc.Mine(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 1 || mine[0].ID != created.ID {
		t.Fatalf("mine %+v", mine)
	}

	_, err = svc.Create(ctx, p, competitor.CreateInput{UserID: userID, EventID: ev.ID})
	if !errors.Is(err, competitor.ErrConflict) || !errors.Is(err, competitor.ErrCompetitorExists) {
		t.Fatalf("dup: %v", err)
	}
}

func TestService_CompetitorRefusals(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := t.Context()
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	leader := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	for _, in := range []competitor.CreateInput{{UserID: uuid.New()}, {EventID: ev.ID}} {
		if _, err := svc.Create(ctx, leader, in); !errors.Is(err, competitor.ErrInvalid) || !errors.Is(err, competitor.ErrCreateFieldsRequired) {
			t.Fatalf("missing ids: %v", err)
		}
	}
	register := func() competitor.Competitor {
		t.Helper()
		c, err := svc.Create(ctx, leader, competitor.CreateInput{UserID: uuid.New(), EventID: ev.ID})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first, other := register(), register()
	if err := svc.Delete(ctx, leader, other.ID); err != nil {
		t.Fatal(err)
	}
	// Withdrawing keeps the person's entry, so a move cannot take it.
	if _, err := svc.Update(ctx, leader, first.ID, competitor.UpdateInput{UserID: other.UserID}); !errors.Is(err, competitor.ErrConflict) || !errors.Is(err, competitor.ErrCompetitorExists) {
		t.Fatalf("duplicate on update: %v", err)
	}
	if got, err := svc.Get(ctx, leader, first.ID); err != nil || got.UserID != first.UserID {
		t.Fatalf("entry after refusal: %+v %v", got, err)
	}
}

func TestService_StaffRegisterOtherAndScore(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	userID := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	score := 12.5
	staff := authz.Principal{ID: "staff", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}

	created, err := svc.Create(ctx, staff, competitor.CreateInput{UserID: userID, EventID: ev.ID, Score: &score, IsWinner: true})
	if err != nil {
		t.Fatal(err)
	}
	if created.Score == nil || *created.Score != 12.5 || !created.IsWinner {
		t.Fatalf("created %+v", created)
	}

	updated, err := svc.Update(ctx, staff, created.ID, competitor.UpdateInput{UserID: userID, EventID: ev.ID, Score: ptr(20), IsWinner: false})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Score == nil || *updated.Score != 20 || updated.IsWinner {
		t.Fatalf("updated %+v", updated)
	}
}

// A plain member of the Owner team enters and withdraws only themselves,
// with no score and no win (a member adding someone else
// was a hole); someone else's competitor they neither add, edit nor remove.
func TestService_MemberRegistersOnlyThemselves(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	memberID := uuid.MustParse("44444444-4444-4444-4444-444444444444")
	member := authz.Principal{ID: memberID.String(), Groups: []string{"/UYELER/ARGE/WEBLAB"}}
	leader := authz.Principal{ID: "leader", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	other := uuid.MustParse("55555555-5555-5555-5555-555555555555")

	if _, err := svc.Create(ctx, member, competitor.CreateInput{UserID: other, EventID: ev.ID, Score: ptr(90)}); !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("a member added someone else: %v", err)
	}
	own, err := svc.Create(ctx, member, competitor.CreateInput{UserID: memberID, EventID: ev.ID, Score: ptr(90), IsWinner: true})
	if err != nil || own.Score != nil || own.IsWinner {
		t.Fatalf("a member entering themselves %+v %v", own, err)
	}
	if _, err := svc.Update(ctx, member, own.ID, competitor.UpdateInput{Score: ptr(100)}); !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("a member scored themselves: %v", err)
	}
	theirs, err := svc.Create(ctx, leader, competitor.CreateInput{UserID: other, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, member, theirs.ID, competitor.UpdateInput{Score: ptr(1)}); !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("a member edited someone else: %v", err)
	}
	if err := svc.Delete(ctx, member, theirs.ID); !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("a member removed someone else: %v", err)
	}
	if err := svc.Delete(ctx, member, own.ID); err != nil {
		t.Fatalf("a member withdrawing themselves: %v", err)
	}
}

// A person brings back only the competitor they withdrew themselves; one
// the Event's managers withdrew comes back only through a manager, and the
// person does not see it among the withdrawn ones either.
func TestService_OnlyWhoWithdrewThemselvesReinstatesThemselves(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	memberID := uuid.New()
	member := authz.Principal{ID: memberID.String(), Groups: []string{"/UYELER/ARGE/WEBLAB"}}
	leader := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}

	own, err := svc.Create(ctx, member, competitor.CreateInput{UserID: memberID, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, member, own.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Reinstate(ctx, member, own.ID); err != nil || got.WithdrawnAt != nil {
		t.Fatalf("a member bringing back what they withdrew %+v %v", got, err)
	}

	if _, err := svc.Update(ctx, leader, own.ID, competitor.UpdateInput{Score: ptr(80), IsWinner: true}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, leader, own.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reinstate(ctx, member, own.ID); !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("a member brought back what the Leader withdrew: %v", err)
	}
	withdrawn, err := svc.ListLifecycle(ctx, member, lifecycle.InactiveOnly)
	if err != nil || len(withdrawn) != 0 {
		t.Fatalf("a member lists what the Leader withdrew %+v %v", withdrawn, err)
	}
	if withdrawn, err := svc.ListLifecycle(ctx, leader, lifecycle.InactiveOnly); err != nil || len(withdrawn) != 1 {
		t.Fatalf("the Leader's withdrawn list %+v %v", withdrawn, err)
	}
	if got, err := svc.Reinstate(ctx, leader, own.ID); err != nil || got.WithdrawnAt != nil {
		t.Fatalf("the Leader bringing it back %+v %v", got, err)
	}
}

// Nobody writes the score or the win of their own competitor on the old
// routes either, a Leader and Privileged included (as the
// Competition ledger's own_entrant): not on their own row, not by making a
// scored row theirs. An edit that leaves their result as it is passes; a
// Leader still scores everybody else.
func TestService_NobodyScoresThemselves(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	leaderID, ykID, otherID := uuid.New(), uuid.New(), uuid.New()
	leader := authz.Principal{ID: leaderID.String(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	yk := authz.Principal{ID: ykID.String(), Groups: []string{"/UYELER/YK"}}

	for name, p := range map[string]authz.Principal{"Leader": leader, "YK": yk} {
		id := uuid.MustParse(p.ID)
		own, err := svc.Create(ctx, p, competitor.CreateInput{UserID: id, EventID: ev.ID, Score: ptr(99), IsWinner: true})
		if err != nil || own.Score != nil || own.IsWinner {
			t.Fatalf("%s entering themselves %+v %v", name, own, err)
		}
		for _, in := range []competitor.UpdateInput{{Score: ptr(99)}, {IsWinner: true}, {UserID: id, EventID: ev.ID, Score: ptr(1)}} {
			if _, err := svc.Update(ctx, p, own.ID, in); !errors.Is(err, competitor.ErrOwnCompetitor) || !errors.Is(err, competitor.ErrForbidden) {
				t.Fatalf("%s scoring themselves %+v: %v", name, in, err)
			}
		}
		if got, err := svc.Update(ctx, p, own.ID, competitor.UpdateInput{}); err != nil || got.Score != nil || got.IsWinner {
			t.Fatalf("%s editing their own row without a result %+v %v", name, got, err)
		}
	}

	scored, err := svc.Create(ctx, leader, competitor.CreateInput{UserID: otherID, EventID: ev.ID, Score: ptr(50), IsWinner: true})
	if err != nil || scored.Score == nil || *scored.Score != 50 {
		t.Fatalf("the Leader scoring someone else %+v %v", scored, err)
	}
	other := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	moved, err := svc.Create(ctx, leader, competitor.CreateInput{UserID: otherID, EventID: other.ID, Score: ptr(70)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, leader, moved.ID, competitor.UpdateInput{UserID: leaderID, Score: ptr(70)}); !errors.Is(err, competitor.ErrOwnCompetitor) {
		t.Fatalf("the Leader made a scored row theirs: %v", err)
	}
	if got, err := svc.Update(ctx, leader, scored.ID, competitor.UpdateInput{Score: ptr(60)}); err != nil || *got.Score != 60 {
		t.Fatalf("the Leader re-scoring someone else %+v %v", got, err)
	}
}

func TestService_StrangerCannotRegisterOther(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	other := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	p := authz.Principal{ID: "skysec", Groups: []string{"/UYELER/ARGE/SKYSEC"}}
	_, err := svc.Create(context.Background(), p, competitor.CreateInput{UserID: other, EventID: ev.ID})
	if !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("got %v", err)
	}
}

// A competitor is added to, and reinstated on, a published Event, an ended
// one too (results come after the Event, ADR 0066); never a draft (404 to
// who may not see it) or a cancelled Event.
func TestService_CompetitorsFollowTheEventStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name   string
		status event.Status
		ended  bool
		reason error // nil: allowed
	}{
		{"published", event.StatusPublished, false, nil},
		{"published and ended", event.StatusPublished, true, nil},
		{"draft", event.StatusDraft, false, event.ErrNotPublished},
		{"cancelled", event.StatusCancelled, false, event.ErrCancelled},
	}
	for _, tc := range cases {
		events := event.NewMemoryStore()
		competitors := competitor.NewMemoryStore(events)
		svc := competitor.NewService(competitors, events, authz.NewAuthorizer(authz.DefaultPolicy()))
		in := event.Event{Name: tc.name, Location: "YTÜ", OwnerTeam: "WEBLAB", Status: tc.status}
		if tc.ended {
			start, end := time.Now().Add(-48*time.Hour), time.Now().Add(-40*time.Hour)
			in.StartDate, in.EndDate = &start, &end
		}
		ev, err := events.Create(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		userID := uuid.New()
		p := authz.Principal{ID: userID.String()}
		// One registered and withdrawn earlier, written to the store as it
		// was then.
		withdrawn, err := competitors.Create(ctx, competitor.Competitor{UserID: userID, EventID: ev.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := competitors.Withdraw(ctx, withdrawn.ID, &userID); err != nil {
			t.Fatal(err)
		}

		other := uuid.New()
		if tc.status == event.StatusDraft {
			// A draft does not exist for who may not see it (ADR 0066);
			// its editor is refused for its status.
			if _, err := svc.Create(ctx, authz.Principal{ID: other.String()}, competitor.CreateInput{UserID: other, EventID: ev.ID}); !errors.Is(err, competitor.ErrNotFound) {
				t.Fatalf("draft: create by a member: %v", err)
			}
			if _, err := svc.Reinstate(ctx, p, withdrawn.ID); !errors.Is(err, competitor.ErrNotFound) {
				t.Fatalf("draft: reinstate by a member: %v", err)
			}
			editor := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
			_, err := svc.Create(ctx, editor, competitor.CreateInput{UserID: other, EventID: ev.ID})
			if !errors.Is(err, competitor.ErrInvalid) || !errors.Is(err, tc.reason) {
				t.Fatalf("draft: create by its editor: %v", err)
			}
			if _, err := svc.Reinstate(ctx, editor, withdrawn.ID); !errors.Is(err, competitor.ErrConflict) || !errors.Is(err, tc.reason) {
				t.Fatalf("draft: reinstate by its editor: %v", err)
			}
			continue
		}
		_, err = svc.Create(ctx, authz.Principal{ID: other.String()}, competitor.CreateInput{UserID: other, EventID: ev.ID})
		if tc.reason == nil && err != nil {
			t.Fatalf("%s: create: %v", tc.name, err)
		}
		if tc.reason != nil && (!errors.Is(err, competitor.ErrInvalid) || !errors.Is(err, tc.reason)) {
			t.Fatalf("%s: create: %v", tc.name, err)
		}
		_, err = svc.Reinstate(ctx, p, withdrawn.ID)
		if tc.reason == nil && err != nil {
			t.Fatalf("%s: reinstate: %v", tc.name, err)
		}
		if tc.reason != nil && (!errors.Is(err, competitor.ErrConflict) || !errors.Is(err, tc.reason)) {
			t.Fatalf("%s: reinstate: %v", tc.name, err)
		}
	}
}

// A person who enters themselves is never the winner on entry, as they
// give themselves no score: before, anyone signed in could enter a
// published Event as its winner.
func TestService_SelfRegisterIsNoWinner(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	userID := uuid.MustParse("66666666-6666-6666-6666-666666666666")
	created, err := svc.Create(ctx, authz.Principal{ID: userID.String()}, competitor.CreateInput{UserID: userID, EventID: ev.ID, IsWinner: true})
	if err != nil {
		t.Fatal(err)
	}
	if created.IsWinner || created.Score != nil {
		t.Fatalf("created %+v, want no score and no win", created)
	}
	// The Event's Leader still enters someone else as its winner.
	leader := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	other := uuid.MustParse("77777777-7777-7777-7777-777777777777")
	won, err := svc.Create(ctx, leader, competitor.CreateInput{UserID: other, EventID: ev.ID, IsWinner: true})
	if err != nil {
		t.Fatal(err)
	}
	if !won.IsWinner {
		t.Fatalf("the Leader's winner %+v", won)
	}
}

func TestService_SelfCannotUpdateScore(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	userID := uuid.MustParse("55555555-5555-5555-5555-555555555555")
	p := authz.Principal{ID: userID.String()}
	created, err := svc.Create(ctx, p, competitor.CreateInput{UserID: userID, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Update(ctx, p, created.ID, competitor.UpdateInput{UserID: userID, EventID: ev.ID, Score: ptr(99)})
	if !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("got %v", err)
	}
}

func TestService_SelfCanDelete(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	userID := uuid.MustParse("66666666-6666-6666-6666-666666666666")
	p := authz.Principal{ID: userID.String()}
	created, err := svc.Create(ctx, p, competitor.CreateInput{UserID: userID, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, p, created.ID); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Get(ctx, p, created.ID)
	if !errors.Is(err, competitor.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestService_WithdrawAndReinstateAreIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	events := event.NewMemoryStore()
	competitors := competitor.NewMemoryStore(events)
	svc := competitor.NewService(competitors, events, authz.NewAuthorizer(authz.DefaultPolicy()))
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	userID := uuid.MustParse("99999999-9999-9999-9999-999999999999")
	p := authz.Principal{ID: userID.String()}
	created, err := svc.Create(ctx, p, competitor.CreateInput{UserID: userID, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.Delete(ctx, p, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, p, created.ID); err != nil {
		t.Fatalf("second withdraw: %v", err)
	}
	withdrawn, err := svc.ListLifecycle(ctx, p, lifecycle.InactiveOnly)
	if err != nil || len(withdrawn) != 1 || withdrawn[0].WithdrawnBy == nil || *withdrawn[0].WithdrawnBy != userID {
		t.Fatalf("withdrawn list = %+v, err = %v", withdrawn, err)
	}

	reinstated, err := svc.Reinstate(ctx, p, created.ID)
	if err != nil || reinstated.WithdrawnAt != nil {
		t.Fatalf("reinstate = %+v, err = %v", reinstated, err)
	}
	if _, err := svc.Reinstate(ctx, p, created.ID); err != nil {
		t.Fatalf("second reinstate: %v", err)
	}

	if err := svc.Delete(ctx, p, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := events.Archive(ctx, ev.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reinstate(ctx, p, created.ID); !errors.Is(err, competitor.ErrConflict) || !errors.Is(err, competitor.ErrEventArchived) {
		t.Fatalf("reinstate under archived event = %v", err)
	}
}

func TestService_DefaultListsHideCompetitorsUnderArchivedEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	events := event.NewMemoryStore()
	competitors := competitor.NewMemoryStore(events)
	svc := competitor.NewService(competitors, events, authz.NewAuthorizer(authz.DefaultPolicy()))
	ev := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	userID := uuid.MustParse("99999999-9999-9999-9999-999999999999")
	user := authz.Principal{ID: userID.String()}
	created, err := svc.Create(ctx, user, competitor.CreateInput{UserID: userID, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := events.Archive(ctx, ev.ID, nil); err != nil {
		t.Fatal(err)
	}

	manager := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}}
	listed, err := svc.List(ctx, manager)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 0 {
		t.Fatalf("default list exposed archived parent: %+v", listed)
	}
	mine, err := svc.Mine(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 0 {
		t.Fatalf("mine exposed archived parent: %+v", mine)
	}

	archivedParent, err := svc.ListLifecycle(ctx, manager, lifecycle.All)
	if err != nil {
		t.Fatal(err)
	}
	if len(archivedParent) != 1 || archivedParent[0].ID != created.ID || archivedParent[0].Event == nil || archivedParent[0].Event.ID != ev.ID {
		t.Fatalf("lifecycle list lost archived parent context: %+v", archivedParent)
	}
}

func TestService_LeaderboardByOwnerTeamAndSeason(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	seasonA := uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	seasonB := uuid.MustParse("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb")
	web := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	web.SeasonID = &seasonA
	if _, err := events.Update(ctx, web); err != nil {
		t.Fatal(err)
	}
	web2 := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	web2.SeasonID = &seasonB
	if _, err := events.Update(ctx, web2); err != nil {
		t.Fatal(err)
	}
	sky := seedEvent(t, events, "SKYSEC", event.StatusPublished)

	ada := uuid.MustParse("77777777-7777-7777-7777-777777777777")
	bob := uuid.MustParse("88888888-8888-8888-8888-888888888888")
	staff := authz.Principal{ID: "staff", Groups: []string{"/UYELER/YK"}}

	mustCreate := func(user uuid.UUID, ev uuid.UUID, score float64) {
		t.Helper()
		if _, err := svc.Create(ctx, staff, competitor.CreateInput{UserID: user, EventID: ev, Score: &score}); err != nil {
			t.Fatal(err)
		}
	}
	mustCreate(ada, web.ID, 10)
	mustCreate(ada, web2.ID, 5)
	mustCreate(bob, web.ID, 10)
	mustCreate(ada, sky.ID, 100)

	board, err := svc.Leaderboard(ctx, staff, "WEBLAB", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(board) != 2 {
		t.Fatalf("team board %+v", board)
	}
	if board[0].TotalScore != 15 || board[0].UserID != ada || board[0].Rank != 1 || board[0].EventCount != 2 {
		t.Fatalf("ada %+v", board[0])
	}
	if board[1].UserID != bob || board[1].TotalScore != 10 || board[1].Rank != 2 {
		t.Fatalf("bob %+v", board[1])
	}

	seasonBoard, err := svc.Leaderboard(ctx, staff, "WEBLAB", &seasonA)
	if err != nil {
		t.Fatal(err)
	}
	if len(seasonBoard) != 2 {
		t.Fatalf("season board %+v", seasonBoard)
	}
	if seasonBoard[0].TotalScore != 10 || seasonBoard[0].Rank != 1 || seasonBoard[1].Rank != 1 {
		t.Fatalf("tied ranks %+v", seasonBoard)
	}

	winner, err := svc.Winner(ctx, staff, web.ID)
	if !errors.Is(err, competitor.ErrNotFound) {
		t.Fatalf("no winner yet: %+v %v", winner, err)
	}
	comps, err := svc.ListByEvent(ctx, staff, web.ID)
	if err != nil || len(comps) != 2 {
		t.Fatalf("event comps %+v %v", comps, err)
	}
	if _, err := svc.Update(ctx, staff, comps[0].ID, competitor.UpdateInput{UserID: comps[0].UserID, EventID: web.ID, Score: comps[0].Score, IsWinner: true}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Winner(ctx, staff, web.ID)
	if err != nil || got.ID != comps[0].ID {
		t.Fatalf("winner %+v %v", got, err)
	}
}

func ptr(v float64) *float64 {
	return &v
}

// allMembersManage answers TeamCompetitionManage: true for the Teams whose
// Leader chose "Yarışmaları kim yönetir: Tüm üyeler".
type allMembersManage map[string]bool

func (m allMembersManage) TeamCompetitionManage(team string) bool { return m[team] }

// Moving a competitor to another Event takes it out of the Event it is in:
// who moves it writes the competitors of both. A writer of team B (its
// Leader) does not move team A's competitor to B's Event, whoever manages
// A's Competitions; A's Leader and Privileged do. An edit that keeps the
// Event is decided as before, on that Event alone.
func TestService_MovingACompetitorTakesTheWriteOfBothEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, aAllMembers := range []bool{false, true} {
		events := event.NewMemoryStore()
		az := authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamSettings(allMembersManage{"WEBLAB": aAllMembers}))
		svc := competitor.NewService(competitor.NewMemoryStore(events), events, az)
		a := seedEvent(t, events, "WEBLAB", event.StatusPublished)
		a2 := seedEvent(t, events, "WEBLAB", event.StatusPublished)
		b := seedEvent(t, events, "SKYSEC", event.StatusPublished)
		yk := authz.Principal{ID: "yk", Groups: []string{"/UYELER/YK"}}
		aLeader := authz.Principal{ID: "a-leader", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
		bWriter := authz.Principal{ID: "b-writer", Groups: []string{"/UYELER/ARGE/SKYSEC/LIDERLER"}}

		inA, err := svc.Create(ctx, yk, competitor.CreateInput{UserID: uuid.New(), EventID: a.ID})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.Update(ctx, bWriter, inA.ID, competitor.UpdateInput{EventID: b.ID, Score: ptr(1)})
		if !errors.Is(err, competitor.ErrForbidden) {
			t.Fatalf("A open to all members %v: B's writer moved A's competitor to B's Event: %v", aAllMembers, err)
		}
		if got, err := svc.Get(ctx, yk, inA.ID); err != nil || got.EventID != a.ID || got.Score != nil {
			t.Fatalf("A's competitor after the refused move %+v %v", got, err)
		}

		moved, err := svc.Update(ctx, aLeader, inA.ID, competitor.UpdateInput{EventID: a2.ID})
		if err != nil || moved.EventID != a2.ID {
			t.Fatalf("A's Leader moving within A %+v %v", moved, err)
		}
		moved, err = svc.Update(ctx, yk, inA.ID, competitor.UpdateInput{EventID: b.ID})
		if err != nil || moved.EventID != b.ID {
			t.Fatalf("Privileged moving A's competitor to B %+v %v", moved, err)
		}

		// Kept in its Event, B's writer edits B's competitor as before.
		scored, err := svc.Update(ctx, bWriter, inA.ID, competitor.UpdateInput{Score: ptr(7), IsWinner: true})
		if err != nil || scored.EventID != b.ID || scored.Score == nil || *scored.Score != 7 || !scored.IsWinner {
			t.Fatalf("B's writer editing in place %+v %v", scored, err)
		}
		scored, err = svc.Update(ctx, bWriter, inA.ID, competitor.UpdateInput{EventID: b.ID, Score: ptr(8)})
		if err != nil || scored.Score == nil || *scored.Score != 8 {
			t.Fatalf("B's writer naming the same Event %+v %v", scored, err)
		}
	}
}

// A member of both Teams writes B's competitors (B's Competitions are all
// its members') but not A's while A's are its Leaders': they do not move A's
// competitor to B's Event. With A's Competitions all members' too, they
// write both and move it. A plain member writes neither.
func TestService_AMemberOfBothTeamsMovesOnlyWhatTheSourceTeamLets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, aAllMembers := range []bool{false, true} {
		events := event.NewMemoryStore()
		competitors := competitor.NewMemoryStore(events)
		az := authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamSettings(allMembersManage{"WEBLAB": aAllMembers, "SKYSEC": true}))
		svc := competitor.NewService(competitors, events, az)
		a := seedEvent(t, events, "WEBLAB", event.StatusPublished)
		b := seedEvent(t, events, "SKYSEC", event.StatusPublished)
		bothMember := authz.Principal{ID: "both-member", Groups: []string{"/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/SKYSEC"}}

		inA, err := competitors.Create(ctx, competitor.Competitor{UserID: uuid.New(), EventID: a.ID})
		if err != nil {
			t.Fatal(err)
		}
		plain := competitor.NewService(competitors, events, authz.NewAuthorizer(authz.DefaultPolicy()))
		if _, err := plain.Update(ctx, bothMember, inA.ID, competitor.UpdateInput{Score: ptr(1)}); !errors.Is(err, competitor.ErrForbidden) {
			t.Fatalf("a plain member edited A's competitor: %v", err)
		}
		moved, err := svc.Update(ctx, bothMember, inA.ID, competitor.UpdateInput{EventID: b.ID, Score: ptr(1)})
		if !aAllMembers {
			if !errors.Is(err, competitor.ErrForbidden) {
				t.Fatalf("A kept to Leaders: a member of both moved A's competitor to B: %+v %v", moved, err)
			}
			if got, err := competitors.Get(ctx, inA.ID); err != nil || got.EventID != a.ID || got.Score != nil {
				t.Fatalf("A's competitor after the refused move %+v %v", got, err)
			}
			continue
		}
		if err != nil || moved.EventID != b.ID || moved.Score == nil || *moved.Score != 1 {
			t.Fatalf("A open to members: a member of both moving A's competitor to B %+v %v", moved, err)
		}
	}
}

// The Event a competitor is moved out of is read as Delete reads it: a draft
// its mover may not see does not exist for them (404); a draft they see but
// whose competitors they do not write refuses them (403). An archived Event
// still asks for its write: its Leader moves the competitor out, B's writer
// does not.
func TestService_MovingOutOfADraftOrArchivedEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	events := event.NewMemoryStore()
	competitors := competitor.NewMemoryStore(events)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	svc := competitor.NewService(competitors, events, az)
	b := seedEvent(t, events, "SKYSEC", event.StatusPublished)
	bWriter := authz.Principal{ID: "b-writer", Groups: []string{"/UYELER/ARGE/SKYSEC/LIDERLER"}}

	unchanged := func(t *testing.T, id, eventID uuid.UUID) {
		t.Helper()
		if got, err := competitors.Get(ctx, id); err != nil || got.EventID != eventID || got.Score != nil {
			t.Fatalf("competitor after the refused move %+v %v", got, err)
		}
	}

	// A WEBLAB draft: B's writer does not see it.
	draft := seedEvent(t, events, "WEBLAB", event.StatusDraft)
	inDraft, err := competitors.Create(ctx, competitor.Competitor{UserID: uuid.New(), EventID: draft.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, bWriter, inDraft.ID, competitor.UpdateInput{EventID: b.ID, Score: ptr(1)}); !errors.Is(err, competitor.ErrNotFound) {
		t.Fatalf("moving out of a draft its mover does not see: %v", err)
	}
	unchanged(t, inDraft.ID, draft.ID)

	// The WEBLAB draft for DK, who reads every draft and writes B as its
	// Leader, but writes no WEBLAB competitor.
	draftReader := authz.Principal{ID: "draft-reader", Groups: []string{"/UYELER/DK", "/UYELER/ARGE/SKYSEC/LIDERLER"}}
	if !event.VisibleTo(az, &draftReader, draft) {
		t.Fatal("DK does not see WEBLAB's draft")
	}
	if _, err := svc.Update(ctx, draftReader, inDraft.ID, competitor.UpdateInput{EventID: b.ID, Score: ptr(1)}); !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("moving out of a draft its mover sees but does not write: %v", err)
	}
	unchanged(t, inDraft.ID, draft.ID)

	// An archived WEBLAB Event.
	archived := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	a2 := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	inArchived, err := competitors.Create(ctx, competitor.Competitor{UserID: uuid.New(), EventID: archived.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := events.Archive(ctx, archived.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, bWriter, inArchived.ID, competitor.UpdateInput{EventID: b.ID, Score: ptr(1)}); !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("B's writer moving out of an archived Event: %v", err)
	}
	unchanged(t, inArchived.ID, archived.ID)
	aLeader := authz.Principal{ID: "a-leader", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	moved, err := svc.Update(ctx, aLeader, inArchived.ID, competitor.UpdateInput{EventID: a2.ID})
	if err != nil || moved.EventID != a2.ID {
		t.Fatalf("A's Leader moving out of an archived Event %+v %v", moved, err)
	}
}

// A competitor moves only to a published Event, ended or not, as Create and
// Reinstate ask (ADR 0066): a draft or cancelled target refuses a writer who
// reaches it (409 with the reason) and leaves the competitor as it was. Who
// may not see the draft still gets 404, who does not write the cancelled
// Event still gets 403. An edit that keeps the Event is not a move: the
// competitor of a cancelled Event still gets its score.
func TestService_MovingToADraftOrCancelledEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	events := event.NewMemoryStore()
	competitors := competitor.NewMemoryStore(events)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	svc := competitor.NewService(competitors, events, az)
	from := seedEvent(t, events, "WEBLAB", event.StatusPublished)
	draft := seedEvent(t, events, "WEBLAB", event.StatusDraft)
	cancelled := seedEvent(t, events, "WEBLAB", event.StatusCancelled)
	yk := authz.Principal{ID: "yk", Groups: []string{"/UYELER/YK"}}
	leader := authz.Principal{ID: "leader", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	bothLeaders := authz.Principal{ID: "both-leaders", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER", "/UYELER/ARGE/SKYSEC/LIDERLER"}}
	bWriter := authz.Principal{ID: "b-writer", Groups: []string{"/UYELER/ARGE/SKYSEC/LIDERLER"}}

	inFrom, err := competitors.Create(ctx, competitor.Competitor{UserID: uuid.New(), EventID: from.ID})
	if err != nil {
		t.Fatal(err)
	}
	unchanged := func(t *testing.T) {
		t.Helper()
		if got, err := competitors.Get(ctx, inFrom.ID); err != nil || got.EventID != from.ID || got.Score != nil {
			t.Fatalf("competitor after the refused move %+v %v", got, err)
		}
	}
	for _, tc := range []struct {
		name   string
		mover  authz.Principal
		target event.Event
		want   []error
	}{
		{"leader to a draft", leader, draft, []error{competitor.ErrConflict, event.ErrNotPublished}},
		{"leader to a cancelled Event", leader, cancelled, []error{competitor.ErrConflict, event.ErrCancelled}},
		{"Privileged to a draft", yk, draft, []error{competitor.ErrConflict, event.ErrNotPublished}},
		{"Privileged to a cancelled Event", yk, cancelled, []error{competitor.ErrConflict, event.ErrCancelled}},
	} {
		_, err := svc.Update(ctx, tc.mover, inFrom.ID, competitor.UpdateInput{EventID: tc.target.ID, Score: ptr(1)})
		for _, want := range tc.want {
			if !errors.Is(err, want) {
				t.Fatalf("%s: %v, want %v", tc.name, err, want)
			}
		}
		unchanged(t)
	}

	// The status is no answer for who may not reach the target.
	inB, err := competitors.Create(ctx, competitor.Competitor{UserID: uuid.New(), EventID: seedEvent(t, events, "SKYSEC", event.StatusPublished).ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, bWriter, inB.ID, competitor.UpdateInput{EventID: draft.ID}); !errors.Is(err, competitor.ErrNotFound) {
		t.Fatalf("moving to a draft the mover does not see: %v", err)
	}
	if _, err := svc.Update(ctx, bWriter, inB.ID, competitor.UpdateInput{EventID: cancelled.ID}); !errors.Is(err, competitor.ErrForbidden) {
		t.Fatalf("moving to a cancelled Event the mover does not write: %v", err)
	}
	if _, err := svc.Update(ctx, bothLeaders, inB.ID, competitor.UpdateInput{EventID: cancelled.ID}); !errors.Is(err, competitor.ErrConflict) {
		t.Fatalf("moving to a cancelled Event by a writer of both: %v", err)
	}

	// Who sees the draft but does not write its Competitors is refused for
	// that (403), not for its status: DK, whose refusal comes from the Event
	// the competitor is in. (Who else sees a draft edits its Event, and so
	// writes its competitors.)
	dk := authz.Principal{ID: "dk", Groups: []string{"/UYELER/DK"}}
	if !event.VisibleTo(az, &dk, draft) {
		t.Fatal("DK does not see the draft")
	}
	if _, err := svc.Update(ctx, dk, inFrom.ID, competitor.UpdateInput{EventID: draft.ID, Score: ptr(1)}); !errors.Is(err, competitor.ErrForbidden) || errors.Is(err, competitor.ErrConflict) {
		t.Fatalf("DK moving to a draft: %v", err)
	}
	unchanged(t)
	// A published target takes it, ended or not.
	start, end := time.Now().Add(-48*time.Hour), time.Now().Add(-40*time.Hour)
	ended, err := events.Create(ctx, event.Event{Name: "Ended", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: event.StatusPublished, StartDate: &start, EndDate: &end})
	if err != nil {
		t.Fatal(err)
	}
	moved, err := svc.Update(ctx, leader, inFrom.ID, competitor.UpdateInput{EventID: ended.ID, Score: ptr(1)})
	if err != nil || moved.EventID != ended.ID {
		t.Fatalf("moving to a published ended Event %+v %v", moved, err)
	}

	// In place, with or without naming the Event and its own user.
	cancelledUser := uuid.New()
	inCancelled, err := competitors.Create(ctx, competitor.Competitor{UserID: cancelledUser, EventID: cancelled.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []competitor.UpdateInput{
		{Score: ptr(2)},
		{EventID: cancelled.ID, Score: ptr(3)},
		{UserID: cancelledUser, EventID: cancelled.ID, Score: ptr(4), IsWinner: true},
	} {
		got, err := svc.Update(ctx, leader, inCancelled.ID, in)
		if err != nil || got.EventID != cancelled.ID || got.Score == nil || *got.Score != *in.Score || got.IsWinner != in.IsWinner {
			t.Fatalf("editing in place in a cancelled Event %+v %v", got, err)
		}
	}
}

// A cancelled Event takes no one new (Create refuses it), so its competitor
// keeps its person: changing userId is 409 event_cancelled and leaves the
// competitor as it was, for YK too. Who may not see the Event still gets 404,
// who does not write its Competitors 403. A draft's competitor still changes
// person.
func TestService_ACancelledEventsCompetitorKeepsItsPerson(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	events := event.NewMemoryStore()
	competitors := competitor.NewMemoryStore(events)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	svc := competitor.NewService(competitors, events, az)
	cancelled := seedEvent(t, events, "WEBLAB", event.StatusCancelled)
	draft := seedEvent(t, events, "WEBLAB", event.StatusDraft)
	leader := authz.Principal{ID: "leader", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	yk := authz.Principal{ID: "yk", Groups: []string{"/UYELER/YK"}}
	dk := authz.Principal{ID: "dk", Groups: []string{"/UYELER/DK"}}
	stranger := authz.Principal{ID: "stranger", Groups: []string{"/UYELER"}}

	user := uuid.New()
	in, err := competitors.Create(ctx, competitor.Competitor{UserID: user, EventID: cancelled.ID, Score: ptr(5)})
	if err != nil {
		t.Fatal(err)
	}
	unchanged := func(t *testing.T, who string) {
		t.Helper()
		if got, err := competitors.Get(ctx, in.ID); err != nil || got.UserID != user || got.Score == nil || *got.Score != 5 || got.IsWinner {
			t.Fatalf("%s: competitor after the refused edit %+v %v", who, got, err)
		}
	}
	for _, tc := range []struct {
		name string
		p    authz.Principal
		in   competitor.UpdateInput
	}{
		{"leader", leader, competitor.UpdateInput{UserID: uuid.New(), Score: ptr(7), IsWinner: true}},
		{"leader naming the Event", leader, competitor.UpdateInput{UserID: uuid.New(), EventID: cancelled.ID, Score: ptr(7)}},
		{"Privileged", yk, competitor.UpdateInput{UserID: uuid.New(), Score: ptr(7)}},
	} {
		_, err := svc.Update(ctx, tc.p, in.ID, tc.in)
		if !errors.Is(err, competitor.ErrConflict) || !errors.Is(err, event.ErrCancelled) {
			t.Fatalf("%s changing the person: %v, want event_cancelled", tc.name, err)
		}
		unchanged(t, tc.name)
	}

	// The status is no answer for who may not edit it.
	if _, err := svc.Update(ctx, dk, in.ID, competitor.UpdateInput{UserID: uuid.New()}); !errors.Is(err, competitor.ErrForbidden) || errors.Is(err, competitor.ErrConflict) {
		t.Fatalf("DK changing the person: %v", err)
	}
	unchanged(t, "DK")
	if _, err := svc.Update(ctx, stranger, in.ID, competitor.UpdateInput{UserID: uuid.New()}); err == nil || errors.Is(err, competitor.ErrConflict) {
		t.Fatalf("a stranger changing the person: %v", err)
	}
	unchanged(t, "stranger")

	// Score and win stay editable.
	got, err := svc.Update(ctx, leader, in.ID, competitor.UpdateInput{UserID: user, Score: ptr(9), IsWinner: true})
	if err != nil || got.UserID != user || got.Score == nil || *got.Score != 9 || !got.IsWinner {
		t.Fatalf("scoring in a cancelled Event %+v %v", got, err)
	}

	// A draft's competitor changes person as before.
	inDraft, err := competitors.Create(ctx, competitor.Competitor{UserID: uuid.New(), EventID: draft.ID})
	if err != nil {
		t.Fatal(err)
	}
	other := uuid.New()
	if got, err := svc.Update(ctx, leader, inDraft.ID, competitor.UpdateInput{UserID: other}); err != nil || got.UserID != other {
		t.Fatalf("changing the person in a draft %+v %v", got, err)
	}
}
