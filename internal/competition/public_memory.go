package competition

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// publicCompetitions are all PublicStore may show, by Competition, in no
// order.
func (s *MemoryStore) publicCompetitions(ctx context.Context) (map[uuid.UUID]PublicCompetition, error) {
	s.mu.Lock()
	var list []Competition
	for _, c := range s.competitions {
		if c.LatestResult != nil && c.PublicResults && c.ArchivedAt == nil && c.Status != StatusCancelled {
			list = append(list, c)
		}
	}
	s.mu.Unlock()
	out := map[uuid.UUID]PublicCompetition{}
	for _, c := range list {
		ev, err := s.events.Get(ctx, c.EventID)
		if errors.Is(err, event.ErrNotFound) || (err == nil && ev.Status != event.StatusPublished) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[c.ID] = PublicCompetition{
			Slug: c.Slug, Name: c.Name, Event: PublicEvent{Name: ev.Name, StartsAt: ev.StartDate},
			OwnerTeam: publicTeam(ev.OwnerTeam), PublishedAt: c.LatestResult.PublishedAt, Version: c.LatestResult.Version,
		}
	}
	return out, nil
}

func (s *MemoryStore) PublicCompetitions(ctx context.Context, f PublicFilter) ([]PublicCompetition, error) {
	all, err := s.publicCompetitions(ctx)
	if err != nil {
		return nil, err
	}
	latestFirst := func(a, b PublicCompetition) int {
		if order := b.PublishedAt.Compare(a.PublishedAt); order != 0 {
			return order
		}
		return strings.Compare(b.Slug, a.Slug)
	}
	after := PublicCompetition{Slug: f.After.Slug, PublishedAt: f.After.At}
	out := []PublicCompetition{}
	for id, c := range all {
		if f.OwnerTeam != "" && c.OwnerTeam.Code != f.OwnerTeam || f.After.Slug != "" && latestFirst(after, c) >= 0 {
			continue
		}
		if f.EventID != nil {
			if got, err := s.GetIncludingArchived(ctx, id); err != nil || got.EventID != *f.EventID {
				continue
			}
		}
		out = append(out, c)
	}
	slices.SortFunc(out, latestFirst)
	return out[:min(len(out), f.Limit)], nil
}

func (s *MemoryStore) PublicResult(ctx context.Context, slug string) (PublicResult, error) {
	all, err := s.publicCompetitions(ctx)
	if err != nil {
		return PublicResult{}, err
	}
	for id, c := range all {
		if c.Slug != slug {
			continue
		}
		result, err := s.Result(ctx, id, c.Version)
		if err != nil {
			return PublicResult{}, err
		}
		out := PublicResult{PublicCompetition: c, Rows: make([]PublicRow, len(result.Rows))}
		for i, r := range result.Rows {
			out.Rows[i] = publicRow(r)
		}
		return out, nil
	}
	return PublicResult{}, ErrNotFound
}

var plainLetters = strings.NewReplacer("ç", "c", "Ç", "c", "ğ", "g", "Ğ", "g", "ı", "i", "I", "i", "İ", "i",
	"ö", "o", "Ö", "o", "ş", "s", "Ş", "s", "ü", "u", "Ü", "u", "â", "a", "Â", "a", "î", "i", "Î", "i", "û", "u", "Û", "u")

// newSlug is what the database's competition_new_slug makes of a name.
func newSlug(name string) string {
	words := strings.FieldsFunc(strings.ToLower(plainLetters.Replace(name)), func(r rune) bool {
		return r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	base := strings.Join(words, "-")
	base = strings.Trim(base[:min(len(base), 48)], "-")
	if base == "" {
		base = "yarisma"
	}
	return base + "-" + uuid.NewString()[:6]
}
