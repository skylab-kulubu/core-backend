package certificate

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

const batchCols = `id,event_id,template_version_id,template_source,reason,status,requested_by,justification,total_count,queued_count,issued_count,failed_count,created_at,started_at,completed_at,competition_id,competition_result_id,award_id`
const jobCols = `id,batch_id,event_id,ticket_id,status,attempt_count,next_attempt_at,lease_until,error_code,certificate_id,created_at,started_at,completed_at`
const claimedJobCols = `j.id,j.batch_id,j.event_id,j.ticket_id,j.status,j.attempt_count,j.next_attempt_at,j.lease_until,j.error_code,j.certificate_id,j.created_at,j.started_at,j.completed_at`

func (s *PostgresStore) CreateBatch(ctx context.Context, b Batch, ticketIDs []uuid.UUID) (Batch, error) {
	if b.ID == uuid.Nil {
		b.ID = uuid.New()
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Batch{}, err
	}
	defer tx.Rollback(ctx)
	if b.Reason == "finalization" {
		// The state row's key (event_id) closes the attendance once: of a
		// manual and an automatic finalization racing, or of two replicas,
		// the second writes nothing and queues nothing.
		tag, err := tx.Exec(ctx, `
			INSERT INTO certificate_event_state (event_id,attendance_finalized_at,attendance_finalized_by,finalized_source)
			VALUES ($1,now(),$2,$3) ON CONFLICT (event_id) DO NOTHING`,
			b.EventID, nullableUUIDPtr(b.RequestedBy), finalizedSource(b))
		if err != nil {
			if subjectlock.IsInactiveAccountReference(err) {
				return Batch{}, ErrForbidden
			}
			return Batch{}, err
		}
		if tag.RowsAffected() == 0 {
			return Batch{}, ErrConflict
		}
	}
	if err := unreplaced(ctx, tx, b); err != nil {
		return Batch{}, err
	}
	if err := insertBatch(ctx, tx, &b, ticketIDs); err != nil {
		return Batch{}, err
	}
	if b.Reason == "finalization" && b.FinalizedSource == FinalizedAuto {
		// The publisher's mail is owed with the closing itself: it goes
		// if and only if this commits (docs/mail-outbox.md).
		if _, err := mailoutbox.Enqueue(ctx, tx, mailoutbox.KindCertificateAutoFinalized, b.ID); err != nil {
			return Batch{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Batch{}, err
	}
	return s.GetBatch(ctx, b.ID)
}

// unreplaced holds a reissue to b.Replaces: ErrConflict while another job
// waits for its Ticket (and Award), CodeReplaced once a later certificate was
// issued. The certificate's row is the lock: the second of two requests waits
// here and then finds the first one's job.
func unreplaced(ctx context.Context, tx pgx.Tx, b Batch) error {
	if b.Replaces == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM certificates WHERE id = $1 FOR UPDATE`, *b.Replaces); err != nil {
		return err
	}
	// The jobs before the certificates: one that ends between the two reads
	// is found among the certificates.
	var waits, replaced bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM certificates c
			JOIN certificate_jobs j ON j.event_id = c.event_id AND j.ticket_id = c.ticket_id AND j.status IN ('queued', 'running')
			JOIN certificate_batches w ON w.id = j.batch_id AND w.award_id IS NOT DISTINCT FROM c.award_id
			WHERE c.id = $1)`, *b.Replaces).Scan(&waits); err != nil {
		return err
	}
	if waits {
		return ErrConflict
	}
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM certificates c
			JOIN certificates later ON later.event_id = c.event_id AND later.ticket_id = c.ticket_id
				AND later.award_id IS NOT DISTINCT FROM c.award_id AND later.issued_at > c.issued_at
			WHERE c.id = $1)`, *b.Replaces).Scan(&replaced); err != nil {
		return err
	}
	if replaced {
		return conflict(CodeReplaced)
	}
	return nil
}

// insertBatch writes b, queued, with a job for each Ticket.
func insertBatch(ctx context.Context, tx pgx.Tx, b *Batch, ticketIDs []uuid.UUID) error {
	b.TotalCount = len(ticketIDs)
	b.QueuedCount = len(ticketIDs)
	status := "queued"
	if len(ticketIDs) == 0 {
		status = "completed"
	}
	err := tx.QueryRow(ctx, `
		INSERT INTO certificate_batches (id,event_id,template_version_id,template_source,reason,status,requested_by,total_count,queued_count,completed_at,justification,competition_id,competition_result_id,award_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8,CASE WHEN $8=0 THEN now() END,$9,$10,$11,$12) RETURNING `+batchCols,
		b.ID, b.EventID, b.TemplateVersionID, b.TemplateSource, b.Reason, status, b.RequestedBy, len(ticketIDs), b.Justification,
		b.CompetitionID, b.ResultID, b.AwardID).Scan(batchScan(b)...)
	if err != nil {
		if subjectlock.IsInactiveAccountReference(err) {
			return ErrForbidden
		}
		return err
	}
	if len(ticketIDs) > 0 {
		// One statement for every job, however many Tickets the batch has.
		jobIDs := make([]uuid.UUID, len(ticketIDs))
		for i := range jobIDs {
			jobIDs[i] = uuid.New()
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO certificate_jobs (id,batch_id,event_id,ticket_id)
			SELECT j.id, $1, $2, j.ticket_id FROM unnest($3::uuid[], $4::uuid[]) AS j(id, ticket_id)`,
			b.ID, b.EventID, jobIDs, ticketIDs); err != nil {
			return err
		}
	}
	return nil
}

func (s *PostgresStore) GetBatch(ctx context.Context, id uuid.UUID) (Batch, error) {
	var b Batch
	err := s.pool.QueryRow(ctx, `SELECT `+batchCols+` FROM certificate_batches WHERE id=$1`, id).Scan(batchScan(&b)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Batch{}, ErrNotFound
	}
	if err != nil {
		return Batch{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+jobCols+` FROM certificate_jobs WHERE batch_id=$1 ORDER BY created_at`, id)
	if err != nil {
		return Batch{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var j Job
		if err := rows.Scan(jobScan(&j)...); err != nil {
			return Batch{}, err
		}
		b.Jobs = append(b.Jobs, j)
	}
	return b, rows.Err()
}

func (s *PostgresStore) ListBatches(ctx context.Context, eventID uuid.UUID) ([]Batch, error) {
	return s.listBatches(ctx, `event_id=$1 AND award_id IS NULL`, eventID)
}

func (s *PostgresStore) listBatches(ctx context.Context, where string, id uuid.UUID) ([]Batch, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+batchCols+` FROM certificate_batches WHERE `+where+` ORDER BY created_at DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Batch, 0)
	for rows.Next() {
		var b Batch
		if err := rows.Scan(batchScan(&b)...); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ClaimJobs(ctx context.Context, limit int, lease time.Duration) ([]Job, error) {
	if limit <= 0 {
		limit = 10
	}
	if lease <= 0 {
		lease = 2 * time.Minute
	}
	// Each claim gets its own lease token: once the lease runs out and another
	// claim takes the job, the earlier holder can no longer finish it.
	leaseToken := uuid.New()
	// A cancelled Event's jobs wait, untouched, until its cancellation is
	// undone (ADR 0066).
	rows, err := s.pool.Query(ctx, `
		WITH picked AS (
			SELECT id FROM certificate_jobs
			WHERE ((status='queued' AND next_attempt_at<=now()) OR (status='running' AND lease_until<now()))
			  AND NOT EXISTS (
				SELECT 1 FROM events e WHERE e.id = certificate_jobs.event_id AND e.status = 'cancelled'
			  )
			ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT $1
		)
		UPDATE certificate_jobs j SET status='running',attempt_count=attempt_count+1,
			lease_until=now()+$2::interval,lease_token=$3,started_at=COALESCE(started_at,now()),error_code=''
		FROM picked WHERE j.id=picked.id RETURNING `+claimedJobCols+`,j.lease_token`, limit, lease.String(), leaseToken)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Job, 0)
	for rows.Next() {
		var j Job
		if err := rows.Scan(append(jobScan(&j), &j.LeaseToken)...); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	for _, j := range out {
		_, _ = s.pool.Exec(ctx, `UPDATE certificate_batches SET status='running',started_at=COALESCE(started_at,now()) WHERE id=$1 AND status='queued'`, j.BatchID)
	}
	return out, rows.Err()
}

func (s *PostgresStore) RenewJobLease(ctx context.Context, jobID, leaseToken uuid.UUID, lease time.Duration) error {
	if lease <= 0 {
		lease = 2 * time.Minute
	}
	tag, err := s.pool.Exec(ctx, `UPDATE certificate_jobs SET lease_until=now()+$3::interval WHERE id=$1 AND status='running' AND lease_token=$2`, jobID, leaseToken, lease.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

func (s *PostgresStore) CompleteJob(ctx context.Context, jobID, leaseToken, certificateID uuid.UUID) error {
	var batchID uuid.UUID
	err := s.pool.QueryRow(ctx, `UPDATE certificate_jobs SET status='issued',certificate_id=$3,lease_until=NULL,lease_token=NULL,completed_at=now() WHERE id=$1 AND status='running' AND lease_token=$2 RETURNING batch_id`, jobID, leaseToken, certificateID).Scan(&batchID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseLost
	}
	if err != nil {
		return err
	}
	return s.refreshBatch(ctx, batchID)
}

func (s *PostgresStore) FailJob(ctx context.Context, jobID, leaseToken uuid.UUID, errorCode string, retryAt time.Time, terminal bool) error {
	status := "queued"
	completed := false
	if terminal {
		status = "failed"
		completed = true
	}
	var batchID uuid.UUID
	err := s.pool.QueryRow(ctx, `UPDATE certificate_jobs SET status=$2,error_code=$3,next_attempt_at=$4,lease_until=NULL,lease_token=NULL,completed_at=CASE WHEN $5 THEN now() ELSE NULL END WHERE id=$1 AND status='running' AND lease_token=$6 RETURNING batch_id`, jobID, status, errorCode, retryAt, completed, leaseToken).Scan(&batchID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseLost
	}
	if err != nil {
		return err
	}
	return s.refreshBatch(ctx, batchID)
}

func (s *PostgresStore) RetryBatch(ctx context.Context, batchID uuid.UUID) error {
	var again bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// SyncAwards' lock, for an Award's batch: nothing else is queued or
		// revoked while the jobs are chosen.
		if _, err := tx.Exec(ctx, `
			SELECT 1 FROM competition_certificates
			WHERE competition_id = (SELECT competition_id FROM certificate_batches WHERE id = $1) FOR UPDATE`, batchID); err != nil {
			return err
		}
		// unreplaced's and Revoke's lock.
		if _, err := tx.Exec(ctx, `
			SELECT 1 FROM certificates WHERE id IN (
				SELECT c.id FROM certificates c JOIN certificate_jobs j ON j.event_id=c.event_id AND j.ticket_id=c.ticket_id
				JOIN certificate_batches b ON b.id=j.batch_id
				WHERE j.batch_id=$1 AND j.status='failed' AND c.award_id IS NOT DISTINCT FROM b.award_id)
			ORDER BY id FOR UPDATE`, batchID); err != nil {
			return err
		}
		// Nothing is to come of a job whose certificate a person revoked since,
		// nor of a reissue or an Award's job whose certificate another request
		// issued since: it would issue and mail a second one. They end here, so
		// that they are not counted as failed for good. Any other job finds the
		// certificate and ends with it.
		ended, err := tx.Exec(ctx, `
			UPDATE certificate_jobs j SET status='cancelled',lease_until=NULL,completed_at=now()
			FROM certificate_batches b
			WHERE j.batch_id=$1 AND b.id=j.batch_id AND j.status='failed' AND EXISTS (
				SELECT 1 FROM certificates c
				WHERE c.event_id=j.event_id AND c.ticket_id=j.ticket_id AND c.award_id IS NOT DISTINCT FROM b.award_id
				  AND ((b.award_id IS NOT NULL OR b.reason='reissue') AND c.issued_at>b.created_at AND c.job_id IS DISTINCT FROM j.id
					OR c.revoked_at>b.created_at AND c.superseded_by_result_id IS NULL AND NOT EXISTS (
						SELECT 1 FROM certificates a
						WHERE a.event_id=c.event_id AND a.ticket_id=c.ticket_id AND a.award_id IS NOT DISTINCT FROM c.award_id AND a.revoked_at IS NULL)))`, batchID)
		if err != nil {
			return err
		}
		// One whose replacement only waits stays failed: that one may fail too.
		tag, err := tx.Exec(ctx, `
			UPDATE certificate_jobs j SET status='queued',next_attempt_at=now(),lease_until=NULL,error_code='',completed_at=NULL
			FROM certificate_batches b
			WHERE j.batch_id=$1 AND b.id=j.batch_id AND j.status='failed'
			  AND (b.award_id IS NULL AND b.reason<>'reissue' OR NOT EXISTS (
				SELECT 1 FROM certificate_jobs o JOIN certificate_batches ob ON ob.id=o.batch_id
				WHERE o.event_id=j.event_id AND o.ticket_id=j.ticket_id AND o.status IN ('queued','running')
				  AND ob.award_id IS NOT DISTINCT FROM b.award_id))`, batchID)
		if err != nil {
			return err
		}
		again = tag.RowsAffected() > 0
		if !again && ended.RowsAffected() == 0 {
			return nil
		}
		return refreshBatch(ctx, tx, batchID)
	})
	if err != nil {
		return err
	}
	// The cancelled jobs stay so.
	if !again {
		return ErrConflict
	}
	return nil
}

func (s *PostgresStore) FinalizeAttendance(ctx context.Context, eventID, by uuid.UUID) (time.Time, error) {
	var finalized time.Time
	err := s.pool.QueryRow(ctx, `
		INSERT INTO certificate_event_state (event_id,attendance_finalized_at,attendance_finalized_by)
		VALUES ($1,now(),$2)
		ON CONFLICT (event_id) DO UPDATE SET attendance_finalized_at=EXCLUDED.attendance_finalized_at,attendance_finalized_by=EXCLUDED.attendance_finalized_by,updated_at=now()
		RETURNING attendance_finalized_at`, eventID, nullableUUID(by)).Scan(&finalized)
	if subjectlock.IsInactiveAccountReference(err) {
		return time.Time{}, ErrForbidden
	}
	return finalized, err
}

func (s *PostgresStore) AttendanceFinalizedAt(ctx context.Context, eventID uuid.UUID) (*time.Time, error) {
	var finalized time.Time
	err := s.pool.QueryRow(ctx, `SELECT attendance_finalized_at FROM certificate_event_state WHERE event_id=$1`, eventID).Scan(&finalized)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &finalized, err
}

func (s *PostgresStore) AttendanceFinalization(ctx context.Context, eventID uuid.UUID) (*Finalization, error) {
	var f Finalization
	err := s.pool.QueryRow(ctx, `SELECT attendance_finalized_at, attendance_finalized_by, finalized_source FROM certificate_event_state WHERE event_id=$1`, eventID).
		Scan(&f.At, &f.By, &f.Source)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (s *PostgresStore) JobCounts(ctx context.Context, eventID uuid.UUID) (queued, failed int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status IN ('queued','running')),count(*) FILTER (WHERE status='failed') FROM certificate_jobs WHERE event_id=$1 AND NOT EXISTS (SELECT 1 FROM certificate_batches b WHERE b.id=batch_id AND b.award_id IS NOT NULL)`, eventID).Scan(&queued, &failed)
	return
}

func (s *PostgresStore) refreshBatch(ctx context.Context, batchID uuid.UUID) error {
	return refreshBatch(ctx, s.pool, batchID)
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// refreshBatch counts the batch's jobs again. A cancelled job (a later
// published version took its place) is none of them.
func refreshBatch(ctx context.Context, q execer, batchID uuid.UUID) error {
	_, err := q.Exec(ctx, `
		UPDATE certificate_batches b SET
			queued_count=x.queued_count,issued_count=x.issued_count,failed_count=x.failed_count,
			status=CASE WHEN x.total_count=0 THEN 'cancelled' WHEN x.issued_count=x.total_count THEN 'completed' WHEN x.queued_count=0 AND x.failed_count=x.total_count THEN 'failed' WHEN x.queued_count=0 THEN 'partial' ELSE 'running' END,
			completed_at=CASE WHEN x.queued_count=0 THEN now() ELSE NULL END
		FROM (SELECT batch_id,count(*) FILTER (WHERE status<>'cancelled') AS total_count,count(*) FILTER (WHERE status IN ('queued','running')) AS queued_count,count(*) FILTER (WHERE status='issued') AS issued_count,count(*) FILTER (WHERE status='failed') AS failed_count FROM certificate_jobs WHERE batch_id=$1 GROUP BY batch_id) x
		WHERE b.id=x.batch_id`, batchID)
	return err
}

func batchScan(b *Batch) []any {
	return []any{&b.ID, &b.EventID, &b.TemplateVersionID, &b.TemplateSource, &b.Reason, &b.Status, &b.RequestedBy, &b.Justification, &b.TotalCount, &b.QueuedCount, &b.IssuedCount, &b.FailedCount, &b.CreatedAt, &b.StartedAt, &b.CompletedAt, &b.CompetitionID, &b.ResultID, &b.AwardID}
}

func jobScan(j *Job) []any {
	return []any{&j.ID, &j.BatchID, &j.EventID, &j.TicketID, &j.Status, &j.AttemptCount, &j.NextAttemptAt, &j.LeaseUntil, &j.ErrorCode, &j.CertificateID, &j.CreatedAt, &j.StartedAt, &j.CompletedAt}
}

func nullableUUID(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

func nullableUUIDPtr(id *uuid.UUID) any {
	if id == nil || *id == uuid.Nil {
		return nil
	}
	return *id
}

// finalizedSource is who a finalization batch closes the attendance as:
// FinalizedManual unless it says FinalizedAuto.
func finalizedSource(b Batch) string {
	if b.FinalizedSource == FinalizedAuto {
		return FinalizedAuto
	}
	return FinalizedManual
}
