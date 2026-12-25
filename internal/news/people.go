package news

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Person is a person an answer names (createdBy, submittedBy, an audit
// row's actorId…): the name core holds of them now.
type Person struct {
	DisplayName string `json:"displayName"`
}

// People are the people an answer names, by id: whoever reads the answer
// reads their names (no other right). A person core has no row of is not
// in it (the panel shows "—"); never null, {} when none.
type People map[uuid.UUID]Person

// Names reads the names of people, all in one read.
type Names interface {
	DisplayNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
}

// Accounts is core's account read (user.Store's Accounts).
type Accounts interface {
	Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error)
}

// AccountNames are the names core's accounts give: the profile name
// (first and last, trimmed); user.DeletedDisplayName for an account
// blocked or being erased, and for user.DeletedSubject; none for a person
// core has no row of or whose profile has no name.
type AccountNames struct {
	Accounts Accounts
}

// DisplayNames reads the names of ids in one read.
func (a AccountNames) DisplayNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return out, nil
	}
	accounts, err := a.Accounts.Accounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	for id, account := range accounts {
		switch {
		case account.Blocked:
			out[id] = user.DeletedDisplayName
		case account.Stored:
			if name := strings.TrimSpace(account.User.FirstName + " " + account.User.LastName); name != "" {
				out[id] = name
			}
		}
	}
	if slices.Contains(ids, user.DeletedSubject) {
		out[user.DeletedSubject] = user.DeletedDisplayName
	}
	return out, nil
}

// people reads the names of the ids given (nil ones skipped) in one read:
// {} without a Names or without anyone.
func (s *Service) people(ctx context.Context, ids []*uuid.UUID) (People, error) {
	out := People{}
	wanted := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id != nil && *id != uuid.Nil {
			wanted = append(wanted, *id)
		}
	}
	if s.names == nil || len(wanted) == 0 {
		return out, nil
	}
	slices.SortFunc(wanted, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	names, err := s.names.DisplayNames(ctx, slices.Compact(wanted))
	if err != nil {
		return nil, err
	}
	for id, name := range names {
		out[id] = Person{DisplayName: name}
	}
	return out, nil
}

// versionPeople are the people a version names.
func versionPeople(v *Version) []*uuid.UUID {
	if v == nil {
		return nil
	}
	out := []*uuid.UUID{v.CreatedBy, v.UpdatedBy, v.SubmittedBy, v.LeaderReviewedBy, v.DecidedBy}
	for _, r := range v.SurfaceRequests {
		out = append(out, r.DecidedBy)
	}
	return out
}

// viewPeople are the people a News's answer names: its author and those of
// its draft, the version waiting, the live one and the last that came
// back.
func viewPeople(v View) []*uuid.UUID {
	out := []*uuid.UUID{v.CreatedBy}
	for _, version := range []*Version{v.Draft, v.Pending, v.Live, v.LastDecided} {
		out = append(out, versionPeople(version)...)
	}
	return out
}

// named fills v.People.
func (s *Service) named(ctx context.Context, v View) (View, error) {
	people, err := s.people(ctx, viewPeople(v))
	if err != nil {
		return View{}, err
	}
	v.People = people
	return v, nil
}

// answered fills in the names of a single News's answer (GET, every write and
// transition): the people and the e-mails' Teams.
func (s *Service) answered(ctx context.Context, c *caller, v View) (View, error) {
	v.EmailTeams = s.emailTeams(ctx, c, v)
	return s.named(ctx, v)
}
