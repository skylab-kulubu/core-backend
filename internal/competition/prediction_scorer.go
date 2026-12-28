package competition

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/metric"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

const (
	// scoringPoll is how often the scorer looks for a file when it has none.
	scoringPoll = 2 * time.Second
	// scoringLimit bounds the scoring of one file: two files of at most
	// scoring.MaxPredictionMiB read, and metric.MaxRows compared.
	scoringLimit = time.Minute
	// scoringLease is how long a file is the instance's that took it.
	scoringLease = 2 * scoringLimit
	// scoringRetry is the wait after a first try that core, not the file, was
	// at fault for; each later one doubles it. After scoringAttempts the
	// prediction is FailureNotScored.
	scoringRetry    = 30 * time.Second
	scoringAttempts = 6
)

// PredictionScorer scores the files of predictions in the order they came, one
// at a time in each instance of core.
type PredictionScorer struct {
	store *PostgresPredictions
	media PredictionMedia
}

func NewPredictionScorer(store *PostgresPredictions, media PredictionMedia) *PredictionScorer {
	return &PredictionScorer{store: store, media: media}
}

// Run scores until ctx ends; the channel closes once it stopped.
func (w *PredictionScorer) Run(ctx context.Context, logf func(string, ...any)) <-chan struct{} {
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			found, err := w.Next(ctx)
			if err != nil && ctx.Err() == nil {
				logf("competition predictions: %v", err)
			}
			if found && err == nil {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(scoringPoll):
			}
		}
	}()
	return stopped
}

// predictionClaim is a queued file as the scorer holds it.
type predictionClaim struct {
	id, mediaID, keyID uuid.UUID
	seed               []byte
	config             scoring.MetricConfig
	attempts           int
}

// Next scores the file that waits longest; false when none does. An error is
// one of core's own: what is wrong with a file is kept with its prediction.
func (w *PredictionScorer) Next(ctx context.Context) (found bool, err error) {
	claim, found, err := w.store.claim(ctx)
	if err != nil || !found {
		return false, err
	}
	if claim.attempts > scoringAttempts {
		// Every try before ended with core itself.
		return true, w.store.failed(ctx, claim, FailureNotScored, 0)
	}
	limited, cancel := context.WithTimeout(ctx, scoringLimit)
	defer cancel()
	public, private, err := w.score(limited, claim)
	var refused *metric.FileError
	switch {
	case err == nil:
		return true, w.store.scored(ctx, claim, public, private)
	case errors.As(err, &refused):
		return true, w.store.failed(ctx, claim, refused.Reason, refused.Line)
	case ctx.Err() != nil:
		return true, ctx.Err()
	}
	err = fmt.Errorf("prediction %s: %w", claim.id, err)
	if claim.attempts >= scoringAttempts {
		return true, errors.Join(err, w.store.failed(ctx, claim, FailureNotScored, 0))
	}
	return true, errors.Join(err, w.store.later(ctx, claim, scoringRetry<<(claim.attempts-1)))
}

func (w *PredictionScorer) score(ctx context.Context, claim predictionClaim) (public, private scoring.Points, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("scoring panicked: %v", p)
		}
	}()
	answers, err := w.file(ctx, claim.keyID)
	if err != nil {
		return 0, 0, err
	}
	key, err := metric.ReadKey(ctx, answers, claim.config.Metric, claim.seed, claim.config.PublicFraction)
	if err != nil {
		// Not %w: it is the key that cannot be read, not the predictions.
		return 0, 0, fmt.Errorf("the answer key: %v", err)
	}
	predictions, err := w.file(ctx, claim.mediaID)
	if err != nil {
		return 0, 0, err
	}
	return key.Score(ctx, predictions)
}

func (w *PredictionScorer) file(ctx context.Context, id uuid.UUID) ([]byte, error) {
	m, err := w.media.Store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return w.media.read(ctx, m)
}

// claim takes the queued file that waits longest, for scoringLease.
func (s *PostgresPredictions) claim(ctx context.Context) (c predictionClaim, found bool, err error) {
	var config []byte
	err = s.pool.QueryRow(ctx, `
		WITH next AS (
			SELECT id FROM competition_predictions
			WHERE state = 'queued' AND (claimed_until IS NULL OR claimed_until < clock_timestamp())
			ORDER BY submitted_at, id LIMIT 1 FOR NO KEY UPDATE SKIP LOCKED
		), taken AS (
			UPDATE competition_predictions p SET attempts = p.attempts + 1, claimed_until = clock_timestamp() + $1::bigint * interval '1 microsecond'
			FROM next WHERE p.id = next.id RETURNING p.id, p.stage_id, p.media_id, p.attempts
		)
		SELECT t.id, t.media_id, t.attempts, k.media_id, k.split_seed, st.config
		FROM taken t JOIN competition_metric_keys k ON k.stage_id = t.stage_id JOIN competition_stages st ON st.id = t.stage_id`,
		scoringLease.Microseconds()).Scan(&c.id, &c.mediaID, &c.attempts, &c.keyID, &c.seed, &config)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	if err == nil {
		c.config, err = scoring.ReadMetric(config)
	}
	return c, err == nil, err
}

// The writes below keep what a claim made of its prediction, unless it is
// somebody else's claim by now or the file went.

func (s *PostgresPredictions) scored(ctx context.Context, c predictionClaim, public, private scoring.Points) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE competition_predictions SET state = 'scored', public_score = $3, private_score = $4, claimed_until = NULL
		WHERE id = $1 AND state = 'queued' AND attempts = $2`, c.id, c.attempts, int64(public), int64(private))
	return err
}

// failed takes it out of the chosen ones too: it counts for nothing.
func (s *PostgresPredictions) failed(ctx context.Context, c predictionClaim, reason string, line int) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE competition_predictions SET state = 'failed', failure = $3, failure_line = NULLIF($4, 0), final_at = NULL, claimed_until = NULL
		WHERE id = $1 AND state = 'queued' AND attempts = $2`, c.id, c.attempts, reason, line)
	return err
}

func (s *PostgresPredictions) later(ctx context.Context, c predictionClaim, wait time.Duration) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE competition_predictions SET claimed_until = clock_timestamp() + $3::bigint * interval '1 microsecond'
		WHERE id = $1 AND state = 'queued' AND attempts = $2`, c.id, c.attempts, wait.Microseconds())
	return err
}
