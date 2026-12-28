package competition_test

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// readsAll is among competingOrganizers the one who changes nothing in a
// Competition and reads all of it.
const readsAll = "reads everything"

// bare is p's token without what makes them an organizer.
func bare(p authz.Principal) authz.Principal { return authz.Principal{ID: p.ID} }

// competingOrganizers are organizers who are in s's Competition by every way
// there is into it, after each tried every way out that is their own, with the
// token that says so and without.
func (s signup) competingOrganizers(t *testing.T) map[string]authz.Principal {
	t.Helper()
	ctx := t.Context()
	captain, other := s.someone(t, "Kaptan"), s.someone(t, "Öteki")
	s.opened(t, captain, "Kaptanın")
	s.opened(t, other, "Ötekinin")
	organizer := func(name string) (authz.Principal, uuid.UUID) {
		tk := s.registered(t, name, "Işık")
		return s.keycloak.knows(authz.Principal{ID: tk.OwnerID.String(), Groups: agcLeader.Groups}), tk.ID
	}
	opened, _ := organizer("Açan")
	s.opened(t, opened, "Açanın")
	joined, _ := organizer("Katılan")
	s.joined(t, joined, s.code(t, captain))
	staff := s.someone(t, "Görevli")
	staff.Groups = []string{"/UYELER/ARGE/WEBLAB"}
	s.opened(t, staff, "Görevlinin")
	s.assigned(t, s.id, s.keycloak.knows(staff))
	reader := s.someone(t, "Denetçi")
	reader.Groups = []string{"/UYELER/DK"}
	s.opened(t, s.keycloak.knows(reader), "Denetçinin")
	added, ticketID := organizer("Eklenen")
	s.team(t, s.id, "Eklenenin", ticketID)
	// A guest's Ticket whose person turned out to be an organizer.
	guest := s.guest(t, "Misafir", "Işık")
	s.team(t, s.id, "Misafirin", guest.ID)
	linked := s.keycloak.knows(authz.Principal{ID: uuid.NewString(), Groups: agcLeader.Groups})
	if _, _, err := s.users.Upsert(ctx, user.User{ID: uuid.MustParse(linked.ID), Email: "misafir@example.test", FirstName: "Misafir"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE tickets SET owner_id = $2, owner_link_source = 'sync', owner_linked_at = now() WHERE id = $1`, guest.ID, linked.ID); err != nil {
		t.Fatal(err)
	}

	stays := map[string]competition.TeamRefusal{"opened a team": competition.TeamRefusedOwn, "joined with a code": competition.TeamRefusedOwn,
		"became staff since": competition.TeamRefusedOwn, readsAll: competition.TeamRefusedOwn, "put there by another": competition.TeamRefusedOrganizers, "was a guest there": competition.TeamRefusedOrganizers}
	out := map[string]authz.Principal{"opened a team": opened, "joined with a code": joined,
		"became staff since": staff, readsAll: reader, "put there by another": added, "was a guest there": linked}
	code := s.code(t, other)
	for name, p := range out {
		var team uuid.UUID
		for _, p := range []authz.Principal{p, bare(p)} {
			_, err := s.teams.Leave(ctx, p, s.id)
			teamRefused(t, name+" leaves", err, stays[name])
			mine, err := s.teams.Mine(ctx, p)
			if err != nil || len(mine) != 1 || mine[0].Team == nil || mine[0].Team.CanLeave || mine[0].Team.LeaveRefusal != stays[name] {
				t.Fatalf("%s: %+v, %v", name, mine, err)
			}
			_, err = s.teams.Open(ctx, p, s.id, name)
			teamRefused(t, name+" opens another", err, competition.TeamRefusedTaken)
			_, err = s.teams.Join(ctx, p, s.id, code)
			teamRefused(t, name+" joins another", err, competition.TeamRefusedTaken)
			team = mine[0].Team.ID
		}

		own := ownRefusal(name)
		entrants, err := s.svc.Entrants(ctx, p, s.id)
		if err != nil {
			t.Fatal(err)
		}
		in := entrants[slices.IndexFunc(entrants, func(e competition.Entrant) bool { return e.ID == team })]
		_, err = s.svc.ChangeTeam(ctx, p, s.id, team, competition.TeamInput{RemoveTicketIDs: memberTickets(in)[len(in.Members)-1:]})
		wantErr(t, name+" takes themselves out", err, own)
		_, err = s.svc.Withdraw(ctx, p, s.id, team, "Çekiliyorum")
		wantErr(t, name+" withdraws", err, own)
	}
	return out
}

// ownRefusal is what one of competingOrganizers gets for changing their own
// Entrant as an organizer.
func ownRefusal(name string) error {
	if name == readsAll {
		return competition.ErrForbidden
	}
	return competition.ErrOwnEntrant
}

// refusedThem has each of organizers do what, with their token and with one that
// does not say they are one, and be refused.
func refusedThem(t *testing.T, organizers map[string]authz.Principal, does map[string]func(authz.Principal) error) {
	t.Helper()
	for what, do := range does {
		for name, p := range organizers {
			for _, p := range []authz.Principal{p, bare(p)} {
				err := do(p)
				if !errors.Is(err, competition.ErrCompetesHere) && !errors.Is(err, competition.ErrNotFound) && !errors.Is(err, competition.ErrForbidden) {
					t.Errorf("%s, one who %s, groups %v: %v", what, name, p.Groups, err)
				}
			}
		}
	}
}

// closedToThem is refusedThem for what an organizer who does not compete gets.
func closedToThem(t *testing.T, organizers map[string]authz.Principal, reads map[string]func(authz.Principal) error) {
	t.Helper()
	refusedThem(t, organizers, reads)
	for what, read := range reads {
		if err := read(ykMember); err != nil {
			t.Errorf("%s, one who does not compete: %v", what, err)
		}
	}
}

// judged is a signup whose Stage judges score, on what its teams hand in.
func judged(t *testing.T) (signup, jury) {
	t.Helper()
	s := newSignup(t)
	h := submissionsOf(s.fixture, s.pool)
	c, err := s.svc.Get(t.Context(), agcLeader, s.id)
	if err != nil {
		t.Fatal(err)
	}
	h.several = several{fixture: s.fixture, id: s.id, first: c.Stages[0].ID}
	h.set(t, h.first, openSettings())
	return s, juryOf(t, h)
}

// An organizer who competes reads nothing of the others' and scores nothing of
// their own, however they came into the Competition and whatever they do about it
// themselves.
func TestPostgresAnOrganizerDoesNotStopCompeting(t *testing.T) {
	s, j := judged(t)
	ctx := t.Context()
	ada, judge := s.someone(t, "Ada"), j.person(t, "Grace")
	s.opened(t, ada, "Kediler")
	file := j.upload(t, ada, "application/pdf", 1<<10)
	sub := j.sent(t, ada, competition.SubmissionInput{Files: []uuid.UUID{file}})
	j.assigned(t, judge)
	j.gives(t, judge, sub, j.card(4, 4, "Gizli"))
	organizers := s.competingOrganizers(t)

	closedToThem(t, organizers, map[string]func(authz.Principal) error{
		"what was handed in": func(p authz.Principal) error {
			_, err := j.subs.List(ctx, p, s.id, j.first, nil)
			return err
		},
		"a file": func(p authz.Principal) error {
			_, err := j.subs.FileLink(ctx, p, s.id, j.first, sub.ID, file)
			return err
		},
		"who scored what": func(p authz.Principal) error {
			_, err := j.judging.Progress(ctx, p, s.id, j.first)
			return err
		},
		"the table": func(p authz.Principal) error {
			_, err := j.svc.LeaderboardAt(ctx, p, s.id, &j.first, nil)
			return err
		},
		"the table's file": func(p authz.Principal) error {
			_, err := j.svc.ExportLeaderboard(ctx, p, s.id, &j.first, false)
			return err
		},
	})
	refusedThem(t, organizers, map[string]func(authz.Principal) error{
		"decides": func(p authz.Principal) error {
			_, err := j.subs.SetStatus(ctx, p, s.id, j.first, sub.ID, competition.SubmissionStatusInput{Status: competition.SubmissionAccepted})
			return err
		},
		"removes": func(p authz.Principal) error { return j.subs.RemoveContent(ctx, p, s.id, j.first, sub.ID) },
		"sends for another": func(p authz.Principal) error {
			in := link("https://example.com")
			in.EntrantID = &sub.EntrantID
			_, _, err := j.subs.Submit(ctx, p, s.id, j.first, in)
			return err
		},
	})
	one := pts(1)
	for name, p := range organizers {
		mine, err := s.teams.Mine(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		_, err = j.svc.Adjust(ctx, p, s.id, competition.AdjustmentInput{StageID: &j.first, EntrantID: mine[0].Team.ID, Kind: competition.AdjustmentBonus, Points: &one, Reason: "Bana"})
		wantErr(t, name+" adds to their own", err, ownRefusal(name))
	}
}

// Nobody comes into a score judges gave, nor competes against what they gave
// as a judge while it counts.
func TestPostgresNoCodeOpensAJudgedScore(t *testing.T) {
	s, j := judged(t)
	ctx := t.Context()
	ada, linus := s.someone(t, "Ada"), s.someone(t, "Linus")
	judge := s.someone(t, "Grace")
	s.opened(t, ada, "Kediler")
	code := s.code(t, ada)
	sub := j.sent(t, ada, link("https://example.com"))
	seat := j.assigned(t, judge)
	j.gives(t, judge, sub, j.card(5, 5, ""))
	_, err := s.teams.Join(ctx, linus, s.id, code)
	teamRefused(t, "into what a judge gave", err, competition.TeamRefusedScored)

	if err := j.judging.Revoke(ctx, agcLeader, s.id, seat.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.teams.Open(ctx, judge, s.id, "Eski jüri")
	teamRefused(t, "a judge taken off whose scores count", err, competition.TeamRefusedJudge)
	if err := j.judging.ExcludeScores(ctx, agcLeader, s.id, seat.ID, true, "Yarışacak"); err != nil {
		t.Fatal(err)
	}
	s.opened(t, judge, "Eski jüri")
}

// Every table about an Entrant either gives them a score, and then JoinTeam asks
// it (scoredSQL), or does not. One that is new is put here, and there if it does.
func TestPostgresEveryScoreOfAnEntrantIsKnown(t *testing.T) {
	_, pool := postgresFixture(t)
	scores := map[string]bool{
		"competition_submissions":  true,
		"competition_adjustments":  true,
		"competition_judge_scores": true,
		"competition_predictions":  true,
		// A solve is in the ledger, what a hint cost among the adjustments.
		"competition_flag_attempts":        false,
		"competition_flag_counts":          false,
		"competition_hint_openings":        false,
		"competition_entrant_members":      false,
		"competition_team_invites":         false,
		"competition_submission_versions":  false,
		"competition_submission_files":     false,
		"competition_judge_recusals":       false,
		"competition_advancement_entrants": false,
		"competition_award_recipients":     false,
		"competition_result_rows":          false,
	}
	rows, err := pool.Query(t.Context(), `
		SELECT DISTINCT conrelid::regclass::text FROM pg_constraint
		WHERE contype = 'f' AND confrelid IN ('competition_entrants'::regclass, 'competition_submission_versions'::regclass)`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if want := slices.Sorted(maps.Keys(scores)); !slices.Equal(got, want) {
		t.Errorf("tables about an entrant %v, want %v: does a new one give a score? then scoredSQL asks it", got, want)
	}
}
