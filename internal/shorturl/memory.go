package shorturl

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

type MemoryStore struct {
	mu      sync.Mutex
	byID    map[uuid.UUID]URL
	hits    []Hit
	retired map[string]uuid.UUID // exact retired spelling → link, like url_retired_aliases
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{byID: map[uuid.UUID]URL{}, retired: map[string]uuid.UUID{}}
}

func (s *MemoryStore) GetByRetiredAlias(_ context.Context, alias string) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	urlID, ok := s.retired[alias]
	if !ok {
		return URL{}, ErrNotFound
	}
	u, ok := s.byID[urlID]
	if !ok || u.DisabledAt != nil {
		return URL{}, ErrNotFound
	}
	return u, nil
}

func (s *MemoryStore) AliasDisabled(_ context.Context, alias string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, err := s.findAliasLocked(alias, uuid.Nil, true); err == nil && u.DisabledAt != nil {
		return true, nil
	}
	if urlID, ok := s.retired[alias]; ok {
		if u, ok := s.byID[urlID]; ok && u.DisabledAt != nil {
			return true, nil
		}
	}
	return false, nil
}

func (s *MemoryStore) GetByForm(_ context.Context, formID uuid.UUID) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.currentFormLinkLocked(formID, uuid.Nil); ok {
		return u, nil
	}
	return URL{}, ErrNotFound
}

func (s *MemoryStore) GetByNews(_ context.Context, newsID uuid.UUID) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.currentNewsLinkLocked(newsID); ok {
		return u, nil
	}
	return URL{}, ErrNotFound
}

// currentNewsLinkLocked is the News's active shared link: the row
// urls_current_news_idx keeps unique. Callers hold s.mu.
func (s *MemoryStore) currentNewsLinkLocked(newsID uuid.UUID) (URL, bool) {
	for _, u := range s.byID {
		if u.DisabledAt == nil && u.NewsID != nil && *u.NewsID == newsID {
			return u, true
		}
	}
	return URL{}, false
}

func (s *MemoryStore) OpenNewsLink(_ context.Context, u URL) (URL, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if link, ok := s.currentNewsLinkLocked(*u.NewsID); ok {
		return link, false, nil
	}
	link, err := s.createLocked(u)
	return link, err == nil, err
}

// currentFormLinkLocked is the form's active link other than except: the row
// urls_current_form_idx keeps unique. Callers hold s.mu.
func (s *MemoryStore) currentFormLinkLocked(formID, except uuid.UUID) (URL, bool) {
	for id, u := range s.byID {
		if id != except && u.DisabledAt == nil && u.FormID != nil && *u.FormID == formID {
			return u, true
		}
	}
	return URL{}, false
}

func (s *MemoryStore) ListByEvent(_ context.Context, eventID uuid.UUID) ([]URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]URL, 0)
	for _, u := range s.byID {
		if u.DisabledAt == nil && u.EventID != nil && *u.EventID == eventID {
			out = append(out, u)
		}
	}
	return out, nil
}

func (s *MemoryStore) BindForm(_ context.Context, id, formID uuid.UUID, eventID *uuid.UUID, label string) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	target, ok := s.byID[id]
	if !ok || target.DisabledAt != nil {
		return URL{}, ErrNotFound
	}
	now := time.Now().UTC()
	if other, ok := s.currentFormLinkLocked(formID, id); ok {
		other.FormID = nil
		other.EventID = nil
		other.UpdatedAt = now
		s.byID[other.ID] = other
	}
	form := formID
	target.FormID = &form
	target.EventID = eventID
	target.Label = label
	target.UpdatedAt = now
	s.byID[id] = target
	return target, nil
}

func (s *MemoryStore) ReleaseForm(_ context.Context, id uuid.UUID) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byID[id]
	if !ok {
		return URL{}, ErrNotFound
	}
	u.FormID = nil
	u.EventID = nil
	u.UpdatedAt = time.Now().UTC()
	s.byID[id] = u
	return u, nil
}

func (s *MemoryStore) AliasTaken(_ context.Context, alias string, except uuid.UUID) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.ToLower(alias)
	for id, u := range s.byID {
		if id != except && strings.ToLower(u.Alias) == key {
			return true, nil
		}
	}
	for retired, urlID := range s.retired {
		if strings.ToLower(retired) == key && urlID != except {
			return true, nil
		}
	}
	return false, nil
}

func (s *MemoryStore) FormSources(_ context.Context, formID uuid.UUID, since time.Time) ([]SourceCount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	needle := strings.ToLower(formID.String())
	counts := map[string]*SourceCount{}
	for _, h := range s.hits {
		u, ok := s.byID[h.URLID]
		if !ok || h.CreatedAt.Before(since) {
			continue
		}
		if (u.FormID != nil && *u.FormID == formID) || strings.Contains(strings.ToLower(u.URL), needle) {
			c := counts[h.UTM.Source]
			if c == nil {
				c = &SourceCount{Source: h.UTM.Source}
				counts[h.UTM.Source] = c
			}
			c.Count++
			if h.scanned() {
				c.Scans++
			}
		}
	}
	out := make([]SourceCount, 0, len(counts))
	for _, c := range counts {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Source < out[j].Source
	})
	return out, nil
}

func (s *MemoryStore) Create(_ context.Context, u URL) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createLocked(u)
}

func (s *MemoryStore) createLocked(u URL) (URL, error) {
	if u.ID == uuid.Nil {
		u.ID = uuid.New()
	}
	now := time.Now().UTC()
	if u.CreatedAt.IsZero() {
		u.CreatedAt = now
	}
	u.UpdatedAt = now
	if _, err := s.findAliasLocked(u.Alias, uuid.Nil, true); err == nil {
		return URL{}, ErrConflict
	}
	s.byID[u.ID] = u
	return u, nil
}

func (s *MemoryStore) Get(_ context.Context, id uuid.UUID) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byID[id]
	if !ok || u.DisabledAt != nil {
		return URL{}, ErrNotFound
	}
	return u, nil
}

func (s *MemoryStore) GetIncludingDisabled(_ context.Context, id uuid.UUID) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byID[id]
	if !ok {
		return URL{}, ErrNotFound
	}
	return u, nil
}

func (s *MemoryStore) GetByAlias(_ context.Context, alias string) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.findAliasLocked(alias, uuid.Nil, false)
}

func (s *MemoryStore) ListByCreator(ctx context.Context, userID uuid.UUID) ([]URL, error) {
	return s.ListByCreatorLifecycle(ctx, userID, lifecycle.CurrentOnly)
}

func (s *MemoryStore) ListByCreatorLifecycle(_ context.Context, userID uuid.UUID, visibility lifecycle.Visibility) ([]URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]URL, 0)
	for _, u := range s.byID {
		if visibility.Matches(u.DisabledAt != nil) && u.CreatedBy != nil && *u.CreatedBy == userID {
			out = append(out, u)
		}
	}
	return out, nil
}

func (s *MemoryStore) ListAll(_ context.Context) ([]URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]URL, 0, len(s.byID))
	for _, u := range s.byID {
		if u.DisabledAt == nil {
			out = append(out, u)
		}
	}
	return out, nil
}

func (s *MemoryStore) ListLifecycle(_ context.Context, visibility lifecycle.Visibility) ([]URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]URL, 0, len(s.byID))
	for _, u := range s.byID {
		if !visibility.Matches(u.DisabledAt != nil) {
			continue
		}
		out = append(out, u)
	}
	return out, nil
}

func (s *MemoryStore) Update(_ context.Context, u URL) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.byID[u.ID]
	if !ok || existing.DisabledAt != nil {
		return URL{}, ErrNotFound
	}
	if _, err := s.findAliasLocked(u.Alias, u.ID, true); err == nil {
		return URL{}, ErrConflict
	}
	if existing.Alias != u.Alias {
		s.retired[existing.Alias] = u.ID
		if urlID, ok := s.retired[u.Alias]; ok && urlID == u.ID {
			delete(s.retired, u.Alias)
		}
	}
	u.UpdatedAt = time.Now().UTC()
	s.byID[u.ID] = u
	return u, nil
}

func (s *MemoryStore) Disable(_ context.Context, id uuid.UUID, actorID *uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byID[id]
	if !ok {
		return ErrNotFound
	}
	if u.DisabledAt == nil {
		now := time.Now().UTC()
		u.DisabledAt = &now
		u.DisabledBy = actorID
		u.UpdatedAt = now
		s.byID[id] = u
	}
	return nil
}

func (s *MemoryStore) Restore(_ context.Context, id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byID[id]
	if !ok {
		return ErrNotFound
	}
	if u.DisabledAt != nil && u.FormID != nil {
		if _, taken := s.currentFormLinkLocked(*u.FormID, id); taken {
			return ErrConflict
		}
	}
	if u.DisabledAt != nil && u.NewsID != nil {
		if _, taken := s.currentNewsLinkLocked(*u.NewsID); taken {
			return ErrConflict
		}
	}
	if u.DisabledAt != nil {
		u.DisabledAt = nil
		u.DisabledBy = nil
		u.UpdatedAt = time.Now().UTC()
		s.byID[id] = u
	}
	return nil
}

func (s *MemoryStore) RecordHit(_ context.Context, id uuid.UUID, hit Hit) (URL, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byID[id]
	if !ok || u.DisabledAt != nil {
		return URL{}, ErrNotFound
	}
	if hit.ID == uuid.Nil {
		hit.ID = uuid.New()
	}
	if hit.CreatedAt.IsZero() {
		hit.CreatedAt = time.Now().UTC()
	}
	hit.URLID = u.ID
	hit.Alias = u.Alias
	s.hits = append(s.hits, hit)
	u.ClickCount = s.pruneLocked(id)
	u.UpdatedAt = time.Now().UTC()
	s.byID[id] = u
	return u, nil
}

func (s *MemoryStore) ListHits(_ context.Context, id uuid.UUID, since time.Time) ([]Hit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byID[id]
	if !ok || u.DisabledAt != nil {
		return nil, ErrNotFound
	}
	out := make([]Hit, 0)
	for i := len(s.hits) - 1; i >= 0; i-- {
		h := s.hits[i]
		if h.URLID == id && !h.CreatedAt.Before(since) {
			out = append(out, h)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (s *MemoryStore) pruneLocked(id uuid.UUID) int {
	cutoff := time.Now().UTC().Add(-HitRetention)
	next := make([]Hit, 0, len(s.hits))
	n := 0
	for _, h := range s.hits {
		if h.URLID == id && h.CreatedAt.Before(cutoff) {
			continue
		}
		next = append(next, h)
		if h.URLID == id {
			n++
		}
	}
	s.hits = next
	return n
}

func (s *MemoryStore) findAliasLocked(alias string, except uuid.UUID, includeDisabled bool) (URL, error) {
	for _, u := range s.byID {
		if u.Alias == alias && u.ID != except && (includeDisabled || u.DisabledAt == nil) {
			return u, nil
		}
	}
	return URL{}, ErrNotFound
}
