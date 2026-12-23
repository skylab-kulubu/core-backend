package attendeeexport

import (
	"strings"
	"testing"
	"time"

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
