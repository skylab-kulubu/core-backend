package news

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The publisher's jobs (news_publications, migration 20261205130000).

// The states of a job.
const (
	JobPending    = "pending"
	JobDone       = "done"
	JobSuperseded = "superseded"
	JobStopped    = "stopped"
)

// job is a news_publications row as the publisher reads it.
type job struct {
	Publication
	Seq           int64
	State         string
	Attempts      int
	NextAttemptAt time.Time
	FirstFailedAt *time.Time
	DataDigest    *string
	// Force: a re-apply asked since inscribed last answered (this job's,
	// or one it superseded): core's record is written whatever core last
	// wrote. Tried are the digests the News's jobs tried to write since
	// then: a record holding one is core's own write (an answer lost).
	Force bool
	Tried []string
}

const jobColumns = `id, news_id, op, reason, version_id, version_number, created_at, seq, state, attempts, next_attempt_at,
	first_failed_at, data_digest`

func scanJob(row pgx.Row) (job, error) {
	var j job
	err := row.Scan(&j.ID, &j.NewsID, &j.Op, &j.Reason, &j.VersionID, &j.VersionNumber, &j.At, &j.Seq, &j.State, &j.Attempts,
		&j.NextAttemptAt, &j.FirstFailedAt, &j.DataDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return job{}, ErrNotFound
	}
	j.At, j.NextAttemptAt = j.At.UTC(), j.NextAttemptAt.UTC()
	utc(&j.FirstFailedAt)
	return j, err
}

// claimJob takes the newest due job of the next News that has one, no
// other core publishing it (its News locked for the claim, SKIP LOCKED: a
// transition writing a newer job waits a moment, or this core passes the
// News over), skip aside. The News's older jobs, waiting or stopped, are
// superseded: the newest says what readers get now; a job written for
// later stays for its time. The job is leased to
// this core until lease, its attempts counted. ErrNotFound: none is due.
func (s *PostgresStore) claimJob(ctx context.Context, now, lease time.Time, skip []uuid.UUID) (job, int, error) {
	var out job
	superseded := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var newsID uuid.UUID
		passed := uuidStrings(skip)
		for {
			err := tx.QueryRow(ctx, `SELECT n.id FROM (
					SELECT p.news_id, min(p.next_attempt_at) AS due FROM news_publications p
					WHERE p.state = 'pending'
					GROUP BY p.news_id
					HAVING min(p.next_attempt_at) <= $1 AND NOT bool_or(p.claimed_until IS NOT NULL AND p.claimed_until > $1)
				) d JOIN news n ON n.id = d.news_id
				WHERE NOT (n.id = ANY($2::uuid[]))
				ORDER BY d.due, n.id LIMIT 1 FOR UPDATE OF n SKIP LOCKED`, now, passed).Scan(&newsID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			// The pick read the jobs as they were before it locked the
			// News: another core may have claimed one, or finished it, and
			// let the News go in between. Read again, holding it; such a
			// News is passed over.
			var still bool
			if err := tx.QueryRow(ctx, `SELECT COALESCE(min(next_attempt_at) <= $2
					AND NOT bool_or(claimed_until IS NOT NULL AND claimed_until > $2), false)
				FROM news_publications WHERE news_id = $1 AND state = 'pending'`, newsID, now).Scan(&still); err != nil {
				return err
			}
			if still {
				break
			}
			passed = append(passed, newsID.String())
		}
		// The newest due job: one written for later (a Team's rename, a
		// file's scan) waits for its time; the older ones go with it.
		newest, err := scanJob(tx.QueryRow(ctx, `SELECT `+jobColumns+` FROM news_publications
			WHERE news_id = $1 AND state = 'pending' AND next_attempt_at <= $2 ORDER BY seq DESC LIMIT 1`, newsID, now))
		if err != nil {
			return err
		}
		// Since the News's last done job: a re-apply asked, and what was
		// tried (superseded jobs included).
		var tried []string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or(reason = 'reapplied'), false),
				COALESCE(array_agg(DISTINCT data_digest) FILTER (WHERE data_digest IS NOT NULL), '{}')
			FROM news_publications WHERE news_id = $1 AND state <> 'done'
			  AND seq > COALESCE((SELECT max(seq) FROM news_publications WHERE news_id = $1 AND state = 'done'), 0)`,
			newsID).Scan(&newest.Force, &tried); err != nil {
			return err
		}
		newest.Tried = tried
		tag, err := tx.Exec(ctx, `UPDATE news_publications SET state = 'superseded', outcome = 'superseded', done_at = $3,
			claimed_until = NULL WHERE news_id = $1 AND seq < $2 AND state IN ('pending', 'stopped')`, newsID, newest.Seq, now)
		if err != nil {
			return err
		}
		superseded = int(tag.RowsAffected())
		if _, err := tx.Exec(ctx, `UPDATE news_publications SET claimed_until = $2, attempts = attempts + 1 WHERE id = $1`,
			newest.ID, lease); err != nil {
			return err
		}
		newest.Attempts++
		out = newest
		return nil
	})
	return out, superseded, err
}

// jobResult is what one attempt of a job did.
type jobResult struct {
	// Outcome: written, unchanged, lost_response, drift, recreated,
	// archived, missing, skipped (Outcome*).
	Outcome string
	// State is inscribed's side after it: InscribedLive, InscribedArchived
	// or InscribedNone; Version its version (nil with none).
	State   string
	Version *int64
	Slug    string
	// Data and Digest are the record written (nil for an archive);
	// Written its version, Found the record someone else had written
	// over it (drift).
	Data    []byte
	Digest  string
	Written *Version
	Found   []byte
	// Shared is where the News's shared short link goes now; empty when no
	// page of it was written.
	Shared string
	// Expected is the version core expected.
	Expected *int64
	// Events are the audit rows it writes (sync results, alarms).
	Events []Event
	// FollowUp: a file was still being scanned: look again at this time.
	FollowUp *time.Time
	// Revalidate are the surfaces with a hook, when the outcome changed
	// what readers get: their sites are owed a message.
	Revalidate []string
}

// The outcomes of a job (news_publications.outcome).
const (
	OutcomeWritten      = "written"
	OutcomeUnchanged    = "unchanged"
	OutcomeLostResponse = "lost_response"
	OutcomeDrift        = "drift"
	OutcomeRecreated    = "recreated"
	OutcomeArchived     = "archived"
	OutcomeMissing      = "missing"
	OutcomeSkipped      = "skipped"
	OutcomeStopped      = "stopped"
	OutcomeSuperseded   = "superseded"
)

// finishJob records a job that reached inscribed (or had nothing to do),
// if this core's lease still holds it: the job done, the News's inscribed
// side, its failure cleared, the audit rows, the follow-up job. false: the
// lease ran out and another core took the job.
func (s *PostgresStore) finishJob(ctx context.Context, j job, lease, now time.Time, r jobResult) (bool, error) {
	held := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var data any
		if r.Data != nil {
			data = string(r.Data)
		}
		var digest *string
		if r.Digest != "" {
			digest = &r.Digest
		}
		var found any
		if r.Found != nil {
			found = string(r.Found)
		}
		tag, err := tx.Exec(ctx, `UPDATE news_publications SET state = 'done', outcome = $3, done_at = $4, claimed_until = NULL,
			data = COALESCE($5::jsonb, data), data_digest = COALESCE($6, data_digest), expected_version = $7, inscribed_version = $8,
			overwritten = $9::jsonb, last_error = NULL, last_status = NULL WHERE id = $1 AND claimed_until = $2`,
			j.ID, lease, r.Outcome, now, data, digest, r.Expected, r.Version, found)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		held = true
		if r.Outcome != OutcomeSkipped {
			var slug *string
			if r.Slug != "" && r.State != InscribedNone {
				slug = &r.Slug
			}
			if _, err := tx.Exec(ctx, `UPDATE news SET inscribed_state = $2, inscribed_version = $3,
				inscribed_digest = COALESCE($4, inscribed_digest), inscribed_synced_at = $5, sync_failing_since = NULL,
				published_slug = COALESCE($6, published_slug) WHERE id = $1`,
				j.NewsID, r.State, r.Version, digest, now, slug); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, `UPDATE news SET sync_failing_since = NULL WHERE id = $1`, j.NewsID); err != nil {
			return err
		}
		if r.Shared != "" {
			if err := followPage(ctx, tx, j.NewsID, r.Shared); err != nil {
				return err
			}
		}
		for _, e := range r.Events {
			if err := insertEvent(ctx, tx, e); err != nil {
				return err
			}
		}
		if r.Outcome == OutcomeDrift {
			// Someone else had written the record: YK is told.
			if err := insertNotice(ctx, tx, Notice{ID: uuid.New(), Kind: NoticeSyncDrift, NewsID: j.NewsID, VersionID: j.VersionID,
				VersionNumber: j.VersionNumber, Audience: AudienceApprovers, Decision: OutcomeDrift, CreatedAt: now, DueAt: now}); err != nil {
				return err
			}
		}
		if r.State == InscribedLive && r.Version != nil && r.Written != nil {
			if err := oweMails(ctx, tx, j.NewsID, r.Written.Number, r.Slug, *r.Version, now); err != nil {
				return err
			}
		}
		if len(r.Revalidate) > 0 {
			var live *uuid.UUID
			if r.Written != nil {
				live = &r.Written.ID
			}
			if err := oweRevalidations(ctx, tx, j.NewsID, r.Slug, live, r.Revalidate, now); err != nil {
				return err
			}
		}
		if r.FollowUp != nil && r.Written != nil {
			next := Publication{ID: uuid.New(), NewsID: j.NewsID, Op: PublishUpsert, Reason: ReasonMediaReady,
				VersionID: &r.Written.ID, VersionNumber: &r.Written.Number, At: now}
			if err := insertPublication(ctx, tx, next, *r.FollowUp); err != nil {
				return err
			}
		}
		return nil
	})
	return held, err
}

// failJob records a failed attempt, if this core's lease still holds the
// job: retried at next (stopped: never, until a newer job or a re-apply
// takes its place). A News whose job has failed an hour, or stopped, is
// marked failing once (sync_failing_since) and YK is told once
// (news.sync-failing): the answer says whether this attempt did so.
func (s *PostgresStore) failJob(ctx context.Context, j job, lease, now time.Time, f failure, failingAfter time.Duration,
	ev *Event) (held, told bool, err error) {
	class, status, next, stopped := f.class, f.status, f.next, f.stopped
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		state, outcome, done := JobPending, (*string)(nil), (*time.Time)(nil)
		if stopped {
			o := OutcomeStopped
			state, outcome, done = JobStopped, &o, &now
		}
		var code *int
		if status != 0 {
			code = &status
		}
		var data any
		if f.data != nil {
			data = string(f.data)
		}
		var digest *string
		if f.digest != "" {
			digest = &f.digest
		}
		var first time.Time
		err := tx.QueryRow(ctx, `UPDATE news_publications SET state = $3, outcome = $4, done_at = $5, claimed_until = NULL,
			next_attempt_at = $6, last_error = $7, last_status = $8, first_failed_at = COALESCE(first_failed_at, $9),
			data = COALESCE($10::jsonb, data), data_digest = COALESCE($11, data_digest), expected_version = $12
			WHERE id = $1 AND claimed_until = $2 RETURNING first_failed_at`,
			j.ID, lease, state, outcome, done, next, class, code, now, data, digest, f.expected).Scan(&first)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		held = true
		if ev != nil {
			if err := insertEvent(ctx, tx, *ev); err != nil {
				return err
			}
		}
		if !stopped && now.Sub(first) < failingAfter {
			return nil
		}
		tag, err := tx.Exec(ctx, `UPDATE news SET sync_failing_since = $2 WHERE id = $1 AND sync_failing_since IS NULL`, j.NewsID, first)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		told = true
		return insertNotice(ctx, tx, Notice{ID: uuid.New(), Kind: NoticeSyncFailing, NewsID: j.NewsID, VersionID: j.VersionID,
			VersionNumber: j.VersionNumber, Audience: AudienceApprovers, Decision: class, CreatedAt: now, DueAt: now})
	})
	return held, told, err
}

// failure is a failed attempt: its class and inscribed's status, when to
// try again (or stopped), and what it tried to write.
type failure struct {
	class    string
	status   int
	next     time.Time
	stopped  bool
	data     []byte
	digest   string
	expected *int64
}

// releaseJob gives a job back without counting the attempt (the core is
// stopping).
func (s *PostgresStore) releaseJob(ctx context.Context, j job, lease time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE news_publications SET claimed_until = NULL, attempts = greatest(attempts - 1, 0)
		WHERE id = $1 AND claimed_until = $2`, j.ID, lease)
	return err
}

// QueueStats are the outbox's gauges.
type QueueStats struct {
	// Pending: jobs waiting; Failing: those of them that failed at least
	// once; Stopped: News whose newest job stopped.
	Pending, Failing, Stopped int
	// Oldest is the oldest waiting job's age (zero: none waits).
	Oldest time.Duration
}

func (s *PostgresStore) queueStats(ctx context.Context, now time.Time) (QueueStats, error) {
	var out QueueStats
	var oldest *time.Time
	err := s.pool.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE state = 'pending'),
			count(*) FILTER (WHERE state = 'pending' AND first_failed_at IS NOT NULL),
			count(*) FILTER (WHERE state = 'stopped'),
			min(created_at) FILTER (WHERE state = 'pending')
		FROM news_publications WHERE state IN ('pending', 'stopped')`).Scan(&out.Pending, &out.Failing, &out.Stopped, &oldest)
	if oldest != nil {
		out.Oldest = now.Sub(*oldest)
	}
	return out, err
}

// pruneJobs deletes the jobs done (or superseded, stopped and replaced)
// before before.
func (s *PostgresStore) pruneJobs(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM news_publications WHERE id IN (
		SELECT id FROM news_publications WHERE done_at < $1 AND state IN ('done', 'superseded') LIMIT 1000)`, before)
	return tag.RowsAffected(), err
}

// enqueue writes a job outside a transition (the publisher's own: a
// re-apply, a refresh, a Team renamed), due at due, with its audit row
// when ev is given, the News locked for it.
func (s *PostgresStore) enqueue(ctx context.Context, job Publication, due time.Time, ev *Event) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM news WHERE id = $1 FOR UPDATE`, job.NewsID); err != nil {
			return err
		}
		if err := insertPublication(ctx, tx, job, due); err != nil {
			return err
		}
		if ev != nil {
			return insertEvent(ctx, tx, *ev)
		}
		return nil
	})
}

// Published are the News on the readers' surfaces now (their live version
// read with them): those a Team's rename may change.
func (s *PostgresStore) published(ctx context.Context) ([]News, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+newsColumns+` FROM news n WHERE n.live_version_id IS NOT NULL
		AND n.unpublished_at IS NULL AND n.expired_at IS NULL AND n.archived_at IS NULL AND n.trashed_at IS NULL`)
	if err != nil {
		return nil, err
	}
	list, err := collect(rows, scanNews)
	if err != nil {
		return nil, err
	}
	return s.withVersions(ctx, s.pool, list)
}

// slugged are the News core gave a slug (approved once), or that inscribed
// knows: those the consistency check compares, with their versions.
func (s *PostgresStore) slugged(ctx context.Context) ([]News, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+newsColumns+` FROM news n WHERE n.slug IS NOT NULL OR n.published_slug IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	list, err := collect(rows, scanNews)
	if err != nil {
		return nil, err
	}
	return s.withVersions(ctx, s.pool, list)
}

// waiting are the News that have a job waiting.
func (s *PostgresStore) waiting(ctx context.Context) (map[uuid.UUID]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT news_id FROM news_publications WHERE state = 'pending'`)
	if err != nil {
		return nil, err
	}
	ids, err := collect(rows, func(row pgx.Row) (uuid.UUID, error) {
		var id uuid.UUID
		return id, row.Scan(&id)
	})
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, err
}

// mediaFollowUps counts the media_ready jobs written for a version: how
// long the publisher has been waiting for its files' scans.
func (s *PostgresStore) mediaFollowUps(ctx context.Context, versionID uuid.UUID) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM news_publications WHERE version_id = $1 AND reason = 'media_ready'`,
		versionID).Scan(&n)
	return n, err
}
