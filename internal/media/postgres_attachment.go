package media

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

const attachmentCols = `id, media_id, owner_service, owner_type, owner_id, role, created_at`

func scanAttachment(row rowScanner) (Attachment, error) {
	var a Attachment
	err := row.Scan(&a.ID, &a.MediaID, &a.Owner.Service, &a.Owner.Type, &a.Owner.ID, &a.Role, &a.CreatedAt)
	return a, err
}

// Attach inserts the Media attachment; the database's triggers refuse a Media
// that is not current and make the Media attached. The same link again
// returns the row already there.
//
// A concurrent call may write the same link between the insert and the read
// that follows it, and a concurrent detach may remove it again before that
// read: the attach then tries again, so it answers the state after both
// rather than a missing row.
func (s *PostgresStore) Attach(ctx context.Context, a Attachment) (Attachment, bool, error) {
	for range 3 {
		created, err := scanAttachment(s.pool.QueryRow(ctx, `
			INSERT INTO media_attachments (media_id, owner_service, owner_type, owner_id, role)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT ON CONSTRAINT media_attachments_link_key DO NOTHING
			RETURNING `+attachmentCols, a.MediaID, a.Owner.Service, a.Owner.Type, a.Owner.ID, a.Role))
		if err == nil {
			return created, true, nil
		}
		if _, refused := DatabaseLinkRefusal(err); refused || isForeignKeyViolation(err) {
			// No such Media (the foreign key), or it is archived, its purge
			// started, or its purpose no longer fits the role
			// (require_current_attached_media).
			return Attachment{}, false, ErrNotLinkable
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Attachment{}, false, err
		}
		existing, err := s.FindAttachment(ctx, a)
		if !errors.Is(err, ErrNotFound) {
			return existing, false, err
		}
	}
	return Attachment{}, false, errors.New("media: the link kept being written and removed under the attach")
}

// AttachHeld locks the held Media's row before anything else, so that two
// attaches of one held Media queue instead of upgrading a shared lock into a
// deadlock, then gives it back legacy when its purpose does not fit the
// role, and inserts the Media attachment.
//
// A Detach of the same link can still deadlock with it: the Detach removed
// the link and its status trigger waits for the Media row this holds, while
// the insert waits for the removal. PostgreSQL fails one of the two; when it
// is this one, it is tried once more, which then runs after the Detach.
func (s *PostgresStore) AttachHeld(ctx context.Context, a Attachment) (Attachment, bool, string, error) {
	created, isNew, demotedFrom, err := s.attachHeld(ctx, a)
	if isDeadlock(err) {
		created, isNew, demotedFrom, err = s.attachHeld(ctx, a)
	}
	return created, isNew, demotedFrom, err
}

// isDeadlock reports PostgreSQL's deadlock_detected. Media attachments are
// written at read committed, so serialization failures do not occur.
func isDeadlock(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "40P01"
}

func (s *PostgresStore) attachHeld(ctx context.Context, a Attachment) (Attachment, bool, string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Attachment{}, false, "", err
	}
	defer tx.Rollback(ctx)
	var purpose string
	err = tx.QueryRow(ctx, `SELECT purpose FROM media WHERE id = $1 AND detach_expiry_held AND `+currentSQL+` FOR UPDATE`, a.MediaID).Scan(&purpose)
	if errors.Is(err, pgx.ErrNoRows) {
		return Attachment{}, false, "", ErrNotLinkable
	}
	if err != nil {
		return Attachment{}, false, "", err
	}
	demotedFrom := ""
	if !fits(a.Owner.Service, a.Role, purpose) {
		if _, err := tx.Exec(ctx, `UPDATE media SET purpose = 'legacy', updated_at = now() WHERE id = $1`, a.MediaID); err != nil {
			return Attachment{}, false, "", err
		}
		demotedFrom = purpose
	}
	created, err := scanAttachment(tx.QueryRow(ctx, `
		INSERT INTO media_attachments (media_id, owner_service, owner_type, owner_id, role)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT ON CONSTRAINT media_attachments_link_key DO NOTHING
		RETURNING `+attachmentCols, a.MediaID, a.Owner.Service, a.Owner.Type, a.Owner.ID, a.Role))
	if errors.Is(err, pgx.ErrNoRows) {
		// The same link is there already; nothing changes.
		existing, err := scanAttachment(tx.QueryRow(ctx, `SELECT `+attachmentCols+` FROM media_attachments
			WHERE media_id = $1 AND owner_service = $2 AND owner_type = $3 AND owner_id = $4 AND role = $5`,
			a.MediaID, a.Owner.Service, a.Owner.Type, a.Owner.ID, a.Role))
		return existing, false, "", err
	}
	if _, refused := DatabaseLinkRefusal(err); refused || isForeignKeyViolation(err) {
		return Attachment{}, false, "", ErrNotLinkable
	}
	if err != nil {
		return Attachment{}, false, "", err
	}
	return created, true, demotedFrom, tx.Commit(ctx)
}

func (s *PostgresStore) HeldBy(ctx context.Context, mediaID uuid.UUID, product authz.Product) (bool, error) {
	var held bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM media_attachments WHERE media_id = $1 AND owner_service = $2)`,
		mediaID, product).Scan(&held)
	return held, err
}

func (s *PostgresStore) FindAttachment(ctx context.Context, a Attachment) (Attachment, error) {
	existing, err := scanAttachment(s.pool.QueryRow(ctx, `SELECT `+attachmentCols+` FROM media_attachments
		WHERE media_id = $1 AND owner_service = $2 AND owner_type = $3 AND owner_id = $4 AND role = $5`,
		a.MediaID, a.Owner.Service, a.Owner.Type, a.Owner.ID, a.Role))
	if errors.Is(err, pgx.ErrNoRows) {
		return Attachment{}, ErrNotFound
	}
	return existing, err
}

func isForeignKeyViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23503"
}

// DatabaseLinkRefusal recognizes a link the database refused because the
// Media's purpose does not fit the role (require_current_attached_media,
// migration 20260926161000): the legacy backfill gave a legacy Media a
// purpose between the link's check and its write. A store returns it as the
// refusal the link check gives a Media that cannot be linked; retrying the
// link gets the ordinary purpose check. Any other error is not one.
func DatabaseLinkRefusal(err error) (*LinkRefusal, bool) {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23514" || pg.ConstraintName != "media_attachment_purpose_fits" {
		return nil, false
	}
	mediaID, role, _ := strings.Cut(pg.Detail, " ")
	id, parseErr := uuid.Parse(mediaID)
	if parseErr != nil {
		return nil, false
	}
	return &LinkRefusal{Err: ErrNotLinkable, MediaID: id, Role: Role(role)}, true
}

func (s *PostgresStore) GetAttachment(ctx context.Context, mediaID, attachmentID uuid.UUID) (Attachment, error) {
	a, err := scanAttachment(s.pool.QueryRow(ctx, `SELECT `+attachmentCols+` FROM media_attachments
		WHERE id = $1 AND media_id = $2`, attachmentID, mediaID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Attachment{}, ErrNotFound
	}
	return a, err
}

// attachedToSQL reads core's own Media attachments of owners ($3) of one type
// ($1) in one role ($2) through media_attachments_owner_idx, each with its
// Media.
const attachedToSQL = `SELECT ` + mediaCols + `, link.attachment_id, link.owner_id, link.linked_at
	FROM (
		SELECT a.id AS attachment_id, a.media_id AS linked_media, a.owner_id, a.created_at AS linked_at
		FROM media_attachments a
		WHERE a.owner_service = '` + string(authz.ProductCore) + `' AND a.owner_type = $1 AND a.role = $2 AND a.owner_id = ANY($3::text[])
	) link
	JOIN media ON media.id = link.linked_media
	ORDER BY link.owner_id, link.linked_at, link.attachment_id`

func (s *PostgresStore) AttachedTo(ctx context.Context, ownerType string, role Role, ownerIDs []string) ([]AttachedMedia, error) {
	if len(ownerIDs) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, attachedToSQL, ownerType, role, ownerIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttachedMedia
	for rows.Next() {
		link := Attachment{Owner: Owner{Service: authz.ProductCore, Type: ownerType}, Role: role}
		m, err := scanMedia(scanWith{rows, []any{&link.ID, &link.Owner.ID, &link.CreatedAt}})
		if err != nil {
			return nil, err
		}
		link.MediaID = m.ID
		out = append(out, AttachedMedia{Attachment: link, Media: m})
	}
	return out, rows.Err()
}

// Detach deletes the Media attachment; the database's status trigger detaches
// the Media when it was the last.
func (s *PostgresStore) Detach(ctx context.Context, mediaID, attachmentID uuid.UUID, service authz.Product) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM media_attachments WHERE id = $1 AND media_id = $2 AND owner_service = $3`,
		attachmentID, mediaID, service)
	return err
}
