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
)

// Kinds of an Award.
const (
	// AwardRankRange goes to every place from RankFrom to RankTo.
	AwardRankRange = "rank_range"
	// AwardManual goes to the Entrants it is given to by hand.
	AwardManual = "manual"
)

// Limits of a Competition's Awards.
const (
	// MaxAwards counts the archived ones too.
	MaxAwards          = 100
	MaxAwardTitleRunes = 200
	MaxAwardRank       = 10000
)

const (
	ErrAwardTitleRequired InvalidReason = "award_title_required"
	ErrAwardTitleTooLong  InvalidReason = "award_title_too_long"
	ErrAwardKind          InvalidReason = "award_kind_invalid"
	ErrAwardRanks         InvalidReason = "award_ranks_invalid"
	ErrAwardPosition      InvalidReason = "award_position_invalid"
	ErrAwardNotManual     InvalidReason = "award_not_manual"
	ErrTooManyAwards      InvalidReason = "too_many_awards"
)

var (
	// ErrAwardNotFound is an Award that is not the Competition's, or an
	// archived one where only a live one will do.
	ErrAwardNotFound = errors.New("competition: award not found")
	// ErrAwardPublished refuses to delete an Award a published version
	// names: it is archived instead.
	ErrAwardPublished = errors.New("competition: the award is in a published result")
)

// Award is a title an Entrant gets in the Competition's results: every place
// of a range does, or the Entrants it is given to by hand. A published
// version keeps the title it gave (ResultRow.Awards), whatever happens to
// the Award later.
type Award struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title" example:"Birincilik"`
	Kind  string    `json:"kind" enums:"rank_range,manual" example:"rank_range"`
	// RankFrom and RankTo are the places of a rank_range Award, both
	// included; null for a manual one.
	RankFrom *int `json:"rankFrom" example:"1"`
	RankTo   *int `json:"rankTo" example:"1"`
	// Position is its place in the Competition's list from 1 on; an Entrant
	// with several gets them in that order.
	Position int `json:"position" example:"1"`
	// Recipients are the Entrants a manual Award is given to, in the order
	// it was. Who is not in the result does not get it there.
	Recipients []uuid.UUID `json:"recipients"`
	// Published is whether a published version names it; then it is
	// archived, not deleted.
	Published bool `json:"published"`
	// ArchivedAt is absent on one that counts.
	ArchivedAt *time.Time `json:"archivedAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// RowAward is an Award a result row got, with its title at the publication.
type RowAward struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title" example:"Birincilik"`
}

// AwardInput is a new Award, or what an edit changes; nil keeps. RankTo is
// RankFrom in a new one without it.
type AwardInput struct {
	Title    *string
	RankFrom *int
	RankTo   *int
	// Position moves the Award there in the list; the others make room.
	Position *int
}

// AwardChange is what a write makes of the Competition's Awards: the whole
// list as it is to be, and the row it adds to the lifecycle record, none
// with an empty kind. It is decided on the list and the Entrants' status as
// they are while the store holds the Competition.
type AwardChange func(awards []Award, entrants map[uuid.UUID]string) ([]Award, audit.Kind, audit.Data, error)

// covers reports whether the Award goes to a place by its range.
func (a Award) covers(rank int) bool {
	return a.Kind == AwardRankRange && *a.RankFrom <= rank && rank <= *a.RankTo
}

// sameRow reports whether a is stored as b is, its recipients aside.
func (a Award) sameRow(b Award) bool {
	return a.Title == b.Title && a.Position == b.Position && sameInt(a.RankFrom, b.RankFrom) && sameInt(a.RankTo, b.RankTo) &&
		(a.ArchivedAt == nil) == (b.ArchivedAt == nil)
}

// cleanAward checks a, trimmed, against what an Award may be.
func cleanAward(a *Award) error {
	a.Title = strings.TrimSpace(a.Title)
	switch {
	case a.Title == "" || !dbText(a.Title):
		return ErrAwardTitleRequired
	case utf8.RuneCountInString(a.Title) > MaxAwardTitleRunes:
		return ErrAwardTitleTooLong
	}
	switch a.Kind {
	case AwardManual:
		if a.RankFrom != nil || a.RankTo != nil {
			return ErrAwardRanks
		}
	case AwardRankRange:
		if a.RankFrom != nil && a.RankTo == nil {
			a.RankTo = new(*a.RankFrom)
		}
		if a.RankFrom == nil || *a.RankFrom < 1 || *a.RankTo < *a.RankFrom || *a.RankTo > MaxAwardRank {
			return ErrAwardRanks
		}
	default:
		return ErrAwardKind
	}
	return nil
}

func awardIndex(awards []Award, id uuid.UUID) int {
	return slices.IndexFunc(awards, func(a Award) bool { return a.ID == id })
}

// changeAwards writes change with the caller's right to the Competition, in
// every status that takes a score: an Award of a published result is
// corrected in the next version, as a score is.
func (s *service) changeAwards(ctx context.Context, p authz.Principal, id uuid.UUID, change AwardChange) error {
	c, by, err := s.loadToChange(ctx, p, id, authz.Update, false)
	if err != nil {
		return err
	}
	if !allowed(c.Status, scoreStatuses) {
		return ErrStatus
	}
	return s.store.ChangeAwards(ctx, c.ID, by, change)
}

// awardEdit changes the Award at an index of the list and fills the row's
// data; "" is no change.
type awardEdit func(awards []Award, at int, entrants map[uuid.UUID]string, data *audit.Data) ([]Award, audit.Kind, error)

// changeAward is changeAwards for one Award, and that Award after it.
func (s *service) changeAward(ctx context.Context, p authz.Principal, id, awardID uuid.UUID, edit awardEdit) (Award, error) {
	err := s.changeAwards(ctx, p, id, func(awards []Award, entrants map[uuid.UUID]string) ([]Award, audit.Kind, audit.Data, error) {
		at := awardIndex(awards, awardID)
		if at < 0 {
			return nil, "", audit.Data{}, ErrAwardNotFound
		}
		data := audit.Data{AwardID: &awardID}
		awards, kind, err := edit(awards, at, entrants, &data)
		if i := awardIndex(awards, awardID); i >= 0 {
			data.Award = awards[i].Title
		}
		return awards, kind, data, err
	})
	if err != nil {
		return Award{}, err
	}
	return s.award(ctx, id, awardID)
}

func (s *service) award(ctx context.Context, competitionID, awardID uuid.UUID) (Award, error) {
	awards, err := s.store.Awards(ctx, competitionID)
	if err != nil {
		return Award{}, err
	}
	at := awardIndex(awards, awardID)
	if at < 0 {
		return Award{}, ErrAwardNotFound
	}
	return awards[at], nil
}

func (s *service) Awards(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Award, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.store.Awards(ctx, c.ID)
}

func (s *service) CreateAward(ctx context.Context, p authz.Principal, id uuid.UUID, kind string, in AwardInput) (Award, error) {
	a := Award{ID: uuid.New(), Kind: kind, RankFrom: in.RankFrom, RankTo: in.RankTo}
	if in.Title != nil {
		a.Title = *in.Title
	}
	err := s.changeAwards(ctx, p, id, func(awards []Award, _ map[uuid.UUID]string) ([]Award, audit.Kind, audit.Data, error) {
		if err := cleanAward(&a); err != nil {
			return nil, "", audit.Data{}, err
		}
		if len(awards) >= MaxAwards {
			return nil, "", audit.Data{}, ErrTooManyAwards
		}
		awards, err := placeAward(append(awards, a), len(awards), in.Position)
		return awards, audit.AwardCreated, audit.Data{AwardID: &a.ID, Award: a.Title}, err
	})
	if err != nil {
		return Award{}, err
	}
	return s.award(ctx, id, a.ID)
}

// placeAward moves the Award at i to the position, from 1 on; nil leaves it.
func placeAward(awards []Award, i int, position *int) ([]Award, error) {
	if position == nil {
		return awards, nil
	}
	if *position < 1 || *position > len(awards) {
		return nil, ErrAwardPosition
	}
	a := awards[i]
	return slices.Insert(slices.Delete(awards, i, i+1), *position-1, a), nil
}

func sameInt(a, b *int) bool { return a == b || a != nil && b != nil && *a == *b }

func (s *service) UpdateAward(ctx context.Context, p authz.Principal, id, awardID uuid.UUID, in AwardInput) (Award, error) {
	return s.changeAward(ctx, p, id, awardID, func(awards []Award, at int, _ map[uuid.UUID]string, data *audit.Data) ([]Award, audit.Kind, error) {
		old := awards[at]
		if old.ArchivedAt != nil {
			return nil, "", ErrAwardNotFound
		}
		a := old
		if in.Title != nil {
			a.Title = *in.Title
		}
		if in.RankFrom != nil {
			a.RankFrom = in.RankFrom
		}
		if in.RankTo != nil {
			a.RankTo = in.RankTo
		}
		if err := cleanAward(&a); err != nil {
			return nil, "", err
		}
		if a.Title != old.Title {
			data.Fields = append(data.Fields, "title")
		}
		if !sameInt(a.RankFrom, old.RankFrom) {
			data.Fields = append(data.Fields, "rankFrom")
		}
		if !sameInt(a.RankTo, old.RankTo) {
			data.Fields = append(data.Fields, "rankTo")
		}
		if in.Position != nil && *in.Position != at+1 {
			data.Fields = append(data.Fields, "position")
		}
		if len(data.Fields) == 0 {
			return awards, "", nil
		}
		awards[at] = a
		awards, err := placeAward(awards, at, in.Position)
		return awards, audit.AwardUpdated, err
	})
}

func (s *service) DeleteAward(ctx context.Context, p authz.Principal, id, awardID uuid.UUID) error {
	return s.changeAwards(ctx, p, id, func(awards []Award, _ map[uuid.UUID]string) ([]Award, audit.Kind, audit.Data, error) {
		at := awardIndex(awards, awardID)
		if at < 0 {
			return nil, "", audit.Data{}, ErrAwardNotFound
		}
		if awards[at].Published {
			return nil, "", audit.Data{}, ErrAwardPublished
		}
		data := audit.Data{AwardID: &awardID, Award: awards[at].Title}
		return slices.Delete(awards, at, at+1), audit.AwardDeleted, data, nil
	})
}

func (s *service) ArchiveAward(ctx context.Context, p authz.Principal, id, awardID uuid.UUID) (Award, error) {
	return s.changeAward(ctx, p, id, awardID, func(awards []Award, at int, _ map[uuid.UUID]string, _ *audit.Data) ([]Award, audit.Kind, error) {
		if awards[at].ArchivedAt != nil {
			return awards, "", nil
		}
		awards[at].ArchivedAt = new(time.Now().UTC())
		return awards, audit.AwardArchived, nil
	})
}

func (s *service) RestoreAward(ctx context.Context, p authz.Principal, id, awardID uuid.UUID) (Award, error) {
	return s.changeAward(ctx, p, id, awardID, func(awards []Award, at int, _ map[uuid.UUID]string, _ *audit.Data) ([]Award, audit.Kind, error) {
		if awards[at].ArchivedAt == nil {
			return awards, "", nil
		}
		awards[at].ArchivedAt = nil
		return awards, audit.AwardRestored, nil
	})
}

func (s *service) GiveAward(ctx context.Context, p authz.Principal, id, awardID, entrantID uuid.UUID) (Award, error) {
	return s.changeRecipient(ctx, p, id, awardID, entrantID, func(a *Award, status string) (audit.Kind, error) {
		if status != EntrantActive {
			return "", ErrUnknownEntrant
		}
		if slices.Contains(a.Recipients, entrantID) {
			return "", nil
		}
		a.Recipients = append(slices.Clone(a.Recipients), entrantID)
		return audit.AwardGiven, nil
	})
}

func (s *service) TakeAward(ctx context.Context, p authz.Principal, id, awardID, entrantID uuid.UUID) (Award, error) {
	return s.changeRecipient(ctx, p, id, awardID, entrantID, func(a *Award, _ string) (audit.Kind, error) {
		if !slices.Contains(a.Recipients, entrantID) {
			return "", nil
		}
		a.Recipients = slices.DeleteFunc(slices.Clone(a.Recipients), func(id uuid.UUID) bool { return id == entrantID })
		return audit.AwardTaken, nil
	})
}

// changeRecipient is a manual Award given to the Entrant or taken back.
// Nobody does it for an Entrant they are in, as with a score.
func (s *service) changeRecipient(ctx context.Context, p authz.Principal, id, awardID, entrantID uuid.UUID, change func(a *Award, status string) (audit.Kind, error)) (Award, error) {
	c, err := s.load(ctx, p, id, authz.Update, false)
	if err != nil {
		return Award{}, err
	}
	switch e, err := s.entrant(ctx, c.ID, entrantID); {
	case errors.Is(err, ErrNotFound):
		return Award{}, ErrUnknownEntrant
	case err != nil:
		return Award{}, err
	case inEntrant(p, e):
		return Award{}, ErrOwnEntrant
	}
	return s.changeAward(ctx, p, id, awardID, func(awards []Award, at int, entrants map[uuid.UUID]string, data *audit.Data) ([]Award, audit.Kind, error) {
		if awards[at].ArchivedAt != nil {
			return nil, "", ErrAwardNotFound
		}
		if awards[at].Kind != AwardManual {
			return nil, "", ErrAwardNotManual
		}
		data.EntrantID = &entrantID
		kind, err := change(&awards[at], entrants[entrantID])
		return awards, kind, err
	})
}

// awarding is what the Awards make of a result.
type awarding struct {
	// awards are the live ones, in the list's order.
	awards []Award
	// bare are the ranked Entrants whose place is in no range, down to the
	// last place one covers.
	bare []uuid.UUID
	// unwon are the Awards nobody in the result gets.
	unwon []uuid.UUID
	// outside are the Entrants given an Award by hand who are not in the
	// result.
	outside []uuid.UUID
}

// give fills the rows' Awards: every place of a range gets it, so two firsts
// both get the first place's.
func give(all []Award, rows []ResultRow) awarding {
	out := awarding{}
	last := 0
	for _, a := range all {
		if a.ArchivedAt != nil {
			continue
		}
		out.awards = append(out.awards, a)
		if a.Kind == AwardRankRange {
			last = max(last, *a.RankTo)
		}
	}
	won, ranked := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for i := range rows {
		row := &rows[i]
		row.Awards = []RowAward{}
		ranked[row.EntrantID] = true
		covered := false
		for _, a := range out.awards {
			inRange := a.covers(row.Rank)
			covered = covered || inRange
			if inRange || slices.Contains(a.Recipients, row.EntrantID) {
				row.Awards = append(row.Awards, RowAward{ID: a.ID, Title: a.Title})
				won[a.ID] = true
			}
		}
		if !covered && row.Rank <= last {
			out.bare = append(out.bare, row.EntrantID)
		}
	}
	for _, a := range out.awards {
		if !won[a.ID] {
			out.unwon = append(out.unwon, a.ID)
		}
		for _, id := range a.Recipients {
			if !ranked[id] && !slices.Contains(out.outside, id) {
				out.outside = append(out.outside, id)
			}
		}
	}
	return out
}

// ranOwn are the Entrants of rows with an Award who have a member that ran
// the Competition: one of people, who added an Entrant, scored or adjusted in
// it, or who made a change in its lifecycle record. What a competitor did about
// their own team (audit.BasisEntrant) runs nothing.
func (l stageLedger) ranOwn(rows []ResultRow, history []HistoryEvent, people []uuid.UUID) []uuid.UUID {
	ran := map[uuid.UUID]bool{}
	add := func(ids ...*uuid.UUID) {
		for _, id := range ids {
			if id != nil {
				ran[*id] = true
			}
		}
	}
	for _, id := range people {
		add(&id)
	}
	for _, e := range l.entries {
		add(e.RecordedBy, e.RevokedBy)
	}
	for _, a := range l.adjustments {
		add(a.RecordedBy, a.RevokedBy)
	}
	for _, h := range history {
		if h.Basis != audit.BasisEntrant {
			add(h.ActorID)
		}
	}
	members := map[uuid.UUID][]Member{}
	for _, e := range l.entrants {
		add(e.addedBy)
		members[e.ID] = e.Members
	}
	var out []uuid.UUID
	for _, row := range rows {
		if len(row.Awards) > 0 && slices.ContainsFunc(members[row.EntrantID], func(m Member) bool {
			return m.OwnerID != nil && ran[*m.OwnerID]
		}) {
			out = append(out, row.EntrantID)
		}
	}
	return out
}
