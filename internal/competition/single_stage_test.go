package competition

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// testdata/single-stage.json is what a Competition with one Stage answered,
// and the digests its result had, before a Competition could have several:
// neither may change, for the panel reads the answers and the digests of
// published versions are compared with the ones of today.
func TestSingleStageAnswersAreAsBefore(t *testing.T) {
	t.Parallel()
	var got bytes.Buffer
	enc := json.NewEncoder(&got)
	enc.SetIndent("", "  ")
	if err := enc.Encode(singleStageAnswers(t)); err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile("testdata/single-stage.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), golden) {
		t.Errorf("a single Stage's answers changed:\n%s", got.String())
	}
}

func goldenID(name string) uuid.UUID { return uuid.NewSHA1(uuid.NameSpaceOID, []byte(name)) }

func singleStageAnswers(t *testing.T) map[string]any {
	t.Helper()
	start := time.Date(2026, 3, 5, 15, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }
	points := func(p int64) *scoring.Points { return new(scoring.Points(p * scoring.Scale)) }
	competitionID, by := goldenID("competition"), goldenID("organizer")

	var l stageLedger
	names := []string{"Ada", "Bora", "Can", "Derya", "Ece", "Fırat"}
	for i, name := range names {
		e := Entrant{
			ID: goldenID(name), CompetitionID: competitionID, Kind: KindIndividual, Status: EntrantActive, DisplayName: name + " Işık",
			Members:   []Member{{TicketID: goldenID("ticket " + name), TicketType: "GUEST", DisplayName: name + " Işık"}},
			CreatedAt: at(-60 + i),
		}
		switch name {
		case "Can":
			e.Kind, e.TeamName, e.DisplayName = KindTeam, "Kara Delik", "Kara Delik"
		case "Derya":
			e.NameHidden = true
		case "Ece":
			e.Status = EntrantWithdrawn
		}
		l.entrants = append(l.entrants, e)
	}
	l.awards = []Award{
		{ID: goldenID("first"), Position: 1, Title: "Birincilik", Kind: AwardRankRange, RankFrom: new(1), RankTo: new(1), Recipients: []uuid.UUID{}},
		{ID: goldenID("jury"), Position: 2, Title: "Jüri özel", Kind: AwardManual, Recipients: []uuid.UUID{goldenID("Bora")}},
	}

	out := map[string]any{}
	for _, strategy := range []string{scoring.SourceManual, "problems"} {
		stage := Stage{
			ID: goldenID("stage " + strategy), CompetitionID: competitionID, Position: 1, Strategy: strategy, Config: json.RawMessage(`{}`), ConfigVersion: 3,
			StartsAt: new(start), EndsAt: new(at(180)), Visibility: VisibilityFrozen, FreezeAt: new(at(120)), CreatedAt: at(-90), UpdatedAt: at(-30),
		}
		l := l
		if strategy == scoring.SourceManual {
			for i, row := range []struct {
				name   string
				points int64
			}{{"Ada", 60}, {"Bora", 50}, {"Can", 60}, {"Derya", 30}, {"Ece", 90}} {
				l.entries = append(l.entries, Entry{
					ID: goldenID("entry " + row.name), CompetitionID: competitionID, StageID: stage.ID, EntrantID: goldenID(row.name),
					Source: scoring.SourceManual, Points: points(row.points), OccurredAt: at(10 * (i + 1)), RecordedAt: at(10 * (i + 1)), RecordedBy: &by, Basis: "leader",
				})
			}
			l.adjustments = []Adjustment{
				{ID: goldenID("bonus"), CompetitionID: competitionID, StageID: stage.ID, EntrantID: goldenID("Bora"), Kind: AdjustmentBonus, Points: points(10),
					Reason: "Bonus soru", OccurredAt: at(70), RecordedAt: at(70), RecordedBy: &by, Basis: "leader"},
				{ID: goldenID("tiebreak"), CompetitionID: competitionID, StageID: stage.ID, EntrantID: goldenID("Can"), Kind: AdjustmentTiebreak,
					AheadOf: []uuid.UUID{goldenID("Ada"), goldenID("Bora")}, Reason: "Ani ölüm turu", OccurredAt: at(80), RecordedAt: at(80), RecordedBy: &by, Basis: "leader"},
			}
		} else {
			stage.Config = json.RawMessage(`{"preset":"icpc"}`)
			for i, key := range []string{"A", "B"} {
				stage.items = append(stage.items, Item{ID: goldenID("item " + key), StageID: stage.ID, Position: i + 1, Key: key, Config: emptyConfig})
			}
			for i, row := range []struct {
				name, key string
				verdict   scoring.Verdict
			}{{"Ada", "A", scoring.Rejected}, {"Ada", "A", scoring.Accepted}, {"Bora", "A", scoring.Accepted}, {"Bora", "B", scoring.Accepted}, {"Can", "B", scoring.Rejected}} {
				l.entries = append(l.entries, Entry{
					ID: uuid.NewSHA1(stage.ID, []byte{byte(i)}), CompetitionID: competitionID, StageID: stage.ID, EntrantID: goldenID(row.name),
					Source: scoring.SourceManual, ItemID: new(goldenID("item " + row.key)), Verdict: row.verdict, OccurredAt: at(20 * (i + 1)), RecordedAt: at(20 * (i + 1)),
				})
			}
		}
		c := Competition{
			ID: competitionID, EventID: goldenID("event"), OwnerTeam: "AGC", ScorePresets: []scoring.Points{}, Slug: "agc-hafta-1", Name: "AGC Hafta 1",
			EntrantMode: ModeBoth, Status: StatusRunning, Stages: []Stage{stage}, PublicResults: true, CreatedBy: &by, CreatedAt: at(-90), UpdatedAt: at(-30),
		}
		standings, err := l.rank(stage)
		if err != nil {
			t.Fatal(err)
		}
		answers := map[string]any{"competition": c, "leaderboard": l.table(stage, standings)}
		d, err := l.draft(c)
		if err != nil {
			t.Fatal(err)
		}
		c.LatestResult = &LatestResult{Version: 1, PublishedAt: at(200), standingsHash: d.standingsHash, names: shownNames(d.rows)}
		second, err := l.draft(c)
		if err != nil {
			t.Fatal(err)
		}
		answers["result"] = map[string]any{
			"basedOn": d.basedOn, "standingsHash": d.standingsHash, "rows": d.rows, "unscored": d.unscored, "shared": d.shared,
			"basedOnAfterFirst": second.basedOn, "nothingNew": second.nothingNew(c.LatestResult),
		}
		c.LatestResult = nil
		for when, now := range map[string]time.Time{"live": at(60), "frozen": at(150)} {
			board, err := newVisibleTable(c, PublicEvent{Name: "AGC", StartsAt: &start}, "AGC", AudienceEveryone, now,
				func() ([]ResultRow, error) { return nil, nil }, func() (stageLedger, Past, error) { return l, Past{}, nil })
			if err != nil {
				t.Fatal(err)
			}
			answers["public "+when] = board
			answers["view "+when] = tableView(c, true, now)
		}
		out[strategy] = answers
	}
	return out
}
