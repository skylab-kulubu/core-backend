package attendeeexport

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// MakeLeaderboard is a Competition's leaderboard as a CSV file
// (docs/competitions.md "Leaderboard"): the places and scores with the name
// the leaderboard shows, a column for each of the Stage's questions or judged
// criteria, and the
// e-mail addresses only when b has them.
func MakeLeaderboard(b competition.LeaderboardExport, now time.Time) (File, error) {
	t := Table{Sheet: "Sıralama", Columns: []Column{
		{Header: "Derece", Kind: Number}, {Header: "Yarışmacı"}, {Header: "Tür"},
		{Header: "Puan", Kind: Decimal}, {Header: "Ceza ve ek puan", Kind: Decimal},
	}}
	inMinutes, inSeconds := false, false
	for _, row := range b.Rows {
		inMinutes, inSeconds = inMinutes || row.PenaltyTime != nil, inSeconds || row.PenaltySeconds != nil
	}
	if inMinutes {
		t.Columns = append(t.Columns, Column{Header: "Ceza süresi (dk)", Kind: Number})
	}
	if inSeconds {
		t.Columns = append(t.Columns, Column{Header: "Ceza süresi (sn)", Kind: Number})
	}
	partly := slices.ContainsFunc(b.Rows, func(row competition.LeaderboardRow) bool { return row.PartiallyJudged })
	if partly {
		t.Columns = append(t.Columns, Column{Header: "Jüri puanı eksik"})
	}
	of := "Soru "
	if b.Strategy == scoring.StrategyRubric {
		of = "Kriter "
	}
	for _, item := range b.Items {
		t.Columns = append(t.Columns, Column{Header: of + item.Key, Kind: Decimal})
	}
	if b.Emails != nil {
		t.Columns = append(t.Columns, Column{Header: "E-posta"})
	}
	for _, row := range b.Rows {
		kind := "Bireysel"
		if row.Kind == competition.KindTeam {
			kind = "Takım"
		}
		cells := []any{nil, row.DisplayName, kind, decimal(row.Score), decimal(row.Adjustments)}
		if row.Rank != nil {
			cells[0] = *row.Rank
		}
		if inMinutes {
			cells = append(cells, whole(row.PenaltyTime))
		}
		if inSeconds {
			cells = append(cells, whole(row.PenaltySeconds))
		}
		if partly {
			missing := ""
			if row.PartiallyJudged {
				missing = "Evet"
			}
			cells = append(cells, missing)
		}
		for _, item := range b.Items {
			var points any // empty for one never tried, or judged
			for _, result := range row.Items {
				if result.ItemID == item.ID && (result.Solved || result.Attempts > 0 || result.Judges != nil && *result.Judges > 0) {
					points = decimal(&result.Points)
				}
			}
			cells = append(cells, points)
		}
		if b.Emails != nil {
			cells = append(cells, strings.Join(b.Emails[row.EntrantID], ", "))
		}
		t.Rows = append(t.Rows, cells)
	}
	return write(t, "csv", stamped(cmp.Or(Slug(b.CompetitionName), "yarisma"), "siralama", "csv", now))
}

func decimal(p *scoring.Points) any {
	if p == nil {
		return nil
	}
	return float64(*p) / scoring.Scale
}

func whole(n *int64) any {
	if n == nil {
		return nil
	}
	return int(*n)
}
