package news

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore keeps News (migration 20261203120000).
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

// Store errors the service answers.
var (
	// ErrRevision: the record changed since the caller read it (412).
	ErrRevision = errors.New("news: revision changed")
	// ErrTrashedRecord: the record is in the trash (409).
	ErrTrashedRecord = errors.New("news: in the trash")
	// ErrNotTrashable: the record was published or waits for a decision
	// (409).
	ErrNotTrashable = errors.New("news: not trashable")
	// ErrArchivedRecord: the record is archived (409): only unarchiving
	// changes it.
	ErrArchivedRecord = errors.New("news: archived")
	// ErrMediaGone: a Media the version names could not be linked when it
	// was written (archived, purged or no longer fitting since it was
	// checked): 422 news_media_invalid.
	ErrMediaGone = errors.New("news: a Media can no longer be linked")
)

// mediaLinkError is ErrMediaGone for a refusal of the database's Media
// link guards (migration 20261203183000: the foreign key, a Media that is
// not current, a purpose that does not fit the role), err otherwise.
func mediaLinkError(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch {
	case pgErr.ConstraintName == "news_version_media_media_fk", pgErr.ConstraintName == "media_attachment_purpose_fits",
		pgErr.Code == "23503" && strings.HasPrefix(pgErr.Message, "media ") && strings.HasSuffix(pgErr.Message, " is not current"):
		return errors.Join(ErrMediaGone, err)
	}
	return err
}

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const newsColumns = `n.id, n.kind, n.owner_team_group_id, n.slug, n.source, n.created_by, n.created_at, n.updated_at, n.revision,
	n.draft_version_id, n.pending_version_id, n.live_version_id, n.published_slug, n.inscribed_version, n.inscribed_state,
	n.inscribed_synced_at, n.unpublished_at, n.archived_at, n.trashed_at, n.expired_at, n.inscribed_digest, n.sync_failing_since`

func scanNews(row pgx.Row) (News, error) {
	var n News
	err := row.Scan(&n.ID, &n.Kind, &n.OwnerTeamID, &n.Slug, &n.Source, &n.CreatedBy, &n.CreatedAt, &n.UpdatedAt, &n.Revision,
		&n.DraftVersionID, &n.PendingVersionID, &n.LiveVersionID, &n.Inscribed.PublishedSlug, &n.Inscribed.Version, &n.Inscribed.State,
		&n.Inscribed.SyncedAt, &n.UnpublishedAt, &n.ArchivedAt, &n.TrashedAt, &n.ExpiredAt, &n.Inscribed.Digest, &n.Inscribed.FailingSince)
	if errors.Is(err, pgx.ErrNoRows) {
		return News{}, ErrNotFound
	}
	n.CreatedAt, n.UpdatedAt = n.CreatedAt.UTC(), n.UpdatedAt.UTC()
	utc(&n.Inscribed.SyncedAt, &n.UnpublishedAt, &n.ArchivedAt, &n.TrashedAt, &n.ExpiredAt, &n.Inscribed.FailingSince)
	return n, err
}

const versionColumns = `v.id, v.news_id, v.number, v.state, v.title, v.summary, v.body, v.cover, v.gallery, v.attachments, v.links,
	v.cta, v.event_id, v.season_id, v.form_url, v.related_team_ids::text[], v.tags, v.surfaces, v.publish_at, v.expires_at,
	v.featured_until, v.seo, v.credits, v.email, v.change_note, v.submitted_by, v.submitted_at, v.leader_reviewed_by,
	v.leader_reviewed_at, v.decided_by, v.decided_at, v.decision_note, v.self_approved, v.approved_surfaces, v.approved_email,
	v.created_by, v.created_at, v.updated_by, v.updated_at, v.body_images::text[], v.approval, v.restricted_from_version_id,
	v.approved_publish_at, v.approved_featured_until, v.published_at, v.reminded_at, v.featured_ended_at, v.leader_email`

func scanVersion(row pgx.Row) (Version, error) {
	var v Version
	var cover, gallery, attachments, links, cta, seo, email, approvedEmail, leaderEmail []byte
	var related, bodyImages []string
	var approval *string
	err := row.Scan(&v.ID, &v.NewsID, &v.Number, &v.State, &v.Title, &v.Summary, &v.Body, &cover, &gallery, &attachments, &links,
		&cta, &v.EventID, &v.SeasonID, &v.FormURL, &related, &v.Tags, &v.Surfaces, &v.PublishAt, &v.ExpiresAt,
		&v.FeaturedUntil, &seo, &v.Credits, &email, &v.ChangeNote, &v.SubmittedBy, &v.SubmittedAt, &v.LeaderReviewedBy,
		&v.LeaderReviewedAt, &v.DecidedBy, &v.DecidedAt, &v.DecisionNote, &v.SelfApproved, &v.ApprovedSurfaces, &approvedEmail,
		&v.CreatedBy, &v.CreatedAt, &v.UpdatedBy, &v.UpdatedAt, &bodyImages, &approval, &v.RestrictedFrom, &v.ApprovedPublishAt,
		&v.ApprovedFeaturedUntil, &v.PublishedAt, &v.RemindedAt, &v.FeaturedEndedAt, &leaderEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return Version{}, ErrNotFound
	}
	if err != nil {
		return Version{}, err
	}
	if approval != nil {
		v.Approval = *approval
	}
	for _, field := range []struct {
		raw []byte
		out any
	}{
		{cover, &v.Cover}, {gallery, &v.Gallery}, {attachments, &v.Attachments}, {links, &v.Links}, {cta, &v.CTA},
		{seo, &v.SEO}, {email, &v.Email}, {approvedEmail, &v.ApprovedEmail},
		{leaderEmail, &v.LeaderEmail},
	} {
		if len(field.raw) == 0 {
			continue
		}
		if err := json.Unmarshal(field.raw, field.out); err != nil {
			return Version{}, err
		}
	}
	if v.RelatedTeamIDs, err = parseIDs(related); err != nil {
		return Version{}, err
	}
	if v.BodyImages, err = parseIDs(bodyImages); err != nil {
		return Version{}, err
	}
	v.Content = v.Content.normalized()
	v.CreatedAt, v.UpdatedAt = v.CreatedAt.UTC(), v.UpdatedAt.UTC()
	utc(&v.PublishAt, &v.ExpiresAt, &v.FeaturedUntil, &v.SubmittedAt, &v.LeaderReviewedAt, &v.DecidedAt, &v.ApprovedPublishAt,
		&v.ApprovedFeaturedUntil, &v.PublishedAt, &v.RemindedAt, &v.FeaturedEndedAt)
	return v, nil
}

// parseIDs reads a uuid[] column read as text[].
func parseIDs(raw []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(raw))
	for _, id := range raw {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return nil, err
		}
		out = append(out, parsed)
	}
	return out, nil
}

func utc(times ...**time.Time) {
	for _, t := range times {
		if *t != nil {
			u := (*t).UTC()
			*t = &u
		}
	}
}

// normalized gives every list a value (never null in an answer).
func (c Content) normalized() Content {
	if c.Gallery == nil {
		c.Gallery = []GalleryImage{}
	}
	if c.Attachments == nil {
		c.Attachments = []Attachment{}
	}
	if c.Links == nil {
		c.Links = []Link{}
	}
	if c.RelatedTeamIDs == nil {
		c.RelatedTeamIDs = []uuid.UUID{}
	}
	if c.BodyImages == nil {
		c.BodyImages = []uuid.UUID{}
	}
	if c.Tags == nil {
		c.Tags = []string{}
	}
	if c.Surfaces == nil {
		c.Surfaces = []string{}
	}
	return c
}

// jsonOrNil is v as JSON, or NULL for a nil pointer.
func jsonOrNil[T any](v *T) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

// contentArgs are a version's content columns' values, in
// contentColumnNames' order.
func contentArgs(c Content) ([]any, error) {
	c = c.normalized()
	cover, err := jsonOrNil(c.Cover)
	if err != nil {
		return nil, err
	}
	cta, err := jsonOrNil(c.CTA)
	if err != nil {
		return nil, err
	}
	seo, err := jsonOrNil(c.SEO)
	if err != nil {
		return nil, err
	}
	email, err := jsonOrNil(c.Email)
	if err != nil {
		return nil, err
	}
	gallery, err := json.Marshal(c.Gallery)
	if err != nil {
		return nil, err
	}
	attachments, err := json.Marshal(c.Attachments)
	if err != nil {
		return nil, err
	}
	links, err := json.Marshal(c.Links)
	if err != nil {
		return nil, err
	}
	return []any{c.Title, c.Summary, c.Body, cover, gallery, attachments, links, cta, c.EventID, c.SeasonID, c.FormURL,
		idStrings(c.RelatedTeamIDs), c.Tags, c.Surfaces, c.PublishAt, c.ExpiresAt, c.FeaturedUntil, seo, c.Credits, email, c.ChangeNote,
		idStrings(c.BodyImages)}, nil
}

func idStrings(ids []uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	return out
}

// contentColumnNames are a version's content columns. Writing cover,
// gallery, attachments, seo or body_images makes the database write the
// version's news_version_media and their Media attachments (migration
// 20261203183000).
const contentColumnNames = `title, summary, body, cover, gallery, attachments, links, cta, event_id, season_id, form_url,
	related_team_ids, tags, surfaces, publish_at, expires_at, featured_until, seo, credits, email, change_note, body_images`

// contentColumns is how many contentColumnNames names.
const contentColumns = 22

// contentPlaceholders are contentColumnNames' placeholders from $first.
func contentPlaceholders(first int) string {
	out := make([]string, 0, contentColumns)
	for i := range contentColumns {
		p := "$" + strconv.Itoa(first+i)
		switch i {
		case 3, 4, 5, 6, 7, 17, 19:
			p += "::jsonb"
		case 11, 21:
			p += "::uuid[]"
		}
		out = append(out, p)
	}
	return strings.Join(out, ", ")
}

// othersWrote is whether a draft that by makes from the content of the
// version from (NULL: of none) holds anybody else's text. NULL: not known, as
// the version says it of itself. The database notes who writes on it later
// (migration 20261224900000).
func othersWrote(by, from string) string {
	return `CASE WHEN ` + from + `::uuid IS NULL THEN false ELSE (SELECT CASE WHEN f.created_by = ` + by + ` THEN f.others_wrote ELSE true END
		FROM news_versions f WHERE f.id = ` + from + `) END`
}

// Create writes a new News with its first draft and its audit row, in one
// transaction.
func (s *PostgresStore) Create(ctx context.Context, n News, draft Version, ev Event) error {
	args, err := contentArgs(draft.Content)
	if err != nil {
		return err
	}
	return mediaLinkError(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO news (id, kind, owner_team_group_id, source, created_by, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6)`, n.ID, n.Kind, n.OwnerTeamID, n.Source, n.CreatedBy, n.CreatedAt); err != nil {
			return err
		}
		insert := `INSERT INTO news_versions (id, news_id, number, state, created_by, created_at, updated_by, updated_at, others_wrote, ` +
			contentColumnNames + `) VALUES ($1, $2, $3, 'draft', $4, $5, $4, $5, false, ` + contentPlaceholders(6) + `)`
		if _, err := tx.Exec(ctx, insert, append([]any{draft.ID, n.ID, draft.Number, draft.CreatedBy, draft.CreatedAt}, args...)...); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE news SET draft_version_id = $2 WHERE id = $1`, n.ID, draft.ID); err != nil {
			return err
		}
		return insertEvent(ctx, tx, ev)
	}))
}

// Get reads a News with the versions it points at.
func (s *PostgresStore) Get(ctx context.Context, id uuid.UUID) (News, error) {
	n, err := scanNews(s.pool.QueryRow(ctx, `SELECT `+newsColumns+` FROM news n WHERE n.id = $1`, id))
	if err != nil {
		return News{}, err
	}
	out, err := s.withVersions(ctx, s.pool, []News{n})
	if err != nil {
		return News{}, err
	}
	return out[0], nil
}

// withVersions reads the versions the records point at, in one query.
func (s *PostgresStore) withVersions(ctx context.Context, q querier, list []News) ([]News, error) {
	var ids []string
	for _, n := range list {
		for _, id := range []*uuid.UUID{n.DraftVersionID, n.PendingVersionID, n.LiveVersionID} {
			if id != nil {
				ids = append(ids, id.String())
			}
		}
	}
	if len(ids) == 0 {
		return list, nil
	}
	rows, err := q.Query(ctx, `SELECT `+versionColumns+` FROM news_versions v WHERE v.id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	versions, err := collect(rows, scanVersion)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]*Version{}
	for i := range versions {
		byID[versions[i].ID] = &versions[i]
	}
	for i := range list {
		n := &list[i]
		if n.DraftVersionID != nil {
			n.Draft = byID[*n.DraftVersionID]
		}
		if n.PendingVersionID != nil {
			n.Pending = byID[*n.PendingVersionID]
		}
		if n.LiveVersionID != nil {
			n.Live = byID[*n.LiveVersionID]
		}
	}
	if err := withRemovals(ctx, q, list); err != nil {
		return nil, err
	}
	return list, withRequests(ctx, q, list)
}

func collect[T any](rows pgx.Rows, scan func(pgx.Row) (T, error)) ([]T, error) {
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListQuery selects News for a list. Every set field narrows it.
type ListQuery struct {
	// CreatedBy: only the person's own.
	CreatedBy *uuid.UUID
	// OwnerTeams: only these Teams' News (none: no News at all); nil
	// leaves the owner free.
	OwnerTeams []uuid.UUID
	// PendingStates: only News whose waiting version is in one of them.
	PendingStates []string
	// State: the latest version's state (draft, leader_review, …, live),
	// as View.State answers it, or trashed (StateTrashed); without it,
	// the trash is left out.
	State    string
	Kind     string
	SeasonID *uuid.UUID
	// Team: only this owner Team's.
	Team  *uuid.UUID
	Limit int
	// After continues a list after the item it names (Cursor).
	After *Cursor
}

// Cursor is a list's place: the last item's update time and id.
type Cursor struct {
	UpdatedAt time.Time
	ID        uuid.UUID
}

// List reads a page of News, the latest change first, with their versions.
func (s *PostgresStore) List(ctx context.Context, q ListQuery) ([]News, error) {
	var where []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if q.CreatedBy != nil {
		where = append(where, `n.created_by = `+arg(*q.CreatedBy))
	}
	if q.OwnerTeams != nil {
		ids := make([]string, 0, len(q.OwnerTeams))
		for _, id := range q.OwnerTeams {
			ids = append(ids, id.String())
		}
		where = append(where, `n.owner_team_group_id = ANY(`+arg(ids)+`::uuid[])`)
	}
	if q.Team != nil {
		where = append(where, `n.owner_team_group_id = `+arg(*q.Team))
	}
	if q.PendingStates != nil {
		where = append(where, `EXISTS (SELECT 1 FROM news_versions pv WHERE pv.id = n.pending_version_id AND pv.state = ANY(`+arg(q.PendingStates)+`::text[]))`)
	}
	// A state is the latest version's (the draft, else the one waiting,
	// else the live one): the state an answer shows (View.State).
	if q.State != "" && q.State != StateTrashed {
		where = append(where, `EXISTS (SELECT 1 FROM news_versions sv
			WHERE sv.id = COALESCE(n.draft_version_id, n.pending_version_id, n.live_version_id) AND sv.state = `+arg(q.State)+`)`)
	}
	if q.State == StateTrashed {
		where = append(where, `n.trashed_at IS NOT NULL`)
	} else {
		where = append(where, `n.trashed_at IS NULL`)
	}
	if q.Kind != "" {
		where = append(where, `n.kind = `+arg(q.Kind))
	}
	if q.SeasonID != nil {
		where = append(where, `EXISTS (SELECT 1 FROM news_versions lv
			WHERE lv.id = COALESCE(n.draft_version_id, n.pending_version_id, n.live_version_id) AND lv.season_id = `+arg(*q.SeasonID)+`)`)
	}
	if q.After != nil {
		where = append(where, `(n.updated_at, n.id) < (`+arg(q.After.UpdatedAt)+`, `+arg(q.After.ID)+`)`)
	}
	limit := q.Limit
	if limit <= 0 || limit > MaxPage {
		limit = DefaultPage
	}
	sql := `SELECT ` + newsColumns + ` FROM news n`
	if len(where) > 0 {
		sql += ` WHERE ` + strings.Join(where, ` AND `)
	}
	sql += ` ORDER BY n.updated_at DESC, n.id DESC LIMIT ` + strconv.Itoa(limit)
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	list, err := collect(rows, scanNews)
	if err != nil {
		return nil, err
	}
	return s.withVersions(ctx, s.pool, list)
}

// The list's page sizes.
const (
	DefaultPage = 50
	MaxPage     = 100
)

// SaveDraft writes content over the News's draft (autosave writes over one
// draft, spec §10.2), or makes a new draft from it when the News has none
// (its last version submitted or live), if the record is still
// at revision. The record's revision goes up by one.
func (s *PostgresStore) SaveDraft(ctx context.Context, id uuid.UUID, revision int64, c Content, by uuid.UUID, now time.Time) (News, error) {
	args, err := contentArgs(c)
	if err != nil {
		return News{}, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		n, err := scanNews(tx.QueryRow(ctx, `SELECT `+newsColumns+` FROM news n WHERE n.id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		switch {
		case n.Revision != revision:
			return ErrRevision
		case n.TrashedAt != nil:
			return ErrTrashedRecord
		case n.ArchivedAt != nil:
			return ErrArchivedRecord
		}
		if n.DraftVersionID != nil {
			update := `UPDATE news_versions SET (` + contentColumnNames + `, updated_by, updated_at) = (` +
				contentPlaceholders(1) + `, $23, $24) WHERE id = $25 AND state = 'draft'`
			tag, err := tx.Exec(ctx, update, append(args, by, now, *n.DraftVersionID)...)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("news: the draft pointer names no draft")
			}
		} else {
			draft, number := uuid.New(), 0
			if err := tx.QueryRow(ctx, nextNumberSQL, n.ID).Scan(&number); err != nil {
				return err
			}
			// The content was patched over the version waiting, else the live
			// one (News.Latest), else nothing.
			from := cmp.Or(n.PendingVersionID, n.LiveVersionID)
			insert := `INSERT INTO news_versions (id, news_id, number, state, created_by, created_at, updated_by, updated_at, ` +
				contentColumnNames + `, others_wrote) VALUES ($1, $2, $3, 'draft', $4, $5, $4, $5, ` + contentPlaceholders(6) + `, ` +
				othersWrote("$4", "$28") + `)`
			if _, err := tx.Exec(ctx, insert, append(append([]any{draft, n.ID, number, by, now}, args...), from)...); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE news SET draft_version_id = $2 WHERE id = $1`, n.ID, draft); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE news SET revision = revision + 1, updated_at = $2 WHERE id = $1`, n.ID, now)
		return err
	})
	if err != nil {
		return News{}, mediaLinkError(err)
	}
	return s.Get(ctx, id)
}

// Trash puts a News never published, and not waiting for a decision, in
// the trash (spec §7.1; the purge after 30 days is separate), with its
// audit row, if the record is still at revision (nil: any).
func (s *PostgresStore) Trash(ctx context.Context, id uuid.UUID, revision *int64, by uuid.UUID, now time.Time, ev Event) (News, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		n, err := scanNews(tx.QueryRow(ctx, `SELECT `+newsColumns+` FROM news n WHERE n.id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		switch {
		case revision != nil && n.Revision != *revision:
			return ErrRevision
		case n.TrashedAt != nil:
			return ErrTrashedRecord
		case n.LiveVersionID != nil || n.PendingVersionID != nil || n.Inscribed.PublishedSlug != nil || n.Inscribed.State != InscribedNone:
			return ErrNotTrashable
		}
		if _, err := tx.Exec(ctx, `UPDATE news SET trashed_at = $2, trashed_by = $3, revision = revision + 1, updated_at = $2
			WHERE id = $1`, id, now, by); err != nil {
			return err
		}
		ev.VersionID, ev.VersionNumber = nil, nil
		if n.DraftVersionID != nil {
			var number int
			if err := tx.QueryRow(ctx, `SELECT number FROM news_versions WHERE id = $1`, *n.DraftVersionID).Scan(&number); err != nil {
				return err
			}
			ev.VersionID, ev.VersionNumber = n.DraftVersionID, &number
		}
		return insertEvent(ctx, tx, ev)
	})
	if err != nil {
		return News{}, err
	}
	return s.Get(ctx, id)
}

// LinkedMedia are the Media any version of the News links
// (news_version_media): what a new version of it may name again, whoever
// uploaded it (MediaCheck).
func (s *PostgresStore) LinkedMedia(ctx context.Context, newsID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT m.media_id FROM news_version_media m
		JOIN news_versions v ON v.id = m.version_id WHERE v.news_id = $1`, newsID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (uuid.UUID, error) {
		var id uuid.UUID
		return id, row.Scan(&id)
	})
}

// SlugTaken reports whether a News already holds slug, here or in
// inscribed.
func (s *PostgresStore) SlugTaken(ctx context.Context, slug string) (bool, error) {
	var taken bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM news WHERE slug = $1 OR published_slug = $1)`, slug).Scan(&taken)
	return taken, err
}

// Events are a News's audit rows, oldest first (GET
// /v1/news/{id}/events).
func (s *PostgresStore) Events(ctx context.Context, newsID uuid.UUID) ([]Event, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, news_id, version_id, version_number, kind, occurred_at, actor_id, actor_basis,
		actor_via_group_id, source, surfaces, email_decision, self_approved, note, correlation_id, owner_team_group_id, sync
		FROM news_events WHERE news_id = $1 ORDER BY occurred_at, id`, newsID)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (Event, error) {
		var e Event
		var basis *string
		var sync []byte
		err := row.Scan(&e.ID, &e.NewsID, &e.VersionID, &e.VersionNumber, &e.Kind, &e.OccurredAt, &e.ActorID, &basis,
			&e.ActorViaGroupID, &e.Source, &e.Surfaces, &e.EmailDecision, &e.SelfApproved, &e.Note, &e.CorrelationID, &e.OwnerTeamID, &sync)
		if basis != nil {
			e.ActorBasis = *basis
		}
		if err == nil && len(sync) > 0 {
			err = json.Unmarshal(sync, &e.Sync)
		}
		e.OccurredAt = e.OccurredAt.UTC()
		return e, err
	})
}

// insertEvent writes an audit row in the change's own transaction: a row
// that cannot be written undoes the change.
func insertEvent(ctx context.Context, q querier, e Event) error {
	var basis *string
	if e.ActorBasis != "" {
		basis = &e.ActorBasis
	}
	var sync any
	if e.Sync != nil {
		raw, err := json.Marshal(e.Sync)
		if err != nil {
			return err
		}
		sync = string(raw)
	}
	_, err := q.Exec(ctx, `INSERT INTO news_events (id, news_id, version_id, version_number, kind, occurred_at, actor_id,
		actor_basis, actor_via_group_id, source, surfaces, email_decision, self_approved, note, correlation_id, owner_team_group_id, sync)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17::jsonb)`,
		e.ID, e.NewsID, e.VersionID, e.VersionNumber, e.Kind, e.OccurredAt, e.ActorID, basis, e.ActorViaGroupID, e.Source,
		e.Surfaces, e.EmailDecision, e.SelfApproved, e.Note, e.CorrelationID, e.OwnerTeamID, sync)
	return err
}
