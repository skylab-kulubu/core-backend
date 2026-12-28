package competition

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/metric"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// Files of predictions an Entrant sends for a Stage, which core compares with
// the answer key of its organizers (docs/competition-predictions.md).

// What became of a Prediction.
const (
	// PredictionQueued waits for the PredictionScorer.
	PredictionQueued = "queued"
	PredictionScored = "scored"
	// PredictionFailed could not be scored (Prediction.Failure). It is not one
	// of the day's.
	PredictionFailed = "failed"
)

// Failures of a Prediction beside the metric package's.
const (
	// FailureNotScored is a file core could not read or score though nothing
	// is known to be wrong with it.
	FailureNotScored = "not_scored"
	// FailureRemoved is one whose file went, with the account that sent it or
	// with time, before it was scored.
	FailureRemoved = "removed"
)

// maxFailedPredictions is how many files an Entrant may send in a day that
// cannot be scored.
const maxFailedPredictions = 20

// PredictionRefusal is why an Entrant may send no prediction now, or choose
// none of theirs.
type PredictionRefusal string

func (r PredictionRefusal) Error() string { return "competition: " + string(r) }

const (
	PredictionsStatus PredictionRefusal = "competition_status"
	// PredictionsNotTaken is a Stage that files of predictions do not score, or
	// that has no answer key for its metric yet.
	PredictionsNotTaken PredictionRefusal = "predictions_not_taken"
	PredictionsNotOpen  PredictionRefusal = "predictions_not_open"
	PredictionsClosed   PredictionRefusal = "predictions_closed"
	PredictionsLimit    PredictionRefusal = "prediction_daily_limit"
)

// ErrTooManySelected is more predictions chosen for the result than the Stage
// counts.
const ErrTooManySelected InvalidReason = "too_many_selected"

var (
	// ErrNotPredicted is an answer key for a Stage that files of predictions
	// do not score.
	ErrNotPredicted = errors.New("competition: the stage is not scored by files of predictions")
	// ErrPredictionsExist is a change that would make other scores of the
	// predictions there are, scored or queued: of the key, the metric or its
	// public rows.
	ErrPredictionsExist = errors.New("competition: predictions were sent for the stage")
	// ErrPredictsHere is the ErrCompetesHere of an organizer who would read what
	// the predictions of a Competition they compete in are worth.
	ErrPredictsHere = fmt.Errorf("%w: the private scores", ErrCompetesHere)
	// ErrPredictionNotFound is a Prediction that is not the Entrant's in the
	// Stage, or one that failed.
	ErrPredictionNotFound = errors.New("competition: prediction not found")
)

// Prediction is a file of predictions an Entrant sent for a Stage. The file
// itself is never answered to anyone.
type Prediction struct {
	ID          uuid.UUID `json:"id"`
	EntrantID   uuid.UUID `json:"entrantId"`
	SubmittedAt time.Time `json:"submittedAt"`
	State       string    `json:"state" enums:"queued,scored,failed"`
	// Failure is why it could not be scored and FailureLine the line of the
	// file at fault; absent on the others, and where no line is.
	Failure     string `json:"failure,omitempty" enums:"unreadable,columns,row_count,row_twice,row_unknown,value,not_scored,removed"`
	FailureLine int    `json:"failureLine,omitempty" example:"42"`
	// PublicScore is what it is worth on the public rows of the answer key, the
	// score of the table while the contest runs; null until it is scored.
	PublicScore *scoring.Points `json:"publicScore" swaggertype:"number" example:"87.5"`
	// PrivateScore is what it is worth on the other rows, which make the
	// result: the organizers' alone until a result is published, then the
	// Entrant's too. Absent for whoever may not see it.
	PrivateScore *scoring.Points `json:"privateScore,omitempty" swaggertype:"number" example:"85.125"`
	// Final is whether the Entrant chose it for the result.
	Final bool `json:"final"`
	// FileRemoved is whether the file is gone, with the account that sent it or
	// with time. The scores stay.
	FileRemoved bool `json:"fileRemoved"`

	stageID uuid.UUID
}

// PredictionSettings are what a Stage takes: a CSV with these columns and one
// row for every row of the answer key.
type PredictionSettings struct {
	Metric scoring.MetricKind `json:"metric" swaggertype:"string" enums:"accuracy,f1_macro,rmse,mae"`
	// Columns are the header, the row's id first.
	Columns []string `json:"columns" example:"id,label"`
	Rows    int      `json:"rows" example:"1000"`
	// PublicFraction is the share of the rows the public score is of.
	PublicFraction scoring.Points `json:"publicFraction" swaggertype:"number" example:"0.3"`
	MaxFileMiB     int            `json:"maxFileMib" example:"10"`
	// DailyLimit is how many files the Entrant, a team together, sends in a day
	// of Istanbul, FinalSelections how many of them count for the result.
	DailyLimit      int `json:"dailyLimit" example:"5"`
	FinalSelections int `json:"finalSelections" example:"2"`
}

// MyPredictions is a Stage as an Entrant's person sees it.
type MyPredictions struct {
	EntrantID uuid.UUID `json:"entrantId"`
	// Settings are null while the Stage takes no predictions.
	Settings  *PredictionSettings `json:"settings"`
	CanSubmit bool                `json:"canSubmit"`
	// SubmitRefusal is why not, the code a file would be refused with.
	SubmitRefusal PredictionRefusal `json:"submitRefusal,omitempty"`
	LeftToday     int               `json:"leftToday" example:"5"`
	// CanSelect is whether the Entrant may still choose what counts.
	CanSelect bool `json:"canSelect"`
	// Predictions are the Entrant's, the last one first.
	Predictions []Prediction `json:"predictions"`
}

// MetricKey is a Stage's answer key without its content, which nobody gets
// back.
type MetricKey struct {
	Columns []string `json:"columns" example:"id,label"`
	Rows    int      `json:"rows" example:"1000"`
	// PublicRows is how many of them the public scores are of.
	PublicRows int `json:"publicRows" example:"300"`
	// Ready is whether it goes with the Stage's metric. One set for another
	// metric has to be set again before the Stage takes predictions.
	Ready bool `json:"ready"`
	// Locked is whether there is a prediction, scored or queued: the key stays
	// then. One that failed does not lock it.
	Locked    bool      `json:"locked"`
	UpdatedAt time.Time `json:"updatedAt"`

	mediaID uuid.UUID
	metric  scoring.MetricKind
}

// KeyWrite is a checked answer key the store writes.
type KeyWrite struct {
	CompetitionID uuid.UUID
	StageID       uuid.UUID
	Person        uuid.UUID
	MediaID       uuid.UUID
	// Metric is the Stage's the file was read for.
	Metric  scoring.MetricKind
	Columns [2]string
	Rows    int
	By      audit.Actor
}

// PredictionWrite is a file a person sends for their Entrant.
type PredictionWrite struct {
	CompetitionID uuid.UUID
	StageID       uuid.UUID
	Person        uuid.UUID
	MediaID       uuid.UUID
	Size          int64
}

// PredictionStore keeps the answer keys and the predictions. Its reads and
// writes for a person answer ErrNotFound for whoever is not in the Stage as an
// active Entrant, as SubmissionStore does.
type PredictionStore interface {
	// Key is a Stage's answer key, nil without one; ErrStageNotFound.
	Key(ctx context.Context, competitionID, stageID uuid.UUID) (*MetricKey, error)
	// SetKey sets or replaces it: ErrPredictionsExist while a prediction is
	// queued or scored, ErrStageChanged when the Stage's metric is another one by now,
	// ErrCompetesHere for an Entrant.
	SetKey(ctx context.Context, w KeyWrite) error
	Mine(ctx context.Context, competitionID, stageID, person uuid.UUID) (MyPredictions, error)
	// Submit queues the file, or answers with the prediction it already is and
	// false. It reads whether the Stage takes it (PredictionRefusal) under the lock
	// it writes with, by the database's clock.
	Submit(ctx context.Context, w PredictionWrite) (Prediction, bool, error)
	// Select makes ids, each named once, the Entrant's chosen ones, and no
	// other.
	Select(ctx context.Context, competitionID, stageID, person uuid.UUID, ids []uuid.UUID) error
	// List are an Entrant's predictions in the Stage, the last one first.
	List(ctx context.Context, competitionID, stageID, entrantID uuid.UUID) ([]Prediction, error)
}

// PredictionMedia is what the predictions read of Media: core's Media, the
// check before a link, and the private files themselves.
type PredictionMedia struct {
	Store   media.Store
	Linker  media.Linker
	Objects media.PrivateObjects
}

// uploaded is the Media when it was uploaded for the purpose and may be linked
// in the role; every other one is ErrFileInvalid.
func (f PredictionMedia) uploaded(ctx context.Context, id uuid.UUID, purpose string, role media.Role) (media.Media, error) {
	m, err := f.Store.Get(ctx, id)
	if errors.Is(err, media.ErrNotFound) || err == nil && m.Purpose != purpose {
		return media.Media{}, ErrFileInvalid
	}
	if err != nil {
		return media.Media{}, err
	}
	var refused *media.LinkRefusal
	if err := f.Linker.CheckLink(ctx, id, role); errors.As(err, &refused) {
		return media.Media{}, ErrFileInvalid
	} else if err != nil {
		return media.Media{}, err
	}
	return m, nil
}

var errNotPrivate = errors.New("competition: the file is no private Media")

// read is what the Media says.
func (f PredictionMedia) read(ctx context.Context, m media.Media) ([]byte, error) {
	sealed, ok := m.Sealed()
	if !ok {
		return nil, errNotPrivate
	}
	return f.Objects.Read(ctx, sealed)
}

// Predictions are the files of predictions and the answer keys of the Stages.
type Predictions struct {
	competitions *service
	store        PredictionStore
	media        PredictionMedia
}

func NewPredictions(competitions Store, events event.Store, az authz.Authorizer, store PredictionStore, media PredictionMedia) *Predictions {
	return &Predictions{competitions: &service{store: competitions, events: events, authz: az}, store: store, media: media}
}

// Mine is the Stage for one of its Entrants: what it takes, and what they, or
// their team, sent.
func (s *Predictions) Mine(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) (MyPredictions, error) {
	person, err := ownID(p)
	if err != nil {
		return MyPredictions{}, err
	}
	return s.store.Mine(ctx, id, stageID, person)
}

// Submit sends a file for the caller's Entrant; false when it was sent before.
func (s *Predictions) Submit(ctx context.Context, p authz.Principal, id, stageID, mediaID uuid.UUID) (Prediction, bool, error) {
	person, err := ownID(p)
	if err != nil {
		return Prediction{}, false, err
	}
	file, err := s.media.uploaded(ctx, mediaID, media.PurposeCompetitionPrediction, media.RoleCompetitionPrediction)
	if err != nil {
		return Prediction{}, false, err
	}
	return s.store.Submit(ctx, PredictionWrite{CompetitionID: id, StageID: stageID, Person: person, MediaID: mediaID, Size: file.Size})
}

// Select chooses which of the Entrant's predictions count for the result, and
// answers with the Stage after it.
func (s *Predictions) Select(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, ids []uuid.UUID) (MyPredictions, error) {
	person, err := ownID(p)
	if err != nil {
		return MyPredictions{}, err
	}
	once := []uuid.UUID{}
	for _, chosen := range ids {
		if !slices.Contains(once, chosen) {
			once = append(once, chosen)
		}
	}
	if err := s.store.Select(ctx, id, stageID, person, once); err != nil {
		return MyPredictions{}, err
	}
	return s.store.Mine(ctx, id, stageID, person)
}

// organizersStage is the Stage of a Competition the caller edits.
func (s *Predictions) organizersStage(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) (Competition, Stage, audit.Actor, error) {
	c, by, err := s.competitions.loadToChange(ctx, p, id, authz.Update, false)
	if err != nil {
		return Competition{}, Stage{}, audit.Actor{}, err
	}
	at, err := c.stageAt(stageID)
	if err != nil {
		return Competition{}, Stage{}, audit.Actor{}, err
	}
	return c, c.Stages[at], by, nil
}

// List are an Entrant's predictions with both scores, for the organizers: for
// one who competes there only once a result is published.
func (s *Predictions) List(ctx context.Context, p authz.Principal, id, stageID, entrantID uuid.UUID) ([]Prediction, error) {
	if _, err := ownID(p); err != nil {
		return nil, err
	}
	c, st, _, err := s.organizersStage(ctx, p, id, stageID)
	if err != nil {
		return nil, err
	}
	if c.LatestResult == nil {
		if competes, err := s.competitions.competes(ctx, p, c.ID); err != nil {
			return nil, err
		} else if competes {
			return nil, ErrCompetesHere
		}
	}
	return s.store.List(ctx, c.ID, st.ID, entrantID)
}

// Key is what the organizers may know of the Stage's answer key; nil without
// one.
func (s *Predictions) Key(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) (*MetricKey, error) {
	c, _, _, err := s.organizersStage(ctx, p, id, stageID)
	if err != nil {
		return nil, err
	}
	return s.store.Key(ctx, c.ID, stageID)
}

// SetKey makes the file the Stage's answer key: a *metric.FileError when it
// cannot be one.
func (s *Predictions) SetKey(ctx context.Context, p authz.Principal, id, stageID, mediaID uuid.UUID) (*MetricKey, error) {
	person, err := ownID(p)
	if err != nil {
		return nil, err
	}
	c, st, by, err := s.organizersStage(ctx, p, id, stageID)
	if err != nil {
		return nil, err
	}
	if !st.predicts() {
		return nil, ErrNotPredicted
	}
	if competes, err := s.competitions.competes(ctx, p, c.ID); err != nil {
		return nil, err
	} else if competes {
		return nil, ErrCompetesHere
	}
	config, err := scoring.ReadMetric(st.Config)
	if err != nil {
		return nil, err
	}
	file, err := s.media.uploaded(ctx, mediaID, media.PurposeCompetitionAnswerKey, media.RoleCompetitionAnswerKey)
	if err != nil {
		return nil, err
	}
	// What is wrong with a file is said to whoever uploaded it, or of the key
	// that is set already.
	had, err := s.store.Key(ctx, c.ID, stageID)
	if err != nil {
		return nil, err
	}
	if file.UploadedBy != person && (had == nil || had.mediaID != mediaID) {
		return nil, ErrFileInvalid
	}
	data, err := s.media.read(ctx, file)
	if err != nil {
		return nil, err
	}
	key, err := metric.ReadKey(ctx, data, config.Metric, nil, config.PublicFraction)
	if err != nil {
		return nil, err
	}
	if err := s.store.SetKey(ctx, KeyWrite{
		CompetitionID: c.ID, StageID: stageID, Person: person, MediaID: mediaID, Metric: config.Metric, Columns: key.Columns(), Rows: key.Rows(), By: by,
	}); err != nil {
		return nil, err
	}
	return s.store.Key(ctx, c.ID, stageID)
}

// scoresPredictionsAs reports whether changed gives the predictions of st the
// scores they have: by the same metric, on the same rows.
func (st Stage) scoresPredictionsAs(changed Stage) bool {
	if !st.predicts() || !changed.predicts() {
		return st.Strategy == changed.Strategy
	}
	a, errA := scoring.ReadMetric(st.Config)
	b, errB := scoring.ReadMetric(changed.Config)
	return errA == nil && errB == nil && a.Metric == b.Metric && a.PublicFraction == b.PublicFraction
}

// predictionRules are what decides whether an Entrant may send a prediction, or
// choose among theirs.
type predictionRules struct {
	stage  Stage
	config scoring.MetricConfig
	key    *MetricKey
	status Status
	// published is whether the Competition has a result: its rows and what they
	// are worth are no secret any more.
	published bool
	// sent and failed are the Entrant's today.
	sent, failed int
}

// refusal is why the Entrant may choose nothing at now, "" when it may.
func (r predictionRules) refusal(now time.Time) PredictionRefusal {
	switch {
	case r.key == nil || !r.key.Ready:
		return PredictionsNotTaken
	case !allowed(r.status, submitStatuses) || r.published:
		return PredictionsStatus
	case r.stage.StartsAt != nil && now.Before(*r.stage.StartsAt):
		return PredictionsNotOpen
	case !r.stage.during(now):
		return PredictionsClosed
	}
	return ""
}

// submitRefusal is why the Entrant may send nothing at now, "" when it may.
func (r predictionRules) submitRefusal(now time.Time) PredictionRefusal {
	if refusal := r.refusal(now); refusal != "" {
		return refusal
	}
	if r.leftToday() == 0 {
		return PredictionsLimit
	}
	return ""
}

func (r predictionRules) leftToday() int {
	if r.failed >= maxFailedPredictions {
		return 0
	}
	return max(0, r.config.DailyLimit-r.sent)
}

// settings are what the Stage takes, nil while it takes nothing.
func (r predictionRules) settings() *PredictionSettings {
	if r.key == nil || !r.key.Ready {
		return nil
	}
	return &PredictionSettings{
		Metric: r.config.Metric, Columns: r.key.Columns, Rows: r.key.Rows, PublicFraction: r.config.PublicFraction,
		MaxFileMiB: r.config.MaxFileMiB, DailyLimit: r.config.DailyLimit, FinalSelections: r.config.FinalSelections,
	}
}

// entrantsView is list without what its Entrant may not see yet.
func entrantsView(list []Prediction, published bool) []Prediction {
	out := slices.Clone(list)
	if !published {
		for i := range out {
			out[i].PrivateScore = nil
		}
	}
	return out
}
