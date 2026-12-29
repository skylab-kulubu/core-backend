package competition_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// signup is a Competition of teams of at most three whose teams are the
// competitors' own to make.
type signup struct {
	fixture
	pool     *pgxpool.Pool
	teams    *competition.TeamSignup
	keycloak keycloak
	id       uuid.UUID
}

// keycloak is what Keycloak knows of the people whose rights are more than none.
type keycloak map[string]authz.Principal

func (k keycloak) knows(p authz.Principal) authz.Principal {
	k[p.ID] = p
	return p
}

func (k keycloak) PrincipalFor(_ context.Context, id uuid.UUID) (authz.Principal, error) {
	if p, ok := k[id.String()]; ok {
		return p, nil
	}
	return authz.Principal{ID: id.String()}, nil
}

func newSignup(t *testing.T) signup {
	t.Helper()
	f, pool := postgresFixture(t)
	s := signup{fixture: f, pool: pool, keycloak: keycloak{}}
	s.teams = competition.NewTeamSignup(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), s.keycloak, competition.NewPostgresTeamSignup(pool))
	s.id = f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam, TeamMin: 2, TeamMax: 3}).ID
	if _, err := f.svc.Open(t.Context(), agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s signup) someone(t *testing.T, name string) authz.Principal {
	t.Helper()
	return authz.Principal{ID: s.registered(t, name, "Işık").OwnerID.String()}
}

func (s signup) opened(t *testing.T, p authz.Principal, name string) competition.MyTeam {
	t.Helper()
	m, err := s.teams.Open(t.Context(), p, s.id, name)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	return m
}

func (s signup) code(t *testing.T, p authz.Principal) string {
	t.Helper()
	invite, err := s.teams.Invite(t.Context(), p, s.id)
	if err != nil {
		t.Fatal(err)
	}
	return invite.Code
}

func (s signup) joined(t *testing.T, p authz.Principal, code string) competition.MyTeam {
	t.Helper()
	m, err := s.teams.Join(t.Context(), p, s.id, code)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	return m
}

// mates are the team's members as its own see them: "*" the captain, "me" the
// caller.
func mates(m competition.MyTeam) string {
	if m.Team == nil {
		return "-"
	}
	var out []string
	for _, mate := range m.Team.Members {
		name, _, _ := strings.Cut(mate.DisplayName, " ")
		if mate.Captain {
			name += "*"
		}
		if mate.Me {
			name += "(me)"
		}
		out = append(out, name)
	}
	return strings.Join(out, " ")
}

func teamRefused(t *testing.T, what string, err error, want competition.TeamRefusal) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: %v, want %s", what, err, want)
	}
}

func TestPostgresTeamSignup(t *testing.T) {
	s := newSignup(t)
	ctx := t.Context()
	ada, grace, linus, ken := s.someone(t, "Ada"), s.someone(t, "Grace"), s.someone(t, "Linus"), s.someone(t, "Ken")

	mine, err := s.teams.Mine(ctx, ada)
	if err != nil || len(mine) != 1 || mine[0].Competition.ID != s.id || mine[0].Team != nil || !mine[0].CanEnter || *mine[0].Competition.TeamMax != 3 || mine[0].Event.ID != s.event.ID {
		t.Fatalf("before a team: %+v, %v", mine, err)
	}
	opened := s.opened(t, ada, "  Kedi   Takımı ")
	if opened.Team.TeamName != "Kedi Takımı" || mates(opened) != "Ada*(me)" || !opened.Team.Captain || !opened.Team.CanLeave || opened.CanEnter || opened.EnterRefusal != competition.TeamRefusedTaken {
		t.Fatalf("opened %+v: %+v", opened, opened.Team)
	}
	_, err = s.teams.Open(ctx, ada, s.id, "Köpekler")
	teamRefused(t, "a second team", err, competition.TeamRefusedTaken)
	if _, err := s.teams.Open(ctx, grace, s.id, "KEDİ takımı"); !errors.Is(err, competition.ErrTeamNameTaken) {
		t.Errorf("the same name: %v", err)
	}
	if _, err := s.teams.Open(ctx, grace, s.id, " "); !errors.Is(err, competition.ErrTeamNameRequired) {
		t.Errorf("no name: %v", err)
	}

	// The code, however it is typed; the one before opens nothing.
	old, code := s.code(t, ada), s.code(t, ada)
	if old == code || len(code) != 19 {
		t.Fatalf("codes %q, %q", old, code)
	}
	_, err = s.teams.Join(ctx, grace, s.id, old)
	teamRefused(t, "a replaced code", err, competition.TeamRefusedInvite)
	joined := s.joined(t, grace, " "+strings.ToLower(strings.ReplaceAll(code, "-", " ")))
	if mates(joined) != "Ada* Grace(me)" || joined.Team.Captain || joined.Team.InviteExpiresAt != nil {
		t.Fatalf("joined %s, %+v", mates(joined), joined.Team)
	}
	if again := s.joined(t, grace, code); mates(again) != "Ada* Grace(me)" {
		t.Fatalf("joined again: %s", mates(again))
	}
	_, err = s.teams.Join(ctx, ada, s.id, "ZZZZ-ZZZZ-ZZZZ-ZZZZ")
	teamRefused(t, "a wrong code from a member", err, competition.TeamRefusedInvite)
	_, err = s.teams.Invite(ctx, grace, s.id)
	teamRefused(t, "a code from who is not the captain", err, competition.TeamRefusedCaptain)
	teamRefused(t, "taken back by who is not the captain", s.teams.DropInvite(ctx, grace, s.id), competition.TeamRefusedCaptain)
	_, err = s.teams.Invite(ctx, linus, s.id)
	teamRefused(t, "a code without a team", err, competition.TeamRefusedNoTeam)

	// The code is nowhere but in the answer.
	for _, text := range []string{code, strings.ReplaceAll(code, "-", ""), strings.ToLower(code)} {
		if tables := testpostgres.TablesHolding(t, s.pool, text); len(tables) > 0 {
			t.Errorf("the code is in %v", tables)
		}
	}

	// Three is the most.
	s.joined(t, linus, code)
	_, err = s.teams.Join(ctx, ken, s.id, code)
	teamRefused(t, "a full team", err, competition.TeamRefusedFull)

	// Whoever leaves takes the code with them, and the next one leads.
	left, err := s.teams.Leave(ctx, ada, s.id)
	if err != nil || left.Team != nil || !left.CanEnter {
		t.Fatalf("left %+v, %v", left, err)
	}
	_, err = s.teams.Join(ctx, ada, s.id, code)
	teamRefused(t, "back with the code", err, competition.TeamRefusedInvite)
	mine, err = s.teams.Mine(ctx, grace)
	if err != nil || mates(mine[0]) != "Grace*(me) Linus" || !mine[0].Team.Captain || mine[0].Team.InviteExpiresAt != nil {
		t.Fatalf("after the captain left: %+v, %v", mine, err)
	}
	_, err = s.teams.Leave(ctx, ada, s.id)
	teamRefused(t, "leaving no team", err, competition.TeamRefusedNoTeam)
	code = s.code(t, grace)
	if err := s.teams.DropInvite(ctx, grace, s.id); err != nil {
		t.Fatal(err)
	}
	if err := s.teams.DropInvite(ctx, grace, s.id); err != nil {
		t.Errorf("taken back twice: %v", err)
	}
	_, err = s.teams.Join(ctx, ada, s.id, code)
	teamRefused(t, "a code taken back", err, competition.TeamRefusedInvite)

	// An organizer's removal ends it too.
	code = s.code(t, grace)
	entrants, err := s.svc.Entrants(ctx, agcLeader, s.id)
	if err != nil || len(entrants) != 1 || len(entrants[0].Members) != 2 || !entrants[0].OpenedByMember {
		t.Fatalf("entrants %+v, %v", entrants, err)
	}
	if _, err := s.svc.ChangeTeam(ctx, agcLeader, s.id, entrants[0].ID, competition.TeamInput{RemoveTicketIDs: ids(entrants[0].Members[1].TicketID)}); err != nil {
		t.Fatal(err)
	}
	_, err = s.teams.Join(ctx, linus, s.id, code)
	teamRefused(t, "back after an organizer's removal", err, competition.TeamRefusedInvite)

	// The last one out withdraws the team; the name stays taken.
	if _, err := s.teams.Leave(ctx, grace, s.id); err != nil {
		t.Fatal(err)
	}
	entrants, err = s.svc.Entrants(ctx, agcLeader, s.id)
	if err != nil || entrants[0].Status != competition.EntrantWithdrawn || len(entrants[0].Members) != 0 || entrants[0].StatusChangedBy == nil || entrants[0].StatusBasis != "" {
		t.Fatalf("with nobody in it: %+v, %v", entrants, err)
	}
	if _, err := s.teams.Open(ctx, grace, s.id, "Kedi Takımı"); !errors.Is(err, competition.ErrTeamNameTaken) {
		t.Errorf("the withdrawn team's name: %v", err)
	}
	want := []string{
		"entrant_status entrant active>withdrawn Takımın son üyesi ayrıldı.",
		"member_left entrant",
		"member_left leader",
		"member_left entrant",
		"member_joined entrant",
		"member_joined entrant",
		"member_joined entrant",
	}
	if got := lines(t, s.fixture, s.id); !slices.Equal(got[:len(want)], want) {
		t.Errorf("history %q, want %q", got[:len(want)], want)
	}
}

// Whoever may not: another Event's people, who is on their own in it, a judge,
// a service, and everybody once it starts.
func TestPostgresTeamSignupIsRefused(t *testing.T) {
	s := newSignup(t)
	ctx := t.Context()
	ada, grace := s.someone(t, "Ada"), s.someone(t, "Grace")
	s.opened(t, ada, "Kediler")
	code := s.code(t, ada)

	outsider := authz.Principal{ID: uuid.NewString()}
	if _, _, err := s.users.Upsert(ctx, user.User{ID: uuid.MustParse(outsider.ID), Email: "out@example.test", FirstName: "Out"}); err != nil {
		t.Fatal(err)
	}
	cancelled := s.registered(t, "Eski", "Bilet")
	if _, err := s.pool.Exec(ctx, `UPDATE tickets SET status = 'cancelled', cancelled_at = now(), cancelled_by = 'operator' WHERE id = $1`, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	draft := s.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	for name, tc := range map[string]struct {
		p    authz.Principal
		id   uuid.UUID
		want error
	}{
		"no ticket":             {outsider, s.id, competition.ErrNotFound},
		"a cancelled ticket":    {authz.Principal{ID: cancelled.OwnerID.String()}, s.id, competition.ErrNotFound},
		"no such competition":   {grace, uuid.New(), competition.ErrNotFound},
		"a draft":               {grace, draft.ID, competition.ErrNotFound},
		"an organizer's rights": {agcLeader, s.id, competition.ErrNotFound},
		"a service":             {authz.Principal{ID: grace.ID, ServiceAccount: true}, s.id, competition.ErrForbidden},
	} {
		if _, err := s.teams.Open(ctx, tc.p, tc.id, "Köpekler"); !errors.Is(err, tc.want) {
			t.Errorf("%s opens: %v", name, err)
		}
		if _, err := s.teams.Join(ctx, tc.p, tc.id, code); !errors.Is(err, tc.want) {
			t.Errorf("%s joins: %v", name, err)
		}
		if _, err := s.teams.Leave(ctx, tc.p, tc.id); !errors.Is(err, tc.want) {
			t.Errorf("%s leaves: %v", name, err)
		}
		if _, err := s.teams.Invite(ctx, tc.p, tc.id); !errors.Is(err, tc.want) {
			t.Errorf("%s invites: %v", name, err)
		}
	}
	if mine, err := s.teams.Mine(ctx, outsider); err != nil || len(mine) != 0 {
		t.Errorf("without a ticket: %+v, %v", mine, err)
	}

	// Another Competition of the Event: neither its code nor its team.
	alone := s.create(t)
	if _, err := s.svc.Open(ctx, agcLeader, alone.ID); err != nil {
		t.Fatal(err)
	}
	_, err := s.teams.Open(ctx, grace, alone.ID, "Köpekler")
	teamRefused(t, "a competition of persons", err, competition.TeamRefusedMode)
	both := s.createMode(t, competition.CreateInput{EntrantMode: competition.ModeBoth})
	if _, err := s.svc.Open(ctx, agcLeader, both.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.teams.Join(ctx, grace, both.ID, code)
	teamRefused(t, "another competition's code", err, competition.TeamRefusedInvite)
	solo := s.registered(t, "Solo", "Işık")
	if _, err := s.svc.AddEntrants(ctx, agcLeader, both.ID, ids(solo.ID)); err != nil {
		t.Fatal(err)
	}
	_, err = s.teams.Open(ctx, authz.Principal{ID: solo.OwnerID.String()}, both.ID, "Yalnızlar")
	teamRefused(t, "who is in it on their own", err, competition.TeamRefusedTaken)

	judge := s.someone(t, "Jüri")
	if _, err := s.pool.Exec(ctx, `INSERT INTO competition_judges (id, competition_id, user_id, assigned_at) VALUES ($1, $2, $3, now())`, uuid.New(), s.id, judge.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.teams.Open(ctx, judge, s.id, "Jüriler")
	teamRefused(t, "a judge opens", err, competition.TeamRefusedJudge)
	_, err = s.teams.Join(ctx, judge, s.id, code)
	teamRefused(t, "a judge joins", err, competition.TeamRefusedJudge)
	if _, err := s.pool.Exec(ctx, `UPDATE competition_judges SET revoked_at = now() WHERE user_id = $1`, judge.ID); err != nil {
		t.Fatal(err)
	}
	s.opened(t, judge, "Eski jüri")

	// An organizer's team is theirs to change, and has no captain.
	theirs, hired := s.registered(t, "Katherine", "Işık"), s.registered(t, "Dorothy", "Işık")
	if made := s.team(t, s.id, "Uzay", theirs.ID, hired.ID); made.OpenedByMember {
		t.Errorf("an organizer's team: %+v", made)
	}
	member := authz.Principal{ID: theirs.OwnerID.String()}
	mine, err := s.teams.Mine(ctx, member)
	if err != nil || len(mine) != 2 {
		t.Fatalf("mine %+v, %v", mine, err)
	}
	at := slices.IndexFunc(mine, func(m competition.MyTeam) bool { return m.Competition.ID == s.id })
	if got := mine[at]; mates(got) != "Katherine(me) Dorothy" || got.Team.LeaveRefusal != competition.TeamRefusedOrganizers {
		t.Errorf("an organizer's team: %s %+v", mates(got), got.Team)
	}
	_, err = s.teams.Leave(ctx, member, s.id)
	teamRefused(t, "leaving it", err, competition.TeamRefusedOrganizers)
	_, err = s.teams.Invite(ctx, member, s.id)
	teamRefused(t, "a code for it", err, competition.TeamRefusedCaptain)

	// A code that ended, a team that is out, one with a score.
	expire := func(sql string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	expire(`UPDATE competition_team_invites SET created_at = now() - interval '8 days', expires_at = now() - interval '1 second'`)
	_, err = s.teams.Join(ctx, grace, s.id, code)
	teamRefused(t, "a code that ended", err, competition.TeamRefusedInvite)
	code = s.code(t, ada)
	entrants, err := s.svc.Entrants(ctx, agcLeader, s.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.svc.Withdraw(ctx, agcLeader, s.id, entrants[0].ID, "Gelemiyor"); err != nil {
		t.Fatal(err)
	}
	_, err = s.teams.Join(ctx, grace, s.id, code)
	teamRefused(t, "a withdrawn team's code", err, competition.TeamRefusedInvite)
	_, err = s.teams.Leave(ctx, ada, s.id)
	teamRefused(t, "leaving a withdrawn team", err, competition.TeamRefusedInactive)
	if _, err := s.svc.Reinstate(ctx, agcLeader, s.id, entrants[0].ID, "Yanlış"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.svc.SetScore(ctx, agcLeader, s.id, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(5)}); err != nil {
		t.Fatal(err)
	}
	_, err = s.teams.Join(ctx, grace, s.id, code)
	teamRefused(t, "into a score", err, competition.TeamRefusedScored)

	// Once it starts nobody changes a team on their own.
	if _, err := s.svc.Start(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	_, err = s.teams.Open(ctx, grace, s.id, "Köpekler")
	teamRefused(t, "open once it runs", err, competition.TeamRefusedStatus)
	_, err = s.teams.Join(ctx, grace, s.id, code)
	teamRefused(t, "join once it runs", err, competition.TeamRefusedStatus)
	_, err = s.teams.Leave(ctx, ada, s.id)
	teamRefused(t, "leave once it runs", err, competition.TeamRefusedStatus)
	_, err = s.teams.Invite(ctx, ada, s.id)
	teamRefused(t, "invite once it runs", err, competition.TeamRefusedStatus)
	if mine, err := s.teams.Mine(ctx, ada); err != nil || mates(mine[slices.IndexFunc(mine, func(m competition.MyTeam) bool { return m.Competition.ID == s.id })]) != "Ada*(me)" {
		t.Errorf("their team once it runs: %+v, %v", mine, err)
	}
}

func TestPostgresTeamsOneOpens(t *testing.T) {
	s := newSignup(t)
	ada := s.someone(t, "Ada")
	for i := range competition.MaxTeamsOpened {
		s.opened(t, ada, fmt.Sprintf("Takım %d", i))
		if _, err := s.teams.Leave(t.Context(), ada, s.id); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.teams.Open(t.Context(), ada, s.id, "Bir daha")
	teamRefused(t, "one more", err, competition.TeamRefusedLimit)
}

// Two with one place left: one comes in.
func TestPostgresTheLastPlaceInATeam(t *testing.T) {
	s := newSignup(t)
	ada := s.someone(t, "Ada")
	s.opened(t, ada, "Kediler")
	code := s.code(t, ada)
	s.joined(t, s.someone(t, "Grace"), code)
	people := []authz.Principal{s.someone(t, "Linus"), s.someone(t, "Ken")}
	errs := make([]error, len(people))
	var wg sync.WaitGroup
	for i, p := range people {
		wg.Go(func() { _, errs[i] = s.teams.Join(t.Context(), p, s.id, code) })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), competition.TeamRefusedFull) {
		t.Fatalf("%v, %v", errs[0], errs[1])
	}
}

// A captain whose account goes leaves no name behind, and the next one leads.
func TestPostgresTheCaptainsAccountGoes(t *testing.T) {
	s := newSignup(t)
	ctx := t.Context()
	ada, grace := s.someone(t, "Ada"), s.someone(t, "Grace")
	s.opened(t, ada, "Kediler")
	s.joined(t, grace, s.code(t, ada))
	users := user.NewPostgresStore(s.pool)
	id := uuid.MustParse(ada.ID)
	if _, err := users.RequestDeletion(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.teams.Invite(ctx, ada, s.id); err == nil {
		t.Error("a person whose account is going made a code")
	}
	if err := users.AnonymizeAccount(ctx, id, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	for _, table := range testpostgres.TablesHolding(t, s.pool, ada.ID) {
		if strings.HasPrefix(table, "competition") {
			t.Errorf("%s still names them", table)
		}
	}
	mine, err := s.teams.Mine(ctx, grace)
	if err != nil || !mine[0].Team.Captain || mine[0].Team.Members[0].DisplayName != user.DeletedDisplayName {
		t.Fatalf("their team: %+v, %v", mine, err)
	}
	// Whose account is gone takes no place: three more people are the most.
	code := s.code(t, grace)
	s.joined(t, s.someone(t, "Linus"), code)
	s.joined(t, s.someone(t, "Ken"), code)
	_, err = s.teams.Join(ctx, s.someone(t, "Dennis"), s.id, code)
	teamRefused(t, "a fourth", err, competition.TeamRefusedFull)
}

// A competitor's own changes of their team run nothing; an organizer who opens
// or joins one does it as an organizer, with a token that does not say they are
// one too.
func TestPostgresAwardsOfTeamsCompetitorsMade(t *testing.T) {
	s := newSignup(t)
	ctx := t.Context()
	ada, grace, linus := s.someone(t, "Ada"), s.someone(t, "Grace"), s.someone(t, "Linus")
	kediler := s.opened(t, ada, "Kediler").Team.ID
	s.joined(t, grace, s.code(t, ada))
	s.opened(t, linus, "Köpekler")
	if _, err := s.teams.Leave(ctx, linus, s.id); err != nil {
		t.Fatal(err)
	}
	s.joined(t, linus, s.code(t, ada))
	s.owned(t, ykMember)
	yk := s.opened(t, ykMember, "Yönetim").Team.ID
	ken := s.someone(t, "Ken")
	mixed := s.opened(t, ken, "Karma").Team.ID
	s.owned(t, agcLeader)
	s.joined(t, bare(s.keycloak.knows(agcLeader)), s.code(t, ken))
	// An organizer who is in none of them.
	scorer := authz.Principal{ID: agcMember.ID, Groups: agcLeader.Groups}
	for _, id := range ids(kediler, yk, mixed) {
		if _, err := s.svc.SetScore(ctx, scorer, s.id, competition.ScoreInput{EntrantID: id, Points: pts(5)}); err != nil {
			t.Fatal(err)
		}
	}
	s.ranged(t, s.id, "Katılım", 1, 10)
	got := warned(s.preview(t, s.id), competition.WarningOrganizerAwards)
	if len(got) != 2 || !slices.Contains(got, yk) || !slices.Contains(got, mixed) {
		t.Fatalf("warned of %v, want the organizers' %v and %v, not the competitors' %v", got, yk, mixed, kediler)
	}
}
