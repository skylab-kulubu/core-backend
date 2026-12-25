package competition

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// staffRow is an assignment, kept once it is taken back.
type staffRow struct {
	id, competitionID, userID uuid.UUID
	grantedBy                 *uuid.UUID
	grantedAt                 time.Time
	revoked                   bool
}

// liveStaff are the assignments match takes that are not taken back, the
// longest assigned first.
func (s *MemoryStore) liveStaff(match func(staffRow) bool) []staffRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.staff), func(r staffRow) bool { return r.revoked || !match(r) })
}

// account is the person's row, a zero one without any.
func (s *MemoryStore) account(ctx context.Context, id *uuid.UUID) (user.User, error) {
	if id == nil {
		return user.User{}, nil
	}
	u, err := s.users.Get(ctx, *id)
	if errors.Is(err, user.ErrNotFound) {
		return user.User{}, nil
	}
	return u, err
}

// staffName names the person of the assignment id, "" without one.
func (s *MemoryStore) staffName(ctx context.Context, id *uuid.UUID) (string, error) {
	if id == nil {
		return "", nil
	}
	s.mu.Lock()
	i := slices.IndexFunc(s.staff, func(r staffRow) bool { return r.id == *id })
	var userID uuid.UUID
	if i >= 0 {
		userID = s.staff[i].userID
	}
	s.mu.Unlock()
	if i < 0 {
		return "", nil
	}
	u, err := s.account(ctx, &userID)
	return actorName(u.AccountState, u.FirstName, u.LastName), err
}

func (s *MemoryStore) Staff(ctx context.Context, competitionID uuid.UUID) ([]StaffMember, error) {
	out := []StaffMember{}
	for _, r := range s.liveStaff(func(r staffRow) bool { return r.competitionID == competitionID }) {
		person, err := s.account(ctx, &r.userID)
		if err != nil {
			return nil, err
		}
		granter, err := s.account(ctx, r.grantedBy)
		if err != nil {
			return nil, err
		}
		m := StaffMember{UserID: r.userID, GrantedAt: r.grantedAt, GrantedBy: r.grantedBy}
		m.name(person, granter)
		out = append(out, m)
	}
	return out, nil
}

func (s *MemoryStore) IsStaff(ctx context.Context, competitionID, userID uuid.UUID) (bool, error) {
	if len(s.liveStaff(func(r staffRow) bool { return r.competitionID == competitionID && r.userID == userID })) == 0 {
		return false, nil
	}
	u, err := s.account(ctx, &userID)
	return u.AccountState == user.AccountActive, err
}

func (s *MemoryStore) GrantStaff(ctx context.Context, competitionID, userID uuid.UUID, by audit.Actor) error {
	u, err := s.account(ctx, &userID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.get(competitionID, false)
	switch {
	case err != nil:
		return err
	case !allowed(c.Status, scoreStatuses):
		return ErrStatus
	case u.AccountState != user.AccountActive:
		return ErrStaffNoAccount
	case slices.ContainsFunc(s.staff, func(r staffRow) bool {
		return !r.revoked && r.competitionID == competitionID && r.userID == userID
	}):
		return ErrStaffAssigned
	}
	row := staffRow{id: uuid.New(), competitionID: competitionID, userID: userID, grantedBy: by.ID, grantedAt: time.Now().UTC()}
	s.staff = append(s.staff, row)
	s.record(competitionID, audit.StaffGranted, by, audit.Data{StaffID: &row.id})
	return nil
}

func (s *MemoryStore) RevokeStaff(_ context.Context, competitionID, userID uuid.UUID, by audit.Actor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range s.staff {
		if !r.revoked && r.competitionID == competitionID && r.userID == userID {
			s.staff[i].revoked = true
			s.record(competitionID, audit.StaffRevoked, by, audit.Data{StaffID: &r.id})
			return nil
		}
	}
	return ErrStaffNotFound
}

func (s *MemoryStore) StaffCompetitions(ctx context.Context, userID uuid.UUID) ([]MyStaffCompetition, error) {
	out := []MyStaffCompetition{}
	for _, r := range s.liveStaff(func(r staffRow) bool { return r.userID == userID }) {
		c, err := s.Get(ctx, r.competitionID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		ev, err := s.events.Get(ctx, c.EventID)
		if errors.Is(err, event.ErrNotFound) || (err == nil && ev.Status == event.StatusDraft) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, MyStaffCompetition{
			Competition: StaffCompetitionInfo{ID: c.ID, Name: c.Name, Status: c.Status},
			Event:       MyCompetitionEvent{ID: ev.ID, Name: ev.Name, StartDate: ev.StartDate, EndDate: ev.EndDate},
			GrantedAt:   r.grantedAt,
		})
	}
	slices.SortStableFunc(out, func(a, b MyStaffCompetition) int { return laterEventFirst(a.Event, b.Event) })
	return out, nil
}
