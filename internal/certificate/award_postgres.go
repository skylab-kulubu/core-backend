package certificate

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

var _ AwardStore = (*PostgresStore)(nil)

// awardScan reads awardCols: NULL together for a participation certificate
// (the table's check).
type awardScan struct {
	competition, result, id   *uuid.UUID
	title, competitionN, team *string
	rank                      *int
}

// awardCols are a certificate's Award columns, each under prefix ("c.").
func awardCols(prefix string) string {
	return prefix + strings.Join([]string{"competition_id", "competition_result_id", "award_id", "award_title", "award_rank", "competition_name", "team_name"}, ", "+prefix)
}

func (r *awardScan) dest() []any {
	return []any{&r.competition, &r.result, &r.id, &r.title, &r.rank, &r.competitionN, &r.team}
}

func (r *awardScan) award() *CertificateAward {
	if r.id == nil {
		return nil
	}
	return &CertificateAward{
		CompetitionID: *r.competition, ResultID: *r.result, AwardID: *r.id, Title: *r.title, Rank: *r.rank,
		CompetitionName: *r.competitionN, TeamName: *r.team,
	}
}

func awardArgs(a *CertificateAward) []any {
	if a == nil {
		return []any{nil, nil, nil, nil, nil, nil, nil}
	}
	return []any{a.CompetitionID, a.ResultID, a.AwardID, a.Title, a.Rank, a.CompetitionName, a.TeamName}
}

func (s *PostgresStore) AwardCompetition(ctx context.Context, id uuid.UUID) (AwardCompetition, error) {
	c := AwardCompetition{ID: id}
	err := s.pool.QueryRow(ctx, `
		SELECT c.event_id, c.name, c.status = 'cancelled',
			ARRAY(SELECT r.id FROM competition_results r WHERE r.competition_id = c.id ORDER BY r.version),
			(SELECT s.result_id FROM competition_certificates s WHERE s.competition_id = c.id)
		FROM competitions c WHERE c.id = $1 AND c.archived_at IS NULL`, id).
		Scan(&c.EventID, &c.Name, &c.Cancelled, &c.Results, &c.SyncedResult)
	if errors.Is(err, pgx.ErrNoRows) {
		return AwardCompetition{}, ErrNotFound
	}
	if err != nil {
		return AwardCompetition{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, title FROM competition_awards WHERE competition_id = $1 AND archived_at IS NULL ORDER BY position, created_at, id`, id)
	if err != nil {
		return AwardCompetition{}, err
	}
	c.Awards, err = pgx.CollectRows(rows, pgx.RowToStructByPos[AwardTitle])
	return c, err
}

func (s *PostgresStore) CompetitionOfAward(ctx context.Context, awardID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT competition_id FROM competition_awards WHERE id = $1`, awardID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	return id, err
}

func (s *PostgresStore) ResultAwards(ctx context.Context, resultID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT (a.award->>'id')::uuid
		FROM competition_result_rows w CROSS JOIN LATERAL jsonb_array_elements(w.awards) AS a(award)
		WHERE w.result_id = $1`, resultID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

type pgQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// queryGrants reads who a published version gives its Awards to: each
// Award's Entrants, and each Entrant's Tickets. awardID and ticketID, when
// not nil, narrow it. It is the one place an Entrant becomes Tickets: a
// team's members as the version was published, so who left the team since
// keeps the certificate and who joined gets none. An Entrant without
// published members, a person's own, is its one member.
func queryGrants(ctx context.Context, q pgQuerier, resultID uuid.UUID, awardID, ticketID *uuid.UUID) ([]AwardGrant, error) {
	rows, err := q.Query(ctx, `
		SELECT r.competition_id, r.id, (a.award->>'id')::uuid, a.award->>'title', w.rank, c.name, COALESCE(w.team_name, ''),
			t.id, h.name, t.status = 'active' AND h.name <> '' AND h.email <> ''
		FROM competition_results r
		JOIN competitions c ON c.id = r.competition_id
		JOIN competition_result_rows w ON w.result_id = r.id
		CROSS JOIN LATERAL jsonb_array_elements(w.awards) AS a(award)
		CROSS JOIN LATERAL (
			SELECT p.ticket_id FROM competition_result_members p WHERE p.result_id = w.result_id AND p.entrant_id = w.entrant_id
			UNION ALL
			SELECT m.ticket_id FROM competition_entrant_members m WHERE m.entrant_id = w.entrant_id
				AND NOT EXISTS (SELECT 1 FROM competition_result_members p WHERE p.result_id = w.result_id AND p.entrant_id = w.entrant_id)
		) member
		JOIN tickets t ON t.id = member.ticket_id
		LEFT JOIN users u ON u.id = t.owner_id
		CROSS JOIN LATERAL (
			SELECT CASE WHEN t.ticket_type = 'GUEST' THEN btrim(COALESCE(t.guest_first_name, '') || ' ' || COALESCE(t.guest_last_name, ''))
				ELSE btrim(COALESCE(u.first_name, '') || ' ' || COALESCE(u.last_name, '')) END AS name,
				CASE WHEN t.ticket_type = 'GUEST' THEN COALESCE(t.guest_email, '') ELSE COALESCE(u.email, '') END AS email
		) h
		WHERE r.id = $1 AND ($2::uuid IS NULL OR (a.award->>'id')::uuid = $2) AND ($3::uuid IS NULL OR t.id = $3)
		ORDER BY w.position, t.created_at, t.id`, resultID, awardID, ticketID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AwardGrant, error) {
		var g AwardGrant
		err := row.Scan(&g.CompetitionID, &g.ResultID, &g.AwardID, &g.Title, &g.Rank, &g.CompetitionName, &g.TeamName,
			&g.TicketID, &g.RecipientName, &g.Reachable)
		return g, err
	})
}

const latestResultSQL = `SELECT id FROM competition_results WHERE competition_id = $1 ORDER BY version DESC LIMIT 1`

func (s *PostgresStore) AwardGrant(ctx context.Context, resultID, awardID, ticketID uuid.UUID) (AwardGrant, bool, error) {
	grants, err := queryGrants(ctx, s.pool, resultID, &awardID, &ticketID)
	if err != nil {
		return AwardGrant{}, false, err
	}
	if len(grants) == 0 {
		return AwardGrant{}, false, ErrNotFound
	}
	var latest uuid.UUID
	if err := s.pool.QueryRow(ctx, latestResultSQL, grants[0].CompetitionID).Scan(&latest); err != nil {
		return AwardGrant{}, false, err
	}
	return grants[0], latest == resultID, nil
}

// awardKey names one certificate of the Competition: an Award and a Ticket.
type awardKey struct{ award, ticket uuid.UUID }

// issuedAward is the last certificate of an awardKey: the active one, else
// the one revoked last.
type issuedAward struct {
	awardKey
	id                 uuid.UUID
	title, team, name  string
	rank               int
	active, superseded bool
}

func (c issuedAward) changed(g AwardGrant) bool {
	return c.title != g.Title || c.rank != g.Rank || c.team != g.TeamName || c.name != g.RecipientName
}

func (s *PostgresStore) SyncAwards(ctx context.Context, sync AwardSync) (AwardIssue, error) {
	out := AwardIssue{Batches: []Batch{}}
	var batches []uuid.UUID
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The Competition's row is the lock: a second core copy waits here,
		// then finds the certificates and the jobs this one wrote.
		if _, err := tx.Exec(ctx, `INSERT INTO competition_certificates (competition_id, result_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			sync.CompetitionID, sync.ResultID); err != nil {
			return err
		}
		var standsOn, latest uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT result_id FROM competition_certificates WHERE competition_id = $1 FOR UPDATE`, sync.CompetitionID).Scan(&standsOn); err != nil {
			return err
		}
		if sync.Follow && standsOn == sync.ResultID {
			return nil
		}
		if err := tx.QueryRow(ctx, latestResultSQL, sync.CompetitionID).Scan(&latest); err != nil {
			return err
		}
		if latest != sync.ResultID {
			return conflict(CodeResultOutdated)
		}
		if _, err := tx.Exec(ctx, `UPDATE competition_certificates SET result_id = $2, updated_at = now() WHERE competition_id = $1`, sync.CompetitionID, latest); err != nil {
			return err
		}
		// The jobs first, as an issuing one takes its rows: job, certificate,
		// batch. One that is being written now is waited for and then found
		// among the certificates.
		touched, err := cancelAwardJobs(ctx, tx, sync.CompetitionID, latest)
		if err != nil {
			return err
		}
		if batches, err = reconcileAwards(ctx, tx, sync, &out); err != nil {
			return err
		}
		if !sync.Follow {
			// A failed mail of a certificate that stands goes again, but not
			// while its replacement waits: that one brings its own mail.
			tag, err := tx.Exec(ctx, `
				INSERT INTO certificate_mails (id, certificate_id, event_id, reason, requested_by, resend_scope)
				SELECT gen_random_uuid(), c.id, c.event_id, 'resend', $2, 'failed' FROM certificates c
				WHERE c.competition_id = $1 AND c.revoked_at IS NULL
				  AND (SELECT m.status FROM certificate_mails m WHERE m.event_id = c.event_id AND m.certificate_id = c.id ORDER BY m.created_at DESC, m.id DESC LIMIT 1) = 'failed'
				  AND NOT EXISTS (
					SELECT 1 FROM certificate_jobs j JOIN certificate_batches b ON b.id = j.batch_id
					WHERE b.award_id = c.award_id AND j.ticket_id = c.ticket_id AND j.status IN ('queued', 'running'))
				ON CONFLICT DO NOTHING`, sync.CompetitionID, nullableUUIDPtr(sync.RequestedBy))
			if err != nil {
				return err
			}
			out.MailsQueued = int(tag.RowsAffected())
		}
		for _, id := range touched {
			if err := refreshBatch(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if subjectlock.IsInactiveAccountReference(err) {
			return AwardIssue{}, ErrForbidden
		}
		return AwardIssue{}, err
	}
	for _, id := range batches {
		b, err := s.GetBatch(ctx, id)
		if err != nil {
			return AwardIssue{}, err
		}
		b.Jobs = nil
		out.Batches = append(out.Batches, b)
	}
	return out, nil
}

// cancelAwardJobs cancels the Competition's unfinished jobs of the versions
// before resultID and its failed ones of any, and returns their batches.
func cancelAwardJobs(ctx context.Context, tx pgx.Tx, competitionID, resultID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		WITH cancelled AS (
			UPDATE certificate_jobs j SET status = 'cancelled', lease_until = NULL, lease_token = NULL, completed_at = now()
			FROM certificate_batches b
			WHERE b.id = j.batch_id AND b.competition_id = $1
			  AND (j.status = 'failed' OR (j.status IN ('queued', 'running') AND b.competition_result_id <> $2))
			RETURNING j.batch_id
		)
		SELECT DISTINCT batch_id FROM cancelled ORDER BY batch_id`, competitionID, resultID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// reconcileAwards revokes what the version no longer gives and queues what
// it gives anew or otherwise, a batch for each Award, returning them.
func reconcileAwards(ctx context.Context, tx pgx.Tx, sync AwardSync, out *AwardIssue) ([]uuid.UUID, error) {
	grants, err := queryGrants(ctx, tx, sync.ResultID, nil, nil)
	if err != nil {
		return nil, err
	}
	// The jobs before the certificates: one that ends between the two reads
	// is found among the certificates, and not in neither.
	pending, err := pendingAwards(ctx, tx, sync.CompetitionID)
	if err != nil {
		return nil, err
	}
	issued, err := issuedAwards(ctx, tx, sync.CompetitionID)
	if err != nil {
		return nil, err
	}
	var order []uuid.UUID
	tickets := map[uuid.UUID][]uuid.UUID{}
	granted := map[awardKey]bool{}
	for _, g := range grants {
		key := awardKey{g.AwardID, g.TicketID}
		if granted[key] {
			continue
		}
		granted[key] = true
		last, had := issued[key]
		switch {
		case pending[key]:
			out.Pending++
		case had && last.active && (!g.Reachable || !last.changed(g)):
			out.Unchanged++
		case had && !last.active && !last.superseded:
			out.RevokedByHand++
		case !g.Reachable:
			out.WithoutRecipient++
		default:
			if len(tickets[g.AwardID]) == 0 {
				order = append(order, g.AwardID)
			}
			tickets[g.AwardID] = append(tickets[g.AwardID], g.TicketID)
			out.Queued++
		}
	}
	var gone []uuid.UUID
	for key, last := range issued {
		if last.active && !granted[key] {
			gone = append(gone, last.id)
		}
	}
	if len(gone) > 0 {
		tag, err := tx.Exec(ctx, `UPDATE certificates SET revoked_at = now(), superseded_by_result_id = $2 WHERE id = ANY($1) AND revoked_at IS NULL`, gone, sync.ResultID)
		if err != nil {
			return nil, err
		}
		out.Revoked = int(tag.RowsAffected())
	}
	batches := make([]uuid.UUID, 0, len(order))
	for _, awardID := range order {
		template, ok := sync.Templates[awardID]
		if !ok {
			return nil, ErrNotFound
		}
		b := Batch{
			ID: uuid.New(), EventID: sync.EventID, TemplateVersionID: template.VersionID, TemplateSource: template.Source,
			Reason: KindAward, RequestedBy: sync.RequestedBy, CompetitionID: &sync.CompetitionID, ResultID: &sync.ResultID, AwardID: &awardID,
		}
		if err := insertBatch(ctx, tx, &b, tickets[awardID]); err != nil {
			return nil, err
		}
		batches = append(batches, b.ID)
	}
	return batches, nil
}

func issuedAwards(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID) (map[awardKey]issuedAward, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (award_id, ticket_id) award_id, ticket_id, id, award_title, team_name, recipient_name, award_rank,
			revoked_at IS NULL, superseded_by_result_id IS NOT NULL
		FROM certificates WHERE competition_id = $1 AND kind = 'award'
		ORDER BY award_id, ticket_id, (revoked_at IS NULL) DESC, revoked_at DESC, issued_at DESC`, competitionID)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issuedAward, error) {
		var c issuedAward
		err := row.Scan(&c.award, &c.ticket, &c.id, &c.title, &c.team, &c.name, &c.rank, &c.active, &c.superseded)
		return c, err
	})
	if err != nil {
		return nil, err
	}
	out := make(map[awardKey]issuedAward, len(list))
	for _, c := range list {
		out[c.awardKey] = c
	}
	return out, nil
}

// pendingAwards are the Competition's Awards and Tickets with a job waiting.
func pendingAwards(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID) (map[awardKey]bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT b.award_id, j.ticket_id FROM certificate_jobs j JOIN certificate_batches b ON b.id = j.batch_id
		WHERE b.competition_id = $1 AND j.status IN ('queued', 'running')`, competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[awardKey]bool{}
	for rows.Next() {
		var key awardKey
		if err := rows.Scan(&key.award, &key.ticket); err != nil {
			return nil, err
		}
		out[key] = true
	}
	return out, rows.Err()
}

func (s *PostgresStore) ReissueAward(ctx context.Context, b Batch, ticketID uuid.UUID) (Batch, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// SyncAwards' lock.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM competition_certificates WHERE competition_id = $1 FOR UPDATE`, *b.CompetitionID); err != nil {
			return err
		}
		pending, err := pendingAwards(ctx, tx, *b.CompetitionID)
		if err != nil {
			return err
		}
		if pending[awardKey{*b.AwardID, ticketID}] {
			return ErrConflict
		}
		if err := unreplaced(ctx, tx, b); err != nil {
			return err
		}
		return insertBatch(ctx, tx, &b, []uuid.UUID{ticketID})
	})
	if err != nil {
		return Batch{}, err
	}
	return s.GetBatch(ctx, b.ID)
}

func (s *PostgresStore) AwardJobStands(ctx context.Context, job Job) (stands bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		stands, err = awardJobStands(ctx, tx, job)
		return err
	})
	return stands, err
}

// awardJobStands locks the job and its Competition, and cancels the job
// when no certificate is to come of it (AwardStore.AwardJobStands).
func awardJobStands(ctx context.Context, tx pgx.Tx, job Job) (bool, error) {
	var awardID uuid.UUID
	var reason string
	var cancelled, withEvent bool
	err := tx.QueryRow(ctx, `
		SELECT b.award_id, b.reason, c.status = 'cancelled', c.cancelled_with_event_at IS NOT NULL
		FROM certificate_jobs j
		JOIN certificate_batches b ON b.id = j.batch_id
		JOIN competitions c ON c.id = b.competition_id
		WHERE j.id = $1 AND j.status = 'running' AND j.lease_token = $2
		FOR UPDATE OF j FOR SHARE OF c`, job.ID, job.LeaseToken).Scan(&awardID, &reason, &cancelled, &withEvent)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrLeaseLost
	}
	if err != nil {
		return false, err
	}
	if cancelled && withEvent {
		// The Event may be brought back, and the Competition with it.
		return false, ErrLeaseLost
	}
	if !cancelled && reason != "reissue" {
		// FOR UPDATE waits for a revocation in flight and reads it.
		err := tx.QueryRow(ctx, `
			SELECT revoked_at IS NOT NULL AND superseded_by_result_id IS NULL FROM certificates
			WHERE award_id = $1 AND ticket_id = $2
			ORDER BY (revoked_at IS NULL) DESC, revoked_at DESC, issued_at DESC LIMIT 1 FOR UPDATE`, awardID, job.TicketID).Scan(&cancelled)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
	}
	if !cancelled {
		return true, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE certificate_jobs SET status = 'cancelled', lease_until = NULL, lease_token = NULL, completed_at = now() WHERE id = $1`, job.ID); err != nil {
		return false, err
	}
	return false, refreshBatch(ctx, tx, job.BatchID)
}

func (s *PostgresStore) IssueAward(ctx context.Context, job Job, c Certificate, pdf []byte, queueMail bool) error {
	if pdf == nil {
		pdf = []byte{}
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Again: the certificate took its time to print.
		if stands, err := awardJobStands(ctx, tx, job); err != nil || !stands {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE certificates SET revoked_at = now(),
				superseded_by_result_id = CASE WHEN competition_result_id <> $3 THEN $3 END
			WHERE award_id = $1 AND ticket_id = $2 AND revoked_at IS NULL`, c.Award.AwardID, c.TicketID, c.Award.ResultID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, insertCertSQL, insertCertArgs(c, pdf)...); err != nil {
			return err
		}
		if queueMail {
			if _, err := tx.Exec(ctx, `INSERT INTO certificate_mails (id, certificate_id, event_id, reason) VALUES (gen_random_uuid(), $1, $2, 'issued')`, c.ID, c.EventID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE certificate_jobs SET status = 'issued', certificate_id = $2, lease_until = NULL, lease_token = NULL, completed_at = now() WHERE id = $1`, job.ID, c.ID); err != nil {
			return err
		}
		return refreshBatch(ctx, tx, job.BatchID)
	})
	if isUnique(err) {
		return ErrConflict
	}
	if subjectlock.IsInactiveAccountReference(err) {
		return ErrInvalid
	}
	return err
}

func (s *PostgresStore) AwardCertificates(ctx context.Context, competitionID uuid.UUID) ([]Certificate, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+certCols+` FROM certificates WHERE competition_id = $1 AND kind = 'award' ORDER BY award_rank, recipient_name, issued_at DESC, id`, competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCerts(rows)
}

func (s *PostgresStore) AwardBatches(ctx context.Context, competitionID uuid.UUID) ([]Batch, error) {
	return s.listBatches(ctx, `competition_id = $1 AND award_id IS NOT NULL`, competitionID)
}

func (s *PostgresStore) AwardsBehind(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s.competition_id FROM competition_certificates s
		JOIN competitions c ON c.id = s.competition_id AND c.archived_at IS NULL AND c.status <> 'cancelled'
		JOIN events e ON e.id = c.event_id AND e.archived_at IS NULL AND e.status = 'published'
		WHERE EXISTS (
			SELECT 1 FROM competition_results r JOIN competition_results mine ON mine.id = s.result_id
			WHERE r.competition_id = s.competition_id AND r.version > mine.version)
		ORDER BY s.updated_at, s.competition_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

func (s *PostgresStore) HoldAwardMails(ctx context.Context, held bool) error {
	if held {
		_, err := s.pool.Exec(ctx, `
			UPDATE certificate_mails m SET error_code = $1, updated_at = now() FROM certificates c
			WHERE c.id = m.certificate_id AND c.kind = 'award' AND m.status = 'queued' AND m.error_code <> $1
			  AND (m.claimed_until IS NULL OR m.claimed_until < now())`, awardMailOff)
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE certificate_mails SET error_code = '', updated_at = now() WHERE status = 'queued' AND error_code = $1`, awardMailOff)
	return err
}
