package competition

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/metric"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// PostgresPredictions is the PredictionStore, and the PredictionScorer's queue.
type PostgresPredictions struct{ pool *pgxpool.Pool }

func NewPostgresPredictions(pool *pgxpool.Pool) *PostgresPredictions {
	return &PostgresPredictions{pool: pool}
}

// queryPredictions are the predictions p that where, with its order, says, both
// scores included: whoever answers with them to an Entrant takes entrantsView.
func queryPredictions(ctx context.Context, q querier, where string, args ...any) ([]Prediction, error) {
	rows, err := q.Query(ctx, `
		SELECT p.id, p.stage_id, p.entrant_id, p.submitted_at, p.state, COALESCE(p.failure, ''), COALESCE(p.failure_line, 0),
			p.public_score, p.private_score, p.final_at IS NOT NULL, p.media_id IS NULL
		FROM competition_predictions p WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (p Prediction, err error) {
		err = row.Scan(&p.ID, &p.stageID, &p.EntrantID, &p.SubmittedAt, &p.State, &p.Failure, &p.FailureLine,
			&p.PublicScore, &p.PrivateScore, &p.Final, &p.FileRemoved)
		return p, err
	})
}

func (s *PostgresStore) Predictions(ctx context.Context, competitionID uuid.UUID) ([]Prediction, error) {
	return queryPredictions(ctx, s.pool, `p.competition_id = $1 ORDER BY p.submitted_at, p.id`, competitionID)
}

// ownPredictions are the Entrant's in the Stage, the last one first.
func ownPredictions(ctx context.Context, q querier, competitionID, stageID, entrantID uuid.UUID) ([]Prediction, error) {
	return queryPredictions(ctx, q, `p.competition_id = $1 AND p.stage_id = $2 AND p.entrant_id = $3 ORDER BY p.submitted_at DESC, p.id`,
		competitionID, stageID, entrantID)
}

// queryKey is st's answer key, nil without one or in a Stage files of
// predictions do not score.
func queryKey(ctx context.Context, q querier, st Stage) (*MetricKey, error) {
	if !st.predicts() {
		return nil, nil
	}
	config, err := scoring.ReadMetric(st.Config)
	if err != nil {
		return nil, err
	}
	key := MetricKey{Columns: make([]string, 2)}
	err = q.QueryRow(ctx, `
		SELECT k.media_id, k.metric, k.id_column, k.value_column, k.row_count, k.updated_at,
			EXISTS (SELECT 1 FROM competition_predictions p WHERE p.competition_id = k.competition_id AND p.stage_id = k.stage_id AND p.state <> 'failed')
		FROM competition_metric_keys k WHERE k.stage_id = $1`, st.ID).
		Scan(&key.mediaID, &key.metric, &key.Columns[0], &key.Columns[1], &key.Rows, &key.UpdatedAt, &key.Locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	key.Ready, key.PublicRows = key.metric == config.Metric, metric.PublicRows(key.Rows, config.PublicFraction)
	return &key, err
}

func (s *PostgresPredictions) Key(ctx context.Context, competitionID, stageID uuid.UUID) (*MetricKey, error) {
	st, err := queryStage(ctx, s.pool, competitionID, stageID)
	if err != nil {
		return nil, err
	}
	return queryKey(ctx, s.pool, st)
}

// SetKey writes under the Competition's row, which a prediction that is being
// sent holds shared: either it is there, or it reads this key. The seed is
// drawn once for a Stage.
func (s *PostgresPredictions) SetKey(ctx context.Context, w KeyWrite) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockSubmissions(ctx, tx, w.CompetitionID, w.By); err != nil {
			return err
		}
		st, err := queryStage(ctx, tx, w.CompetitionID, w.StageID)
		if err != nil {
			return err
		}
		if !st.predicts() {
			return ErrNotPredicted
		}
		if config, err := scoring.ReadMetric(st.Config); err != nil {
			return err
		} else if config.Metric != w.Metric {
			return ErrStageChanged
		}
		old, err := queryKey(ctx, tx, st)
		if err != nil {
			return err
		}
		if old != nil && old.Locked {
			return ErrPredictionsExist
		}
		if old == nil || old.mediaID != w.MediaID {
			if err := ownUpload(ctx, tx, w.MediaID, w.Person); err != nil {
				return err
			}
		} else if old.metric == w.Metric {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO competition_metric_keys (stage_id, competition_id, media_id, split_seed, metric, id_column, value_column, row_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (stage_id) DO UPDATE SET media_id = $3, metric = $5, id_column = $6, value_column = $7, row_count = $8, updated_at = clock_timestamp()`,
			w.StageID, w.CompetitionID, w.MediaID, newSeed(), string(w.Metric), w.Columns[0], w.Columns[1], w.Rows); err != nil {
			return err
		}
		return audit.Record(ctx, tx, w.CompetitionID, audit.Updated, w.By, audit.Data{StageID: &w.StageID, Fields: []string{"metricKey"}})
	}))
}

func newSeed() []byte {
	seed := make([]byte, 32)
	rand.Read(seed)
	return seed
}

// ownUpload is ErrFileInvalid unless the Media is the person's own upload that
// nothing holds.
func ownUpload(ctx context.Context, tx pgx.Tx, mediaID, person uuid.UUID) error {
	var own bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM media m WHERE m.id = $1 AND m.uploaded_by = $2
			AND NOT EXISTS (SELECT 1 FROM media_attachments a WHERE a.media_id = m.id))`, mediaID, person).Scan(&own); err != nil {
		return err
	}
	if !own {
		return ErrFileInvalid
	}
	return nil
}

// rulesFor are the Stage's rules for the Entrant in a Competition of the status
// at now.
func rulesFor(ctx context.Context, q querier, competitionID, stageID, entrant uuid.UUID, status Status, now time.Time) (r predictionRules, err error) {
	r.status = status
	if r.stage, err = queryStage(ctx, q, competitionID, stageID); err != nil {
		return r, err
	}
	if r.key, err = queryKey(ctx, q, r.stage); err != nil || r.key == nil {
		return r, err
	}
	if r.config, err = scoring.ReadMetric(r.stage.Config); err != nil {
		return r, err
	}
	err = q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM competition_results WHERE competition_id = $1),
			count(*) FILTER (WHERE p.state <> 'failed'), count(*) FILTER (WHERE p.state = 'failed')
		FROM competition_predictions p
		WHERE p.competition_id = $1 AND p.stage_id = $2 AND p.entrant_id = $3
		  AND (p.submitted_at AT TIME ZONE 'Europe/Istanbul')::date = ($4::timestamptz AT TIME ZONE 'Europe/Istanbul')::date`,
		competitionID, stageID, entrant, now).Scan(&r.published, &r.sent, &r.failed)
	return r, err
}

func (s *PostgresPredictions) Mine(ctx context.Context, competitionID, stageID, person uuid.UUID) (out MyPredictions, err error) {
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		entrant, status, err := ownPlace(ctx, tx, competitionID, stageID, person)
		if err != nil {
			return err
		}
		now, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		rules, err := rulesFor(ctx, tx, competitionID, stageID, entrant, status, now)
		if err != nil {
			return err
		}
		sent, err := ownPredictions(ctx, tx, competitionID, stageID, entrant)
		if err != nil {
			return err
		}
		out = MyPredictions{
			EntrantID: entrant, Settings: rules.settings(), SubmitRefusal: rules.submitRefusal(now), LeftToday: rules.leftToday(),
			CanSelect: rules.refusal(now) == "", Predictions: entrantsView(sent, rules.published),
		}
		out.CanSubmit = out.SubmitRefusal == ""
		return nil
	})
	return out, err
}

// lockPlace holds the person's Entrant in the Stage, and the Competition shared:
// its status, its Stages, the answer key and who is in it change under the same
// row, and the account's erasure holds it.
func lockPlace(ctx context.Context, tx pgx.Tx, competitionID, stageID, person uuid.UUID) (uuid.UUID, Status, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM competitions WHERE id = $1 FOR SHARE`, competitionID); err != nil {
		return uuid.Nil, "", err
	}
	entrant, status, err := ownPlace(ctx, tx, competitionID, stageID, person)
	if err != nil {
		return uuid.Nil, "", err
	}
	_, err = tx.Exec(ctx, `SELECT 1 FROM competition_entrants WHERE id = $1 FOR NO KEY UPDATE`, entrant)
	return entrant, status, err
}

func (s *PostgresPredictions) Submit(ctx context.Context, w PredictionWrite) (out Prediction, created bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		entrant, status, err := lockPlace(ctx, tx, w.CompetitionID, w.StageID, w.Person)
		if err != nil {
			return err
		}
		had, err := queryPredictions(ctx, tx, `p.media_id = $1 AND p.stage_id = $2 AND p.entrant_id = $3`, w.MediaID, w.StageID, entrant)
		if err != nil {
			return err
		}
		if len(had) == 0 {
			// The clock is read here, after every wait.
			now, err := writtenAt(ctx, tx)
			if err != nil {
				return err
			}
			rules, err := rulesFor(ctx, tx, w.CompetitionID, w.StageID, entrant, status, now)
			if err != nil {
				return err
			}
			if refusal := rules.submitRefusal(now); refusal != "" {
				return refusal
			}
			if err := ownUpload(ctx, tx, w.MediaID, w.Person); err != nil {
				return err
			}
			if w.Size > int64(rules.config.MaxFileMiB)<<20 {
				return ErrFileTooBig
			}
			id := uuid.New()
			if _, err := tx.Exec(ctx, `
				INSERT INTO competition_predictions (id, competition_id, stage_id, entrant_id, media_id, submitted_by, submitted_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, w.CompetitionID, w.StageID, entrant, w.MediaID, w.Person, now); err != nil {
				return err
			}
			if had, err = queryPredictions(ctx, tx, `p.id = $1`, id); err != nil {
				return err
			}
			created = true
		}
		out = entrantsView(had, false)[0]
		return nil
	})
	if err != nil {
		return Prediction{}, false, writeErr(err)
	}
	return out, created, nil
}

func (s *PostgresPredictions) Select(ctx context.Context, competitionID, stageID, person uuid.UUID, ids []uuid.UUID) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		entrant, status, err := lockPlace(ctx, tx, competitionID, stageID, person)
		if err != nil {
			return err
		}
		now, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		rules, err := rulesFor(ctx, tx, competitionID, stageID, entrant, status, now)
		if err != nil {
			return err
		}
		if refusal := rules.refusal(now); refusal != "" {
			return refusal
		}
		sent, err := ownPredictions(ctx, tx, competitionID, stageID, entrant)
		if err != nil {
			return err
		}
		chosen := 0
		for _, p := range sent {
			if slices.Contains(ids, p.ID) && p.State != PredictionFailed {
				chosen++
			}
		}
		switch {
		case chosen != len(ids):
			return ErrPredictionNotFound
		case chosen > rules.config.FinalSelections:
			return ErrTooManySelected
		}
		_, err = tx.Exec(ctx, `
			UPDATE competition_predictions SET final_at = CASE WHEN id = ANY($4) THEN $5::timestamptz END
			WHERE competition_id = $1 AND stage_id = $2 AND entrant_id = $3 AND (final_at IS NOT NULL) <> (id = ANY($4))`,
			competitionID, stageID, entrant, ids, now)
		return err
	}))
}

func (s *PostgresPredictions) List(ctx context.Context, competitionID, stageID, entrantID uuid.UUID) ([]Prediction, error) {
	return ownPredictions(ctx, s.pool, competitionID, stageID, entrantID)
}
