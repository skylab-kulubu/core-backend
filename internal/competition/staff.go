package competition

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// Limits of the search for a person to assign.
const (
	MinStaffQueryRunes = 3
	MaxStaffQueryRunes = identity.MaxClubMemberQuery
	MaxStaffCandidates = 10
)

// staffMembersTimeout bounds the reading of who still is a Member for the
// list of staff, which is shown without it.
const staffMembersTimeout = 3 * time.Second

var (
	// ErrStaffAssigned is a person who already is the Competition's staff.
	ErrStaffAssigned = errors.New("competition: already staff")
	// ErrStaffNotFound is a person who is not the Competition's staff now.
	ErrStaffNotFound = errors.New("competition: not staff")
	// ErrStaffExpired is an assignment to a Competition whose staff's rights
	// have ended with its Event (event.CoOrganizerPersonExpiry).
	ErrStaffExpired = errors.New("competition: staff rights have ended")
)

// StaffStatus is whether a staff member's right holds now.
type StaffStatus string

const (
	StaffActive StaffStatus = "active"
	// StaffExpired: ExpiresAt has passed, for everybody.
	StaffExpired StaffStatus = "expired"
	// StaffLeft: they are not a Member any more, or their account is closed.
	StaffLeft StaffStatus = "not_member"
	// StaffUnknown: who is a Member could not be read; the right itself is
	// decided at their request, without that read.
	StaffUnknown StaffStatus = "unknown"
)

// StaffMember is a person who manages the one Competition
// (docs/competitions.md "Staff").
type StaffMember struct {
	UserID uuid.UUID `json:"userId"`
	// Name is their name now, "Silinmiş kullanıcı" while their account is
	// being deleted.
	Name      string    `json:"name" example:"Ada Lovelace"`
	GrantedAt time.Time `json:"grantedAt"`
	// GrantedBy assigned them; absent once that account is erased.
	GrantedBy     *uuid.UUID `json:"grantedBy,omitempty"`
	GrantedByName string     `json:"grantedByName" example:"Ayşe Işık"`
	// ExpiresAt is when the right ends, 30 days after the Event; absent for
	// an Event without a date.
	ExpiresAt *time.Time  `json:"expiresAt,omitempty"`
	Status    StaffStatus `json:"status" swaggertype:"string" enums:"active,expired,not_member,unknown"`
}

// StaffCandidate is a Member an organizer may assign.
type StaffCandidate struct {
	UserID uuid.UUID `json:"userId"`
	Name   string    `json:"name" example:"Ada Lovelace"`
	// Email is the school e-mail masked, to tell two people of the same
	// name apart; absent without one.
	Email string `json:"email,omitempty" example:"a***@std.yildiz.edu.tr"`
	// Staff is whether they already are the Competition's staff.
	Staff bool `json:"staff"`
}

// MyStaffCompetition is a Competition the caller is staff of
// (GET /v1/competitions/mine-staff). The Event is its name and dates alone:
// staff have no right on it.
type MyStaffCompetition struct {
	Competition StaffCompetitionInfo `json:"competition"`
	Event       MyCompetitionEvent   `json:"event"`
	GrantedAt   time.Time            `json:"grantedAt"`
}

// StaffCompetitionInfo names the Competition, a draft too.
type StaffCompetitionInfo struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name" example:"AGC 7. Hafta"`
	Status Status    `json:"status" swaggertype:"string" enums:"draft,open,running,closed,cancelled"`
}

// StaffService is a Competition's staff. Assigning them, taking them back
// and looking for whom to assign are the organizers' (authz.Assign), never
// the staff's own.
type StaffService interface {
	Staff(ctx context.Context, p authz.Principal, id uuid.UUID) ([]StaffMember, error)
	// GrantStaff assigns a Member: ErrStaffExpired, ErrStaffNotMember, ErrStaffNoAccount for
	// one who never signed in to core, ErrStaffAssigned.
	GrantStaff(ctx context.Context, p authz.Principal, id, userID uuid.UUID) (StaffMember, error)
	// RevokeStaff takes one back, in any status: ErrStaffNotFound.
	RevokeStaff(ctx context.Context, p authz.Principal, id, userID uuid.UUID) error
	// StaffCandidates are the Members whose name holds every word of query,
	// at most MaxStaffCandidates.
	StaffCandidates(ctx context.Context, p authz.Principal, id uuid.UUID, query string) ([]StaffCandidate, error)
	// MyStaffCompetitions are the ones the caller may manage as staff, the
	// Event that starts last first. Any signed-in person's call.
	MyStaffCompetitions(ctx context.Context, p authz.Principal) ([]MyStaffCompetition, error)
}

// StaffStore keeps the assignments. A row is added and taken back, each with
// its row in the Competition's lifecycle record; it is not deleted here.
type StaffStore interface {
	// Staff are the Competition's staff now, the longest assigned first,
	// without ExpiresAt and Status.
	Staff(ctx context.Context, competitionID uuid.UUID) ([]StaffMember, error)
	// IsStaff reports whether the person, with an active account, is the
	// Competition's staff now.
	IsStaff(ctx context.Context, competitionID, userID uuid.UUID) (bool, error)
	// GrantStaff assigns the person: ErrNotFound for an archived
	// Competition, ErrStatus for a cancelled one, ErrStaffNoAccount without
	// an active account, ErrStaffAssigned.
	GrantStaff(ctx context.Context, competitionID, userID uuid.UUID, by audit.Actor) error
	// RevokeStaff takes the person back (ErrStaffNotFound).
	RevokeStaff(ctx context.Context, competitionID, userID uuid.UUID, by audit.Actor) error
	// StaffCompetitions are the ones the person is staff of now, without an
	// archived one, one of an archived Event or of a draft Event, the Event
	// that starts last first, one without a date last.
	StaffCompetitions(ctx context.Context, userID uuid.UUID) ([]MyStaffCompetition, error)
}

// StaffPeople finds and checks the Members to assign
// (identity.ClubMembers).
type StaffPeople interface {
	Search(ctx context.Context, q string, limit int) ([]identity.ClubMemberStatus, error)
	Resolve(ctx context.Context, subs []uuid.UUID) ([]identity.ClubMemberStatus, error)
}

// WithStaffPeople lets organizers assign staff from people. Without it
// nobody can be assigned (identity.ErrClubMembersUnavailable); who already
// is staff stays so.
func WithStaffPeople(people StaffPeople) Option {
	return func(s *service) { s.people = people }
}

// personID is p's account; false for a service account or a product.
func personID(p authz.Principal) (uuid.UUID, bool) {
	id, err := uuid.Parse(p.ID)
	return id, err == nil && id != uuid.Nil && !p.ServiceAccount && p.Product == ""
}

// withStaff is ev for the decisions on the one Competition: it names p when
// p has no other right on it and is its staff. What is decided on the Event
// itself (a new Competition, its list) reads the Event without it.
func (s *service) withStaff(ctx context.Context, p authz.Principal, ev event.Event, competitionID uuid.UUID) (event.Event, error) {
	id, ok := personID(p)
	if !ok || s.authz.CompetitionBasis(p, event.AuthzResource(ev, authz.TypeCompetition, time.Now())) != "" {
		return ev, nil
	}
	staff, err := s.store.IsStaff(ctx, competitionID, id)
	if err != nil {
		return event.Event{}, err
	}
	if staff {
		ev.CompetitionStaffIDs = []uuid.UUID{id}
	}
	return ev, nil
}

func (s *service) Staff(ctx context.Context, p authz.Principal, id uuid.UUID) ([]StaffMember, error) {
	c, ev, err := s.fetch(ctx, p, id, false)
	if err != nil {
		return nil, err
	}
	if err := s.allow(p, ev, authz.Read); err != nil {
		return nil, err
	}
	staff, err := s.store.Staff(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	expires, expired := staffExpiry(ev)
	var members map[uuid.UUID]bool
	if !expired {
		members = s.staffMembers(ctx, staff)
	}
	for i := range staff {
		m := &staff[i]
		m.ExpiresAt, m.Status = expires, StaffActive
		if member, known := members[m.UserID]; expired {
			m.Status = StaffExpired
		} else if !known {
			m.Status = StaffUnknown
		} else if !member {
			m.Status = StaffLeft
		}
	}
	return staff, nil
}

// staffExpiry is when the rights of the staff of ev's Competitions end, nil
// for an Event without a date, and whether they have (event.AuthzResource).
func staffExpiry(ev event.Event) (*time.Time, bool) {
	end, ok := event.CoOrganizerPersonExpiry(ev)
	if !ok {
		return nil, false
	}
	return &end, !time.Now().Before(end)
}

// mayBeStaff reports whether the person is a Member whose account is open.
func mayBeStaff(person identity.ClubMemberStatus) bool { return person.Member && person.Enabled }

// staffMembers is who of staff still may be; nobody of those the directory
// did not answer for is in it.
func (s *service) staffMembers(ctx context.Context, staff []StaffMember) map[uuid.UUID]bool {
	out := make(map[uuid.UUID]bool, len(staff))
	if s.people == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, staffMembersTimeout)
	defer cancel()
	ids := make([]uuid.UUID, len(staff))
	for i, m := range staff {
		ids[i] = m.UserID
	}
	for some := range slices.Chunk(ids, identity.MaxClubMemberSubs) {
		people, err := s.people.Resolve(ctx, some)
		if err != nil {
			return out
		}
		for _, person := range people {
			out[person.Sub] = mayBeStaff(person)
		}
	}
	return out
}

func (s *service) GrantStaff(ctx context.Context, p authz.Principal, id, userID uuid.UUID) (StaffMember, error) {
	c, ev, err := s.fetch(ctx, p, id, false)
	if err != nil {
		return StaffMember{}, err
	}
	if err := s.allow(p, ev, authz.Assign); err != nil {
		return StaffMember{}, err
	}
	expires, expired := staffExpiry(ev)
	if expired {
		return StaffMember{}, ErrStaffExpired
	}
	if s.people == nil {
		return StaffMember{}, identity.ErrClubMembersUnavailable
	}
	people, err := s.people.Resolve(ctx, []uuid.UUID{userID})
	if err != nil {
		return StaffMember{}, err
	}
	if len(people) != 1 || !mayBeStaff(people[0]) {
		return StaffMember{}, ErrStaffNotMember
	}
	if err := s.store.GrantStaff(ctx, c.ID, userID, s.actor(p, ev)); err != nil {
		return StaffMember{}, err
	}
	staff, err := s.store.Staff(ctx, c.ID)
	if err != nil {
		return StaffMember{}, err
	}
	i := slices.IndexFunc(staff, func(m StaffMember) bool { return m.UserID == userID })
	if i < 0 {
		// Taken back by another organizer in between.
		return StaffMember{}, ErrConflict
	}
	staff[i].ExpiresAt, staff[i].Status = expires, StaffActive
	return staff[i], nil
}

func (s *service) RevokeStaff(ctx context.Context, p authz.Principal, id, userID uuid.UUID) error {
	c, by, err := s.loadToChange(ctx, p, id, authz.Assign, false)
	if err != nil {
		return err
	}
	return s.store.RevokeStaff(ctx, c.ID, userID, by)
}

func (s *service) StaffCandidates(ctx context.Context, p authz.Principal, id uuid.UUID, query string) ([]StaffCandidate, error) {
	c, err := s.load(ctx, p, id, authz.Assign, false)
	if err != nil {
		return nil, err
	}
	people, err := s.searchMembers(ctx, query)
	if err != nil {
		return nil, err
	}
	staff, err := s.store.Staff(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	out := make([]StaffCandidate, 0, len(people))
	for _, person := range people {
		out = append(out, StaffCandidate{
			UserID: person.Sub,
			Name:   strings.TrimSpace(person.FirstName + " " + person.LastName),
			Email:  person.SchoolEmail,
			Staff:  slices.ContainsFunc(staff, func(m StaffMember) bool { return m.UserID == person.Sub }),
		})
	}
	return out, nil
}

// searchMembers are the Members whose name holds every word of query, at most
// MaxStaffCandidates.
func (s *service) searchMembers(ctx context.Context, query string) ([]identity.ClubMemberStatus, error) {
	q := strings.TrimSpace(query)
	switch n := utf8.RuneCountInString(q); {
	case n < MinStaffQueryRunes:
		return nil, ErrStaffQueryTooShort
	case n > MaxStaffQueryRunes:
		return nil, ErrStaffQueryTooLong
	}
	if s.people == nil {
		return nil, identity.ErrClubMembersUnavailable
	}
	people, err := s.people.Search(ctx, q, MaxStaffCandidates)
	if errors.Is(err, identity.ErrClubMembersInvalid) {
		// Long enough, but of words too short to search by.
		return nil, ErrStaffQueryTooShort
	}
	return people, err
}

func (s *service) MyStaffCompetitions(ctx context.Context, p authz.Principal) ([]MyStaffCompetition, error) {
	id, ok := personID(p)
	if !ok {
		return nil, ErrForbidden
	}
	list, err := s.store.StaffCompetitions(ctx, id)
	if err != nil {
		return nil, err
	}
	// Not one whose right has ended, nor any for a person who left the club:
	// both would only answer 403.
	return slices.DeleteFunc(list, func(m MyStaffCompetition) bool {
		return s.allow(p, event.Event{
			StartDate: m.Event.StartDate, EndDate: m.Event.EndDate, CompetitionStaffIDs: []uuid.UUID{id},
		}, authz.Update) != nil
	}), nil
}
