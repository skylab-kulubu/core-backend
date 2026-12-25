package identity

import (
	"context"
	"log"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// YearMembers tells who is a member of the club's year today is in
// (docs/club-membership.md; membership.PostgresStore). ok is false when today
// is in no year.
type YearMembers interface {
	MembersToday(ctx context.Context, accounts []uuid.UUID) (members map[uuid.UUID]bool, ok bool, err error)
}

// seesYearMembers reports whether a caller who reads every Group may see who
// is a Year member in this one: the boards may (authz.TypeMembership, List),
// and who reads Groups by a role only as a Leader of this Team or of one above
// it.
func (s *service) seesYearMembers(ctx context.Context, p authz.Principal, groupRef string) bool {
	if s.yearMembers == nil {
		return false
	}
	if s.allow(p, authz.TypeMembership, authz.List) == nil {
		return true
	}
	_, _, _, err := s.delegatedRead(ctx, p, groupRef)
	return err == nil
}

// markYearMembers sets YearMember on a roster, for a caller who may see it:
// seesYearMembers, or a Leader's own roster (delegatedMembers). Without a
// year, or when it cannot be read, the roster goes without: no mark is better
// than a wrong one.
func (s *service) markYearMembers(ctx context.Context, roster []GroupMember) {
	if s.yearMembers == nil || len(roster) == 0 {
		return
	}
	accounts := make([]uuid.UUID, len(roster))
	for i, m := range roster {
		accounts[i] = m.ID
	}
	members, ok, err := s.yearMembers.MembersToday(ctx, accounts)
	if err != nil {
		log.Printf("identity: a roster goes without the year members: %v", err)
		return
	}
	if !ok {
		return
	}
	for i := range roster {
		is := members[roster[i].ID]
		roster[i].YearMember = &is
	}
}
