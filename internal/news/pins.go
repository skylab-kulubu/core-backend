package news

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// Pinned on a Team's site (docs/news-workflow.md "Pinned on a Team's site"):
// the site's Leaders keep a few News at the top of their own site for a
// while. YK approved them for the site already, so a pin needs no approval.
// core alone knows the pins: the site reads them here, inscribed's record
// does not change.

const (
	// MaxPinned is how many News a site pins at once at most.
	MaxPinned = 3
	// MaxPinnedFor is how long a News stays pinned at most.
	MaxPinnedFor = 30 * 24 * time.Hour
	// CodePinLimit: the site has MaxPinned pinned News already.
	CodePinLimit = "news_pin_limit"
)

// The audit rows of a pin; surfaces names the site, note the end.
const (
	EventSurfacePinned   = "surface_pinned"
	EventSurfaceUnpinned = "surface_unpinned"
)

// PinnedNews is a News pinned on a site.
type PinnedNews struct {
	ID    uuid.UUID `json:"id"`
	Kind  string    `json:"kind"`
	Title string    `json:"title"`
	// Slug is the published record's: the rest is read there.
	Slug        string    `json:"slug,omitempty"`
	PinnedUntil time.Time `json:"pinnedUntil"`
}

// PinnedList is GET /v1/news/pinned's answer.
type PinnedList struct {
	// Limit is how many News a site pins at once at most.
	Limit int          `json:"limit"`
	Items []PinnedNews `json:"items"`
}

// PinInput is PUT /v1/news/{id}/surfaces/{surface}/pin's body.
type PinInput struct {
	Until time.Time `json:"until"`
}

// Pinned answers GET /v1/news/pinned?surface=: the site's pinned News, the
// latest pinned first, as anyone reads them.
func (s *Service) Pinned(ctx context.Context, surface string) (PinnedList, error) {
	if x, ok := s.surfaces.Get(surface); !ok || !x.site() {
		return PinnedList{}, fieldProblem(400, "invalid_query", "surface", "surface is a Team's site")
	}
	items, err := s.store.pinned(ctx, s.store.pool, s.now().UTC(), surface, true)
	return PinnedList{Limit: MaxPinned, Items: items}, err
}

// Pin keeps a News live on the site at its top until in.Until, or moves the
// end of a pin there is.
func (s *Service) Pin(ctx context.Context, p authz.Principal, id uuid.UUID, key string, in PinInput) error {
	until := in.Until.UTC().Truncate(time.Second)
	_, err := s.siteTransition(ctx, p, id, key, func(w *wtx, _ *caller, ev Event) error {
		if !published(w.n) || !slices.Contains(w.n.Live.Terms().Surfaces, key) {
			return ErrNotFound
		}
		w.keepRevision = true
		if !until.After(w.now) || until.After(w.now.Add(MaxPinnedFor)) {
			return fieldProblem(422, CodeScheduleInvalid, "until", "a pin ends within 30 days")
		}
		// Two pins on one site are counted one after the other.
		if err := w.exec(`SELECT pg_advisory_xact_lock(hashtextextended('news_surface_pins ' || $1::text, 0))`, key); err != nil {
			return err
		}
		pinned, err := s.store.pinned(w.ctx, w.tx, w.now, key, false)
		if err != nil {
			return err
		}
		if len(pinned) >= MaxPinned && !slices.ContainsFunc(pinned, func(n PinnedNews) bool { return n.ID == w.n.ID }) {
			return problem(409, CodePinLimit, "the site has three pinned News: unpin one first")
		}
		if err := w.exec(`DELETE FROM news_surface_pins WHERE surface = $1 AND pinned_until <= $2`, key, w.now); err != nil {
			return err
		}
		if err := w.exec(`INSERT INTO news_surface_pins (surface, news_id, pinned_until, pinned_by, pinned_at) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (surface, news_id) DO UPDATE SET pinned_until = $3, pinned_by = $4, pinned_at = $5`,
			key, w.n.ID, until, ev.ActorID, w.now); err != nil {
			return err
		}
		end := "until " + until.Format(time.RFC3339)
		ev.Note, ev.Surfaces = &end, []string{key}
		return w.versionEvent(EventSurfacePinned, *w.n.Live, ev)
	})
	return err
}

// Unpin ends a pin before its time; the News stays on the site.
func (s *Service) Unpin(ctx context.Context, p authz.Principal, id uuid.UUID, key string) error {
	_, err := s.siteTransition(ctx, p, id, key, func(w *wtx, _ *caller, ev Event) error {
		if !published(w.n) {
			return ErrNotFound
		}
		w.keepRevision = true
		tag, err := w.tx.Exec(w.ctx, `DELETE FROM news_surface_pins WHERE surface = $1 AND news_id = $2 AND pinned_until > $3`, key, w.n.ID, w.now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		ev.Surfaces = []string{key}
		return w.versionEvent(EventSurfaceUnpinned, *w.n.Live, ev)
	})
	return err
}

// pinned are the News pinned on the site key now and live there, the latest
// pinned first; public, only those whose record a reader finds in inscribed.
// A News back on the site before its pin ends may be the fourth: the latest
// three stay.
func (s *PostgresStore) pinned(ctx context.Context, q querier, now time.Time, key string, public bool) ([]PinnedNews, error) {
	rows, err := q.Query(ctx, `SELECT n.id, n.kind, l.title, COALESCE(n.published_slug, ''), r.pinned_until
		FROM news_surface_pins r
		JOIN news n ON n.id = r.news_id
		JOIN news_versions l ON l.id = n.live_version_id
		WHERE r.surface = $1 AND r.pinned_until > $2 AND `+onSite+` AND (l.expires_at IS NULL OR l.expires_at > $2)
		  AND (NOT $3 OR n.published_slug IS NOT NULL AND n.inscribed_state = 'live')
		ORDER BY r.pinned_at DESC, n.id LIMIT $4`, key, now, public, MaxPinned)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (PinnedNews, error) {
		var n PinnedNews
		err := row.Scan(&n.ID, &n.Kind, &n.Title, &n.Slug, &n.PinnedUntil)
		n.PinnedUntil = n.PinnedUntil.UTC()
		return n, err
	})
}
