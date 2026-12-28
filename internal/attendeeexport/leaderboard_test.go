package attendeeexport

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// The penalty time has the column of its unit: minutes by the ICPC rules,
// seconds by the AtCoder ones, none by the others.
func TestLeaderboardPenaltyTime(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		row        competition.LeaderboardRow
		head, cell string
	}{
		"icpc":    {competition.LeaderboardRow{PenaltyTime: new(int64(135))}, `;"Ceza süresi (dk)"`, `;"135"`},
		"atcoder": {competition.LeaderboardRow{PenaltySeconds: new(int64(963))}, `;"Ceza süresi (sn)"`, `;"963"`},
		"fixed":   {},
	} {
		tt.row.Rank, tt.row.DisplayName, tt.row.Score = new(1), "Ada", new(scoring.Points(300*scoring.Scale))
		file, err := MakeLeaderboard(competition.LeaderboardExport{Leaderboard: competition.Leaderboard{
			Rows: []competition.LeaderboardRow{tt.row, {DisplayName: "Grace"}},
		}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		empty := strings.Repeat(`;""`, strings.Count(tt.head, ";"))
		want := "\ufeff\"Derece\";\"Yarışmacı\";\"Tür\";\"Puan\";\"Ceza ve ek puan\"" + tt.head +
			"\r\n\"1\";\"Ada\";\"Bireysel\";\"300\";\"\"" + tt.cell + "\r\n\"\";\"Grace\";\"Bireysel\";\"\";\"\"" + empty + "\r\n"
		if string(file.Body) != want {
			t.Errorf("%s: %q, want %q", name, file.Body, want)
		}
	}
}

// A judged Stage has a column for each criterion, empty for whom no judge
// scored on it, and one that says whose judges are not complete.
func TestLeaderboardOfAJudgedStage(t *testing.T) {
	t.Parallel()
	design, code := competition.Item{ID: uuid.New(), Key: "tasarim"}, competition.Item{ID: uuid.New(), Key: "kod"}
	given := func(item competition.Item, points scoring.Points, judges int) scoring.ItemResult {
		return scoring.ItemResult{ItemID: item.ID, Key: item.Key, Points: points, Judges: &judges}
	}
	file, err := MakeLeaderboard(competition.LeaderboardExport{Items: []competition.Item{design, code}, Leaderboard: competition.Leaderboard{Strategy: scoring.StrategyRubric,
		Rows: []competition.LeaderboardRow{
			{Rank: new(1), DisplayName: "Ada", Score: new(scoring.Points(4500)), Items: []scoring.ItemResult{given(design, 4500, 2), given(code, 0, 2)}},
			{Rank: new(2), DisplayName: "Grace", Score: new(scoring.Points(4000)), Items: []scoring.ItemResult{given(design, 4000, 1), given(code, 0, 0)}, PartiallyJudged: true},
		},
	}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := "\ufeff\"Derece\";\"Yarışmacı\";\"Tür\";\"Puan\";\"Ceza ve ek puan\";\"Jüri puanı eksik\";\"Kriter tasarim\";\"Kriter kod\"" +
		"\r\n\"1\";\"Ada\";\"Bireysel\";\"4,5\";\"\";\"\";\"4,5\";\"0\"\r\n\"2\";\"Grace\";\"Bireysel\";\"4\";\"\";\"Evet\";\"4\";\"\"\r\n"
	if string(file.Body) != want {
		t.Errorf("%q, want %q", file.Body, want)
	}
}
