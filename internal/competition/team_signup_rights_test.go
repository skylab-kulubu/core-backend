package competition_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// asked is what Keycloak answers about anybody, and how often it was asked. It
// never answers one who would wait for it for good.
type asked struct {
	now   authz.Principal
	err   error
	times int
}

func (a *asked) PrincipalFor(ctx context.Context, id uuid.UUID) (authz.Principal, error) {
	a.times++
	if until, ok := ctx.Deadline(); !ok || time.Until(until) > 2*time.Second {
		return authz.Principal{}, fmt.Errorf("no limit to the wait: %v", until)
	}
	a.now.ID = id.String()
	return a.now, a.err
}

// teamWrites keeps who changed their team, and has the caller in teams of theirs
// they may leave.
type teamWrites struct {
	teams []uuid.UUID
	by    []competition.TeamChanger
}

func (s *teamWrites) MyTeams(context.Context, uuid.UUID) ([]competition.MyTeam, error) {
	var out []competition.MyTeam
	for _, id := range s.teams {
		out = append(out, competition.MyTeam{Competition: competition.TeamCompetition{ID: id}, Team: &competition.OwnTeam{CanLeave: true}})
	}
	return out, nil
}

func (s *teamWrites) wrote(by competition.TeamChanger) (competition.MyTeam, error) {
	s.by = append(s.by, by)
	return competition.MyTeam{}, nil
}

func (s *teamWrites) OpenTeam(_ context.Context, _ uuid.UUID, by competition.TeamChanger, _ string) (competition.MyTeam, error) {
	return s.wrote(by)
}

func (s *teamWrites) JoinTeam(_ context.Context, _ uuid.UUID, by competition.TeamChanger, _ string) (competition.MyTeam, error) {
	return s.wrote(by)
}

func (s *teamWrites) LeaveTeam(_ context.Context, _ uuid.UUID, by competition.TeamChanger) (competition.MyTeam, error) {
	return s.wrote(by)
}

func (s *teamWrites) InviteToTeam(context.Context, uuid.UUID, uuid.UUID, string, time.Duration) (time.Time, error) {
	return time.Time{}, nil
}

func (s *teamWrites) DropTeamInvite(context.Context, uuid.UUID, uuid.UUID) error { return nil }

// Who changes their team is what they are now, whatever their token carries.
// Without an answer nobody is taken for a competitor.
func TestTeamSignupRights(t *testing.T) {
	f := newFixture(t, memoryStore)
	first, second := f.create(t).ID, f.create(t).ID
	as := func(roles []string, groups ...string) authz.Principal {
		return authz.Principal{Groups: groups, Roles: roles}
	}
	nothing := as(nil)
	leader, dk, manages := as(nil, agcLeader.Groups...), as(nil, "/UYELER/DK"), []string{authz.RoleCompetitionManage}
	const own = competition.TeamRefusedOwn
	unread := identity.ErrPrincipalUnavailable
	for name, tc := range map[string]struct {
		mode       authz.RoleMode
		token, now authz.Principal
		err        error
		// asks is whether Keycloak is asked, basis what is recorded, stays
		// why they do not leave and refused what a change is refused with.
		asks    bool
		basis   string
		stays   competition.TeamRefusal
		refused error
	}{
		"a competitor":                        {token: nothing, now: nothing, asks: true, basis: "entrant"},
		"a member":                            {token: as(nil, agcMember.Groups...), now: as(nil, agcMember.Groups...), asks: true, basis: "entrant"},
		"a leader":                            {token: leader, basis: "leader", stays: own},
		"a leader while Keycloak is away":     {token: leader, err: unread, basis: "leader", stays: own},
		"a leader whose token has no groups":  {token: nothing, now: leader, asks: true, basis: "leader", stays: own},
		"a leader since the token":            {token: as(nil, agcMember.Groups...), now: leader, asks: true, basis: "leader", stays: own},
		"YK whose token has no groups":        {token: nothing, now: as(nil, ykMember.Groups...), asks: true, basis: "privileged", stays: own},
		"YK by a role":                        {mode: authz.RoleModeRoles, token: as(manages), basis: "privileged", stays: own},
		"YK whose token has no roles":         {mode: authz.RoleModeRoles, token: as(nil, ykMember.Groups...), now: as(manages, ykMember.Groups...), asks: true, basis: "privileged", stays: own},
		"DK":                                  {token: dk, now: dk, asks: true, basis: "entrant", stays: own},
		"DK whose token has no groups":        {token: nothing, now: dk, asks: true, basis: "entrant", stays: own},
		"DK until a moment ago":               {token: dk, now: nothing, asks: true, basis: "entrant", stays: own},
		"DK by a role":                        {mode: authz.RoleModeRoles, token: nothing, now: as([]string{authz.RoleGlobalRead}), asks: true, basis: "entrant", stays: own},
		"DK who leads the team":               {token: dk, now: as(nil, "/UYELER/DK", agcLeader.Groups[0]), asks: true, basis: "leader", stays: own},
		"a competitor while Keycloak is away": {token: nothing, err: unread, asks: true, stays: competition.TeamRefusedUnknown, refused: competition.TeamRefusedUnknown},
		"DK while Keycloak is away":           {token: dk, err: unread, asks: true, stays: competition.TeamRefusedUnknown, refused: competition.TeamRefusedUnknown},
		"without an active account":           {token: nothing, err: identity.ErrForbidden, asks: true, refused: competition.ErrForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			policy := authz.DefaultPolicy()
			policy.RoleMode = tc.mode
			people := &asked{now: tc.now, err: tc.err}
			store := &teamWrites{teams: []uuid.UUID{first, second}}
			teams := competition.NewTeamSignup(f.store, f.events, authz.NewAuthorizer(policy), people, store)
			p := tc.token
			p.ID = uuid.NewString()

			for what, change := range map[string]func() error{
				"opens":  func() error { _, err := teams.Open(t.Context(), p, first, "Kediler"); return err },
				"joins":  func() error { _, err := teams.Join(t.Context(), p, first, "7K2M-9QXT-4B8C-HJ5R"); return err },
				"leaves": func() error { _, err := teams.Leave(t.Context(), p, first); return err },
			} {
				people.times, store.by = 0, nil
				err := change()
				if !errors.Is(err, tc.refused) || (people.times > 0) != tc.asks {
					t.Errorf("%s: %v, asked %d times", what, err, people.times)
				}
				if tc.refused != nil {
					if len(store.by) > 0 {
						t.Errorf("%s: refused, and wrote as %+v", what, store.by)
					}
					continue
				}
				if len(store.by) != 1 || *store.by[0].ID != uuid.MustParse(p.ID) || store.by[0].Basis != tc.basis || store.by[0].Stays != (tc.stays != "") {
					t.Errorf("%s as %+v, want %s", what, store.by, tc.basis)
				}
			}

			people.times = 0
			mine, err := teams.Mine(t.Context(), p)
			if tc.refused == competition.ErrForbidden {
				if !errors.Is(err, tc.refused) {
					t.Errorf("mine: %v", err)
				}
				return
			}
			if err != nil || len(mine) != 2 || people.times > 1 {
				t.Fatalf("mine: %+v, %v, asked %d times", mine, err, people.times)
			}
			for _, m := range mine {
				if m.Team.CanLeave != (tc.stays == "") || m.Team.LeaveRefusal != tc.stays {
					t.Errorf("mine: %+v, want %q", m.Team, tc.stays)
				}
			}
		})
	}
}
