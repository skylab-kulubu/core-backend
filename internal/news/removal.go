package news

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// "Görseli kaldır" (docs/news-workflow.md "Media", spec §10.6):
// YK takes a Media off a News at once, without approval. A submitted
// version's content stays frozen, so the removal is a row of its own
// (news_media_removals): every version of the News is read without the
// Media, the database unlinks it (it is purged 7 days later) and never
// links it again, and a live News is written to inscribed again.

// EventMediaRemoved: YK took a Media off the News (the note says why).
const EventMediaRemoved = "media_removed"

// ReasonMediaRemoved: the live record is written again without a Media YK
// removed.
const ReasonMediaRemoved = "media_removed"

// The removal's problem codes.
const (
	CodeMediaRemoveNotAllowed = "news_media_remove_not_allowed"
	CodeMediaNotFound         = "news_media_not_found"
	CodeMediaRemoved          = "news_media_removed"
)

// removals are the Media removed from one News: their ids and the
// addresses the body showed them at.
type removals struct {
	ids       map[uuid.UUID]bool
	addresses map[string]bool
}

func (r removals) empty() bool { return len(r.ids) == 0 }

func (r *removals) add(id uuid.UUID, addresses []string) {
	if r.ids == nil {
		r.ids, r.addresses = map[uuid.UUID]bool{}, map[string]bool{}
	}
	r.ids[id] = true
	for _, a := range addresses {
		if a != "" {
			r.addresses[a] = true
		}
	}
}

// apply leaves the removed Media out of v's content: its cover, gallery
// photos, body images, attachments and share image. The body keeps its
// text: a version's body is frozen and a narrowing keeps it (the database
// compares it); its img at a removed address is taken out of what readers
// get (body).
func (r removals) apply(v *Version) {
	if v == nil || r.empty() {
		return
	}
	keep := map[uuid.UUID]bool{}
	for _, id := range mediaIDs(v.Content) {
		if !r.ids[id] {
			keep[id] = true
		}
	}
	v.Content = keepMedia(v.Content, keep)
}

// body is a body as readers get it: its img at a removed address left out.
// A body without one is returned as it is (the record's digest stays).
func (r removals) body(body string) string {
	if len(r.addresses) == 0 || !strings.Contains(body, "<img") {
		return body
	}
	shows := false
	for src := range imageSources(body) {
		if r.addresses[src] {
			shows = true
			break
		}
	}
	if !shows {
		return body
	}
	return strings.TrimSpace(dropImages(body, func(src string) bool { return !r.addresses[src] }))
}

// shown is v as an answer shows it: a copy whose body leaves out the img
// at a removed address (the version itself keeps it, frozen). nil stays
// nil.
func (r removals) shown(v *Version) *Version {
	if v == nil || len(r.addresses) == 0 {
		return v
	}
	out := *v
	out.Body = r.body(v.Body)
	return &out
}

// removalsOf reads the removals of the News ids, in one query.
func removalsOf(ctx context.Context, q querier, ids []uuid.UUID) (map[uuid.UUID]removals, error) {
	out := map[uuid.UUID]removals{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT news_id, media_id, addresses FROM news_media_removals WHERE news_id = ANY($1::uuid[])`,
		uuidStrings(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var newsID, mediaID uuid.UUID
		var addresses []string
		if err := rows.Scan(&newsID, &mediaID, &addresses); err != nil {
			return nil, err
		}
		r := out[newsID]
		r.add(mediaID, addresses)
		out[newsID] = r
	}
	return out, rows.Err()
}

// withRemovals leaves the removed Media out of the versions read with the
// records (withVersions).
func withRemovals(ctx context.Context, q querier, list []News) error {
	ids := make([]uuid.UUID, 0, len(list))
	for _, n := range list {
		ids = append(ids, n.ID)
	}
	byNews, err := removalsOf(ctx, q, ids)
	if err != nil {
		return err
	}
	for i := range list {
		r, ok := byNews[list[i].ID]
		if !ok {
			continue
		}
		list[i].removed = r
		r.apply(list[i].Draft)
		r.apply(list[i].Pending)
		r.apply(list[i].Live)
	}
	return nil
}

// versionsWithout leaves the removed Media out of versions of one News.
func versionsWithout(ctx context.Context, q querier, newsID uuid.UUID, versions []Version) ([]Version, error) {
	if len(versions) == 0 {
		return versions, nil
	}
	byNews, err := removalsOf(ctx, q, []uuid.UUID{newsID})
	if err != nil {
		return nil, err
	}
	r := byNews[newsID]
	for i := range versions {
		r.apply(&versions[i])
	}
	return versions, nil
}

// versionWithout is versionsWithout of one version (err from its read
// passed on).
func versionWithout(ctx context.Context, q querier, v Version, err error) (Version, error) {
	if err != nil {
		return v, err
	}
	out, err := versionsWithout(ctx, q, v.NewsID, []Version{v})
	if err != nil {
		return Version{}, err
	}
	return out[0], nil
}

// LinkedMediaRef is a Media a version of the News links and the roles it
// has there (View.Media).
type LinkedMediaRef struct {
	MediaID uuid.UUID `json:"mediaId"`
	// Roles: cover, gallery, body, og, attachment.
	Roles []string `json:"roles"`
}

// linkedRoles are the Media the News's versions link, with their roles,
// the newest version's first.
func (s *PostgresStore) linkedRoles(ctx context.Context, newsID uuid.UUID) ([]LinkedMediaRef, error) {
	rows, err := s.pool.Query(ctx, `SELECT m.media_id, array_agg(DISTINCT m.role ORDER BY m.role) FROM news_version_media m
		JOIN news_versions v ON v.id = m.version_id WHERE v.news_id = $1
		GROUP BY m.media_id ORDER BY max(v.number) DESC, min(m.position), m.media_id`, newsID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (LinkedMediaRef, error) {
		var r LinkedMediaRef
		return r, row.Scan(&r.MediaID, &r.Roles)
	})
}

// RemovedMedia are the Media removed from the News: a version of it may
// never name one again (MediaCheck).
func (s *PostgresStore) RemovedMedia(ctx context.Context, newsID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `SELECT media_id FROM news_media_removals WHERE news_id = $1`, newsID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (uuid.UUID, error) {
		var id uuid.UUID
		return id, row.Scan(&id)
	})
}

// PageAddresser answers an image's page-size address (MediaLookup).
type PageAddresser interface {
	PageAddress(ctx context.Context, id uuid.UUID) (string, error)
}

// RemovedMediaReader reads the Media removed from a News (PostgresStore).
type RemovedMediaReader interface {
	RemovedMedia(ctx context.Context, newsID uuid.UUID) ([]uuid.UUID, error)
}

// RemoveMediaInput is POST /v1/news/{id}/media/{mediaId}/remove's body.
type RemoveMediaInput struct {
	// Note says why (the audit record keeps it).
	Note string `json:"note"`
}

// RemoveMedia takes a Media off the News (POST
// /v1/news/{id}/media/{mediaId}/remove, "Görseli kaldır"): news:approve or
// news:manage (YK, ADMIN), at once and without approval, whatever the
// News's state but the trash. The Media must be one a version of the News
// links (404 news_media_not_found otherwise; removed already: 409
// news_media_removed). Every version is read without it from then on, the
// database unlinks it (purged 7 days later unless another News links it),
// the audit record says so, and a published News is written to inscribed
// again.
func (s *Service) RemoveMedia(ctx context.Context, p authz.Principal, id, mediaID uuid.UUID, revision *int64,
	in RemoveMediaInput) (View, error) {
	text, err := note(in.Note, false)
	if err != nil {
		return View{}, err
	}
	// The address a body shows the image at: its page address, whatever
	// its state now (MediaCheck gave it while it could be served).
	var addresses []string
	if pa, ok := s.media.(PageAddresser); ok {
		url, err := pa.PageAddress(ctx, mediaID)
		if err != nil {
			return View{}, err
		}
		if url != "" {
			addresses = append(addresses, url)
		}
	}
	return s.transitionOf(ctx, p, id, revision, func(w *wtx, c *caller, a Access) error {
		if !removesMedia(a) {
			return problem(403, CodeMediaRemoveNotAllowed, "YK takes a Media off a News")
		}
		if w.n.removed.ids[mediaID] {
			return problem(409, CodeMediaRemoved, "the Media was taken off the News already")
		}
		var linked bool
		if err := w.tx.QueryRow(w.ctx, `SELECT EXISTS (SELECT 1 FROM news_version_media m
			JOIN news_versions v ON v.id = m.version_id WHERE v.news_id = $1 AND m.media_id = $2)`, w.n.ID, mediaID).Scan(&linked); err != nil {
			return err
		}
		if !linked {
			return problem(404, CodeMediaNotFound, "no version of the News links this Media")
		}
		if err := w.exec(`INSERT INTO news_media_removals (news_id, media_id, addresses, removed_by, reason, removed_at)
			VALUES ($1, $2, $3, $4, $5, $6)`, w.n.ID, mediaID, nonNil(addresses), c.id, text, w.now); err != nil {
			return err
		}
		w.n.removed.add(mediaID, addresses)
		ev := restrictor(c, a)
		ev.Kind, ev.Note = EventMediaRemoved, text
		if err := w.event(ev); err != nil {
			return err
		}
		s.metrics.add(EventMediaRemoved)
		if published(w.n) && w.n.Live != nil {
			return w.publication(PublishUpsert, ReasonMediaRemoved, w.n.Live)
		}
		return nil
	})
}

// removesMedia: YK and ADMIN take a Media off a News (news:approve,
// news:manage).
func removesMedia(a Access) bool { return a.Approve || a.Manage }

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// FeaturedNews is a News featured now or approved to be (GET
// /v1/news/featured): what the five-at-once limit counts.
type FeaturedNews struct {
	ID    uuid.UUID `json:"id"`
	Kind  string    `json:"kind"`
	Title string    `json:"title"`
	// Slug is the published record's (its page on a surface): empty for a
	// News not published yet.
	Slug string `json:"slug,omitempty"`
	// FeaturedUntil is YK's term: when the featuring ends.
	FeaturedUntil time.Time `json:"featuredUntil"`
	// Publication is live (on the surfaces now) or scheduled (approved
	// for later).
	Publication string `json:"publication"`
}

// FeaturedList is GET /v1/news/featured's answer.
type FeaturedList struct {
	// Limit is how many News are featured at once at most.
	Limit int            `json:"limit"`
	Items []FeaturedNews `json:"items"`
}

// Featured answers GET /v1/news/featured: the News the five-at-once limit
// counts (YK's decision screen shows "5'ten 3'ü dolu"), the earliest end
// first. Readers of every News (news:approve, news:manage, DK,
// global:read); others 403 news_view_not_allowed.
func (s *Service) Featured(ctx context.Context, p authz.Principal) (FeaturedList, error) {
	c := s.callerOf(p)
	if !c.person || !c.readAll {
		return FeaturedList{}, problem(403, CodeViewNotAllowed, "YK and DK read the featured News")
	}
	items, err := s.store.featured(ctx, s.now().UTC())
	if err != nil {
		return FeaturedList{}, err
	}
	return FeaturedList{Limit: MaxFeaturedAtOnce, Items: items}, nil
}

// featured are the News featured now or approved to be: the count
// featuredOthers takes, each News once.
func (s *PostgresStore) featured(ctx context.Context, now time.Time) ([]FeaturedNews, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (n.id) n.id, n.kind, v.title, COALESCE(n.published_slug, ''), v.approved_featured_until, v.state
		FROM news n
		JOIN news_versions v ON v.id = n.live_version_id OR v.id = n.pending_version_id
		WHERE n.archived_at IS NULL AND n.trashed_at IS NULL
		  AND (v.state = 'approved' OR v.state = 'live' AND n.unpublished_at IS NULL AND n.expired_at IS NULL)
		  AND v.approved_featured_until > $1 AND v.featured_ended_at IS NULL
		ORDER BY n.id, v.state = 'live' DESC`, now)
	if err != nil {
		return nil, err
	}
	items, err := collect(rows, func(row pgx.Row) (FeaturedNews, error) {
		var f FeaturedNews
		var state string
		if err := row.Scan(&f.ID, &f.Kind, &f.Title, &f.Slug, &f.FeaturedUntil, &state); err != nil {
			return f, err
		}
		f.FeaturedUntil = f.FeaturedUntil.UTC()
		f.Publication = PublicationScheduled
		if state == StateLive {
			f.Publication = PublicationLive
		}
		return f, nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(items, func(a, b FeaturedNews) int {
		if c := a.FeaturedUntil.Compare(b.FeaturedUntil); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	return items, nil
}

// PublicFeatured answers GET /v1/news/featured?surface=: the News featured
// now on the surface, in FeaturedList's shape, the earliest end first. Only
// what is on the surface already: live, not archived, trashed, unpublished
// or expired, its record readable there (InscribedLive: a News approved
// again waits for the publisher to restore its archived record), its
// featuring not ended; a scheduled approval is not in it.
// The same to anyone, signed in or out. A key the register does not have
// is 400 invalid_query (param surface).
func (s *Service) PublicFeatured(ctx context.Context, surface string) (FeaturedList, error) {
	if _, ok := s.surfaces.Get(surface); !ok {
		return FeaturedList{}, &ProblemError{Status: 400, Code: "invalid_query", Field: "surface",
			Detail: "surface is a key of GET /v1/news/surfaces"}
	}
	items, err := s.store.publicFeatured(ctx, s.now().UTC(), surface)
	if err != nil {
		return FeaturedList{}, err
	}
	return FeaturedList{Limit: MaxFeaturedAtOnce, Items: items}, nil
}

// publicFeatured are the live News featured at now on surface, each once,
// the earliest end first; at most MaxFeaturedAtOnce.
func (s *PostgresStore) publicFeatured(ctx context.Context, now time.Time, surface string) ([]FeaturedNews, error) {
	rows, err := s.pool.Query(ctx, `SELECT n.id, n.kind, v.title, n.published_slug, v.approved_featured_until
		FROM news n
		JOIN news_versions v ON v.id = n.live_version_id
		WHERE n.archived_at IS NULL AND n.trashed_at IS NULL AND n.unpublished_at IS NULL AND n.expired_at IS NULL
		  AND n.published_slug IS NOT NULL AND n.inscribed_state = 'live'
		  AND v.state = 'live' AND v.approved_featured_until > $1 AND v.featured_ended_at IS NULL
		  AND (v.expires_at IS NULL OR v.expires_at > $1)
		  AND $2 = ANY(COALESCE(v.approved_surfaces, v.surfaces))
		ORDER BY v.approved_featured_until, n.id
		LIMIT $3`, now, surface, MaxFeaturedAtOnce)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (FeaturedNews, error) {
		f := FeaturedNews{Publication: PublicationLive}
		if err := row.Scan(&f.ID, &f.Kind, &f.Title, &f.Slug, &f.FeaturedUntil); err != nil {
			return f, err
		}
		f.FeaturedUntil = f.FeaturedUntil.UTC()
		return f, nil
	})
}

// SurfaceList is GET /v1/news/surfaces' answer.
type SurfaceList struct {
	Items []ProjectedTarget `json:"items"`
}

// SurfaceRegister answers GET /v1/news/surfaces: every surface of the
// register (config/news-surfaces.json) in its order, by key, name and
// site root: the names the panel shows for any key, one the caller may not
// target included. Any signed-in caller; who may target which is the
// capabilities' surfaces.
func (s *Service) SurfaceRegister() SurfaceList {
	out := SurfaceList{Items: make([]ProjectedTarget, 0, len(s.surfaces))}
	for _, x := range s.surfaces {
		out.Items = append(out.Items, ProjectedTarget{Key: x.Key, Name: x.Name, URL: x.URL})
	}
	return out
}
