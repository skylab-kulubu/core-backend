package problemreport

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// Both attaching and reading require a clean, private screenshot that is
// still available. The upload service checks the bytes before storage.
const reportImage = `m.purpose='problem_report_image' AND m.visibility='private'
 AND m.kind='IMAGE' AND m.file_type IN ('image/jpeg','image/png') AND m.scan_result='clean'
 AND m.serving_policy_applied AND m.file_size BETWEEN 1 AND 10485760
 AND m.width BETWEEN 1 AND 2560 AND m.height BETWEEN 1 AND 2560
 AND m.file_url LIKE 'private/images/_%' AND m.encryption_algorithm='aes-256-gcm-chunked-v1'
 AND m.wrapped_data_key<>'' AND m.key_version>0
 AND m.deleted_at IS NULL AND m.blob_purge_started_at IS NULL AND m.blob_purged_at IS NULL`

const readableImages = `ARRAY(
 SELECT i.media_id FROM problem_report_images i
 JOIN media m ON m.id=i.media_id
 JOIN media_attachments a ON a.media_id=i.media_id
 WHERE i.report_id=r.id AND r.app='` + media.ProblemReportImageApp + `' AND m.uploaded_by=r.reporter_id
 AND a.owner_service='core' AND a.owner_type='problem_report' AND a.owner_id=r.id::text
 AND a.role='problem_report_image' AND m.status='attached' AND m.expires_at IS NULL
 AND ` + reportImage + ` ORDER BY i.position)`

// Recheck the exact scope used for authorization in the same statement
// that reads the images. The reference alone never grants access.
func (s *PostgresStore) reportImages(ctx context.Context, id uuid.UUID, ref reportRef) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT `+readableImages+` FROM problem_reports r
 WHERE r.id=$1 AND r.app=$2 AND r.team_group_id=$3 AND r.reporter_id=$4 AND `+visibleReport,
		id, ref.app, ref.team, ref.reporter).Scan(&ids)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	return ids, nil
}

// A missing upload is indistinguishable from one owned by another person,
// of another purpose, already attached, expired or still being scanned.
func invalidImages() error {
	return &InvalidError{Fields: []string{"mediaIds"}}
}

func lockPendingImages(ctx context.Context, tx pgx.Tx, reporter uuid.UUID, ids []uuid.UUID) error {
	// Take the link tables before media rows, as in the lifecycle sweeps.
	// Sorting here must not change the caller's chosen display order.
	if _, err := tx.Exec(ctx, `LOCK TABLE problem_report_images, media_attachments IN ROW EXCLUSIVE MODE`); err != nil {
		return ErrUnavailable
	}
	// Lock only the reporter's own rows: another person's upload is refused
	// below without waiting on, or holding up, whoever is using it.
	tag, err := tx.Exec(ctx, `SELECT m.id FROM media m WHERE m.id=ANY($1::uuid[]) AND m.uploaded_by=$2
 ORDER BY m.id FOR UPDATE OF m`, ids, reporter)
	if err != nil {
		return ErrUnavailable
	}
	if tag.RowsAffected() != int64(len(ids)) {
		return invalidImages()
	}
	// This separate READ COMMITTED statement sees any attachments made
	// while we waited, and checks expiry against the clock after the wait.
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM media m
 WHERE m.id=ANY($1::uuid[]) AND m.uploaded_by=$2 AND m.status='pending'
 AND m.expires_at>clock_timestamp() AND `+reportImage+`
 AND NOT EXISTS (SELECT 1 FROM media_attachments a WHERE a.media_id=m.id)
 AND NOT EXISTS (SELECT 1 FROM problem_report_images i WHERE i.media_id=m.id)`, ids, reporter).Scan(&n); err != nil {
		return ErrUnavailable
	}
	if n != len(ids) {
		return invalidImages()
	}
	return nil
}

func attachImages(ctx context.Context, tx pgx.Tx, report uuid.UUID, ids []uuid.UUID) error {
	tag, err := tx.Exec(ctx, `INSERT INTO problem_report_images (report_id, media_id, position)
 SELECT $1, media_id, ord-1 FROM unnest($2::uuid[]) WITH ORDINALITY AS requested(media_id, ord)`, report, ids)
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			switch pg.ConstraintName {
			case "problem_report_images_media_id_key", "problem_report_images_media_id_fkey", "problem_report_images_position_check",
				"problem_report_image_invalid", "media_attachment_purpose_fits":
				return invalidImages()
			}
		}
		return ErrUnavailable
	}
	if tag.RowsAffected() != int64(len(ids)) {
		return ErrUnavailable
	}
	return nil
}
