package competition

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The import of results from a contest held elsewhere (docs/competitions.md
// "Importing results"). A preview says what the file would write; the import
// is the same request with the preview's digest, and is refused when it would
// write anything else by then. It writes ledger rows, so the standings, the
// preview of a publication and the publication itself read them like any
// other. Taking an import back revokes its rows.

var (
	// ErrImportChanged is an import that would write something other than
	// its caller previewed. Nothing is written.
	ErrImportChanged = errors.New("competition: the import changed since its preview")
	// ErrNothingToImport is a file with no result the ledger lacks.
	ErrNothingToImport = errors.New("competition: nothing to import")
	// ErrImportNotFound is an import the Competition does not have.
	ErrImportNotFound = errors.New("competition: import not found")
	// ErrImportReverted is a second revert.
	ErrImportReverted = errors.New("competition: the import is reverted already")
)

// ImportRefusedError is an import with rows that cannot be written, whose
// caller did not say to leave them out. Nothing is written.
type ImportRefusedError struct{ Refused []ImportRefusal }

func (e *ImportRefusedError) Error() string {
	return "competition: the file has results that cannot be written"
}

// ImportInput is a file to import and how its caller wants it.
type ImportInput struct {
	// StageID is the Stage the results are of; nil is the first one.
	StageID *uuid.UUID
	Format  ImportFormat
	File    []byte
	// Mapping is a CSV list of whose account in the source is whose; empty
	// without one.
	Mapping []byte

	// BasedOn is the preview's, SkipRefused whether to write the rest when
	// some rows are refused. A preview reads neither.
	BasedOn     string
	SkipRefused bool
	// RequestKey is the request's Idempotency-Key: the same author's second
	// import with it in the Competition returns the first one.
	RequestKey string
}

// Import is one import, as the Competition keeps it.
type Import struct {
	ID            uuid.UUID    `json:"id"`
	CompetitionID uuid.UUID    `json:"competitionId"`
	StageID       uuid.UUID    `json:"stageId"`
	Format        ImportFormat `json:"format" enums:"csv,ctfd,codeforces_gym" example:"ctfd"`
	// FileSHA256 is the file's digest; the file itself is not kept.
	FileSHA256 string `json:"fileSha256" example:"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"`
	// Rows are the results in the file, Written how many of them became
	// ledger rows, Live how many of those are not revoked.
	Rows       int        `json:"rows" example:"42"`
	Written    int        `json:"written" example:"40"`
	Live       int        `json:"live" example:"40"`
	RecordedAt time.Time  `json:"recordedAt"`
	RecordedBy *uuid.UUID `json:"recordedBy,omitempty"`
	// Basis is its author's authority, as a ledger row's.
	Basis string `json:"basis,omitempty" example:"leader"`
	// RevertedAt and the three after are of an import that was taken back.
	RevertedAt    *time.Time `json:"revertedAt,omitempty"`
	RevertedBy    *uuid.UUID `json:"revertedBy,omitempty"`
	RevertReason  string     `json:"revertReason,omitempty" example:"Yanlış dosya"`
	RevertedBasis string     `json:"revertedBasis,omitempty" example:"leader"`
	// Warnings are the preview's, in the answer to the request that wrote the
	// import only: they are not kept.
	Warnings []ImportWarning `json:"warnings,omitempty"`

	basedOn     string
	requestHash string
}

// ImportPreview is what an import would write.
type ImportPreview struct {
	StageID    uuid.UUID    `json:"stageId"`
	Format     ImportFormat `json:"format" enums:"csv,ctfd,codeforces_gym" example:"ctfd"`
	FileSHA256 string       `json:"fileSha256" example:"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"`
	// BasedOn names what is previewed: the import sends it back.
	BasedOn string `json:"basedOn" example:"2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"`
	// Rows are the results in the file; Written, the refused and the skipped
	// ones make them up.
	Rows     int               `json:"rows" example:"42"`
	Written  int               `json:"written" example:"40"`
	Entrants []ImportedEntrant `json:"entrants"`
	Refused  []ImportRefusal   `json:"refused"`
	Skipped  []ImportSkip      `json:"skipped"`
	Warnings []ImportWarning   `json:"warnings"`
}

// ImportedEntrant is an Entrant with what the file has for it: its total, or
// how many submissions, and how many of them were accepted.
type ImportedEntrant struct {
	EntrantID   uuid.UUID `json:"entrantId"`
	Kind        string    `json:"kind" enums:"individual,team" example:"team"`
	DisplayName string    `json:"displayName" example:"Kediler"`
	// Source is the Entrant as the file names it, an e-mail masked.
	Source       string          `json:"source" example:"kediler"`
	Rows         int             `json:"rows" example:"1"`
	Accepted     *int            `json:"accepted,omitempty" example:"3"`
	Points       *scoring.Points `json:"points,omitempty" swaggertype:"number" example:"1500"`
	ExternalRank *int            `json:"externalRank,omitempty" example:"2"`
}

// ImportRefusal are the rows of one name in the file that cannot be written
// for one reason.
type ImportRefusal struct {
	Code string `json:"code" enums:"entrant_not_found,not_entrant,entrant_ambiguous,email_ambiguous,entrant_inactive,entrant_not_in_stage,own_entrant,duplicate_entrant,score_exists,verdict_changed,revoked_before,points_invalid,rank_invalid,time_invalid,verdict_unknown,unknown_item,verdict_outside_stage,verdict_in_future,verdict_time_required" example:"entrant_not_found"`
	// Source is whom the rows name, as the file does, an e-mail masked.
	Source string `json:"source" example:"a***@example.com"`
	// Item is the question of an unknown_item.
	Item string `json:"item,omitempty" example:"F"`
	// Line is the first of the rows: its line in a CSV file, its place in
	// the list of a JSON one, from 1.
	Line int `json:"line" example:"7"`
	Rows int `json:"rows" example:"1"`
}

// ImportSkip counts results that are left out and need no decision.
type ImportSkip struct {
	Code string `json:"code" enums:"already_recorded,not_contestant" example:"already_recorded"`
	Rows int    `json:"rows" example:"12"`
}

// Codes of an ImportWarning.
const (
	// WarnFileImported is a file the Competition has a live import of.
	WarnFileImported = "file_imported"
	// WarnRankUnused are equal totals the source ranks apart, in a Stage
	// that does not break a tie by the source's places.
	WarnRankUnused = "external_rank_unused"
	// WarnRankContradicts is a place in the source that the totals do not
	// give: the higher total is ahead here.
	WarnRankContradicts = "external_rank_contradicts"
	// WarnEntrantsMissing are active Entrants the file has nothing for.
	WarnEntrantsMissing = "entrants_missing"
	// WarnSameMinute are submissions that would be written beside an imported
	// one of the same Entrant, question and minute, at another moment of it,
	// which the file does not have: a contest that came once with seconds and
	// once without counts twice.
	WarnSameMinute = "submissions_same_minute"
	// WarnNoSubtasks are rejected submissions that would be written to a Stage
	// that scores by subtask, of an Entrant without an accepted one to the
	// question: a file has no subtasks, so each gets nothing.
	WarnNoSubtasks = "rejected_without_subtasks"
)

// ImportWarning is something to look at before the import; none stops it.
type ImportWarning struct {
	Code string `json:"code" enums:"file_imported,submissions_same_minute,rejected_without_subtasks,external_rank_unused,external_rank_contradicts,entrants_missing" example:"file_imported"`
	// ImportID and ImportedAt are the earlier import (file_imported).
	ImportID   *uuid.UUID `json:"importId,omitempty"`
	ImportedAt *time.Time `json:"importedAt,omitempty"`
	// Count is of how many Entrants, or submissions (submissions_same_minute,
	// rejected_without_subtasks).
	Count int `json:"count,omitempty" example:"3"`
}

// ImportState is what an import is decided on: the Competition's Stage,
// Entrants and ledger at one moment.
type ImportState struct {
	Status   Status
	Stage    Stage
	Entrants []Entrant
	Ledger   []Entry
	Imports  []Import
}

// ImportWrite is what the store writes for an import, in one transaction.
type ImportWrite struct {
	// Import is the row, without what Plan decides.
	Import Import
	// Plan makes the ledger rows from the state the store holds, and fills
	// in Import's counts; its error writes nothing.
	Plan func(ImportState) (rows []Entry, written int, err error)
	By   audit.Actor
}

// priorImport is the import the same request made before, false when there
// is none. A key its author used for another file, or another preview, is
// ErrIdempotencyConflict.
func (w ImportWrite) priorImport(imports []Import) (Import, bool, error) {
	if w.Import.requestHash == "" {
		return Import{}, false, nil
	}
	for _, made := range imports {
		if made.requestHash != w.Import.requestHash || made.RecordedBy == nil || *made.RecordedBy != *w.Import.RecordedBy {
			continue
		}
		if made.FileSHA256 != w.Import.FileSHA256 || made.basedOn != w.Import.basedOn || made.StageID != w.Import.StageID || made.Format != w.Import.Format {
			return Import{}, false, ErrIdempotencyConflict
		}
		return made, true, nil
	}
	return Import{}, false, nil
}

// importRequest is a file that was read, and whom its e-mails are: all an
// import needs beside the Competition's state.
type importRequest struct {
	file    importFile
	format  ImportFormat
	sha     string
	mapping string
	emails  map[string][]uuid.UUID
	p       authz.Principal
	now     time.Time
}

// importEntrants finds the Entrants the rows name.
type importEntrants struct {
	byTicket map[uuid.UUID]*Entrant
	// teams are by teamNameKey; so are people, a team's member being the
	// team.
	teams, people map[string][]*Entrant
	emails        map[string][]uuid.UUID
}

func newImportEntrants(entrants []Entrant, emails map[string][]uuid.UUID) importEntrants {
	f := importEntrants{byTicket: map[uuid.UUID]*Entrant{}, teams: map[string][]*Entrant{}, people: map[string][]*Entrant{}, emails: emails}
	for i := range entrants {
		e := &entrants[i]
		if e.Kind == KindTeam {
			key := importNameKey(e.TeamName)
			f.teams[key] = append(f.teams[key], e)
		}
		for _, m := range e.Members {
			f.byTicket[m.TicketID] = e
			// Everybody whose account is gone has one name.
			if key := importNameKey(m.DisplayName); m.DisplayName != user.DeletedDisplayName && !slices.Contains(f.people[key], e) {
				f.people[key] = append(f.people[key], e)
			}
		}
	}
	return f
}

// importNameKey is teamNameKey with the blanks made one: a file's name was
// typed again.
func importNameKey(name string) string { return teamNameKey(strings.Join(strings.Fields(name), " ")) }

// one is the Entrant ref names, or the code of why it names none.
func (f importEntrants) one(ref importRef) (*Entrant, string) {
	named := func(list []*Entrant) (*Entrant, string) {
		switch len(list) {
		case 0:
			return nil, ImportEntrantNotFound
		case 1:
			return list[0], ""
		}
		return nil, ImportEntrantAmbiguous
	}
	switch ref.kind {
	case refTicket:
		if id, err := uuid.Parse(ref.value); err == nil && f.byTicket[id] != nil {
			return f.byTicket[id], ""
		}
	case refEmail:
		tickets := f.emails[ref.value]
		var found []*Entrant
		for _, id := range tickets {
			if e := f.byTicket[id]; e != nil && !slices.Contains(found, e) {
				found = append(found, e)
			}
		}
		switch {
		case len(found) > 1:
			return nil, ImportEmailAmbiguous
		case len(found) == 0 && len(tickets) > 0:
			return nil, ImportNotEntrant
		}
		return named(found)
	case refTeam:
		return named(f.teams[importNameKey(ref.value)])
	case refPerson:
		return named(f.people[importNameKey(ref.value)])
	}
	return nil, ImportEntrantNotFound
}

// find is the one Entrant the refs name together: a team is found by any of
// its people the file knows.
func (f importEntrants) find(refs []importRef) (*Entrant, string) {
	var found *Entrant
	first := ""
	for _, ref := range refs {
		e, code := f.one(ref)
		switch {
		case e == nil:
			first = cmp.Or(first, code)
		case found != nil && found != e:
			return nil, ImportEntrantAmbiguous
		default:
			found = e
		}
	}
	if found == nil {
		return nil, cmp.Or(first, ImportEntrantNotFound)
	}
	return found, ""
}

// ledgerMoment is what makes two verdicts the same submission, ledgerResult
// what makes them the same result of it.
type ledgerMoment struct {
	entrant, item uuid.UUID
	at            int64
}

// ledgerMinute is a ledgerMoment without its seconds.
type ledgerMinute ledgerMoment

func (m ledgerMoment) minute() ledgerMinute {
	m.at -= m.at % time.Minute.Microseconds()
	return ledgerMinute(m)
}

type ledgerResult struct {
	ledgerMoment
	verdict scoring.Verdict
}

// result is the row's, a verdict's.
func (e Entry) result() ledgerResult {
	return ledgerResult{ledgerMoment{e.EntrantID, *e.ItemID, e.OccurredAt.UnixMicro()}, e.Verdict}
}

// importLedger is what the Stage's ledger says of the results a file may
// bring.
type importLedger struct {
	// recorded counts the live verdicts, revoked the ones somebody revoked
	// by themselves. The file may have two of a kind in one second: as many
	// of them are the ledger's as the ledger has.
	recorded, revoked map[ledgerResult]int
	// imported counts the verdicts an import wrote, but the ones taken back
	// with it whole.
	imported map[ledgerMoment]int
	// live is each Entrant's live score, revokedScores the ones somebody
	// revoked.
	live          map[uuid.UUID]Entry
	revokedScores map[uuid.UUID][]scoring.Points
}

// newImportLedger reads the state's rows. A revoked row says that its result
// does not count when an import wrote it that is not taken back whole, and no
// live row brings it back: a result typed in and revoked made room for the
// import, and a wrong import's results come again with the right one.
func newImportLedger(s ImportState) importLedger {
	l := importLedger{recorded: map[ledgerResult]int{}, revoked: map[ledgerResult]int{}, imported: map[ledgerMoment]int{}, live: map[uuid.UUID]Entry{}, revokedScores: map[uuid.UUID][]scoring.Points{}}
	reverted := map[uuid.UUID]bool{}
	for _, made := range s.Imports {
		reverted[made.ID] = made.RevertedAt != nil
	}
	back := broughtBack(s.Ledger)
	for _, row := range s.Ledger {
		if row.StageID != s.Stage.ID {
			continue
		}
		verdict := row.Verdict != "" && row.ItemID != nil
		if verdict && row.ImportID != nil && (back[row.ID] || !reverted[*row.ImportID]) {
			l.imported[row.result().ledgerMoment]++
		}
		switch {
		case row.isLiveScore(s.Stage.ID):
			l.live[row.EntrantID] = row
		case row.RevokedAt == nil && verdict:
			l.recorded[row.result()]++
		case row.RevokedAt == nil || row.ImportID == nil || reverted[*row.ImportID] || back[row.ID]:
		case verdict:
			l.revoked[row.result()]++
		case row.Points != nil:
			l.revokedScores[row.EntrantID] = append(l.revokedScores[row.EntrantID], *row.Points)
		}
	}
	return l
}

// changed are the submissions whose live rows have a verdict the file's
// results do not: the source judged them again.
func (l importLedger) changed(file map[ledgerResult]int) map[ledgerMoment]bool {
	out := map[ledgerMoment]bool{}
	for result, n := range l.recorded {
		if n > file[result] {
			out[result.ledgerMoment] = true
		}
	}
	return out
}

// unmatched are the moments of the imported submissions the file does not
// have, by their minute.
func (l importLedger) unmatched(file map[ledgerMoment]int) map[ledgerMinute][]int64 {
	out := map[ledgerMinute][]int64{}
	for moment, n := range l.imported {
		if n > file[moment] {
			out[moment.minute()] = append(out[moment.minute()], moment.at)
		}
	}
	return out
}

// importResult is a row of the file with the ledger row it would be, or the
// code it is refused with whatever the ledger has; question is the one of an
// unknown_item, as the file has it. A verdict_unknown has the entry too when
// its question and time are known.
type importResult struct {
	importRow
	entrant           *Entrant
	entry             Entry
	refused, question string
}

// submission says whether the row is one of a known Entrant, question and
// time, be it with a verdict or without.
func (r importResult) submission() bool { return r.entry.ItemID != nil && r.at != nil }

// resolve finds the row's Entrant and question in the state.
func (r importRequest) resolve(s ImportState, entrants importEntrants, row importRow) importResult {
	entrant, code := entrants.find(row.refs)
	out := importResult{importRow: row, entrant: entrant}
	refused := func(code, question string) importResult {
		out.refused, out.question = code, question
		return out
	}
	switch {
	case code != "":
		return refused(code, "")
	case entrant.Status != EntrantActive:
		return refused(ImportEntrantInactive, "")
	case !s.Stage.has(entrant.ID):
		return refused(string(ErrNotInStage), "")
	case inEntrant(r.p, *entrant):
		return refused(ImportOwnEntrant, "")
	case row.code != "" && row.code != ImportVerdictUnknown:
		return refused(row.code, "")
	}
	out.entry = Entry{StageID: s.Stage.ID, EntrantID: entrant.ID, OccurredAt: momentOf(r.now), Points: row.points, ExternalRank: row.rank}
	if s.Stage.takesVerdicts() {
		at := slices.IndexFunc(s.Stage.items, func(i Item) bool { return i.ArchivedAt == nil && strings.EqualFold(i.Key, row.item) })
		if at < 0 {
			if row.code != "" {
				return refused(row.code, "")
			}
			return refused(string(ErrUnknownItem), row.item)
		}
		out.entry.ItemID, out.entry.Verdict = &s.Stage.items[at].ID, row.verdict
	}
	if row.at != nil {
		out.entry.OccurredAt = *row.at
	}
	if row.code != "" {
		return refused(row.code, "")
	}
	if row.at != nil {
		if !s.Stage.during(*row.at) {
			return refused(string(ErrVerdictTime), "")
		}
		if row.at.After(r.now.Add(verdictClockSkew)) {
			return refused(string(ErrVerdictFuture), "")
		}
	}
	return out
}

// plan decides on every row of the file, in the file's order: what is
// written, refused and skipped. It is pure but for the clock.
func (r importRequest) plan(s ImportState) (ImportPreview, []Entry, error) {
	strategy, items := s.Stage.verdictStrategy()
	switch {
	case !items && s.Stage.Strategy != scoring.SourceManual:
		return ImportPreview{}, nil, ErrImportFormatStage
	case items && s.Stage.StartsAt == nil && strategy.NeedsStart(s.Stage.Config):
		return ImportPreview{}, nil, ErrStageNeedsStart
	}
	out := ImportPreview{
		StageID: s.Stage.ID, Format: r.format, FileSHA256: r.sha, Rows: r.file.results(),
		Entrants: []ImportedEntrant{}, Refused: []ImportRefusal{}, Skipped: []ImportSkip{}, Warnings: []ImportWarning{},
	}
	digest := sha256.New()
	fmt.Fprintf(digest, "stage %s %s %d\nfile %s %s\nmapping %s\n", s.Stage.ID, s.Stage.Strategy, s.Stage.ConfigVersion, r.format, r.sha, r.mapping)

	type refusal struct{ code, key, item string }
	refusals, places := map[refusal]int{}, map[uuid.UUID]int{}
	refuse := func(row importResult, code string) {
		key := refusal{code, row.key(), row.question}
		at, ok := refusals[key]
		if !ok {
			at = len(out.Refused)
			refusals[key] = at
			out.Refused = append(out.Refused, ImportRefusal{Code: code, Source: row.who, Item: importWho(row.question), Line: row.line})
		}
		out.Refused[at].Rows++
	}
	skipped := map[string]int{}
	for code, n := range r.file.skipped {
		skipped[code] += n
	}
	entrants := newImportEntrants(s.Entrants, r.emails)
	results := make([]importResult, len(r.file.rows))
	had, moments := map[ledgerResult]int{}, map[ledgerMoment]int{}
	for i, row := range r.file.rows {
		if results[i] = r.resolve(s, entrants, row); results[i].submission() {
			had[results[i].entry.result()]++
			moments[results[i].entry.result().ledgerMoment]++
		}
	}
	ledger := newImportLedger(s)
	changed, unmatched, sameMinute := ledger.changed(had), ledger.unmatched(moments), 0
	totals := map[uuid.UUID]bool{}
	var rows []Entry
	for _, row := range results {
		entrant, entry := row.entrant, row.entry
		switch {
		case row.refused == ImportVerdictUnknown && row.submission() && changed[entry.result().ledgerMoment]:
			// The source took back the verdict the ledger has.
			refuse(row, ImportVerdictChanged)
			continue
		case row.refused != "":
			refuse(row, row.refused)
			continue
		}
		if items {
			result := entry.result()
			switch {
			case ledger.recorded[result] > 0:
				ledger.recorded[result]--
				skipped[ImportAlreadyRecorded]++
				continue
			case ledger.revoked[result] > 0:
				ledger.revoked[result]--
				refuse(row, ImportRevokedBefore)
				continue
			case changed[result.ledgerMoment]:
				refuse(row, ImportVerdictChanged)
				continue
			}
			if slices.ContainsFunc(unmatched[result.minute()], func(at int64) bool { return at != result.at }) {
				sameMinute++
			}
		} else {
			before, scored := ledger.live[entrant.ID]
			switch {
			case totals[entrant.ID]:
				refuse(row, ImportDuplicateEntrant)
				continue
			case scored && *before.Points == *row.points && sameRank(before.ExternalRank, row.rank):
				totals[entrant.ID] = true
				skipped[ImportAlreadyRecorded]++
				continue
			case scored:
				refuse(row, ImportScoreExists)
				continue
			case slices.Contains(ledger.revokedScores[entrant.ID], *row.points):
				totals[entrant.ID] = true
				refuse(row, ImportRevokedBefore)
				continue
			}
			totals[entrant.ID] = true
		}
		rows = append(rows, entry)
		at, ok := places[entrant.ID]
		if !ok {
			at = len(out.Entrants)
			places[entrant.ID] = at
			out.Entrants = append(out.Entrants, ImportedEntrant{EntrantID: entrant.ID, Kind: entrant.Kind, DisplayName: entrant.DisplayName, Source: row.who,
				Points: entry.Points, ExternalRank: entry.ExternalRank})
			if items {
				out.Entrants[at].Accepted = new(0)
			}
		}
		out.Entrants[at].Rows++
		if entry.Verdict == scoring.Accepted {
			*out.Entrants[at].Accepted++
		}
		fmt.Fprintf(digest, "row %d %s\n", row.line, entrant.ID)
	}
	out.Written = len(rows)
	for _, refused := range out.Refused {
		fmt.Fprintf(digest, "refused %d %d %s\n", refused.Line, refused.Rows, refused.Code)
	}
	for _, code := range []string{ImportAlreadyRecorded, ImportNotContestant} {
		if skipped[code] > 0 {
			out.Skipped = append(out.Skipped, ImportSkip{Code: code, Rows: skipped[code]})
			fmt.Fprintf(digest, "skipped %s %d\n", code, skipped[code])
		}
	}
	if sameMinute > 0 {
		// The rows would be the same ones: whoever saw no warning did not
		// agree to them.
		fmt.Fprintf(digest, "same minute %d\n", sameMinute)
	}
	noSubtasks := 0
	if items && strategy.TakesSubtasks(s.Stage.Config) {
		noSubtasks = withoutSubtasks(s, rows)
	}
	if noSubtasks > 0 {
		// As above: somebody may have revoked the accepted one meanwhile.
		fmt.Fprintf(digest, "no subtasks %d\n", noSubtasks)
	}
	out.BasedOn = hex.EncodeToString(digest.Sum(nil))
	out.Warnings = r.warnings(s, out, ledger.live, recordedEntrants(s), sameMinute, noSubtasks)
	return out, rows, nil
}

func sameRank(a, b *int) bool { return a == b || a != nil && b != nil && *a == *b }

// withoutSubtasks counts the rejected ones of rows whose Entrant has no
// accepted submission to the question, in rows or live in the ledger: with one
// it has every point, and the subtasks of the others have no say.
func withoutSubtasks(s ImportState, rows []Entry) int {
	type answer struct{ entrant, item uuid.UUID }
	solved := map[answer]bool{}
	for _, row := range slices.Concat(s.Ledger, rows) {
		if row.StageID == s.Stage.ID && row.RevokedAt == nil && row.ItemID != nil && row.Verdict == scoring.Accepted {
			solved[answer{row.EntrantID, *row.ItemID}] = true
		}
	}
	n := 0
	for _, row := range rows {
		if row.Verdict == scoring.Rejected && !solved[answer{row.EntrantID, *row.ItemID}] {
			n++
		}
	}
	return n
}

// recordedEntrants are the Entrants with a live row in the Stage.
func recordedEntrants(s ImportState) map[uuid.UUID]bool {
	out := map[uuid.UUID]bool{}
	for _, row := range s.Ledger {
		if row.StageID == s.Stage.ID && row.RevokedAt == nil {
			out[row.EntrantID] = true
		}
	}
	return out
}

// warnings are what the preview draws attention to.
func (r importRequest) warnings(s ImportState, out ImportPreview, live map[uuid.UUID]Entry, scored map[uuid.UUID]bool, sameMinute, noSubtasks int) []ImportWarning {
	warnings := []ImportWarning{}
	for _, made := range s.Imports {
		if made.FileSHA256 == r.sha && made.RevertedAt == nil {
			warnings = append(warnings, ImportWarning{Code: WarnFileImported, ImportID: &made.ID, ImportedAt: &made.RecordedAt})
			break
		}
	}
	if sameMinute > 0 {
		warnings = append(warnings, ImportWarning{Code: WarnSameMinute, Count: sameMinute})
	}
	if noSubtasks > 0 {
		warnings = append(warnings, ImportWarning{Code: WarnNoSubtasks, Count: noSubtasks})
	}
	type total struct {
		points scoring.Points
		rank   int
	}
	var totals []total
	for _, e := range out.Entrants {
		if e.Points != nil && e.ExternalRank != nil {
			totals = append(totals, total{*e.Points, *e.ExternalRank})
		}
	}
	for _, e := range live {
		if e.ExternalRank != nil {
			totals = append(totals, total{*e.Points, *e.ExternalRank})
		}
	}
	slices.SortFunc(totals, func(a, b total) int { return cmp.Or(cmp.Compare(b.points, a.points), cmp.Compare(a.rank, b.rank)) })
	tied, against := 0, 0
	best := 0
	for i, t := range totals {
		if i > 0 && totals[i-1].points == t.points && totals[i-1].rank != t.rank {
			tied++
		}
		if t.rank < best {
			against++
		}
		best = max(best, t.rank)
	}
	if strategy, ok := scoring.Lookup(s.Stage.Strategy); ok && tied > 0 {
		if chain, err := strategy.TieChain(s.Stage.Config); err == nil && !slices.Contains(chain, scoring.ExternalRank) {
			warnings = append(warnings, ImportWarning{Code: WarnRankUnused, Count: tied + 1})
		}
	}
	if against > 0 {
		warnings = append(warnings, ImportWarning{Code: WarnRankContradicts, Count: against})
	}
	missing := 0
	for _, e := range s.Entrants {
		if e.Status == EntrantActive && !scored[e.ID] && !slices.ContainsFunc(out.Entrants, func(i ImportedEntrant) bool { return i.EntrantID == e.ID }) {
			missing++
		}
	}
	if missing > 0 {
		warnings = append(warnings, ImportWarning{Code: WarnEntrantsMissing, Count: missing})
	}
	return warnings
}

// readImport reads the file of in for the Stage, and whose its e-mails are.
func (s *service) readImport(ctx context.Context, p authz.Principal, c Competition, stage Stage, in ImportInput) (importRequest, error) {
	accounts, err := parseMapping(in.Mapping)
	if err != nil {
		return importRequest{}, err
	}
	file, err := parseImport(in.Format, in.File, accounts, stage.takesVerdicts())
	if err != nil {
		return importRequest{}, err
	}
	r := importRequest{file: file, format: in.Format, sha: sha256Hex(in.File), mapping: sha256Hex(in.Mapping), p: p, now: time.Now()}
	if emails := file.emails(); len(emails) > 0 {
		if r.emails, err = s.store.TicketsByEmail(ctx, c.EventID, emails); err != nil {
			return importRequest{}, err
		}
	}
	return r, nil
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *service) PreviewImport(ctx context.Context, p authz.Principal, id uuid.UUID, in ImportInput) (ImportPreview, error) {
	c, _, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return ImportPreview{}, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return ImportPreview{}, ErrStatus
	}
	stage, err := stageOf(c, in.StageID)
	if err != nil {
		return ImportPreview{}, err
	}
	r, err := s.readImport(ctx, p, c, stage, in)
	if err != nil {
		return ImportPreview{}, err
	}
	state := ImportState{Status: c.Status, Stage: stage}
	if state.Entrants, err = s.store.Entrants(ctx, c.ID); err != nil {
		return ImportPreview{}, err
	}
	if state.Ledger, err = s.store.Entries(ctx, c.ID); err != nil {
		return ImportPreview{}, err
	}
	if state.Imports, err = s.store.Imports(ctx, c.ID); err != nil {
		return ImportPreview{}, err
	}
	preview, _, err := r.plan(state)
	return preview, err
}

func (s *service) ImportResults(ctx context.Context, p authz.Principal, id uuid.UUID, in ImportInput) (Import, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Import{}, err
	}
	hash, err := ticket.RequestHash(in.RequestKey)
	if err != nil {
		return Import{}, err
	}
	stage, err := stageOf(c, in.StageID)
	if err != nil {
		return Import{}, err
	}
	actor := lifecycle.ActorID(p.ID)
	if actor == nil {
		hash = "" // a key is its author's
	}
	w := ImportWrite{By: audit.Actor{ID: actor, Basis: string(basis)}, Import: Import{
		ID: uuid.New(), CompetitionID: c.ID, StageID: stage.ID, Format: in.Format, FileSHA256: sha256Hex(in.File),
		RecordedBy: actor, Basis: string(basis), basedOn: in.BasedOn, requestHash: hash,
	}}
	if hash != "" {
		// As SetScores: the first answer may have been lost, and the
		// Competition changed since.
		made, err := s.store.Imports(ctx, c.ID)
		if err != nil {
			return Import{}, err
		}
		if prior, ok, err := w.priorImport(made); ok || err != nil {
			return prior, err
		}
	}
	if !allowed(c.Status, scoreStatuses) {
		return Import{}, ErrStatus
	}
	r, err := s.readImport(ctx, p, c, stage, in)
	if err != nil {
		return Import{}, err
	}
	var warnings []ImportWarning
	w.Plan = func(state ImportState) ([]Entry, int, error) {
		if state.Stage.takesVerdicts() != stage.takesVerdicts() {
			return nil, 0, ErrImportChanged // the file was read for the other kind of Stage
		}
		plan, rows, err := r.plan(state)
		switch {
		case err != nil:
			return nil, 0, err
		case plan.BasedOn != in.BasedOn:
			return nil, 0, ErrImportChanged
		case len(plan.Refused) > 0 && !in.SkipRefused:
			return nil, 0, &ImportRefusedError{Refused: plan.Refused}
		case len(rows) == 0:
			return nil, 0, ErrNothingToImport
		}
		warnings = plan.Warnings
		return rows, plan.Rows, nil
	}
	made, err := s.store.AddImport(ctx, w)
	if err == nil && made.ID == w.Import.ID { // not the one the same request made before
		made.Warnings = warnings
	}
	return made, err
}

func (s *service) Imports(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Import, error) {
	c, err := s.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.store.Imports(ctx, c.ID)
}

func (s *service) RevertImport(ctx context.Context, p authz.Principal, id, importID uuid.UUID, reason string) (Import, error) {
	c, basis, err := s.loadWriter(ctx, p, id)
	if err != nil {
		return Import{}, err
	}
	if !allowed(c.Status, scoreStatuses) {
		return Import{}, ErrStatus
	}
	why, err := cleanReason(reason)
	if err != nil {
		return Import{}, err
	}
	ledger, err := s.store.Entries(ctx, c.ID)
	if err != nil {
		return Import{}, err
	}
	entrants, err := s.store.Entrants(ctx, c.ID)
	if err != nil {
		return Import{}, err
	}
	own := map[uuid.UUID]bool{}
	for _, e := range entrants {
		own[e.ID] = inEntrant(p, e)
	}
	for _, row := range ledger {
		if row.ImportID != nil && *row.ImportID == importID && row.RevokedAt == nil && own[row.EntrantID] {
			return Import{}, ErrOwnEntrant
		}
	}
	return s.store.RevertImport(ctx, c.ID, importID, audit.Actor{ID: lifecycle.ActorID(p.ID), Basis: string(basis)}, why)
}
