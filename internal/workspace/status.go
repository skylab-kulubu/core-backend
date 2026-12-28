package workspace

import (
	"context"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// The team status (docs/team-workspace.md "Team status"): how the Team
// stands, in its Leader's own words, every two weeks or so. An update is
// never changed; a newer one follows it.

// How a Team stands.
const (
	StatusOnTrack  = "on_track"
	StatusAtRisk   = "at_risk"
	StatusOffTrack = "off_track"
)

const (
	// MaxStatusNote bounds an update's note, in characters.
	MaxStatusNote = 2000
	// statusLimit is how many updates the list answers: with one every two
	// weeks, more than the three years they are kept.
	statusLimit = 100
)

// StatusUpdate is one update.
type StatusUpdate struct {
	ID       uuid.UUID  `json:"id"`
	SeasonID *uuid.UUID `json:"seasonId"`
	// Status is on_track, at_risk or off_track.
	Status string `json:"status"`
	Note   string `json:"note"`
	// Author is who wrote it; null once their account is being erased or is
	// erased ("Silinmiş kullanıcı").
	Author    *StatusAuthor `json:"author"`
	WrittenAt time.Time     `json:"writtenAt"`

	teamID    uuid.UUID
	writtenBy *uuid.UUID
}

// StatusAuthor is who wrote an update or a notice.
type StatusAuthor struct {
	UserID    uuid.UUID `json:"userId"`
	FirstName string    `json:"firstName"`
	LastName  string    `json:"lastName"`
}

// StatusInput is an update written: Status is needed.
type StatusInput struct {
	Status string `json:"status"`
	Note   string `json:"note"`
}

// StatusUpdates answers the Team's updates, newest first, at most
// statusLimit: for who manages the whole Team and Privileged readers. A
// member and a Sub-team's Leader are ErrForbidden, as for the report.
func (s *Service) StatusUpdates(ctx context.Context, p authz.Principal, groupID string) ([]StatusUpdate, error) {
	_, team, _, err := s.reportScope(ctx, p, groupID, "")
	if err != nil {
		return nil, err
	}
	found, err := s.store.StatusUpdates(ctx, uuid.MustParse(team.ID), statusLimit)
	if err != nil {
		return nil, err
	}
	return s.statusAuthors(ctx, found)
}

// WriteStatus writes an update of groupID's Team for who manages the whole
// Team: its Leaders, ADMIN and YK. A Privileged reader (DK) is ErrForbidden.
func (s *Service) WriteStatus(ctx context.Context, p authz.Principal, groupID string, in StatusInput) (StatusUpdate, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return StatusUpdate{}, err
	}
	a, err := c.access(ctx, team, nil)
	if err != nil {
		return StatusUpdate{}, err
	}
	if !a.Manage {
		return StatusUpdate{}, ErrForbidden
	}
	note := cleanText(in.Note, true)
	switch in.Status {
	case StatusOnTrack, StatusAtRisk, StatusOffTrack:
	case "":
		return StatusUpdate{}, fieldRequired("status")
	default:
		return StatusUpdate{}, fieldInvalid("status", "status is on_track, at_risk or off_track")
	}
	if utf8.RuneCountInString(note) > MaxStatusNote {
		return StatusUpdate{}, fieldTooLong("note", MaxStatusNote)
	}
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return StatusUpdate{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	update := StatusUpdate{
		ID: uuid.New(), SeasonID: seasonFor(seasons, now), Status: in.Status, Note: note, WrittenAt: now,
		teamID: uuid.MustParse(team.ID), writtenBy: &c.id,
	}
	if err := s.store.AddStatusUpdate(ctx, update); err != nil {
		return StatusUpdate{}, err
	}
	named, err := s.statusAuthors(ctx, []StatusUpdate{update})
	if err != nil {
		return StatusUpdate{}, err
	}
	return named[0], nil
}

// statusAuthors names the writers in one read; one being erased is nobody.
func (s *Service) statusAuthors(ctx context.Context, updates []StatusUpdate) ([]StatusUpdate, error) {
	written := make([]*uuid.UUID, len(updates))
	for i, u := range updates {
		written[i] = u.writtenBy
	}
	authors, err := s.authorsOf(ctx, written)
	if err != nil {
		return nil, err
	}
	for i := range updates {
		updates[i].Author = authors[i]
	}
	return updates, nil
}

// authorsOf names who wrote each record, in its order: nil for one whose
// account is being erased or is erased.
func (s *Service) authorsOf(ctx context.Context, written []*uuid.UUID) ([]*StatusAuthor, error) {
	var ids []uuid.UUID
	for _, id := range written {
		if id != nil {
			ids = append(ids, *id)
		}
	}
	erasing, err := s.store.Erasing(ctx, ids)
	if err != nil {
		return nil, err
	}
	people, err := s.store.People(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*StatusAuthor, len(written))
	for i, id := range written {
		if id != nil && !erasing[*id] {
			out[i] = &StatusAuthor{UserID: *id, FirstName: people[*id].FirstName, LastName: people[*id].LastName}
		}
	}
	return out, nil
}
