package competition

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// The files an import of external results reads (docs/competitions.md
// "Importing results"). Reading one decides nothing: it says whom each row
// names, as the file does, and what the row says of them. A cell is only ever
// a text; a formula in one is a name nobody has.

// ImportFormat is what kind of file an import reads.
type ImportFormat string

const (
	// ImportCSV is core's own: a CSV file with a header row, of totals or,
	// for a Stage with questions, of submissions.
	ImportCSV ImportFormat = "csv"
	// ImportCTFd is the scoreboard CTFd exports as CSV.
	ImportCTFd ImportFormat = "ctfd"
	// ImportCodeforces is the answer of Codeforces' contest.status method,
	// the submissions of a gym or group contest.
	ImportCodeforces ImportFormat = "codeforces_gym"
)

const (
	// MaxImportFileBytes bounds the file of an import, MaxImportMappingBytes
	// the list of who has which account in the source.
	MaxImportFileBytes    = 5 << 20
	MaxImportMappingBytes = 256 << 10
	// MaxImportedRows bounds the results in the file.
	MaxImportedRows = 10_000
	// MaxImportColumns bounds the cells of a CSV file's row: a file of
	// separators alone would be millions of them.
	MaxImportColumns = 100
	// maxImportWhoRunes bounds what a row's name in the file is repeated as.
	maxImportWhoRunes = 100
)

// Input errors of an import's file as a whole.
const (
	ErrImportFormat        InvalidReason = "import_format_unknown"
	ErrImportFormatStage   InvalidReason = "import_format_stage"
	ErrImportResultColumns InvalidReason = "import_result_columns_missing"
	// ErrImportColumnsAmbiguous is a file with two columns for one thing.
	ErrImportColumnsAmbiguous InvalidReason = "import_columns_ambiguous"
	ErrImportMapping          InvalidReason = "import_mapping_invalid"
	ErrImportMappingRequired  InvalidReason = "import_mapping_required"
)

// ImportSizeError is a file past a limit: Rows and Columns say which one Max
// is, the results in it or the cells of a row; its bytes with neither.
type ImportSizeError struct {
	Rows, Columns bool
	Max           int
}

func (e *ImportSizeError) Error() string { return "competition: the file to import is too large" }

// Codes of a row that is not written (ImportRefusal), beside the InvalidReason
// of a verdict (unknown_item, verdict_outside_stage, …), ImportEmailAmbiguous
// and own_entrant.
const (
	// ImportEntrantNotFound is a row that names nobody of the Competition.
	ImportEntrantNotFound = "entrant_not_found"
	// ImportNotEntrant is an e-mail with a Ticket of the Event that is in no
	// Entrant.
	ImportNotEntrant = "not_entrant"
	// ImportEntrantAmbiguous is a name more than one Entrant has, or a party
	// whose people are in more than one.
	ImportEntrantAmbiguous = "entrant_ambiguous"
	// ImportEntrantInactive is an Entrant that withdrew or was disqualified.
	ImportEntrantInactive = "entrant_inactive"
	ImportOwnEntrant      = "own_entrant"
	// ImportDuplicateEntrant is a second total of an Entrant in the file.
	ImportDuplicateEntrant = "duplicate_entrant"
	// ImportScoreExists is a total for an Entrant with another live score.
	ImportScoreExists = "score_exists"
	// ImportVerdictChanged is a submission whose live row has another
	// verdict: the source judged it again, or took the verdict back, since
	// the earlier import.
	ImportVerdictChanged = "verdict_changed"
	// ImportRevokedBefore is a result somebody revoked by itself, not with
	// its whole import.
	ImportRevokedBefore = "revoked_before"
	ImportPointsInvalid = "points_invalid"
	ImportRankInvalid   = "rank_invalid"
	ImportTimeInvalid   = "time_invalid"
	// ImportVerdictUnknown is a verdict core knows no equal of, or none yet.
	ImportVerdictUnknown = "verdict_unknown"
)

// Codes of rows that are left out without a decision (ImportSkip).
const (
	// ImportAlreadyRecorded is a result the ledger has, live.
	ImportAlreadyRecorded = "already_recorded"
	// ImportNotContestant is a submission outside the contest: practice, a
	// virtual participation, out of competition.
	ImportNotContestant = "not_contestant"
)

type importRefKind int

const (
	refTicket importRefKind = iota
	refEmail
	refTeam
	refPerson
	// refNobody is an account of the source the mapping does not say whose
	// it is.
	refNobody
)

// importRef is one way a row names an Entrant.
type importRef struct {
	kind  importRefKind
	value string
}

// importRow is one result of the file.
type importRow struct {
	line int
	// who is the Entrant as the file names it, safe to repeat: an e-mail is
	// masked.
	who string
	// name is who before that, for key alone: no answer, log or error has it.
	name string
	// refs name the Entrant; every one that finds somebody finds the same.
	refs []importRef
	// code refuses the row before anybody is looked for.
	code string

	item    string
	verdict scoring.Verdict
	points  *scoring.Points
	rank    *int
	at      *time.Time
}

// key tells the rows' names apart, which who does not: two addresses may be
// masked alike, two long names cut alike. As name, it is never repeated.
func (r importRow) key() string {
	var key strings.Builder
	key.WriteString(r.name)
	for _, ref := range r.refs {
		key.WriteString("\x00" + strconv.Itoa(int(ref.kind)) + ref.value)
	}
	return key.String()
}

// importFile is a file as it was read.
type importFile struct {
	rows []importRow
	// skipped counts the results that are left out, by code.
	skipped map[string]int
}

func (f importFile) results() int {
	n := len(f.rows)
	for _, skipped := range f.skipped {
		n += skipped
	}
	return n
}

// Names of the columns, folded (ticket.FoldHeader), beside teamColumns,
// ticketIDColumns and emailColumns.
var (
	personColumns  = []string{"ad", "adsoyad", "isim", "yarismaci", "katilimci", "name", "fullname"}
	accountColumns = []string{"handle", "hesap", "kullaniciadi", "username"}
	itemColumns    = []string{"soru", "kalem", "problem", "question", "item"}
	verdictColumns = []string{"sonuc", "hukum", "verdict", "result"}
	timeColumns    = []string{"zaman", "gonderimzamani", "tarih", "time", "occurredat"}
	pointsColumns  = []string{"puan", "toplam", "toplampuan", "score", "points", "total"}
	rankColumns    = []string{"derece", "sira", "siralama", "rank", "place"}
)

// importTable is a CSV file's rows under its header.
type importTable struct {
	header []string
	rows   []ticket.ListRow
	delim  rune
}

func readTable(raw []byte, maxBytes, maxRows int) (importTable, error) {
	// A UTF-16 file, as Excel's "Unicode text" is, has a NUL in every line;
	// PostgreSQL takes none in a text.
	if len(raw) <= maxBytes && bytes.IndexByte(raw, 0) >= 0 {
		return importTable{}, ticket.ErrImportUnreadable
	}
	rows, delim, err := ticket.ReadListUpTo(string(raw), maxBytes, maxRows, MaxImportColumns)
	switch {
	case errors.Is(err, ticket.ErrImportTooManyCells):
		return importTable{}, &ImportSizeError{Columns: true, Max: MaxImportColumns}
	case errors.Is(err, ticket.ErrImportTooLarge):
		return importTable{}, &ImportSizeError{Max: maxBytes}
	case errors.Is(err, ticket.ErrImportTooManyRows) || err == nil && len(rows) > maxRows+1:
		return importTable{}, &ImportSizeError{Rows: true, Max: maxRows}
	case err != nil:
		return importTable{}, err
	}
	t := importTable{rows: rows[1:], delim: delim}
	for _, cell := range rows[0].Cells {
		t.header = append(t.header, ticket.FoldHeader(cell))
	}
	return t, nil
}

// column is where the header has one of names, -1 without.
func (t importTable) column(names ...string) int {
	return slices.IndexFunc(t.header, func(cell string) bool { return slices.Contains(names, cell) })
}

// ambiguous reports whether the header has two columns of one of the names.
func (t importTable) ambiguous(columns ...[]string) bool {
	return slices.ContainsFunc(columns, func(names []string) bool {
		n := 0
		for _, cell := range t.header {
			if slices.Contains(names, cell) {
				n++
			}
		}
		return n > 1
	})
}

// cell is the row's under the column at, "" outside it.
func cell(row ticket.ListRow, at int) string {
	if at < 0 || at >= len(row.Cells) {
		return ""
	}
	return row.Cells[at]
}

// entrantColumns are where a list names an Entrant.
type entrantColumns struct{ ticket, email, team, person int }

// nameColumns are the columns that name an Entrant, in the file or by an
// account.
var nameColumns = [][]string{ticketIDColumns, emailColumns, teamColumns, personColumns, accountColumns}

func (t importTable) entrantColumns() entrantColumns {
	return entrantColumns{
		ticket: t.column(ticketIDColumns...), email: t.column(emailColumns...),
		team: t.column(teamColumns...), person: t.column(personColumns...),
	}
}

func (c entrantColumns) any() bool { return max(c.ticket, c.email, c.team, c.person) >= 0 }

// ref is whom the row names: by the first of its cells that is not empty, in
// the order of what is surest. One that finds nobody is not looked for by the
// next: two cells of a row may name two people.
func (c entrantColumns) ref(row ticket.ListRow) (importRef, bool) {
	for _, by := range []struct {
		at   int
		kind importRefKind
	}{{c.ticket, refTicket}, {c.email, refEmail}, {c.team, refTeam}, {c.person, refPerson}} {
		if value := cell(row, by.at); value != "" {
			if by.kind == refEmail {
				value = strings.ToLower(value)
			}
			return importRef{by.kind, value}, true
		}
	}
	return importRef{}, false
}

// importWho is a name of the file as an answer may repeat it.
func importWho(name string) string {
	if strings.Contains(name, "@") {
		name = identity.MaskEmail(name)
	}
	if utf8.RuneCountInString(name) > maxImportWhoRunes {
		name = string([]rune(name)[:maxImportWhoRunes]) + "…"
	}
	return name
}

// importAccounts are whose the accounts of the source are, by accountKey.
type importAccounts map[string]importRef

func accountKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// parseMapping reads the list of whose account is whose: a column of the
// accounts (a handle, or a team's name in the source) and one that names the
// Entrant. An account named twice, or with nobody, refuses the list, as do two
// columns for one thing.
func parseMapping(raw []byte) (importAccounts, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	t, err := readTable(raw, MaxImportMappingBytes, MaxImportedRows)
	if size := (*ImportSizeError)(nil); errors.As(err, &size) {
		return nil, err
	} else if err != nil {
		return nil, ErrImportMapping
	}
	account, entrant := t.column(accountColumns...), t.entrantColumns()
	if account < 0 || !entrant.any() || t.ambiguous(nameColumns...) {
		return nil, ErrImportMapping
	}
	out := importAccounts{}
	for _, row := range t.rows {
		key := accountKey(cell(row, account))
		ref, ok := entrant.ref(row)
		if _, twice := out[key]; key == "" || !ok || twice {
			return nil, ErrImportMapping
		}
		out[key] = ref
	}
	return out, nil
}

// parseImport reads a file of the format for a Stage that takes items, or
// scores.
func parseImport(format ImportFormat, raw []byte, accounts importAccounts, items bool) (importFile, error) {
	var f importFile
	var err error
	switch format {
	case ImportCSV:
		f, err = parseResultsCSV(raw, accounts, items)
	case ImportCTFd:
		if items {
			return importFile{}, ErrImportFormatStage
		}
		f, err = parseCTFd(raw, accounts)
	case ImportCodeforces:
		if !items {
			return importFile{}, ErrImportFormatStage
		}
		if len(accounts) == 0 {
			return importFile{}, ErrImportMappingRequired
		}
		f, err = parseCodeforces(raw, accounts)
	default:
		return importFile{}, ErrImportFormat
	}
	switch {
	case err != nil:
		return importFile{}, err
	case f.results() > MaxImportedRows:
		return importFile{}, &ImportSizeError{Rows: true, Max: MaxImportedRows}
	case f.results() == 0:
		return importFile{}, ticket.ErrImportEmpty
	}
	return f, nil
}

// parseResultsCSV reads core's own format: a column that names the Entrant,
// and for a Stage with questions the question, the verdict and the time of
// one submission a row, else the total, with its place and time when there
// are such columns.
func parseResultsCSV(raw []byte, accounts importAccounts, items bool) (importFile, error) {
	t, err := readTable(raw, MaxImportFileBytes, MaxImportedRows)
	if err != nil {
		return importFile{}, err
	}
	entrant, account := t.entrantColumns(), t.column(accountColumns...)
	item, verdict, at := t.column(itemColumns...), t.column(verdictColumns...), t.column(timeColumns...)
	points, rank := t.column(pointsColumns...), t.column(rankColumns...)
	if !entrant.any() && account < 0 || items && min(item, verdict, at) < 0 || !items && points < 0 {
		return importFile{}, ErrImportResultColumns
	}
	read := [][]string{pointsColumns, rankColumns, timeColumns}
	if items {
		read = [][]string{itemColumns, verdictColumns, timeColumns}
	}
	if t.ambiguous(nameColumns...) || t.ambiguous(read...) {
		return importFile{}, ErrImportColumnsAmbiguous
	}
	var f importFile
	for _, row := range t.rows {
		r := importRow{line: row.Line}
		ref, ok := entrant.ref(row)
		if name := cell(row, account); !ok && name != "" {
			ref, ok = accounts[accountKey(name)]
			r.name = name
		}
		if !ok {
			ref.kind = refNobody
		}
		if r.refs = []importRef{ref}; r.name == "" {
			r.name = ref.value
		}
		r.who = importWho(r.name)
		when := cell(row, at)
		if when != "" {
			if r.at = parseImportTime(when); r.at == nil {
				r.code = ImportTimeInvalid
			}
		}
		if items {
			r.item, r.verdict = cell(row, item), importVerdicts[ticket.FoldHeader(cell(row, verdict))]
			switch {
			case r.verdict == "":
				r.code = ImportVerdictUnknown
			case when == "":
				r.code = string(ErrVerdictUntimed)
			}
		} else {
			r.setTotal(cell(row, points), cell(row, rank), t.delim)
		}
		f.rows = append(f.rows, r)
	}
	return f, nil
}

// importVerdicts are how a CSV file says a verdict, folded.
var importVerdicts = map[string]scoring.Verdict{
	"accepted": scoring.Accepted, "kabul": scoring.Accepted,
	"rejected": scoring.Rejected, "ret": scoring.Rejected,
	"compileerror": scoring.CompileError, "derlemehatasi": scoring.CompileError,
}

// setTotal reads a total and its place.
func (r *importRow) setTotal(points, rank string, delim rune) {
	p, err := parseImportPoints(points, delim)
	if err != nil {
		r.code = ImportPointsInvalid
		return
	}
	r.points = &p
	if rank == "" {
		return
	}
	n, err := strconv.Atoi(rank)
	if err != nil || n < 1 || n > 1_000_000 {
		r.code = ImportRankInvalid
		return
	}
	r.rank = &n
}

// parseImportPoints reads a score as ParsePoints does, and one with a decimal
// comma where a comma does not separate the cells. There "1,234" and "1.234"
// are none: each may be a thousand. "0.125" and "1234.567" may not.
func parseImportPoints(raw string, delim rune) (scoring.Points, error) {
	if at := strings.IndexAny(raw, ".,"); at >= 0 && delim != ',' {
		whole, frac := strings.TrimPrefix(raw[:at], "-"), raw[at+1:]
		if len(frac) == 3 && len(whole) <= 3 && !strings.HasPrefix(whole, "0") {
			return 0, scoring.ErrInvalidPoints
		}
		raw = raw[:at] + "." + frac
	}
	return scoring.ParsePoints(raw)
}

// importSince and importUntil bound a time in a file: outside them it is a
// broken export's, such as the zero of a missing one.
var (
	importSince = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	importUntil = time.Date(2101, 1, 1, 0, 0, 0, 0, time.UTC)
)

// importMoment is t as a row has it, nil for no time a contest had.
func importMoment(t time.Time) *time.Time {
	if t.Before(importSince) || !t.Before(importUntil) {
		return nil
	}
	return new(momentOf(t))
}

// importTimeLayouts are the times without a zone, read as Istanbul's; Go
// reads a fraction of a second after any of them.
var importTimeLayouts = []string{"2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02 15:04", "2.1.2006 15:04:05", "2.1.2006 15:04"}

func parseImportTime(raw string) *time.Time {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return importMoment(t)
	}
	for _, layout := range importTimeLayouts {
		if t, err := time.ParseInLocation(layout, raw, istanbul); err == nil {
			return importMoment(t)
		}
	}
	return nil
}

// parseCTFd reads CTFd's scoreboard export (CTFd/utils/csv/__init__.py,
// dump_scoreboard_csv; versions 3.7.0 and 3.8.2, and master of 2026-12):
// "place, user name, user id, user email, score" of people, or "place, team,
// team id, score, member name, …" of teams, where rows of the members, with an
// empty place, follow each team's. Newer versions have brackets, and an
// installation its own fields, after or between those columns. It has no
// time and nothing of the challenges.
func parseCTFd(raw []byte, accounts importAccounts) (importFile, error) {
	t, err := readTable(raw, MaxImportFileBytes, MaxImportedRows*2)
	if err != nil {
		return importFile{}, err
	}
	place, score := t.column("place"), t.column("score")
	user, email := t.column("username"), t.column("useremail")
	team, member := t.column("team"), t.column("membername")
	teams := team >= 0 && member >= 0
	if place < 0 || score < 0 || !teams && min(user, email) < 0 {
		return importFile{}, ErrImportResultColumns
	}
	read := []string{"place", "score", "username", "useremail"}
	if teams {
		read = []string{"place", "score", "team"}
	}
	for _, name := range read {
		// An installation's own field may have the name of CTFd's.
		if t.ambiguous([]string{name}) {
			return importFile{}, ErrImportColumnsAmbiguous
		}
	}
	var f importFile
	for _, row := range t.rows {
		if teams && cell(row, place) == "" && cell(row, team) == "" && cell(row, score) == "" {
			continue // a member of the team above
		}
		name, ref := cell(row, user), importRef{refEmail, strings.ToLower(cell(row, email))}
		if teams {
			name = cell(row, team)
			ref = importRef{refTeam, name}
		}
		if mapped, ok := accounts[accountKey(name)]; ok {
			ref = mapped
		}
		r := importRow{line: row.Line, who: importWho(name), name: name, refs: []importRef{ref}}
		r.setTotal(cell(row, score), cell(row, place), t.delim)
		f.rows = append(f.rows, r)
	}
	return f, nil
}

// codeforcesSubmission is what core reads of the API's Submission object.
type codeforcesSubmission struct {
	CreationTimeSeconds int64 `json:"creationTimeSeconds"`
	Problem             struct {
		Index string `json:"index"`
	} `json:"problem"`
	Author struct {
		Members         codeforcesMembers `json:"members"`
		ParticipantType string            `json:"participantType"`
		TeamName        string            `json:"teamName"`
	} `json:"author"`
	Verdict string `json:"verdict"`
}

// maxCodeforcesMembers bounds a party; a Codeforces team is three people.
const maxCodeforcesMembers = 100

// codeforcesMembers are the handles of a party, read one at a time as the
// submissions are.
type codeforcesMembers []string

func (m *codeforcesMembers) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	switch open, err := dec.Token(); {
	case err != nil:
		return err
	case open == nil:
		return nil // null
	case open != json.Delim('['):
		return ticket.ErrImportUnreadable
	}
	for dec.More() {
		var member struct {
			Handle string `json:"handle"`
		}
		if err := dec.Decode(&member); err != nil {
			return err
		}
		if len(*m) == maxCodeforcesMembers {
			return ticket.ErrImportUnreadable
		}
		*m = append(*m, member.Handle)
	}
	return nil
}

// readCodeforces gives each the submissions of contest.status' answer, its
// "result", one at a time: an answer with too many of them is never in memory
// whole. An error of each stops it and is returned; any other is
// ticket.ErrImportUnreadable, as an answer whose "status" is not "OK" is.
func readCodeforces(raw []byte, each func(codeforcesSubmission) error) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	is := func(want json.Delim) bool {
		got, err := dec.Token()
		return err == nil && got == want
	}
	if !is('{') {
		return ticket.ErrImportUnreadable
	}
	status, listed := "", false
	for dec.More() {
		key, err := dec.Token()
		switch {
		case err != nil:
		case key == "status":
			err = dec.Decode(&status)
		case key == "result":
			if listed || !is('[') {
				return ticket.ErrImportUnreadable
			}
			for listed = true; dec.More(); {
				var s codeforcesSubmission
				if dec.Decode(&s) != nil {
					return ticket.ErrImportUnreadable
				}
				if err := each(s); err != nil {
					return err
				}
			}
			if !is(']') {
				return ticket.ErrImportUnreadable
			}
		default:
			var other json.RawMessage
			err = dec.Decode(&other)
		}
		if err != nil {
			return ticket.ErrImportUnreadable
		}
	}
	if !is('}') || status != "OK" {
		return ticket.ErrImportUnreadable
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ticket.ErrImportUnreadable // something after the answer
	}
	return nil
}

// codeforcesVerdicts are the ones core has an equal of. Any other, and a
// submission still without one, is verdict_unknown: nobody's result is
// guessed.
var codeforcesVerdicts = map[string]scoring.Verdict{
	"OK":                      scoring.Accepted,
	"COMPILATION_ERROR":       scoring.CompileError,
	"WRONG_ANSWER":            scoring.Rejected,
	"RUNTIME_ERROR":           scoring.Rejected,
	"TIME_LIMIT_EXCEEDED":     scoring.Rejected,
	"MEMORY_LIMIT_EXCEEDED":   scoring.Rejected,
	"IDLENESS_LIMIT_EXCEEDED": scoring.Rejected,
}

// parseCodeforces reads contest.status' answer. Only submissions made in the
// contest count (participantType CONTESTANT). A party is found by the handles
// of its members, or by its team's name, in the accounts; a team's name there
// is its own choice, so it is never compared with the Entrants' names.
func parseCodeforces(raw []byte, accounts importAccounts) (importFile, error) {
	if len(raw) > MaxImportFileBytes {
		return importFile{}, &ImportSizeError{Max: MaxImportFileBytes}
	}
	f := importFile{skipped: map[string]int{}}
	err := readCodeforces(raw, func(s codeforcesSubmission) error {
		line := f.results() + 1
		if line > MaxImportedRows {
			return &ImportSizeError{Rows: true, Max: MaxImportedRows}
		}
		if s.Author.ParticipantType != "CONTESTANT" {
			f.skipped[ImportNotContestant]++
			return nil
		}
		r := importRow{line: line, item: s.Problem.Index, verdict: codeforcesVerdicts[s.Verdict], at: importMoment(time.Unix(s.CreationTimeSeconds, 0))}
		names := []string(s.Author.Members)
		r.who = importWho(strings.Join(names, ", "))
		if s.Author.TeamName != "" {
			r.who = importWho(s.Author.TeamName)
			names = append(names, s.Author.TeamName)
		}
		r.name = strings.Join(names, "\x00")
		for _, name := range names {
			if ref, ok := accounts[accountKey(name)]; ok {
				r.refs = append(r.refs, ref)
			}
		}
		if len(r.refs) == 0 {
			r.refs = []importRef{{kind: refNobody}}
		}
		switch {
		case r.at == nil:
			r.code = ImportTimeInvalid
		case r.verdict == "":
			r.code = ImportVerdictUnknown
		}
		f.rows = append(f.rows, r)
		return nil
	})
	return f, err
}

// emails are the addresses the rows name Entrants by.
func (f importFile) emails() []string {
	seen := map[string]bool{}
	out := []string{}
	for _, row := range f.rows {
		for _, ref := range row.refs {
			if ref.kind == refEmail && ref.value != "" && !seen[ref.value] {
				seen[ref.value] = true
				out = append(out, ref.value)
			}
		}
	}
	return out
}
