package scoring

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"github.com/google/uuid"
)

// How the result of a Competition with several Stages is made of them: by the
// last one alone, or by what each of them adds.
const (
	// LastStage is the last Stage's ranking: the ones before it decide who is
	// in it.
	LastStage = "last_stage"
	// WeightedSum adds up the Stages' scores by their weights.
	WeightedSum = "weighted_sum"
	// RankPoints adds up what a table gives for the place in each Stage.
	RankPoints = "rank_points"
)

// What a score of a Stage is divided by before its weight counts.
const (
	// NormalizeNone takes the score as it is: only for Stages scored the same
	// way (SameScale).
	NormalizeNone = "none"
	// NormalizeMax divides by the Stage's highest score; a score below 0 gives
	// nothing.
	NormalizeMax = "max"
	// NormalizeMinMax puts the lowest score of the Stage at 0 and the highest
	// at 1.
	NormalizeMinMax = "minmax"
)

// FullWeight is what the weights of a weighted sum add up to: 100 percent.
const FullWeight Points = 100 * Scale

// AheadInLastStage breaks an equal composite score: the better place in the
// last Stage. It is no rule of a Stage's own tie chain.
const AheadInLastStage TieRule = "last_stage"

// WeightedStage is a Stage's ranking, everyone who was in it included, and its
// weight in percent (WeightedSum).
type WeightedStage struct {
	Weight  Points
	Ranking []Ranked
}

// Weigh is what a score of the Stage gives in a weighted sum, in points out of
// 100 for all the Stages together, or in the Stages' own points without
// normalization. By NormalizeMax a score below 0 gives nothing, and so does a
// Stage whose highest score is not above 0: divided by a low highest, a penalty
// would outweigh every other Stage. One whose scores are all equal gives
// everyone its whole weight by NormalizeMinMax.
func (s WeightedStage) Weigh(normalization string) (map[uuid.UUID]Points, error) {
	out := make(map[uuid.UUID]Points, len(s.Ranking))
	if len(s.Ranking) == 0 {
		return out, nil
	}
	low, high := s.Ranking[0].Score, s.Ranking[0].Score
	for _, r := range s.Ranking {
		low, high = min(low, r.Score), max(high, r.Score)
	}
	from, whole := big.NewInt(0), big.NewInt(0)
	switch normalization {
	case NormalizeNone:
		whole.SetInt64(int64(FullWeight))
	case NormalizeMax:
		whole.SetInt64(int64(max(high, 0)))
	case NormalizeMinMax:
		from.SetInt64(int64(low))
		whole.Sub(big.NewInt(int64(high)), from)
	default:
		return nil, fmt.Errorf("scoring: unknown normalization %q", normalization)
	}
	for _, r := range s.Ranking {
		if whole.Sign() == 0 {
			out[r.EntrantID] = 0
			if normalization == NormalizeMinMax {
				out[r.EntrantID] = s.Weight
			}
			continue
		}
		part := new(big.Int).Sub(big.NewInt(int64(r.Score)), from)
		part = divide(part.Mul(part, big.NewInt(int64(s.Weight))), whole)
		if normalization == NormalizeMax && part.Sign() < 0 {
			part.SetInt64(0)
		}
		if !part.IsInt64() {
			return nil, errOverflow
		}
		out[r.EntrantID] = Points(part.Int64())
	}
	return out, nil
}

// divide is a/b rounded to the nearest whole number, half up; b is above 0.
func divide(a, b *big.Int) *big.Int {
	twice := new(big.Int).Lsh(a, 1)
	// Div rounds down for a b above 0, a negative a included.
	return twice.Div(twice.Add(twice, b), new(big.Int).Lsh(b, 1))
}

// PlacePoints is what table gives for each place of the ranking, the first one
// first: Entrants that share a place get the same, and nothing past its end.
func PlacePoints(ranking []Ranked, table []Points) map[uuid.UUID]Points {
	out := make(map[uuid.UUID]Points, len(ranking))
	for _, r := range ranking {
		out[r.EntrantID] = 0
		if r.Rank <= len(table) {
			out[r.EntrantID] = table[r.Rank-1]
		}
	}
	return out
}

// Total adds up what the Stages gave.
func Total(parts ...Points) (Points, error) {
	var out Points
	for _, p := range parts {
		sum, ok := add(out, p)
		if !ok {
			return 0, errOverflow
		}
		out = sum
	}
	return out, nil
}

// ParseSum reads what String or MarshalJSON wrote of a computed score, which
// may be more than one value in a request may be (MaxPoints).
func ParseSum(raw json.Number) (Points, error) {
	whole, frac, _ := strings.Cut(string(raw), ".")
	units := strings.TrimPrefix(whole, "-")
	if len(frac) > 3 || !digits(frac) || units == "" || !digits(units) {
		return 0, ErrInvalidPoints
	}
	v, ok := new(big.Int).SetString(whole+frac+strings.Repeat("0", 3-len(frac)), 10)
	if !ok || !v.IsInt64() {
		return 0, ErrInvalidPoints
	}
	return Points(v.Int64()), nil
}
