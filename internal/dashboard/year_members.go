package dashboard

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

const (
	// MembershipYearDays is how long before a membership year ends the one
	// after it is a thing to set.
	MembershipYearDays = 30
	// teamMembersTimeout bounds the wait for who is in a Team: the first read
	// after a start takes longer, and the summary goes without that figure.
	teamMembersTimeout = 2 * time.Second
)

// ClubMembership reads the yearly club memberships (docs/club-membership.md):
// membership.Members.
type ClubMembership interface {
	Years(ctx context.Context) ([]membership.YearSummary, error)
	YearMembers(ctx context.Context, seasonID uuid.UUID, accounts []uuid.UUID) (map[uuid.UUID]bool, error)
}

// TeamMembers reads the enabled accounts in a Team or a management Group:
// commpref.Recipients.
type TeamMembers interface {
	TeamMembers(ctx context.Context) ([]uuid.UUID, error)
}

// YearMembers are the numbers of the membership year today is in. They are
// apart from Members.Active, which counts who has an account.
type YearMembers struct {
	SeasonID uuid.UUID `json:"seasonId"`
	// Label names the year: "2026–2027".
	Label string `json:"label" example:"2026–2027"`
	// Count is the year's members, those without an account too: the
	// members number of GET /v1/memberships/years, which counts a person
	// recorded twice as two until one of the records is cancelled.
	Count int `json:"count"`
	// TeamNotMembers are the people in a Team or a management Group who are
	// no member of the year; nil when who is in one has not been read since
	// the start.
	TeamNotMembers *int `json:"teamNotMembers"`
}

// The states of a MembershipYear.
const (
	// MembershipYearMissing: today is in no year, and none is set to come.
	MembershipYearMissing = "missing"
	// MembershipYearEnding: the year ends in at most MembershipYearDays days,
	// and none is set after it.
	MembershipYearEnding = "ending"
)

// MembershipYear is the next membership year waiting to be set.
type MembershipYear struct {
	State string `json:"state" enums:"missing,ending"`
	// Label names the year to set, "2027–2028"; "" when there was none before.
	Label string `json:"label" example:"2027–2028"`
	// EndsOn is the last day of the year that is ending, YYYY-MM-DD; nil when
	// missing.
	EndsOn *string `json:"endsOn" example:"2027-08-31"`
}

// clubYears are the membership years as the caller may have them: read is
// false while the memberships are off, for a caller who may not read them, and
// when they could not be read.
type clubYears struct {
	years       []membership.YearSummary
	read, sets  bool
	currentYear int // index in years; -1 when today is in none
}

// clubYears reads the years for a person who may read the club memberships
// (authz.TypeMembership, Read). They are a part, as Members is: unread, the
// summary goes without them.
func (s *service) clubYears(ctx context.Context, p authz.Principal) clubYears {
	out := clubYears{currentYear: -1}
	if s.clubDues == nil || p.Product != "" || !s.authz.Allow(p, authz.Resource{Type: authz.TypeMembership}, authz.Read) {
		return out
	}
	years, err := s.clubDues.Years(ctx)
	if err != nil {
		s.logf(`{"event":"dashboard_year_members","outcome":"unavailable","error":%q}`, err.Error())
		return out
	}
	out.years, out.read = years, true
	out.sets = s.authz.Allow(p, authz.Resource{Type: authz.TypeMembership}, authz.Update)
	out.currentYear = slices.IndexFunc(years, func(y membership.YearSummary) bool { return y.State == membership.YearCurrent })
	return out
}

// yearMembers are the numbers of the current year; nil without one.
func (s *service) yearMembers(ctx context.Context, c clubYears) *YearMembers {
	if c.currentYear < 0 {
		return nil
	}
	year := c.years[c.currentYear]
	out := &YearMembers{SeasonID: year.SeasonID, Label: year.Label(), Count: year.Members}
	n, err := s.teamNotMembers(ctx, year.SeasonID)
	if err != nil {
		s.logf(`{"event":"dashboard_year_members","outcome":"no_teams","error":%q}`, err.Error())
		return out
	}
	out.TeamNotMembers = &n
	return out
}

func (s *service) teamNotMembers(ctx context.Context, seasonID uuid.UUID) (int, error) {
	waiting, cancel := context.WithTimeout(ctx, teamMembersTimeout)
	inTeams, err := s.teams.TeamMembers(waiting)
	cancel()
	if err != nil {
		return 0, err
	}
	members, err := s.clubDues.YearMembers(ctx, seasonID, inTeams)
	if err != nil {
		return 0, err
	}
	accounts, err := s.store.Accounts(ctx, inTeams)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range inTeams {
		if !members[id] && !accounts[id].Blocked {
			n++
		}
	}
	return n, nil
}

// yearToSet is the year whoever sets them has to set now; nil when there is
// nothing to do, or the caller does not set them.
func (c clubYears) yearToSet(now time.Time) *MembershipYear {
	if !c.read || !c.sets || slices.ContainsFunc(c.years, func(y membership.YearSummary) bool { return y.State == membership.YearUpcoming }) {
		return nil
	}
	today := membership.DayOf(now)
	if c.currentYear >= 0 {
		last := c.years[c.currentYear].EndsOn
		if last > membership.DayOf(now.AddDate(0, 0, MembershipYearDays)) {
			return nil
		}
		endsOn := string(last)
		return &MembershipYear{State: MembershipYearEnding, Label: membership.LabelAfter(last, today), EndsOn: &endsOn}
	}
	out := &MembershipYear{State: MembershipYearMissing}
	if len(c.years) > 0 {
		// None to come and none now: the first is the one that ended last.
		out.Label = membership.LabelAfter(c.years[0].EndsOn, today)
	}
	return out
}
