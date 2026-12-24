package certificate

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

type PostgresStore struct {
	pool        *pgxpool.Pool
	tellRevoked bool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

const certCols = `id, event_id, ticket_id, owner_id, serial, recipient_name, recipient_email, event_name, owner_team, verify_url, template_version_id, template_source, pdf_key, pdf_sha256, batch_id, job_id, revoked_at, issued_at, attended_count, counted_total, program_minutes, co_organizer_teams, competition_id, competition_result_id, award_id, award_title, award_rank, competition_name, team_name`

// certScan reads certCols into a Certificate: the attendance snapshot's
// three columns are NULL together for a certificate issued before core kept
// it (the table's check).
type certScan struct {
	c                        Certificate
	attended, total, minutes *int
	award                    awardScan
}

func (r *certScan) dest(extra ...any) []any {
	c := &r.c
	return append(append([]any{
		&c.ID, &c.EventID, &c.TicketID, &c.OwnerID, &c.Serial, &c.RecipientName, &c.RecipientEmail,
		&c.EventName, &c.OwnerTeam, &c.VerifyURL, &c.TemplateVersionID, &c.TemplateSource,
		&c.PDFKey, &c.PDFSHA256, &c.BatchID, &c.JobID, &c.RevokedAt, &c.IssuedAt,
		&r.attended, &r.total, &r.minutes, &c.CoOrganizerTeams,
	}, r.award.dest()...), extra...)
}

func (r *certScan) cert() Certificate {
	c := r.c
	c.Attendance = nil
	if r.attended != nil && r.total != nil && r.minutes != nil {
		c.Attendance = &AttendanceSnapshot{Attended: *r.attended, CountedTotal: *r.total, ProgramMinutes: *r.minutes}
	}
	c.Award = r.award.award()
	return c
}

// snapshotArgs are the snapshot's three column values, NULL without one.
func snapshotArgs(a *AttendanceSnapshot) (attended, total, minutes *int) {
	if a == nil {
		return nil, nil, nil
	}
	return &a.Attended, &a.CountedTotal, &a.ProgramMinutes
}

// insertCertSQL writes a certificate with its PDF and attendance snapshot.
const insertCertSQL = `
		INSERT INTO certificates (
			id, event_id, ticket_id, owner_id, serial, recipient_name, recipient_email,
			event_name, owner_team, verify_url, template_version_id, template_source,
			pdf_key, pdf_sha256, batch_id, job_id, pdf, issued_at,
			attended_count, counted_total, program_minutes, co_organizer_teams,
			competition_id, competition_result_id, award_id, award_title, award_rank, competition_name, team_name, kind
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,now(),$18,$19,$20,$21,
			$22,$23,$24,$25,$26,$27,$28,CASE WHEN $24::uuid IS NULL THEN 'participation' ELSE 'award' END)
		RETURNING ` + certCols

func insertCertArgs(c Certificate, pdf []byte) []any {
	attended, total, minutes := snapshotArgs(c.Attendance)
	return append([]any{
		c.ID, c.EventID, c.TicketID, c.OwnerID, c.Serial, c.RecipientName, c.RecipientEmail,
		c.EventName, c.OwnerTeam, c.VerifyURL, c.TemplateVersionID, c.TemplateSource,
		c.PDFKey, c.PDFSHA256, c.BatchID, c.JobID, pdf, attended, total, minutes, c.CoOrganizerTeams,
	}, awardArgs(c.Award)...)
}

func (s *PostgresStore) Create(ctx context.Context, c Certificate, pdf []byte) (Certificate, error) {
	if c.ID == uuid.Nil {
		c.ID = uuid.New()
	}
	if c.TemplateSource == "" {
		c.TemplateSource = "legacy"
	}
	if pdf == nil {
		pdf = []byte{}
	}
	var row certScan
	err := s.pool.QueryRow(ctx, insertCertSQL, insertCertArgs(c, pdf)...).Scan(row.dest()...)
	if isUnique(err) {
		return Certificate{}, ErrConflict
	}
	if subjectlock.IsInactiveAccountReference(err) {
		return Certificate{}, ErrInvalid
	}
	if err != nil {
		return Certificate{}, err
	}
	return row.cert(), nil
}

// CreateWithMail writes c and its issued mail (m, for c) in one transaction:
// the certificate exists if and only if its mail is queued
// (docs/certificate-mail.md).
func (s *PostgresStore) CreateWithMail(ctx context.Context, c Certificate, pdf []byte, m Mail) (Certificate, error) {
	if c.ID == uuid.Nil {
		c.ID = uuid.New()
	}
	if c.TemplateSource == "" {
		c.TemplateSource = "legacy"
	}
	if pdf == nil {
		pdf = []byte{}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Certificate{}, err
	}
	defer tx.Rollback(ctx)
	var row certScan
	err = tx.QueryRow(ctx, insertCertSQL, insertCertArgs(c, pdf)...).Scan(row.dest()...)
	if isUnique(err) {
		return Certificate{}, ErrConflict
	}
	if subjectlock.IsInactiveAccountReference(err) {
		return Certificate{}, ErrInvalid
	}
	if err != nil {
		return Certificate{}, err
	}
	created := row.cert()
	if _, err := tx.Exec(ctx, `
		INSERT INTO certificate_mails (id, certificate_id, event_id, reason, requested_by, resend_scope)
		VALUES ($1, $2, $3, $4, $5, CASE WHEN $4 = 'resend' THEN 'one' END)
		ON CONFLICT DO NOTHING`, m.ID, created.ID, created.EventID, m.Reason, nullableUUIDPtr(m.RequestedBy)); err != nil {
		return Certificate{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Certificate{}, err
	}
	return created, nil
}

func (s *PostgresStore) Replace(ctx context.Context, previousSerial string, c Certificate, pdf []byte) (Certificate, error) {
	if c.ID == uuid.Nil {
		c.ID = uuid.New()
	}
	if c.TemplateSource == "" {
		c.TemplateSource = "legacy"
	}
	if pdf == nil {
		pdf = []byte{}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Certificate{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE certificates SET revoked_at=now()
		WHERE serial=$1 AND event_id=$2 AND ticket_id=$3 AND revoked_at IS NULL`,
		previousSerial, c.EventID, c.TicketID)
	if err != nil {
		return Certificate{}, err
	}
	if tag.RowsAffected() != 1 {
		return Certificate{}, ErrConflict
	}
	var row certScan
	err = tx.QueryRow(ctx, insertCertSQL, insertCertArgs(c, pdf)...).Scan(row.dest()...)
	if isUnique(err) {
		return Certificate{}, ErrConflict
	}
	if subjectlock.IsInactiveAccountReference(err) {
		return Certificate{}, ErrInvalid
	}
	if err != nil {
		return Certificate{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Certificate{}, err
	}
	return row.cert(), nil
}

func (s *PostgresStore) GetBySerial(ctx context.Context, serial string) (Certificate, []byte, error) {
	var row certScan
	var pdf []byte
	err := s.pool.QueryRow(ctx, `SELECT `+certCols+`, pdf FROM certificates WHERE serial = $1`, serial).Scan(row.dest(&pdf)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Certificate{}, nil, ErrNotFound
	}
	if err != nil {
		return Certificate{}, nil, err
	}
	return row.cert(), pdf, nil
}

func (s *PostgresStore) GetActive(ctx context.Context, eventID, ticketID uuid.UUID) (Certificate, error) {
	var row certScan
	err := s.pool.QueryRow(ctx, `
		SELECT `+certCols+` FROM certificates
		WHERE event_id = $1 AND ticket_id = $2 AND revoked_at IS NULL AND kind = 'participation'
	`, eventID, ticketID).Scan(row.dest()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Certificate{}, ErrNotFound
	}
	if err != nil {
		return Certificate{}, err
	}
	return row.cert(), nil
}

func (s *PostgresStore) ListByOwner(ctx context.Context, ownerID uuid.UUID) ([]Certificate, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+certCols+` FROM certificates WHERE owner_id = $1 ORDER BY issued_at DESC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCerts(rows)
}

func (s *PostgresStore) ListByEvent(ctx context.Context, eventID uuid.UUID) ([]Certificate, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+certCols+` FROM certificates WHERE event_id = $1 AND kind = 'participation' ORDER BY issued_at`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCerts(rows)
}

// RevocationNoticeDelay is how long the notice of a revocation waits: a
// certificate revoked to be issued anew is not told of
// (docs/record-notices.md).
const RevocationNoticeDelay = 10 * time.Minute

// NotifyRevocations sets whether a certificate's person is told that
// somebody else revoked it (docs/record-notices.md).
func (s *PostgresStore) NotifyRevocations(on bool) { s.tellRevoked = on }

// lockReplacements locks the jobs waiting to take certificate serial's place:
// its Award's for the same Ticket, or a participation certificate's reissue.
// The Competition's certificates come first (SyncAwards' lock, so none is
// queued meanwhile), and the jobs before the certificate, as a job that
// issues takes them.
func lockReplacements(ctx context.Context, tx pgx.Tx, serial string) ([]uuid.UUID, error) {
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM competition_certificates
		WHERE competition_id = (SELECT competition_id FROM certificates WHERE serial = $1) FOR UPDATE`, serial); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		SELECT j.id FROM certificates c
		JOIN certificate_jobs j ON j.event_id = c.event_id AND j.ticket_id = c.ticket_id AND j.status IN ('queued', 'running')
		JOIN certificate_batches b ON b.id = j.batch_id AND b.award_id IS NOT DISTINCT FROM c.award_id
		WHERE c.serial = $1 AND (b.award_id IS NOT NULL OR b.reason = 'reissue')
		ORDER BY j.id FOR UPDATE OF j`, serial)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// cancelJobs cancels the jobs and counts their batches again.
func cancelJobs(ctx context.Context, tx pgx.Tx, jobs []uuid.UUID) error {
	for _, id := range jobs {
		var batchID uuid.UUID
		if err := tx.QueryRow(ctx, `
			UPDATE certificate_jobs SET status = 'cancelled', lease_until = NULL, lease_token = NULL, completed_at = now()
			WHERE id = $1 RETURNING batch_id`, id).Scan(&batchID); err != nil {
			return err
		}
		if err := refreshBatch(ctx, tx, batchID); err != nil {
			return err
		}
	}
	return nil
}

func (s *PostgresStore) Revoke(ctx context.Context, serial string, by uuid.UUID) (Certificate, error) {
	var row certScan
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		waiting, err := lockReplacements(ctx, tx, serial)
		if err != nil {
			return err
		}
		var now bool
		if err := tx.QueryRow(ctx, `
			WITH was AS (
				SELECT id AS was_id, revoked_at IS NULL AS live FROM certificates WHERE serial = $1 FOR UPDATE
			)
			UPDATE certificates SET revoked_at = COALESCE(revoked_at, now())
			FROM was WHERE id = was_id
			RETURNING `+certCols+`, live`, serial,
		).Scan(row.dest(&now)...); err != nil {
			return err
		}
		if !now {
			return nil
		}
		// What waited to take its place does not come after the revocation; a
		// reissue asked for later does.
		if err := cancelJobs(ctx, tx, waiting); err != nil {
			return err
		}
		if !s.tellRevoked || row.c.OwnerID != nil && *row.c.OwnerID == by {
			return nil
		}
		_, err = mailoutbox.EnqueueAfter(ctx, tx, mailoutbox.KindCertificateRevoked, []uuid.UUID{row.c.ID}, RevocationNoticeDelay)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Certificate{}, ErrNotFound
	}
	if err != nil {
		return Certificate{}, err
	}
	return row.cert(), nil
}

type certRows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}

func scanCerts(rows certRows) ([]Certificate, error) {
	out := make([]Certificate, 0)
	for rows.Next() {
		var row certScan
		if err := rows.Scan(row.dest()...); err != nil {
			return nil, err
		}
		out = append(out, row.cert())
	}
	return out, rows.Err()
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}
