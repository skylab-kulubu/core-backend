package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// mediaCols and scanMedia map the media columns to Media fields; the part
// of that mapping a record reads with the Media it links is repeated in
// LinkedImageSQL (linked_image.go), so a column changed here changes there.
const mediaCols = `id, file_name, file_type, file_url, file_size, uploaded_by, kind, cover_colors, cover_colors_computed, deleted_at, deleted_by, blob_purge_started_at, blob_purged_at, blob_purge_checked_at, created_at, updated_at, serving_policy_applied, purpose, status, expires_at, detach_expiry_held, width, height, size_objects, visibility, encryption_algorithm, wrapped_data_key, key_version, scan_result`

func (s *PostgresStore) Create(ctx context.Context, m Media) (Media, error) {
	return insertMedia(ctx, s.pool, newRecord(m))
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// insertMedia writes a record prepared by newRecord.
func insertMedia(ctx context.Context, db rowQuerier, m Media) (Media, error) {
	sizeObjects, err := sizeObjectsColumn(m.SizeObjects)
	if err != nil {
		return Media{}, err
	}
	var algorithm, wrappedKey *string
	var keyVersion *int
	if m.Encryption != nil {
		algorithm, wrappedKey, keyVersion = &m.Encryption.Algorithm, &m.Encryption.WrappedKey, &m.Encryption.KeyVersion
	}
	created, err := scanMedia(db.QueryRow(ctx, `
		INSERT INTO media (id, file_name, file_type, file_url, file_size, uploaded_by, kind, cover_colors, cover_colors_computed, serving_policy_applied, purpose, status, expires_at, width, height, size_objects,
			visibility, encryption_algorithm, wrapped_data_key, key_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16::jsonb, $17, $18, $19, $20)
		RETURNING `+mediaCols, m.ID, m.Name, m.Type, m.Key, m.Size, uploaderColumn(m.UploadedBy), m.Kind, m.CoverColors, m.CoverColorsComputed, m.ServingPolicyApplied, m.Purpose, m.Status, m.ExpiresAt,
		positiveOrNil(m.Width), positiveOrNil(m.Height), sizeObjects, m.Visibility, algorithm, wrappedKey, keyVersion))
	if subjectlock.IsInactiveAccountReference(err) {
		return Media{}, ErrForbidden
	}
	return created, err
}

// uploaderColumn is how UploadedBy is written: NULL for none, as for a
// video's frame, which core makes itself (and as account erasure leaves an
// upload).
func uploaderColumn(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func (s *PostgresStore) Get(ctx context.Context, id uuid.UUID) (Media, error) {
	return s.get(ctx, id, false)
}

func (s *PostgresStore) GetIncludingDeleted(ctx context.Context, id uuid.UUID) (Media, error) {
	return s.get(ctx, id, true)
}

func (s *PostgresStore) get(ctx context.Context, id uuid.UUID, includeDeleted bool) (Media, error) {
	q := `SELECT ` + mediaCols + ` FROM media WHERE id = $1`
	if !includeDeleted {
		q += ` AND deleted_at IS NULL`
	}
	m, err := scanMedia(s.pool.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Media{}, ErrNotFound
	}
	return m, err
}

// GetMany reads the current (not archived) Media of ids in one query, in
// no set order; an id with no such Media is left out.
func (s *PostgresStore) GetMany(ctx context.Context, ids []uuid.UUID) ([]Media, error) {
	if len(ids) == 0 {
		return []Media{}, nil
	}
	keys := make([]string, 0, len(ids))
	for _, id := range ids {
		keys = append(keys, id.String())
	}
	rows, err := s.pool.Query(ctx, `SELECT `+mediaCols+` FROM media WHERE id = ANY($1::uuid[]) AND deleted_at IS NULL`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Media, 0, len(ids))
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) List(ctx context.Context) ([]Media, error) {
	return s.list(ctx, lifecycle.CurrentOnly)
}

func (s *PostgresStore) ListLifecycle(ctx context.Context, visibility lifecycle.Visibility) ([]Media, error) {
	return s.list(ctx, visibility)
}

func (s *PostgresStore) list(ctx context.Context, visibility lifecycle.Visibility) ([]Media, error) {
	q := `SELECT ` + mediaCols + ` FROM media`
	if condition := visibility.SQLCondition("deleted_at"); condition != "" {
		q += ` WHERE ` + condition
	}
	rows, err := s.pool.Query(ctx, q+` ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Media, 0)
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListPendingCoverColors(ctx context.Context, limit int) ([]Media, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := s.pool.Query(ctx, `SELECT `+mediaCols+` FROM media WHERE kind = $1 AND cover_colors_computed = false AND deleted_at IS NULL ORDER BY created_at LIMIT $2`, KindImage, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Media, 0)
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SetCoverColors(ctx context.Context, id uuid.UUID, colors []string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE media SET cover_colors = $2, cover_colors_computed = true, updated_at = now() WHERE id = $1 AND deleted_at IS NULL`, id, colors)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ListPendingServingPolicy(ctx context.Context, after uuid.UUID, limit int) ([]Media, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := s.pool.Query(ctx, `SELECT `+mediaCols+` FROM media
		WHERE serving_policy_applied = false AND id > $1 AND blob_purge_started_at IS NULL AND blob_purged_at IS NULL
		ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Media, 0)
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SetServingPolicyApplied(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `UPDATE media SET serving_policy_applied = true WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) Archive(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE media
		SET deleted_at = COALESCE(deleted_at, now()),
			deleted_by = CASE WHEN deleted_at IS NULL THEN $2 ELSE deleted_by END,
			updated_at = CASE WHEN deleted_at IS NULL THEN now() ELSE updated_at END
		WHERE id = $1`, id, actorID)
	if err != nil {
		if subjectlock.IsInactiveAccountReference(err) {
			return ErrForbidden
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) Restore(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE media
		SET deleted_at = NULL,
			deleted_by = NULL,
			expires_at = CASE WHEN deleted_at IS NOT NULL THEN NULL ELSE expires_at END,
			updated_at = CASE WHEN deleted_at IS NOT NULL THEN now() ELSE updated_at END
		WHERE id = $1 AND blob_purge_started_at IS NULL AND blob_purged_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		m, getErr := s.GetIncludingDeleted(ctx, id)
		if getErr != nil {
			return getErr
		}
		if m.BlobPurgedAt != nil {
			return ErrPurged
		}
		if m.BlobPurgeStartedAt != nil {
			return ErrPurgeInProgress
		}
		return ErrNotFound
	}
	return nil
}

// currentSQL holds for a current Media: not archived, no purge started.
const currentSQL = `media.deleted_at IS NULL AND media.blob_purge_started_at IS NULL AND media.blob_purged_at IS NULL`

// unattachedCurrentSQL holds for a current Media no Media attachment keeps.
// The status says so for every Media but one waiting for its malware scan,
// which stays scanning whatever its Media attachments.
const unattachedCurrentSQL = `media.status <> 'attached' AND NOT EXISTS (SELECT 1 FROM media_attachments a WHERE a.media_id = media.id) AND ` + currentSQL

// ExpireUnattachedAt sets the expiry; a Media whose detach expiry is held
// (the legacy backfill) keeps none, as a legacy one does.
func (s *PostgresStore) ExpireUnattachedAt(ctx context.Context, id uuid.UUID, at *time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE media SET expires_at = CASE WHEN media.detach_expiry_held THEN NULL ELSE $2::TIMESTAMPTZ END
		WHERE id = $1 AND `+unattachedCurrentSQL, id, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.Get(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// ListPurgeCandidates returns the archived Media to purge, the one tried or
// checked longest ago first: a Media whose objects cannot be deleted goes to
// the back after each try, so however many fail, the others get their turn.
func (s *PostgresStore) ListPurgeCandidates(ctx context.Context, deletedBefore time.Time, limit int) ([]Media, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := s.pool.Query(ctx, `SELECT `+mediaCols+` FROM media
		WHERE deleted_at IS NOT NULL AND deleted_at <= $1 AND blob_purged_at IS NULL
		ORDER BY COALESCE(blob_purge_checked_at, deleted_at), id LIMIT $2`, deletedBefore, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Media, 0)
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// expiredSQL is the database's counterpart of Media.expired, with the time
// as $1. It is NULL for a Media with no expiry: a WHERE clause leaves such a
// Media out, and a value read from it goes through COALESCE.
const expiredSQL = `expires_at <= $1`

// ListExpired returns, in id order and after the given id, the Media the
// expiry cleanup purges at now: expired, with a blob. Archived Media are left
// to the archive window, unless the cleanup already claimed their purge.
func (s *PostgresStore) ListExpired(ctx context.Context, now time.Time, after uuid.UUID, limit int) ([]Media, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := s.pool.Query(ctx, `SELECT `+mediaCols+` FROM media
		WHERE `+expiredSQL+` AND blob_purged_at IS NULL
		  AND (deleted_at IS NULL OR blob_purge_started_at IS NOT NULL)
		  AND id > $2
		ORDER BY id LIMIT $3`, now, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Media, 0)
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// purgeQueue is why a Media's blob may be purged.
type purgeQueue int

const (
	// archivedQueue: the Media is archived. The caller decides the window.
	archivedQueue purgeQueue = iota
	// expiredQueue: the Media is current and past its expiry.
	expiredQueue
	// erasedQueue: account erasure recorded the Media, an upload of the
	// person being erased (account_deletion_media). The person's own goes in
	// whatever state it is in and whatever still uses it.
	erasedQueue
)

// claimable reports whether a purge that has not started yet may start on a
// Media in this state.
func (q purgeQueue) claimable(archived, expired bool) bool {
	switch q {
	case expiredQueue:
		return !archived && expired
	case erasedQueue:
		return true
	}
	return archived
}

// holdsBack reports whether the queue must leave the Media: the archive and
// expiry purges while anything uses it (mediaReferenced), the erasure purge
// unless account erasure recorded it and it is the person's own
// (erasedAsPersonal).
func (q purgeQueue) holdsBack(ctx context.Context, db postgresMediaTx, id uuid.UUID) (bool, error) {
	if q == erasedQueue {
		personal, err := erasedAsPersonal(ctx, db, id)
		return !personal, err
	}
	return mediaReferenced(ctx, db, id)
}

// purgeOutcome is how a purge of one Media ended.
type purgeOutcome int

const (
	// purgeSkipped: the queue may not start on the Media now (not
	// claimable, purged already, or its claim went meanwhile).
	purgeSkipped purgeOutcome = iota
	// purgeHeldBack: the queue's check leaves it.
	purgeHeldBack
	// purgeClaimed: the durable claim is taken (now or before); the purge
	// goes on. Only the claim answers it.
	purgeClaimed
	// purgeDone: its objects are deleted and the purge recorded.
	purgeDone
)

func (s *PostgresStore) PurgeBlobIfUnreferenced(ctx context.Context, id uuid.UUID, purgedAt time.Time, purge func(string) error) (bool, error) {
	return s.purgeBlob(ctx, id, purgedAt, archivedQueue, purge)
}

// PurgeExpiredBlobIfUnattached purges the blob of a Media past its expiry
// the way PurgeBlobIfUnreferenced purges an archived one, and archives the
// Media as its blob goes.
func (s *PostgresStore) PurgeExpiredBlobIfUnattached(ctx context.Context, id uuid.UUID, now time.Time, purge func(string) error) (bool, error) {
	return s.purgeBlob(ctx, id, now, expiredQueue, purge)
}

func (s *PostgresStore) purgeBlob(ctx context.Context, id uuid.UUID, purgedAt time.Time, queue purgeQueue, purge func(string) error) (bool, error) {
	outcome, err := s.purge(ctx, id, purgedAt, queue, purge)
	return outcome == purgeDone, err
}

// purge is the two-phase purge: a durable claim after the locked check of
// its queue (queue.holdsBack), the idempotent object deletion, then the
// record.
//
// Only the claim takes locks, for the moment its check takes. The deletion
// waits on object storage, so it runs with no lock, transaction or
// connection held: slow storage never holds up a write to an Event, a User
// or any other record that can use a Media. What keeps the Media safe
// meanwhile is the claim itself:
//
//   - nothing can start using it: the current-media triggers refuse a new
//     link to a claimed Media, and the claim waited for every link that was
//     being written before it;
//   - it cannot be restored, moved to another key or given new sizes;
//   - no purge lets a claim go, its own or another's: an object may be half
//     deleted behind it. A claimed Media ends only purged.
//
// So a purge cut short at any point is finished by a later one, and two at
// once delete the same objects and record them once.
func (s *PostgresStore) purge(ctx context.Context, id uuid.UUID, purgedAt time.Time, queue purgeQueue, purge func(string) error) (purgeOutcome, error) {
	claim, err := s.claimBlobPurge(ctx, id, purgedAt, queue)
	if err != nil || claim != purgeClaimed {
		return claim, err
	}
	var key string
	err = s.pool.QueryRow(ctx, `SELECT file_url FROM media
		WHERE id = $1 AND blob_purge_started_at IS NOT NULL AND blob_purged_at IS NULL`, id).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return purgeSkipped, nil
	}
	if err != nil {
		return purgeSkipped, err
	}
	// A claim this queue would not have taken (account erasure's, on an
	// Answer file a response still holds) is left to whoever took it.
	held, err := queue.holdsBack(ctx, s.pool, id)
	if err != nil {
		return purgeSkipped, err
	}
	if held {
		return purgeHeldBack, nil
	}
	if err := purgeMediaObjects(id, key, purge); err != nil {
		return purgeSkipped, err
	}
	return s.recordBlobPurged(ctx, id, purgedAt, queue)
}

// recordBlobPurged records a claimed Media's objects deleted: purgeDone, or
// purgeSkipped when another purge recorded it first.
func (s *PostgresStore) recordBlobPurged(ctx context.Context, id uuid.UUID, purgedAt time.Time, queue purgeQueue) (purgeOutcome, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return purgeSkipped, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE media
		SET blob_purged_at = $2, blob_purge_checked_at = $2, updated_at = $2, deleted_at = COALESCE(deleted_at, $2)
		WHERE id = $1 AND blob_purged_at IS NULL`, id, purgedAt)
	if err != nil {
		return purgeSkipped, err
	}
	if tag.RowsAffected() == 0 {
		return purgeSkipped, nil
	}
	// Account erasure's record of the Media goes with its purge, so the
	// request never holds the id of a Media already gone.
	if queue == erasedQueue {
		if err := forgetErased(ctx, tx, id); err != nil {
			return purgeSkipped, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return purgeSkipped, err
	}
	return purgeDone, nil
}

type postgresMediaTx interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

const (
	// mediaLockTimeout is how long a purge's claim waits for one lock.
	mediaLockTimeout = "2s"
	lockNotAvailable = "55P03"
)

// ErrMediaReferencesBusy is a purge that gave up its claim because a write
// that can link a Media went on too long. Nothing was claimed or deleted.
var ErrMediaReferencesBusy = errors.New("media: a write that can link a media is taking too long, purge skipped")

// lockMediaReferenceWriters waits for every link being written and holds off
// new ones until the transaction ends. Writes to these tables wait
// meanwhile, behind this one while it waits itself, so nothing slow may run
// under it and it waits for each table no longer than mediaLockTimeout:
// then the error is ErrMediaReferencesBusy.
func lockMediaReferenceWriters(ctx context.Context, tx postgresMediaTx) error {
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '`+mediaLockTimeout+`'`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `LOCK TABLE events, event_images, event_files, event_videos, event_ticket_images, users, certificate_templates, certificate_template_versions, certificate_fonts, team_task_submission_files, problem_report_images, team_resources, competition_submission_files, competition_metric_keys, competition_predictions, media_attachments IN SHARE MODE`)
	var database *pgconn.PgError
	if errors.As(err, &database) && database.Code == lockNotAvailable {
		return fmt.Errorf("%w: %w", ErrMediaReferencesBusy, err)
	}
	return err
}

// mediaReferenced reports whether anything still uses the Media: a Media
// attachment, or one of core's own links. The links are checked directly
// too, as a safety net, until the legacy backfill
// has proven every link has its Media attachment: a Media is unused only when
// both say so.
func mediaReferenced(ctx context.Context, tx postgresMediaTx, id uuid.UUID) (bool, error) {
	var referenced bool
	err := tx.QueryRow(ctx, `SELECT `+referencedSQL("$1"), id).Scan(&referenced)
	return referenced, err
}

// referencedSQL is mediaReferenced as an SQL condition on the Media id names
// (a parameter or a column).
func referencedSQL(id string) string {
	return `EXISTS (
		SELECT 1 FROM media_attachments WHERE media_id = ` + id + `
		UNION ALL ` + coreLinksSQL(id) + `
	)`
}

// coreLinkSources are core's own links as their records hold them: the
// hard-coded list the purge and the legacy report read beside the Media
// attachments, as a safety net. Migration 20260926120000 wrote the first
// Media attachments from the same list and its triggers keep them in step
// (its copy stays as written: migrations are frozen); an Event's files and
// videos came later, with their own triggers (20260928160000), and so did
// their posters (20260929140000), frames (20260929160000), an Event's map
// (20261122160000), a certificate font's file (20261127183000) and a team
// task submission's files (20261202120000), report images (20261219170000),
// a Team resource's file (20261223150000), a Competition submission's files
// (20261226100000) and a Stage's answer key and files of predictions
// (20261228210000).
var coreLinkSources = []struct {
	table     string
	ownerType string
	role      Role
	owner     string
	// media names the column that holds the Media id, or the certificate
	// layout with it; manifest a published version's asset manifest.
	media, manifest string
	layout          bool
}{
	{table: "events", ownerType: "event", role: RoleEventCover, owner: "id", media: "cover_image_id"},
	{table: "event_images", ownerType: "event", role: RoleEventGallery, owner: "event_id", media: "media_id"},
	{table: "event_files", ownerType: "event", role: RoleEventFile, owner: "event_id", media: "media_id"},
	{table: "event_videos", ownerType: "event", role: RoleEventVideo, owner: "event_id", media: "media_id"},
	{table: "event_videos", ownerType: "event", role: RoleEventVideoPoster, owner: "event_id", media: "poster_media_id"},
	{table: "event_videos", ownerType: "event", role: RoleEventVideoFrame, owner: "event_id", media: "frame_media_id"},
	{table: "events", ownerType: "event", role: RoleEventMap, owner: "id", media: "map_media_id"},
	{table: "event_ticket_images", ownerType: "event", role: RoleEventTicketImage, owner: "event_id", media: "media_id"},
	{table: "users", ownerType: "user", role: RoleProfilePicture, owner: "id", media: "profile_picture_id"},
	{table: "certificate_templates", ownerType: "certificate_template", role: RoleCertificateAsset, owner: "id", media: "draft_layout", layout: true},
	{table: "certificate_template_versions", ownerType: "certificate_template_version", role: RoleCertificateAsset, owner: "id", media: "layout", manifest: "asset_manifest", layout: true},
	{table: "certificate_fonts", ownerType: "certificate_font", role: RoleCertificateFont, owner: "id", media: "media_id"},
	{table: "team_task_submission_files", ownerType: "team_task_submission", role: RoleTeamSubmission, owner: "submission_id", media: "media_id"},
	{table: "team_resources", ownerType: "team_resource", role: RoleTeamResource, owner: "id", media: "media_id"},
	{table: "problem_report_images", ownerType: "problem_report", role: RoleProblemReportImage, owner: "report_id", media: "media_id"},
	{table: "competition_submission_files", ownerType: "competition_submission", role: RoleCompetitionSubmission, owner: "version_id", media: "media_id"},
	{table: "competition_metric_keys", ownerType: "competition_answer_key", role: RoleCompetitionAnswerKey, owner: "stage_id", media: "media_id"},
	{table: "competition_predictions", ownerType: "competition_prediction", role: RoleCompetitionPrediction, owner: "id", media: "media_id"},
}

// coreLinksSQL selects a row for each of core's own links to the Media id
// names (a parameter or a column).
func coreLinksSQL(id string) string {
	selects := make([]string, 0, len(coreLinkSources))
	for _, source := range coreLinkSources {
		match := source.media + ` = ` + id
		if source.layout {
			manifest := "NULL"
			if source.manifest != "" {
				manifest = source.manifest
			}
			match = id + ` = ANY (certificate_layout_media_ids(` + source.media + `, ` + manifest + `))`
		}
		selects = append(selects, `SELECT 1 FROM `+source.table+` WHERE `+match)
	}
	return strings.Join(selects, "\n\t\tUNION ALL ")
}

// coreLinkRowsSQL selects each of core's own links as (owner_type, role,
// owner_id, media_id), read as the Media attachment migration read them.
func coreLinkRowsSQL() string {
	selects := make([]string, 0, len(coreLinkSources))
	for _, source := range coreLinkSources {
		manifest := "NULL::TEXT"
		if source.manifest != "" {
			manifest = `'` + source.manifest + `'`
		}
		selects = append(selects, `SELECT '`+source.ownerType+`', '`+string(source.role)+`', to_jsonb(owner), '`+source.owner+`', '`+source.media+`', `+manifest+` FROM `+source.table+` owner`)
	}
	return `SELECT source.owner_type, source.role, link.owner_id, link.media_id
		FROM (` + strings.Join(selects, "\n\t\tUNION ALL ") + `) source (owner_type, role, record, owner_column, media_column, manifest_column)
		CROSS JOIN LATERAL core_media_links(source.record, source.owner_column, source.media_column, source.manifest_column) link`
}

// claimBlobPurge takes the durable claim: purgeClaimed when the purge may go
// on (claimed now or before), purgeHeldBack when the queue's check leaves the
// Media, purgeSkipped when the queue may not start on it.
func (s *PostgresStore) claimBlobPurge(ctx context.Context, id uuid.UUID, claimedAt time.Time, queue purgeQueue) (purgeOutcome, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return purgeSkipped, err
	}
	defer tx.Rollback(ctx)
	if err := lockMediaReferenceWriters(ctx, tx); err != nil {
		return purgeSkipped, err
	}
	var startedAt, purgedAt *time.Time
	var archived, expired, claimed bool
	err = tx.QueryRow(ctx, `SELECT blob_purge_started_at, blob_purged_at, deleted_at IS NOT NULL, COALESCE(`+expiredSQL+`, false),
			COALESCE(scan_claimed_until > $1, false) OR COALESCE(video_faststart_claimed_until > $1, false)
		FROM media WHERE id = $2 FOR UPDATE`, claimedAt, id).Scan(&startedAt, &purgedAt, &archived, &expired, &claimed)
	if errors.Is(err, pgx.ErrNoRows) || purgedAt != nil {
		return purgeSkipped, nil
	}
	if err != nil {
		return purgeSkipped, err
	}
	if startedAt != nil && queue == erasedQueue {
		// Another purge's claim (the archive or expiry purge) is left as it
		// is: it guards an object that may be half deleted. The erasure goes
		// on only with the person's own; club content is held back.
		held, err := queue.holdsBack(ctx, tx, id)
		if err != nil || held {
			return purgeHeldBack, err
		}
	}
	if startedAt != nil {
		if _, err := tx.Exec(ctx, `UPDATE media SET blob_purge_checked_at = $2 WHERE id = $1`, id, claimedAt); err != nil {
			return purgeSkipped, err
		}
	} else {
		if !queue.claimable(archived, expired) {
			return purgeSkipped, nil
		}
		held, err := queue.holdsBack(ctx, tx, id)
		if err != nil {
			return purgeSkipped, err
		}
		// The archive and expiry purges wait while a scan's or a faststart
		// rewrite's claim is live: a copy either makes cannot then land
		// after the purge. Account erasure does not wait.
		held = held || (claimed && queue != erasedQueue)
		if held {
			if _, err := tx.Exec(ctx, `UPDATE media SET blob_purge_checked_at = $2 WHERE id = $1`, id, claimedAt); err != nil {
				return purgeSkipped, err
			}
			if err := tx.Commit(ctx); err != nil {
				return purgeSkipped, err
			}
			return purgeHeldBack, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE media SET blob_purge_started_at = $2, blob_purge_checked_at = $2 WHERE id = $1`, id, claimedAt); err != nil {
			return purgeSkipped, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return purgeSkipped, err
	}
	return purgeClaimed, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMedia(row rowScanner) (Media, error) {
	var m Media
	var created, updated time.Time
	var width, height *int
	var sizeObjects []byte
	var algorithm, wrappedKey, scanResult *string
	var keyVersion *int
	err := row.Scan(&m.ID, &m.Name, &m.Type, &m.Key, &m.Size, &m.UploadedBy, &m.Kind, &m.CoverColors, &m.CoverColorsComputed, &m.DeletedAt, &m.DeletedBy, &m.BlobPurgeStartedAt, &m.BlobPurgedAt, &m.BlobPurgeCheckedAt, &created, &updated, &m.ServingPolicyApplied, &m.Purpose, &m.Status, &m.ExpiresAt, &m.DetachExpiryHeld, &width, &height, &sizeObjects,
		&m.Visibility, &algorithm, &wrappedKey, &keyVersion, &scanResult)
	if err != nil {
		return m, err
	}
	if scanResult != nil {
		m.ScanResult = ScanResult(*scanResult)
	}
	if algorithm != nil && wrappedKey != nil && keyVersion != nil {
		m.Encryption = &Encryption{Algorithm: *algorithm, WrappedKey: *wrappedKey, KeyVersion: *keyVersion}
	}
	if m.CoverColors == nil {
		m.CoverColors = []string{}
	}
	if width != nil && height != nil {
		m.Width, m.Height = *width, *height
	}
	if sizeObjects != nil {
		if err := json.Unmarshal(sizeObjects, &m.SizeObjects); err != nil {
			return m, fmt.Errorf("media %s size objects: %w", m.ID, err)
		}
		if m.SizeObjects == nil {
			m.SizeObjects = map[string]SizeObject{}
		}
	}
	m.CreatedAt = created
	m.UpdatedAt = updated
	return m, nil
}

// sizeObjectsColumn is how SizeObjects is written: NULL while the sizes are
// not made, a JSON object once they are.
func sizeObjectsColumn(objects map[string]SizeObject) (*string, error) {
	if objects == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(objects)
	if err != nil {
		return nil, err
	}
	column := string(encoded)
	return &column, nil
}

func positiveOrNil(n int) *int {
	if n <= 0 {
		return nil
	}
	return &n
}

func (s *PostgresStore) ListPendingImageSizes(ctx context.Context, purposes []string, after uuid.UUID, limit int) ([]Media, error) {
	if limit <= 0 {
		limit = 25
	}
	// The conditions repeat media_size_objects_pending_idx's predicate
	// literally, so the planner can use the partial index.
	rows, err := s.pool.Query(ctx, `SELECT `+mediaCols+` FROM media
		WHERE size_objects IS NULL AND kind = 'IMAGE' AND deleted_at IS NULL
		  AND blob_purge_started_at IS NULL AND blob_purged_at IS NULL
		  AND purpose = ANY($1) AND id > $2
		ORDER BY id LIMIT $3`, purposes, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Media, 0)
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SetImageSizes(ctx context.Context, id uuid.UUID, size ImageSize, objects map[string]SizeObject) error {
	column, err := sizeObjectsColumn(objects)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE media SET width = $2, height = $3, size_objects = $4::jsonb
		WHERE id = $1 AND blob_purge_started_at IS NULL AND blob_purged_at IS NULL`,
		id, positiveOrNil(size.Width), positiveOrNil(size.Height), column)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		m, err := s.GetIncludingDeleted(ctx, id)
		if err != nil {
			return err
		}
		if m.BlobPurgedAt != nil {
			return ErrPurged
		}
		return ErrPurgeInProgress
	}
	return nil
}
