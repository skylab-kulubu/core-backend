package competition_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

func TestServiceImportVerdictsAgain(t *testing.T) {
	t.Parallel()
	runImportVerdictsAgain(t, newFixture(t, memoryStore))
}

func TestPostgresImportVerdictsAgain(t *testing.T) {
	f, _ := postgresFixture(t)
	runImportVerdictsAgain(t, f)
}

func TestServiceImportSameMinute(t *testing.T) {
	t.Parallel()
	runImportSameMinute(t, newFixture(t, memoryStore))
}

func TestPostgresImportSameMinute(t *testing.T) {
	f, _ := postgresFixture(t)
	runImportSameMinute(t, f)
}

func TestServiceImportWithoutSubtasks(t *testing.T) {
	t.Parallel()
	runImportWithoutSubtasks(t, newFixture(t, memoryStore))
}

func TestPostgresImportWithoutSubtasks(t *testing.T) {
	f, _ := postgresFixture(t)
	runImportWithoutSubtasks(t, f)
}

func TestServiceImportTotalsAgain(t *testing.T) {
	t.Parallel()
	runImportTotalsAgain(t, newFixture(t, memoryStore))
}

func TestPostgresImportTotalsAgain(t *testing.T) {
	f, _ := postgresFixture(t)
	runImportTotalsAgain(t, f)
}

func TestServiceImportRefusalsApart(t *testing.T) {
	t.Parallel()
	runImportRefusalsApart(t, newFixture(t, memoryStore))
}

func TestPostgresImportRefusalsApart(t *testing.T) {
	f, _ := postgresFixture(t)
	runImportRefusalsApart(t, f)
}

func skips(p competition.ImportPreview) string {
	var out []string
	for _, s := range p.Skipped {
		out = append(out, fmt.Sprintf("%s x%d", s.Code, s.Rows))
	}
	return strings.Join(out, ", ")
}

// liveRow is the Competition's one live row that is.
func (f fixture) liveRow(t *testing.T, id uuid.UUID, is func(competition.Entry) bool) competition.Entry {
	t.Helper()
	rows, err := f.svc.Entries(t.Context(), agcLeader, id)
	if err != nil {
		t.Fatal(err)
	}
	var found []competition.Entry
	for _, row := range rows {
		if row.RevokedAt == nil && is(row) {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d live rows, want one: %+v", len(found), found)
	}
	return found[0]
}

func (f fixture) revoke(t *testing.T, id, entry uuid.UUID) {
	t.Helper()
	if _, err := f.svc.Revoke(t.Context(), agcLeader, id, entry, "Sayılmaz"); err != nil {
		t.Fatal(err)
	}
}

// A later file of the same contest never puts a second verdict beside the one
// the ledger has of a submission, and never brings back a result somebody
// revoked by itself; taking the whole import back frees its results.
func runImportVerdictsAgain(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	pr := f.problems(t, 2)
	entrants, err := f.svc.Entrants(ctx, agcLeader, pr.id)
	if err != nil {
		t.Fatal(err)
	}
	mapping := fmt.Appendf(nil, "handle;ticketId\nada;%s\ngrace;%s\n", entrants[0].Members[0].TicketID, entrants[1].Members[0].TicketID)
	file := func(rows ...[5]any) competition.ImportInput {
		return competition.ImportInput{Format: competition.ImportCodeforces, File: codeforces(rows...), Mapping: mapping}
	}
	expect := func(in competition.ImportInput, written int, refused, skipped string) {
		t.Helper()
		p := f.previewImport(t, pr.id, in)
		if p.Written != written || refusals(p) != refused || skips(p) != skipped {
			t.Fatalf("written %d, refused %q, skipped %q; want %d, %q, %q", p.Written, refusals(p), skips(p), written, refused, skipped)
		}
	}
	const in = "CONTESTANT"
	wrong, solved := [5]any{"ada", "A", "WRONG_ANSWER", 5, in}, [5]any{"ada", "A", "OK", 10, in}
	later := [5]any{"grace", "B", "OK", 12, in}
	first := f.importNow(t, pr.id, file(wrong, solved))

	// The source took a verdict back, or is judging the submission again: the
	// ledger's no longer holds. One it never had is only unknown, and so is
	// one beside a submission of that second the file still has.
	skipped := [5]any{"ada", "A", "SKIPPED", 5, in}
	expect(file(skipped, solved, [5]any{"ada", "A", "", 6, in}), 0, "1 verdict_changed x1, 3 verdict_unknown x1", "already_recorded x1")
	expect(file(skipped, wrong, solved), 0, "1 verdict_unknown x1", "already_recorded x2")
	expect(file(skipped, [5]any{"ada", "C", "SKIPPED", 5, in}, [5]any{"grace", "A", "SKIPPED", 5, in}), 0, "1 verdict_changed x1, 2 verdict_unknown x1, 3 verdict_unknown x1", "")

	// The source judged both submissions again.
	judged := file([5]any{"ada", "A", "OK", 5, in}, [5]any{"ada", "A", "WRONG_ANSWER", 10, in}, later)
	expect(judged, 1, "1 verdict_changed x2", "")
	if second := f.importNow(t, pr.id, judged); second.Written != 1 {
		t.Fatalf("import %+v", second)
	}
	ada := func(minutes int) func(competition.Entry) bool {
		return func(row competition.Entry) bool {
			return row.EntrantID == entrants[0].ID && row.OccurredAt.Equal(*minute(minutes))
		}
	}
	if row := f.liveRow(t, pr.id, ada(5)); row.Verdict != scoring.Rejected {
		t.Fatalf("the verdict in the ledger %+v", row)
	}
	// A second submission in the same second is not the first one judged
	// again: the file has both, in whichever order.
	expect(file([5]any{"ada", "A", "OK", 5, in}, wrong, solved, later), 1, "", "already_recorded x3")
	expect(file(wrong, solved, later), 0, "", "already_recorded x3")

	// Revoked by itself, brought back, and revoked again.
	row := f.liveRow(t, pr.id, ada(10))
	f.revoke(t, pr.id, row.ID)
	longer := file(wrong, solved, later, [5]any{"grace", "A", "OK", 20, in})
	expect(longer, 1, "2 revoked_before x1", "already_recorded x2")
	back, err := f.svc.RestoreEntry(ctx, agcLeader, pr.id, row.ID, nil, "Sayılır")
	if err != nil {
		t.Fatal(err)
	}
	expect(longer, 1, "", "already_recorded x3")
	f.revoke(t, pr.id, back.ID)
	expect(longer, 1, "2 revoked_before x1", "already_recorded x2")
	// Another verdict typed in for it does not change why.
	if _, err := f.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, competition.VerdictInput{EntrantID: entrants[0].ID, ItemID: pr.a.ID, Verdict: scoring.Rejected, OccurredAt: minute(10)}); err != nil {
		t.Fatal(err)
	}
	expect(longer, 1, "2 revoked_before x1", "already_recorded x2")
	f.revoke(t, pr.id, f.liveRow(t, pr.id, ada(10)).ID)

	// The import taken back whole: its results may come again, as the source
	// has them now. What was typed in and revoked stops nothing.
	if _, err := f.svc.RevertImport(ctx, agcLeader, pr.id, first.ID, "Kaynak yeniden değerlendirdi"); err != nil {
		t.Fatal(err)
	}
	expect(longer, 3, "", "already_recorded x1")
	if again := f.importNow(t, pr.id, judged); again.Written != 2 {
		t.Fatalf("import %+v", again)
	}
	if row := f.liveRow(t, pr.id, ada(5)); row.Verdict != scoring.Accepted {
		t.Fatalf("the verdict after the revert %+v", row)
	}
}

// A contest that comes once with seconds and once without has other moments
// for the same submissions. They are written, since they may be others, and
// the preview and the import say so.
func runImportSameMinute(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	pr := f.problems(t, 2)
	entrants, err := f.svc.Entrants(ctx, agcLeader, pr.id)
	if err != nil {
		t.Fatal(err)
	}
	mapping := fmt.Appendf(nil, "handle;ticketId\nada;%s\ngrace;%s\n", entrants[0].Members[0].TicketID, entrants[1].Members[0].TicketID)
	at := func(minutes, seconds int) time.Time {
		return minute(minutes).Add(time.Duration(seconds) * time.Second)
	}
	const in = "CONTESTANT"
	exact := func(rows ...[5]any) competition.ImportInput {
		return competition.ImportInput{Format: competition.ImportCodeforces, File: codeforces(rows...), Mapping: mapping}
	}
	expect := func(in competition.ImportInput, written int, warnings string) competition.ImportPreview {
		t.Helper()
		p := f.previewImport(t, pr.id, in)
		if p.Written != written || importWarnings(p) != warnings || len(p.Refused) != 0 {
			t.Fatalf("written %d, warnings %q, refused %q; want %d, %q", p.Written, importWarnings(p), refusals(p), written, warnings)
		}
		return p
	}
	wrong, solved, other := [5]any{"ada", "A", "WRONG_ANSWER", at(10, 25), in}, [5]any{"ada", "A", "OK", at(30, 40), in}, [5]any{"grace", "B", "OK", at(20, 5), in}
	rows := []string{"handle;soru;sonuc;zaman"}
	for _, r := range [][3]any{{"ada;A;ret", 10}, {"ada;A;kabul", 30}, {"grace;B;kabul", 20}, {"grace;A;kabul", 40}} {
		rows = append(rows, fmt.Sprintf("%s;%s", r[0], at(r[1].(int), 0).Format(time.RFC3339)))
	}
	minutes := competition.ImportInput{Format: competition.ImportCSV, File: []byte(strings.Join(rows, "\n")), Mapping: mapping}

	// What was typed in is not of another file.
	if _, err := f.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, competition.VerdictInput{EntrantID: entrants[1].ID, ItemID: pr.a.ID, Verdict: scoring.Rejected, OccurredAt: new(at(40, 30))}); err != nil {
		t.Fatal(err)
	}
	silent := expect(minutes, 4, "")
	first := f.importNow(t, pr.id, exact(wrong, solved, other))
	if len(first.Warnings) != 0 {
		t.Fatalf("import %+v", first)
	}

	// Nobody saw the warning of the preview made before.
	minutes.BasedOn = silent.BasedOn
	if _, err := f.svc.ImportResults(ctx, agcLeader, pr.id, minutes); !errors.Is(err, competition.ErrImportChanged) {
		t.Fatalf("import of the silent preview: %v", err)
	}
	expect(minutes, 4, "submissions_same_minute:3")
	// One that was revoked by itself comes back the same way.
	f.revoke(t, pr.id, f.liveRow(t, pr.id, func(row competition.Entry) bool { return row.OccurredAt.Equal(at(20, 5)) }).ID)
	minutes.BasedOn = expect(minutes, 4, "submissions_same_minute:3").BasedOn

	// Two of one minute that the file tells apart are two; a file that leaves
	// the first one out does not.
	second := [5]any{"ada", "A", "WRONG_ANSWER", at(10, 50), in}
	expect(exact(wrong, second, solved), 1, "")
	if p := f.previewImport(t, pr.id, exact([5]any{"ada", "A", "SKIPPED", at(10, 25), in}, second)); p.Written != 1 || importWarnings(p) != "" || refusals(p) != "1 verdict_changed x1" {
		t.Fatalf("beside one without a verdict %+v", p)
	}
	expect(exact(second), 1, "submissions_same_minute:1")

	minutes.RequestKey = "dakikali"
	made, err := f.svc.ImportResults(ctx, agcLeader, pr.id, minutes)
	if err != nil || made.Written != 4 || warningCounts(made.Warnings) != "submissions_same_minute:3" {
		t.Fatalf("import %+v %v", made, err)
	}
	if again, err := f.svc.ImportResults(ctx, agcLeader, pr.id, minutes); err != nil || again.ID != made.ID || again.Warnings != nil {
		t.Fatalf("the same request %+v %v", again, err)
	}

	// Taken back whole, neither says anything of the other. A row somebody
	// brought back stays, and still counts.
	if _, err := f.svc.RevertImport(ctx, agcLeader, pr.id, made.ID, "Biçim değişti"); err != nil {
		t.Fatal(err)
	}
	expect(exact(wrong, solved), 0, "")
	row := f.liveRow(t, pr.id, func(row competition.Entry) bool { return row.OccurredAt.Equal(at(30, 40)) })
	f.revoke(t, pr.id, row.ID)
	if _, err := f.svc.RestoreEntry(ctx, agcLeader, pr.id, row.ID, nil, "Sayılır"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RevertImport(ctx, agcLeader, pr.id, first.ID, "Biçim değişti"); err != nil {
		t.Fatal(err)
	}
	expect(minutes, 4, "submissions_same_minute:1")
}

// A file has no subtasks, so a rejected submission gives nothing by the IOI
// rules: the preview and the import say how many would be written, but the
// ones to a question the Entrant solved, and write them. By other rules there
// is nothing to say.
func runImportWithoutSubtasks(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	pr := f.problems(t, 2)
	in := competition.ImportInput{Format: competition.ImportCSV, File: []byte(strings.Join([]string{
		"ad;soru;sonuç;zaman",
		"Yarışmacı A;A;ret;2026-12-01T10:20:00Z",
		"Yarışmacı A;A;kabul;2026-12-01T10:21:00Z",
		"Yarışmacı B;B;ret;2026-12-01T10:22:00Z",
		"Yarışmacı B;B;derleme hatası;2026-12-01T10:23:00Z",
		"Yarışmacı B;C;ret;2026-12-01T10:24:00Z",
	}, "\n"))}
	expect := func(written int, warnings string) competition.ImportPreview {
		t.Helper()
		p := f.previewImport(t, pr.id, in)
		if p.Written != written || importWarnings(p) != warnings || refusals(p) != "6 unknown_item x1 C" {
			t.Fatalf("written %d, warnings %q, refused %q; want %d, %q", p.Written, importWarnings(p), refusals(p), written, warnings)
		}
		return p
	}
	fixed := expect(4, "")
	if _, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset":"ioi"}`), ClearItemConfigs: true}); err != nil {
		t.Fatal(err)
	}
	// Nobody saw the warning of the preview made before.
	in.SkipRefused, in.BasedOn = true, fixed.BasedOn
	if _, err := f.svc.ImportResults(ctx, agcLeader, pr.id, in); !errors.Is(err, competition.ErrImportChanged) {
		t.Fatalf("import of the silent preview: %v", err)
	}
	in.BasedOn = expect(4, "rejected_without_subtasks:1").BasedOn
	// So does an accepted one in the ledger, as long as it is live.
	accepted, err := f.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, competition.VerdictInput{EntrantID: pr.entrants[1], ItemID: pr.b.ID, Verdict: scoring.Accepted, OccurredAt: minute(40)})
	if err != nil {
		t.Fatal(err)
	}
	solved := in
	solved.BasedOn = expect(4, "").BasedOn
	f.revoke(t, pr.id, accepted.ID)
	if _, err := f.svc.ImportResults(ctx, agcLeader, pr.id, solved); !errors.Is(err, competition.ErrImportChanged) {
		t.Fatalf("import of the preview with the accepted one: %v", err)
	}
	expect(4, "rejected_without_subtasks:1")
	made, err := f.svc.ImportResults(ctx, agcLeader, pr.id, in)
	if err != nil || made.Written != 4 || warningCounts(made.Warnings) != "rejected_without_subtasks:1" {
		t.Fatalf("import %+v %v", made, err)
	}
	board, err := f.svc.Leaderboard(ctx, agcLeader, pr.id)
	if err != nil || len(board.Rows) != 2 || *board.Rows[0].Score != pts(100) || *board.Rows[1].Score != 0 {
		t.Fatalf("board %+v %v", board.Rows, err)
	}
	// What the ledger has is not written again.
	expect(0, "file_imported:0")
}

// The same of totals: one somebody revoked does not come back with the file
// it came from, and a new total does.
func runImportTotalsAgain(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c := f.create(t)
	if _, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, ids(f.guest(t, "Ada", "Lovelace").ID, f.guest(t, "Grace", "Hopper").ID)); err != nil {
		t.Fatal(err)
	}
	file := func(rows ...string) competition.ImportInput {
		return competition.ImportInput{Format: competition.ImportCSV, File: []byte("ad;puan;derece\n" + strings.Join(rows, "\n"))}
	}
	expect := func(in competition.ImportInput, written int, refused, skipped string) {
		t.Helper()
		p := f.previewImport(t, c.ID, in)
		if p.Written != written || refusals(p) != refused || skips(p) != skipped {
			t.Fatalf("written %d, refused %q, skipped %q; want %d, %q, %q", p.Written, refusals(p), skips(p), written, refused, skipped)
		}
	}
	score := func(points float64) competition.Entry {
		t.Helper()
		return f.liveRow(t, c.ID, func(row competition.Entry) bool { return *row.Points == pts(points) })
	}
	first := f.importNow(t, c.ID, file("Ada Lovelace;300;1"))
	f.revoke(t, c.ID, score(300).ID)
	both := file("Ada Lovelace;300;2", "Grace Hopper;200;3")
	expect(both, 1, "2 revoked_before x1", "")
	expect(file("Ada Lovelace;300;2", "Ada Lovelace;10;3"), 0, "2 revoked_before x1, 3 duplicate_entrant x1", "")
	expect(file("Ada Lovelace;310;1"), 1, "", "")
	if made := f.importNow(t, c.ID, both); made.Written != 1 {
		t.Fatalf("import %+v", made)
	}

	// Corrected by hand, then the correction revoked: still revoked. A score
	// that was only ever typed in makes room for the import.
	row := score(200)
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: row.EntrantID, Points: pts(210), ReplacesID: &row.ID, Reason: "Geç gelen bayrak"}); err != nil {
		t.Fatal(err)
	}
	expect(both, 0, "2 revoked_before x1, 3 score_exists x1", "")
	f.revoke(t, c.ID, score(210).ID)
	expect(both, 0, "2 revoked_before x1, 3 revoked_before x1", "")
	expect(file("Grace Hopper;210;1"), 1, "", "")

	if _, err := f.svc.RevertImport(ctx, agcLeader, c.ID, first.ID, "Yanlış dosya"); err != nil {
		t.Fatal(err)
	}
	expect(both, 1, "3 revoked_before x1", "")
}

// Two people whose names are masked, or cut, alike are two refusals, and
// nothing repeats what tells them apart.
func runImportRefusalsApart(t *testing.T, f fixture) {
	t.Helper()
	c := f.create(t)
	long := strings.Repeat("x", 150)
	p := f.previewImport(t, c.ID, competition.ImportInput{Format: competition.ImportCSV, File: []byte(strings.Join([]string{
		"eposta;ad;puan",
		"ali.veli@example.test;;1",
		"ayse.kaya@example.test;;2",
		"ali.veli@example.test;;3",
		";" + long + "1;4",
		";" + long + "2;5",
	}, "\n"))})
	if got := refusals(p); got != "2 entrant_not_found x2, 3 entrant_not_found x1, 5 entrant_not_found x1, 6 entrant_not_found x1" {
		t.Fatalf("refused %s", got)
	}
	if p.Refused[0].Source != "a***@example.test" || p.Refused[1].Source != p.Refused[0].Source {
		t.Fatalf("sources %+v", p.Refused)
	}
	pr := f.problems(t, 1)
	questions := f.previewImport(t, pr.id, competition.ImportInput{Format: competition.ImportCSV, File: []byte(strings.Join([]string{
		"ad;soru;sonuç;zaman",
		"Yarışmacı A;ali.veli@example.test;kabul;2026-12-01T10:20:00Z",
		"Yarışmacı A;ayse.kaya@example.test;kabul;2026-12-01T10:20:00Z",
	}, "\n"))})
	if got := refusals(questions); got != "2 unknown_item x1 a***@example.test, 3 unknown_item x1 a***@example.test" {
		t.Fatalf("refused %s", got)
	}
	in := competition.ImportInput{Format: competition.ImportCSV, File: []byte("eposta;puan\nali.veli@example.test;1\n")}
	in.BasedOn = f.previewImport(t, c.ID, in).BasedOn
	_, err := f.svc.ImportResults(t.Context(), agcLeader, c.ID, in)
	var refused *competition.ImportRefusedError
	if !errors.As(err, &refused) {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]any{p, questions, refused.Refused, err.Error()})
	for _, whole := range []string{"ali.veli", "ayse.kaya", long} {
		if strings.Contains(string(raw), whole) {
			t.Fatalf("%s is repeated: %s", whole, raw)
		}
	}
}

// Of two imports at once one waits for the other and is decided on what it
// wrote: no result is written twice.
func TestPostgresImportsAtOnce(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	pr := f.problems(t, 2)
	file := func(rows ...string) competition.ImportInput {
		return competition.ImportInput{Format: competition.ImportCSV, File: []byte("ad;soru;sonuç;zaman\n" + strings.Join(rows, "\n"))}
	}
	const a, b, c = "Yarışmacı A;A;kabul;2026-12-01T10:20:00Z", "Yarışmacı B;B;ret;2026-12-01T10:21:00Z", "Yarışmacı B;B;kabul;2026-12-01T10:22:00Z"
	atOnce := func(in ...competition.ImportInput) ([]competition.Import, []error) {
		t.Helper()
		for i := range in {
			in[i].BasedOn = f.previewImport(t, pr.id, in[i]).BasedOn
		}
		made, errs := make([]competition.Import, len(in)), make([]error, len(in))
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range in {
			wg.Go(func() {
				<-start
				made[i], errs[i] = f.svc.ImportResults(ctx, agcLeader, pr.id, in[i])
			})
		}
		close(start)
		wg.Wait()
		return made, errs
	}
	count := func(want int) {
		t.Helper()
		var rows, imports int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM competition_submissions WHERE competition_id = $1),
			(SELECT count(*) FROM competition_imports WHERE competition_id = $1)`, pr.id).Scan(&rows, &imports); err != nil || rows != want || imports != want-1 {
			t.Fatalf("%d rows of %d imports, %v; want %d", rows, imports, err, want)
		}
	}
	// The shorter file and the longer one: whichever comes second would
	// write something else than its preview.
	_, errs := atOnce(file(a, b), file(a, b), file(a, b))
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, competition.ErrImportChanged):
			t.Fatal(err)
		}
	}
	if won != 1 {
		t.Fatalf("%d imports were written: %v", won, errs)
	}
	count(2)

	// The same request twice, as a client that lost the answer sends it.
	twice := file(a, b, c)
	twice.RequestKey = "anahtar"
	made, errs := atOnce(twice, twice)
	if errs[0] != nil || errs[1] != nil || made[0].ID != made[1].ID || made[0].Written != 1 {
		t.Fatalf("the same request at once: %+v %v", made, errs)
	}
	count(3)
}
