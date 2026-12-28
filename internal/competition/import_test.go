package competition_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func TestServiceImportTotals(t *testing.T) {
	t.Parallel()
	runImportTotals(t, newFixture(t, memoryStore))
}

func TestPostgresImportTotals(t *testing.T) {
	f, _ := postgresFixture(t)
	runImportTotals(t, f)
}

func TestServiceImportTeams(t *testing.T) {
	t.Parallel()
	runImportOfTeams(t, newFixture(t, memoryStore))
}

func TestPostgresImportTeams(t *testing.T) {
	f, _ := postgresFixture(t)
	runImportOfTeams(t, f)
}

func TestServiceImportVerdicts(t *testing.T) {
	t.Parallel()
	runImportVerdicts(t, newFixture(t, memoryStore))
}

func TestPostgresImportVerdicts(t *testing.T) {
	f, _ := postgresFixture(t)
	runImportVerdicts(t, f)
}

func (f fixture) previewImport(t *testing.T, id uuid.UUID, in competition.ImportInput) competition.ImportPreview {
	t.Helper()
	out, err := f.svc.PreviewImport(t.Context(), agcLeader, id, in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// importNow previews in and writes what the preview shows, refused rows left
// out.
func (f fixture) importNow(t *testing.T, id uuid.UUID, in competition.ImportInput) competition.Import {
	t.Helper()
	in.BasedOn, in.SkipRefused = f.previewImport(t, id, in).BasedOn, true
	out, err := f.svc.ImportResults(t.Context(), agcLeader, id, in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func refusals(p competition.ImportPreview) string {
	var out []string
	for _, r := range p.Refused {
		out = append(out, strings.TrimRight(fmt.Sprintf("%d %s x%d %s", r.Line, r.Code, r.Rows, r.Item), " "))
	}
	return strings.Join(out, ", ")
}

func importWarnings(p competition.ImportPreview) string { return warningCounts(p.Warnings) }

func warningCounts(warnings []competition.ImportWarning) string {
	var out []string
	for _, w := range warnings {
		out = append(out, fmt.Sprintf("%s:%d", w.Code, w.Count))
	}
	return strings.Join(out, " ")
}

// CTFd's scoreboard of people becomes their scores: the preview writes
// nothing and says what the import would leave out, no answer repeats an
// address, the source's place breaks a tie where the Stage says so, a typed
// score corrects an imported one, and the revert takes back the rest.
func runImportTotals(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c := f.create(t)
	var tickets []ticket.Ticket
	var entrants []uuid.UUID
	for _, name := range []string{"Ada", "Grace", "Linus"} {
		tk := f.guest(t, name, "Yılmaz")
		added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, ids(tk.ID))
		if err != nil {
			t.Fatal(err)
		}
		tickets, entrants = append(tickets, tk), append(entrants, added[0].ID)
	}
	outsider := f.guest(t, "Alan", "Turing")
	own := f.owned(t, agcLeader)
	if _, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, ids(own.ID)); err != nil {
		t.Fatal(err)
	}

	file := []byte(strings.Join([]string{
		"place,user name,user id,user email,score,user bracket id,user bracket name",
		"1,ada,4," + strings.ToUpper(tickets[0].GuestEmail) + ",300,,",
		"2,grace,7," + tickets[1].GuestEmail + ",300,,",
		"3,alan,9," + outsider.GuestEmail + ",200,,",
		"4,\"=HYPERLINK(\"\"http://x\"\")\",11,kimse@example.test,100,,",
		"5,lider,12," + agcLeader.ID + "@example.test,50,,",
		"6,ada2,13," + tickets[0].GuestEmail + ",40,,",
	}, "\r\n"))
	in := competition.ImportInput{Format: competition.ImportCTFd, File: file}
	preview := f.previewImport(t, c.ID, in)
	if got := refusals(preview); got != "4 not_entrant x1, 5 entrant_not_found x1, 6 own_entrant x1, 7 duplicate_entrant x1" {
		t.Fatalf("refused %s", got)
	}
	if preview.Rows != 6 || preview.Written != 2 || len(preview.Entrants) != 2 || preview.Entrants[0].DisplayName != "Ada Yılmaz" ||
		*preview.Entrants[1].Points != pts(300) || *preview.Entrants[1].ExternalRank != 2 {
		t.Fatalf("preview %+v", preview)
	}
	if got := importWarnings(preview); got != "external_rank_unused:2 entrants_missing:2" {
		t.Fatalf("warnings %s", got)
	}
	raw, _ := json.Marshal(preview)
	for _, address := range []string{tickets[0].GuestEmail, outsider.GuestEmail, "kimse@example.test"} {
		if strings.Contains(strings.ToLower(string(raw)), address) {
			t.Fatalf("the preview repeats %s", address)
		}
	}
	if rows, err := f.svc.Entries(ctx, agcLeader, c.ID); err != nil || len(rows) != 0 {
		t.Fatalf("a preview wrote %d rows, %v", len(rows), err)
	}

	in.BasedOn = strings.Repeat("0", 64)
	if _, err := f.svc.ImportResults(ctx, agcLeader, c.ID, in); !errors.Is(err, competition.ErrImportChanged) {
		t.Fatalf("another preview's import: %v", err)
	}
	in.BasedOn = preview.BasedOn
	var refused *competition.ImportRefusedError
	if _, err := f.svc.ImportResults(ctx, agcLeader, c.ID, in); !errors.As(err, &refused) || len(refused.Refused) != 4 {
		t.Fatalf("refused rows not left out: %v", err)
	}
	if _, err := f.svc.PreviewImport(ctx, agcMember, c.ID, in); !errors.Is(err, competition.ErrForbidden) {
		t.Fatalf("a member without the right: %v", err)
	}
	in.SkipRefused, in.RequestKey = true, "anahtar-1"
	made, err := f.svc.ImportResults(ctx, agcLeader, c.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if made.Rows != 6 || made.Written != 2 || made.Live != 2 || made.Basis != "leader" || made.FileSHA256 != preview.FileSHA256 || made.RecordedAt.IsZero() {
		t.Fatalf("import %+v", made)
	}
	if again, err := f.svc.ImportResults(ctx, agcLeader, c.ID, in); err != nil || again.ID != made.ID || again.Live != 2 {
		t.Fatalf("the same request again: %+v %v", again, err)
	}
	other := in
	other.File = append([]byte{}, file[:len(file)-1]...)
	if _, err := f.svc.ImportResults(ctx, agcLeader, c.ID, other); !errors.Is(err, competition.ErrIdempotencyConflict) {
		t.Fatalf("the key with another file: %v", err)
	}
	in.RequestKey = ""
	if _, err := f.svc.ImportResults(ctx, agcLeader, c.ID, in); !errors.Is(err, competition.ErrImportChanged) {
		t.Fatalf("the same preview twice: %v", err)
	}
	preview = f.previewImport(t, c.ID, in)
	if preview.Written != 0 || len(preview.Skipped) != 1 || preview.Skipped[0] != (competition.ImportSkip{Code: "already_recorded", Rows: 2}) ||
		preview.Warnings[0].Code != competition.WarnFileImported || *preview.Warnings[0].ImportID != made.ID {
		t.Fatalf("the file again: %+v", preview)
	}
	in.BasedOn = preview.BasedOn
	if _, err := f.svc.ImportResults(ctx, agcLeader, c.ID, in); !errors.Is(err, competition.ErrNothingToImport) {
		t.Fatalf("nothing new: %v", err)
	}

	rows, err := f.svc.Entries(ctx, agcLeader, c.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("ledger %+v %v", rows, err)
	}
	for _, row := range rows {
		if row.Source != scoring.SourceImport(made.ID) || *row.ImportID != made.ID || row.ExternalRank == nil || row.Basis != "leader" {
			t.Fatalf("row %+v", row)
		}
	}
	if got := f.ranks(t, c, entrants[:2]); got[0] != 1 || got[1] != 1 {
		t.Fatalf("ranks without the source's places %v", got)
	}
	if _, err := f.svc.UpdateStage(ctx, agcLeader, c.ID, c.Stages[0].ID, competition.StageInput{
		Config: json.RawMessage(`{"tieChain": ["external_rank", "shared"]}`), Reason: "Eşitlik kaynaktaki sırayla",
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.ranks(t, c, entrants[:2]); got[0] != 1 || got[1] != 2 {
		t.Fatalf("ranks with the source's places %v", got)
	}

	// An imported score is corrected as a typed one is, and a new total for
	// its Entrant is refused, not summed.
	var grace competition.Entry
	for _, row := range rows {
		if row.EntrantID == entrants[1] {
			grace = row
		}
	}
	var changed *competition.ScoreChangedError
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrants[1], Points: pts(310)}); !errors.As(err, &changed) {
		t.Fatalf("a typed score over an imported one: %v", err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrants[1], Points: pts(310), ReplacesID: &grace.ID, Reason: "Geç gelen bayrak"}); err != nil {
		t.Fatal(err)
	}
	csv := competition.ImportInput{Format: competition.ImportCSV, File: []byte("Ad Soyad;Puan;Derece\nGrace  yılmaz;120,5;1\nLinus Yılmaz;120,5;\n")}
	if got := refusals(f.previewImport(t, c.ID, csv)); got != "2 score_exists x1" {
		t.Fatalf("refused %s", got)
	}
	second := f.importNow(t, c.ID, csv)

	if _, err := f.svc.RevertImport(ctx, agcLeader, c.ID, made.ID, "  "); !errors.Is(err, competition.ErrReasonRequired) {
		t.Fatalf("a revert without a reason: %v", err)
	}
	reverted, err := f.svc.RevertImport(ctx, agcLeader, c.ID, made.ID, "Yanlış dosya")
	if err != nil || reverted.Live != 0 || reverted.RevertedAt == nil || reverted.RevertReason != "Yanlış dosya" || reverted.RevertedBasis != "leader" {
		t.Fatalf("reverted %+v %v", reverted, err)
	}
	if _, err := f.svc.RevertImport(ctx, agcLeader, c.ID, made.ID, "Yine"); !errors.Is(err, competition.ErrImportReverted) {
		t.Fatalf("reverted twice: %v", err)
	}
	if _, err := f.svc.RevertImport(ctx, agcLeader, c.ID, uuid.New(), "Yok"); !errors.Is(err, competition.ErrImportNotFound) {
		t.Fatalf("an unknown import: %v", err)
	}
	board, err := f.svc.Leaderboard(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	scores := map[uuid.UUID]scoring.Points{}
	for _, row := range board.Rows {
		if row.Score != nil {
			scores[row.EntrantID] = *row.Score
		}
	}
	if len(scores) != 2 || scores[entrants[1]] != pts(310) || scores[entrants[2]] != pts(120.5) {
		t.Fatalf("the board after the revert %v", scores)
	}
	if rows, err := f.svc.Entries(ctx, agcLeader, c.ID); err != nil || len(rows) != 4 {
		t.Fatalf("the ledger keeps every row: %d %v", len(rows), err)
	}
	restored, err := f.svc.RestoreEntry(ctx, agcLeader, c.ID, rows[0].ID, nil, "Bu satır doğruydu")
	if rows[0].EntrantID != entrants[0] {
		restored, err = f.svc.RestoreEntry(ctx, agcLeader, c.ID, rows[1].ID, nil, "Bu satır doğruydu")
	}
	if err != nil || restored.Source != scoring.SourceManual || restored.ExternalRank == nil || *restored.ExternalRank != 1 {
		t.Fatalf("restored %+v %v", restored, err)
	}

	list, err := f.svc.Imports(ctx, agcLeader, c.ID)
	if err != nil || len(list) != 2 || list[0].ID != second.ID || list[0].Live != 1 || list[1].RevertedAt == nil {
		t.Fatalf("imports %+v %v", list, err)
	}
	history, err := f.svc.History(ctx, agcLeader, c.ID)
	if err != nil || history[0].Kind != audit.ImportReverted || *history[0].Data.ImportID != made.ID || history[0].Data.Rows != 1 || history[1].Kind != audit.ResultsImported {
		t.Fatalf("history %+v %v", history, err)
	}

	// A version published from imported rows reads back whole.
	f.run(t, c)
	published := f.publish(t, c.ID, "")
	if got := f.result(t, c.ID, published.Version); len(got.Rows) == 0 {
		t.Fatalf("published %+v", got)
	}
}

// CTFd's scoreboard of teams is matched by the team's name, a mapping saying
// which is which where the names differ; the member rows under a team are not
// results. Nobody imports a score of the team they are in, nor takes one
// back.
func runImportOfTeams(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	a, b, d := f.guest(t, "Ada", "Lovelace"), f.guest(t, "Grace", "Hopper"), f.guest(t, "Alan", "Turing")
	kediler, kopekler := f.team(t, c.ID, "Işıklı Kediler", a.ID, b.ID), f.team(t, c.ID, "Köpekler", d.ID)
	mine := f.team(t, c.ID, "Düzenleyenler", f.owned(t, agcLeader).ID)
	gone := f.team(t, c.ID, "Gidenler", f.guest(t, "Giden", "Kişi").ID)
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, gone.ID, "Gelmedi"); err != nil {
		t.Fatal(err)
	}
	file := strings.Join([]string{
		"place,team,team id,score,member name,member id,member email,member score",
		"1,IŞIKLI  KEDİLER,1,500,,,,",
		",,,,ada,1,ada@example.test,300",
		",,,,grace,2,grace@example.test,200",
		"2,dogs,2,400,,,,",
		",,,,alan,3,alan@example.test,400",
		"3,Düzenleyenler,3,300,,,,",
		"4,Gidenler,4,200,,,,",
	}, "\n")
	in := competition.ImportInput{Format: competition.ImportCTFd, File: []byte(file), Mapping: []byte("Hesap,Takım Adı\nDOGS,köpekler\n")}
	preview := f.previewImport(t, c.ID, in)
	if got := refusals(preview); got != "7 own_entrant x1, 8 entrant_inactive x1" {
		t.Fatalf("refused %s", got)
	}
	if preview.Rows != 4 || len(preview.Entrants) != 2 || preview.Entrants[0].EntrantID != kediler.ID || preview.Entrants[1].EntrantID != kopekler.ID ||
		preview.Entrants[1].Source != "dogs" || preview.Entrants[1].Kind != competition.KindTeam {
		t.Fatalf("preview %+v", preview)
	}
	in.Mapping = nil
	if got := refusals(f.previewImport(t, c.ID, in)); !strings.HasPrefix(got, "5 entrant_not_found x1") {
		t.Fatalf("without the mapping %s", got)
	}
	for _, bad := range []string{"Hesap,Takım Adı\nDOGS,Köpekler\ndogs,Işıklı Kediler\n", "Hesap\nDOGS\n", "Hesap,Takım Adı\nDOGS,\n"} {
		in.Mapping = []byte(bad)
		_, err := f.svc.PreviewImport(ctx, agcLeader, c.ID, in)
		wantInvalidReason(t, err, competition.ErrImportMapping)
	}

	// The YK member may import that team's result, and then its own member
	// may not take the import back.
	in.Mapping = nil
	theirs, err := f.svc.PreviewImport(ctx, ykMember, c.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	in.BasedOn, in.SkipRefused = theirs.BasedOn, true
	made, err := f.svc.ImportResults(ctx, ykMember, c.ID, in)
	if err != nil || made.Written != 2 {
		t.Fatalf("imported %+v %v", made, err)
	}
	if _, err := f.svc.RevertImport(ctx, agcLeader, c.ID, made.ID, "Puanım düşük"); !errors.Is(err, competition.ErrOwnEntrant) {
		t.Fatalf("a revert of one's own team's score: %v", err)
	}
	if got := f.ranks(t, c, ids(kediler.ID, mine.ID)); got[0] != 1 || got[1] != 2 {
		t.Fatalf("ranks %v", got)
	}

	// A person's name finds their team too, unless two teams have one.
	people := competition.ImportInput{Format: competition.ImportCSV, File: []byte("ad;puan\nAlan Turing;10\n")}
	if preview := f.previewImport(t, c.ID, people); preview.Written != 1 || preview.Entrants[0].EntrantID != kopekler.ID {
		t.Fatalf("a member's row %+v", preview)
	}
	f.team(t, c.ID, "Balıklar", f.guest(t, "Alan", "Turing").ID)
	if got := refusals(f.previewImport(t, c.ID, people)); got != "2 entrant_ambiguous x1" {
		t.Fatalf("two of a name %s", got)
	}
}

// codeforces is contest.status' answer with a submission per row: handle,
// question, verdict, minute, kind of participation.
func codeforces(rows ...[5]any) []byte {
	result := []map[string]any{}
	for _, r := range rows {
		at, ok := r[3].(time.Time)
		if !ok {
			at = *minute(r[3].(int))
		}
		s := map[string]any{
			"id": 1, "contestId": 100003, "creationTimeSeconds": at.Unix(), "relativeTimeSeconds": int(at.Sub(stageStart).Seconds()),
			"problem": map[string]any{"contestId": 100003, "index": r[1], "name": "x", "type": "PROGRAMMING", "tags": []string{}},
			"author":  map[string]any{"contestId": 100003, "participantType": r[4], "ghost": false, "members": []map[string]any{{"handle": r[0]}}},
		}
		if r[2] != "" {
			s["verdict"] = r[2]
		}
		result = append(result, s)
	}
	raw, _ := json.Marshal(map[string]any{"status": "OK", "result": result})
	return raw
}

// Submissions become verdicts: only those made in the contest, with a verdict
// core knows, inside the Stage's window. The same file again, or a longer one
// of the same contest, writes only what is new.
func runImportVerdicts(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	pr := f.problems(t, 2)
	if _, err := pr.set(t, competition.StageInput{EndsAt: sent(minute(120))}); err != nil {
		t.Fatal(err)
	}
	entrants, err := f.svc.Entrants(ctx, agcLeader, pr.id)
	if err != nil {
		t.Fatal(err)
	}
	mapping := fmt.Appendf(nil, "handle;ticketId\nada_l;%s\nghopper;%s\n", entrants[0].Members[0].TicketID, entrants[1].Members[0].TicketID)
	rows := [][5]any{
		{"Ada_L", "A", "WRONG_ANSWER", 5, "CONTESTANT"},
		{"Ada_L", "A", "WRONG_ANSWER", 5, "CONTESTANT"},
		{"Ada_L", "a", "OK", 10, "CONTESTANT"},
		{"ghopper", "B", "COMPILATION_ERROR", 11, "CONTESTANT"},
		{"ghopper", "B", "OK", 12, "CONTESTANT"},
		{"ghopper", "C", "OK", 13, "CONTESTANT"},
		{"ghopper", "A", "TESTING", 14, "CONTESTANT"},
		{"ghopper", "A", "", 14, "CONTESTANT"},
		{"ghopper", "A", "OK", 121, "CONTESTANT"},
		{"ghopper", "A", "OK", 500, "PRACTICE"},
		{"turing", "A", "OK", 20, "CONTESTANT"},
		{"turing", "B", "OK", 21, "CONTESTANT"},
	}
	in := competition.ImportInput{Format: competition.ImportCodeforces, File: codeforces(rows[:5]...), Mapping: mapping}
	first := f.importNow(t, pr.id, in)
	if first.Rows != 5 || first.Written != 5 {
		t.Fatalf("import %+v", first)
	}
	in.File = codeforces(rows...)
	preview := f.previewImport(t, pr.id, in)
	if got := refusals(preview); got != "6 unknown_item x1 C, 7 verdict_unknown x2, 9 verdict_outside_stage x1, 11 entrant_not_found x2" {
		t.Fatalf("refused %s", got)
	}
	if preview.Written != 0 || preview.Rows != 12 || fmt.Sprint(preview.Skipped) != "[{already_recorded 5} {not_contestant 1}]" {
		t.Fatalf("preview %+v", preview)
	}
	board, err := f.svc.Leaderboard(ctx, agcLeader, pr.id)
	if err != nil || len(board.Rows) != 2 || *board.Rows[0].Score != pts(200) || *board.Rows[1].Score != pts(100) {
		t.Fatalf("board %+v %v", board.Rows, err)
	}

	// The same from a spreadsheet, whose times are Istanbul's.
	csv := competition.ImportInput{Format: competition.ImportCSV, File: []byte(strings.Join([]string{
		"Ad Soyad;Soru;Sonuç;Zaman",
		"Yarışmacı A;B;Kabul;01.12.2026 13:30",
		"Yarışmacı A;B;Ret;2026-12-01T10:20:00Z",
		"Yarışmacı A;B;Kabul;",
		"Yarışmacı A;B;Kabul;dün",
		"Yarışmacı A;B;Yarım;01.12.2026 13:30",
		"Yarışmacı A;ada@example.test;Kabul;01.12.2026 13:30",
	}, "\n"))}
	preview = f.previewImport(t, pr.id, csv)
	if got := refusals(preview); got != "4 verdict_time_required x1, 5 time_invalid x1, 6 verdict_unknown x1, 7 unknown_item x1 a***@example.test" {
		t.Fatalf("refused %s", got)
	}
	if preview.Written != 2 || *preview.Entrants[0].Accepted != 1 || preview.Entrants[0].Points != nil {
		t.Fatalf("preview %+v", preview)
	}
	f.importNow(t, pr.id, csv)
	ledger, err := f.svc.Entries(ctx, agcLeader, pr.id)
	if err != nil {
		t.Fatal(err)
	}
	at := 0
	for _, row := range ledger {
		if row.Verdict == scoring.Accepted && row.OccurredAt.Equal(*minute(30)) || row.Verdict == scoring.Rejected && row.OccurredAt.Equal(*minute(20)) {
			at++
		}
	}
	if at != 2 {
		t.Fatalf("times %+v", ledger)
	}
	if _, err := f.svc.RevertImport(ctx, agcLeader, pr.id, first.ID, "Yanlış yarışma"); err != nil {
		t.Fatal(err)
	}
	if preview := f.previewImport(t, pr.id, in); preview.Written != 5 {
		t.Fatalf("after a revert the rows may come again: %+v", preview)
	}

	// The file has to be one for the Stage.
	for want, bad := range map[competition.InvalidReason]competition.ImportInput{
		competition.ErrImportFormatStage:     {Format: competition.ImportCTFd, File: []byte("place,user name,user email,score\n1,a,b,3")},
		competition.ErrImportMappingRequired: {Format: competition.ImportCodeforces, File: in.File},
		competition.ErrImportFormat:          {Format: "domjudge", File: in.File},
		competition.ErrImportResultColumns:   {Format: competition.ImportCSV, File: []byte("ad;puan\na;3\n")},
	} {
		_, err := f.svc.PreviewImport(ctx, agcLeader, pr.id, bad)
		wantInvalidReason(t, err, want)
	}
	for _, bad := range []string{`{"status":"FAILED","comment":"contestId: You have to be authenticated to use this method"}`, `[`, ``} {
		if _, err := f.svc.PreviewImport(ctx, agcLeader, pr.id, competition.ImportInput{Format: competition.ImportCodeforces, File: []byte(bad), Mapping: mapping}); !errors.Is(err, ticket.ErrImportUnreadable) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	var size *competition.ImportSizeError
	if _, err := f.svc.PreviewImport(ctx, agcLeader, pr.id, competition.ImportInput{Format: competition.ImportCSV, File: make([]byte, competition.MaxImportFileBytes+1)}); !errors.As(err, &size) || size.Rows {
		t.Fatalf("a file too large: %v", err)
	}
	many := "ad;soru;sonuç;zaman\n" + strings.Repeat("Yarışmacı A;A;Ret;2026-12-01T10:20:00Z\n", competition.MaxImportedRows+1)
	if _, err := f.svc.PreviewImport(ctx, agcLeader, pr.id, competition.ImportInput{Format: competition.ImportCSV, File: []byte(many)}); !errors.As(err, &size) || !size.Rows {
		t.Fatalf("too many rows: %v", err)
	}
}

// The Competition's staff import and revert as they write scores.
func TestServiceStaffImport(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	people := &club{}
	f = f.withClub(people)
	c := f.create(t)
	if _, err := f.svc.AddEntrants(t.Context(), agcLeader, c.ID, ids(f.guest(t, "Ada", "Lovelace").ID)); err != nil {
		t.Fatal(err)
	}
	in := competition.ImportInput{Format: competition.ImportCSV, File: []byte("ad;puan\nAda Lovelace;10\n")}
	staff := f.member(t, people, "Grace", "Hopper")
	if _, err := f.svc.PreviewImport(t.Context(), staff, c.ID, in); !errors.Is(err, competition.ErrForbidden) && !errors.Is(err, competition.ErrNotFound) {
		t.Fatalf("before the assignment: %v", err)
	}
	f.assigned(t, c.ID, staff)
	preview, err := f.svc.PreviewImport(t.Context(), staff, c.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	in.BasedOn = preview.BasedOn
	made, err := f.svc.ImportResults(t.Context(), staff, c.ID, in)
	if err != nil || made.Basis != "staff" {
		t.Fatalf("import %+v %v", made, err)
	}
	if _, err := f.svc.RevertImport(t.Context(), staff, c.ID, made.ID, "Yanlış"); err != nil {
		t.Fatal(err)
	}
}

func TestServiceExportLeaderboard(t *testing.T) {
	t.Parallel()
	runExportLeaderboard(t, newFixture(t, memoryStore))
}

func TestPostgresExportLeaderboard(t *testing.T) {
	f, _ := postgresFixture(t)
	runExportLeaderboard(t, f)
}

// The addresses come only to who reads the Event's Tickets, and the lifecycle
// record says who took them; the board itself is the leaderboard.
func runExportLeaderboard(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamSettings(allMembers{})))
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	a, b := f.guest(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds")
	deleted := f.registered(t, "Alan", "Turing")
	team := f.team(t, c.ID, "Kediler", a.ID, b.ID, deleted.ID)
	// Neither a deleted account nor an Entrant that is not in the file.
	if _, err := f.users.RequestDeletion(ctx, *deleted.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	gone := f.team(t, c.ID, "Gidenler", f.guest(t, "Giden", "Kişi").ID)
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, gone.ID, "Gelmedi"); err != nil {
		t.Fatal(err)
	}
	owner, err := f.users.Get(ctx, *b.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	kinds := func() int {
		history, err := f.svc.History(ctx, agcLeader, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range history {
			if e.Kind == audit.EmailsExported && e.Data.Rows == 2 && e.Basis == "leader" {
				n++
			}
		}
		return n
	}
	plain, err := f.svc.ExportLeaderboard(ctx, agcMember, c.ID, nil, false)
	if err != nil || plain.Emails != nil || plain.CompetitionName != c.Name || len(plain.Rows) != 1 || kinds() != 0 {
		t.Fatalf("without addresses %+v %v", plain, err)
	}
	if _, err := f.svc.ExportLeaderboard(ctx, agcMember, c.ID, nil, true); !errors.Is(err, competition.ErrForbidden) || kinds() != 0 {
		t.Fatalf("a member through the setting: %v", err)
	}
	with, err := f.svc.ExportLeaderboard(ctx, agcLeader, c.ID, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	got := with.Emails[team.ID]
	if len(with.Emails) != 1 || len(got) != 2 || !slices.Contains(got, a.GuestEmail) || !slices.Contains(got, owner.Email) || kinds() != 1 {
		t.Fatalf("addresses %v, %d rows", with.Emails, kinds())
	}
}
