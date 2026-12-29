package scoring

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
)

// StrategyMetric is the key of Metric, presetKaggle its only preset.
const (
	StrategyMetric = "metric"
	presetKaggle   = "kaggle"
)

// MetricKind is how a file of predictions is compared with the answer key.
type MetricKind string

const (
	// MetricAccuracy is the share of right labels, MetricF1Macro the mean of
	// every label's F1. Both are out of 100.
	MetricAccuracy MetricKind = "accuracy"
	MetricF1Macro  MetricKind = "f1_macro"
	// MetricRMSE is the root of the mean squared error, MetricMAE the mean
	// absolute error. Their score is the negative of the error.
	MetricRMSE MetricKind = "rmse"
	MetricMAE  MetricKind = "mae"
)

var metricKinds = []MetricKind{MetricAccuracy, MetricF1Macro, MetricRMSE, MetricMAE}

// Numeric is whether the metric compares numbers, not labels.
func (m MetricKind) Numeric() bool { return m == MetricRMSE || m == MetricMAE }

// EarlierPrediction is the earlier one of the predictions that count.
const EarlierPrediction TieRule = "earlier_prediction"

// The defaults and bounds of a Metric setting. Kaggle leaves the first two to
// each contest; these are ours (docs/competition-predictions.md).
const (
	defaultPublicFraction  Points = 300
	defaultDailyLimit             = 5
	defaultFinalSelections        = 2
	maxDailyLimit                 = 100
	maxFinalSelections            = 10
	// MaxPredictionMiB is the largest file of predictions a Stage may take,
	// and the default.
	MaxPredictionMiB = 10
)

// Prediction is what a file of predictions was worth on the public rows of
// the answer key and on the private ones.
type Prediction struct {
	EntrantID       uuid.UUID
	Public, Private Points
	SubmittedAt     time.Time
	// Final is whether the Entrant chose it for the result.
	Final bool
}

// Metric ranks files of predictions (docs/competition-predictions.md). While
// the contest runs the table is each Entrant's best public score. The result
// (Input.Private) is the best private score among the predictions the Entrant
// chose, filled up with its best public ones when it chose fewer than it may.
// Bonuses and penalties are added. An Entrant without a scored prediction is not in the
// standings.
type Metric struct{}

func (Metric) Key() string { return StrategyMetric }

func (Metric) Describe() Description {
	return Description{
		Title: "Tahmin dosyası",
		Presets: []Preset{{Key: presetKaggle, Title: "Kaggle tarzı (genel ve gizli puan)", Config: json.RawMessage(
			`{"preset": "kaggle", "metric": "accuracy", "publicFraction": 0.3, "dailyLimit": 5, "finalSelections": 2, "maxFileMib": 10, "tieChain": ["earlier_prediction"]}`)}},
		ConfigSchema: json.RawMessage(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"additionalProperties": false,
		"properties": {
			"preset": {
				"title": "Hazır ayar",
				"oneOf": [{"const": "kaggle", "title": "Kaggle tarzı (genel ve gizli puan)"}]
			},
			"metric": {
				"title": "Ölçüt",
				"description": "Doğruluk ve F1 100 üzerindendir. Hata ölçütlerinde puan hatanın eksi işaretlisidir, yüksek olan her zaman daha iyidir.",
				"oneOf": [
					{"const": "accuracy", "title": "Doğruluk"},
					{"const": "f1_macro", "title": "F1 (sınıfların ortalaması)"},
					{"const": "rmse", "title": "RMSE (ortalama kare hatanın karekökü)"},
					{"const": "mae", "title": "MAE (ortalama mutlak hata)"}
				]
			},
			"publicFraction": {
				"title": "Genel puanın payı",
				"description": "Cevap anahtarındaki satırların bu kadarı yarışma sürerken görünen puanı verir, kalanı sonucu.",
				"type": "number",
				"exclusiveMinimum": 0,
				"exclusiveMaximum": 1
			},
			"dailyLimit": {
				"title": "Günlük gönderim",
				"description": "Bir yarışmacının, takımsa bütün takımın, bir günde gönderebileceği dosya.",
				"type": "integer",
				"minimum": 1,
				"maximum": 100
			},
			"finalSelections": {
				"title": "Sonuç için seçilen",
				"description": "Yarışmacı sonuç için en çok bu kadar gönderimini seçer.",
				"type": "integer",
				"minimum": 1,
				"maximum": 10
			},
			"maxFileMib": {
				"title": "Dosyanın en büyüğü (MiB)",
				"type": "integer",
				"minimum": 1,
				"maximum": 10
			},
			"tieChain": {
				"title": "Eşitlik",
				"type": "array",
				"uniqueItems": true,
				"items": {"oneOf": [
					{"const": "earlier_prediction", "title": "Sayılan gönderimini önce yapan önde"},
					{"const": "shared", "title": "Eşitler aynı dereceyi paylaşır"}
				]}
			}
		}
	}`)}
}

// MetricConfig is a Metric setting with its defaults filled in.
type MetricConfig struct {
	Metric MetricKind
	// PublicFraction is the share of the key's rows that are public.
	PublicFraction Points
	// DailyLimit is how many predictions an Entrant sends in a day,
	// FinalSelections how many of them it may choose for the result.
	DailyLimit, FinalSelections int
	MaxFileMiB                  int
	chain                       []TieRule
}

// ReadMetric reads a Metric setting (SettingError).
func ReadMetric(config json.RawMessage) (MetricConfig, error) {
	c := MetricConfig{
		Metric: MetricAccuracy, PublicFraction: defaultPublicFraction, DailyLimit: defaultDailyLimit,
		FinalSelections: defaultFinalSelections, MaxFileMiB: MaxPredictionMiB, chain: []TieRule{EarlierPrediction},
	}
	all, err := settings(config)
	if err != nil {
		return MetricConfig{}, err
	}
	var bad []string
	preset := presetKaggle
	check := func(name string, v any, valid func() bool) {
		if !readSetting(all, name, v) || !valid() {
			bad = append(bad, name)
		}
	}
	within := func(n *int, most int) func() bool { return func() bool { return *n >= 1 && *n <= most } }
	check("preset", &preset, func() bool { return preset == presetKaggle })
	check("metric", &c.Metric, func() bool { return slices.Contains(metricKinds, c.Metric) })
	check("publicFraction", &c.PublicFraction, func() bool { return c.PublicFraction > 0 && c.PublicFraction < Scale })
	check("dailyLimit", &c.DailyLimit, within(&c.DailyLimit, maxDailyLimit))
	check("finalSelections", &c.FinalSelections, within(&c.FinalSelections, maxFinalSelections))
	check("maxFileMib", &c.MaxFileMiB, within(&c.MaxFileMiB, MaxPredictionMiB))
	check("tieChain", &c.chain, func() bool { return validChain(c.chain, EarlierPrediction, Shared) })
	return c, checkSettings(all, bad, "preset", "metric", "publicFraction", "dailyLimit", "finalSelections", "maxFileMib", "tieChain")
}

func (Metric) Validate(config json.RawMessage) error {
	_, err := ReadMetric(config)
	return err
}

func (Metric) TieChain(config json.RawMessage) ([]TieRule, error) {
	c, err := ReadMetric(config)
	return c.chain, err
}

func (Metric) Standings(in Input) ([]Standing, error) {
	c, err := ReadMetric(in.Config)
	if err != nil {
		return nil, err
	}
	active, byEntrant := in.activeEntrants(), map[uuid.UUID][]Prediction{}
	for _, p := range in.Predictions {
		if active[p.EntrantID] && (in.AsOf.IsZero() || !p.SubmittedAt.After(in.AsOf)) {
			byEntrant[p.EntrantID] = append(byEntrant[p.EntrantID], p)
		}
	}
	scores, standings := map[uuid.UUID]Points{}, make([]Standing, 0, len(byEntrant))
	for id, sent := range byEntrant {
		// The better one by the score everybody may see, then the earlier one.
		slices.SortFunc(sent, func(a, b Prediction) int {
			return cmp.Or(cmp.Compare(b.Public, a.Public), a.SubmittedAt.Compare(b.SubmittedAt), cmp.Compare(b.Private, a.Private))
		})
		st, counts := Standing{EntrantID: id}, sent[0]
		scores[id] = counts.Public
		if in.Private {
			st.PublicScore = new(counts.Public)
			counts = best(chosen(sent, c.FinalSelections))
			scores[id] = counts.Private
		}
		st.TieKeys = map[TieRule]int64{EarlierPrediction: counts.SubmittedAt.UnixMicro()}
		standings = append(standings, st)
	}
	if err := in.adjust(scores); err != nil {
		return nil, err
	}
	for i := range standings {
		standings[i].Score = scores[standings[i].EntrantID]
	}
	slices.SortFunc(standings, func(a, b Standing) int { return cmp.Compare(a.EntrantID.String(), b.EntrantID.String()) })
	return standings, nil
}

// chosen are the most predictions of an Entrant that count for the result: the
// ones it chose, then the others, both by the public score, which orders sent.
func chosen(sent []Prediction, most int) []Prediction {
	out := slices.Clone(sent)
	slices.SortStableFunc(out, func(a, b Prediction) int {
		switch {
		case a.Final == b.Final:
			return 0
		case a.Final:
			return -1
		}
		return 1
	})
	return out[:min(most, len(out))]
}

// best is the prediction with the highest private score, the earliest of equal
// ones.
func best(list []Prediction) Prediction {
	return slices.MinFunc(list, func(a, b Prediction) int {
		return cmp.Or(cmp.Compare(b.Private, a.Private), a.SubmittedAt.Compare(b.SubmittedAt))
	})
}
