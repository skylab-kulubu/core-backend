package news

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// The consistency check (spec §9.1 "Tutarlılık denetimi", ADR 0099 karar
// 4): every news record in inscribed, archived ones included (read with
// the publisher's token), against what core expects of it: the slugs, live
// or archived, coreId, coreVersion and the digest of the data core would
// write now. The report is counts, News ids and slugs: no person, no
// text. core's state wins: YK re-applies it (every difference core knows
// gets a job); a record core does not know is reported, never taken off.

// The kinds of difference.
const (
	// DiffMissing: core publishes the News, inscribed has no record.
	DiffMissing = "missing"
	// DiffArchivedThere: core publishes it, inscribed's record is archived.
	DiffArchivedThere = "archived_in_inscribed"
	// DiffLiveThere: core took it off (or never published it), inscribed's
	// record is live.
	DiffLiveThere = "live_in_inscribed"
	// DiffUnknown: a record of a slug core has not given.
	DiffUnknown = "unknown"
	// DiffCoreID: the record's coreId is not the News's.
	DiffCoreID = "core_id"
	// DiffCoreVersion: its coreVersion is not the live version's number.
	DiffCoreVersion = "core_version"
	// DiffData: its data is not what core would write now, and not what
	// core last wrote either (the record changed in inscribed).
	DiffData = "data"
	// DiffForeignWrite: inscribed's version is not the one core wrote.
	DiffForeignWrite = "foreign_write"
	// DiffStale: inscribed holds what core last wrote, but core would
	// write it otherwise now (a Team or Season renamed, a file's scan
	// ended): refreshed at once, no person needed.
	DiffStale = "stale"
	// DiffNotWritten: core publishes the News but never wrote it to
	// inscribed, which has no record of it (it went live while no
	// publisher ran): written at once, no person needed.
	DiffNotWritten = "not_written"
)

// selfMending are the differences the check mends itself: core's own
// state, nothing of anyone else's overwritten.
var selfMending = []string{DiffStale, DiffNotWritten}

// The triggers of a check.
const (
	CheckNightly = "nightly"
	CheckManual  = "manual"
)

// NightlyCheckAt is when the nightly check runs (Europe/Istanbul): after
// the backups' hour.
const NightlyCheckAt = 4*time.Hour + 15*time.Minute

// checkKeep is how long the reports are kept.
const checkKeep = 90 * 24 * time.Hour

// Difference is one record that differs.
type Difference struct {
	Kind   string     `json:"kind"`
	NewsID *uuid.UUID `json:"newsId,omitempty"`
	Slug   string     `json:"slug"`
}

// ConsistencyReport is a check's answer (GET, POST
// /v1/news/consistency-check).
type ConsistencyReport struct {
	ID         uuid.UUID  `json:"id"`
	Trigger    string     `json:"trigger"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	// Counts: the website's records (live, archived), core's News compared
	// (checked), those whose job still waits (pending: not counted as a
	// difference), and each kind of difference.
	Counts      map[string]int `json:"counts"`
	Differences []Difference   `json:"differences"`
	// Refreshed: stale records given a job at once; Reapplied: the
	// differences YK re-applied core's state over.
	Refreshed int `json:"refreshed"`
	Reapplied int `json:"reapplied"`
	// Error: why the check stopped before its end (a class).
	Error string `json:"error,omitempty"`
}

// Summary is the report's line for the log: counts only.
func (r ConsistencyReport) Summary() string {
	keys := make([]string, 0, len(r.Counts))
	for k := range r.Counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, r.Counts[k]))
	}
	line := fmt.Sprintf("%s check: %s; refreshed %d, re-applied %d", r.Trigger, strings.Join(parts, ", "), r.Refreshed, r.Reapplied)
	if r.Error != "" {
		line += "; stopped: " + r.Error
	}
	return line
}

// differs reports whether the report found a difference a person should
// look at (not those the check mends itself).
func (r ConsistencyReport) differs() bool {
	return slices.ContainsFunc(r.Differences, func(d Difference) bool { return !slices.Contains(selfMending, d.Kind) })
}

// ErrPublisherOff: no inscribed is configured (NEWS_INSCRIBED_URL).
var ErrPublisherOff = errors.New("news: the publisher is off")

// ConsistencyInput is POST /v1/news/consistency-check's body.
type ConsistencyInput struct {
	// Reapply gives every difference core knows a job: core's state is
	// written over the website's.
	Reapply bool `json:"reapply"`
}

// ConsistencyCheck runs the check now (POST /v1/news/consistency-check):
// news:manage (YK, ADMIN). With reapply, every difference core knows gets
// a job, each with its audit row naming who asked.
func (s *Service) ConsistencyCheck(ctx context.Context, p authz.Principal, in ConsistencyInput) (ConsistencyReport, error) {
	c := s.callerOf(p)
	if !c.person {
		return ConsistencyReport{}, ErrForbidden
	}
	if !c.manage {
		return ConsistencyReport{}, problem(403, CodeNotManager, "the consistency check is YK's")
	}
	if !s.PublisherOn() {
		return ConsistencyReport{}, problem(503, CodePublisherOff, "the publisher is not configured: nothing to compare")
	}
	var by *Event
	if in.Reapply {
		by = &Event{ActorID: &c.id, ActorBasis: BasisManager, CorrelationID: correlationID(ctx)}
	}
	report, err := s.check(ctx, CheckManual, nil, by)
	if err != nil {
		return ConsistencyReport{}, err
	}
	if report.Error != "" {
		return report, &ProblemError{Status: 503, Code: CodeInscribedUnavailable, Detail: "inscribed could not be read to its end: " + report.Error}
	}
	return report, nil
}

// LastConsistencyCheck answers GET /v1/news/consistency-check: the latest
// report. news:manage and every News's readers (YK, DK).
func (s *Service) LastConsistencyCheck(ctx context.Context, p authz.Principal) (ConsistencyReport, error) {
	c := s.callerOf(p)
	if !c.person {
		return ConsistencyReport{}, ErrForbidden
	}
	if !c.manage && !c.readAll {
		return ConsistencyReport{}, problem(403, CodeNotManager, "the consistency check is YK's")
	}
	return s.store.lastCheck(ctx)
}

// NightlyCheck runs the night's check once, after NightlyCheckAt: the core
// that writes the night's row first runs it. ran is false when it was not
// time, or another core had it.
func (s *Service) NightlyCheck(ctx context.Context) (ConsistencyReport, bool, error) {
	if !s.PublisherOn() {
		return ConsistencyReport{}, false, nil
	}
	local := s.now().In(istanbul)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, istanbul)
	if local.Sub(midnight) < NightlyCheckAt {
		return ConsistencyReport{}, false, nil
	}
	night := midnight
	day := night.Format(time.DateOnly)
	if seen, _ := s.nightSeen.Load().(string); seen == day {
		return ConsistencyReport{}, false, nil
	}
	report, err := s.check(ctx, CheckNightly, &night, nil)
	if errors.Is(err, errNightTaken) {
		s.nightSeen.Store(day)
		return ConsistencyReport{}, false, nil
	}
	if err == nil {
		s.nightSeen.Store(day)
	}
	return report, err == nil, err
}

var errNightTaken = errors.New("news: the night's check is taken")

// inscribedRecord is a record of inscribed's listing, read for the check.
type inscribedRecord struct {
	item     InscribedItem
	coreID   string
	version  *int64
	digest   string
	archived bool
}

// check compares inscribed with core and keeps the report. night is the
// nightly run's date (nil: a manual run). by: re-apply every difference
// core knows, as that actor.
func (s *Service) check(ctx context.Context, trigger string, night *time.Time, by *Event) (ConsistencyReport, error) {
	now := s.now().UTC().Truncate(time.Microsecond)
	report := ConsistencyReport{ID: uuid.New(), Trigger: trigger, StartedAt: now, Counts: map[string]int{}, Differences: []Difference{}}
	if err := s.store.startCheck(ctx, report, night); err != nil {
		return ConsistencyReport{}, err
	}
	err := s.compare(ctx, &report, by)
	finished := s.now().UTC().Truncate(time.Microsecond)
	report.FinishedAt = &finished
	if err != nil {
		class, _ := classOf(err)
		var ie *InscribedError
		if !errors.As(err, &ie) {
			class = "core"
			s.logf("news consistency: %v", err)
		}
		report.Error = class
	}
	s.metrics.setConsistency(report)
	if report.differs() {
		s.logf("news consistency: ALARM %s", report.Summary())
	}
	return report, s.store.finishCheck(ctx, report)
}

// compare fills report: inscribed's records against core's News.
func (s *Service) compare(ctx context.Context, report *ConsistencyReport, by *Event) error {
	there := map[string]inscribedRecord{}
	for _, archived := range []bool{false, true} {
		for offset := 0; ; {
			page, err := s.inscribed.List(ctx, archived, offset, ListPage)
			if err != nil {
				return err
			}
			for _, item := range page.Items {
				r := inscribedRecord{item: item, digest: dataDigest(item.Data), archived: archived || item.IsArchived}
				var d struct {
					CoreID      string `json:"coreId"`
					CoreVersion *int64 `json:"coreVersion"`
				}
				_ = json.Unmarshal(item.Data, &d)
				r.coreID, r.version = d.CoreID, d.CoreVersion
				there[item.Slug] = r
				if r.archived {
					report.Counts["archived"]++
				} else {
					report.Counts["live"]++
				}
			}
			offset += len(page.Items)
			if len(page.Items) == 0 || offset >= page.Total {
				break
			}
		}
	}
	list, err := s.store.slugged(ctx)
	if err != nil {
		return err
	}
	waiting, err := s.store.waiting(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, n := range list {
		slug := ""
		if n.Inscribed.PublishedSlug != nil {
			slug = *n.Inscribed.PublishedSlug
		} else if n.Slug != nil {
			slug = *n.Slug
		}
		if n.Slug != nil {
			known[*n.Slug] = true
		}
		known[slug] = true
		report.Counts["checked"]++
		if waiting[n.ID] {
			report.Counts["pending"]++
			continue
		}
		kinds, err := s.compareOne(ctx, n, slug, there)
		if err != nil {
			return err
		}
		id := n.ID
		for _, kind := range kinds {
			report.Counts[kind]++
			report.Differences = append(report.Differences, Difference{Kind: kind, NewsID: &id, Slug: slug})
		}
		switch {
		case len(kinds) == 0:
		case by != nil:
			if err := s.reapply(ctx, n, *by, ReasonReapplied, 0); err != nil {
				return err
			}
			report.Reapplied++
		case len(kinds) == 1 && slices.Contains(selfMending, kinds[0]):
			if err := s.reapply(ctx, n, Event{}, ReasonRefreshed, 0); err != nil {
				return err
			}
			report.Refreshed++
		}
	}
	slugs := make([]string, 0, len(there))
	for slug := range there {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)
	for _, slug := range slugs {
		if !known[slug] {
			report.Counts[DiffUnknown]++
			report.Differences = append(report.Differences, Difference{Kind: DiffUnknown, Slug: slug})
		}
	}
	return nil
}

// compareOne is how inscribed's record of n differs from what core
// expects of it.
func (s *Service) compareOne(ctx context.Context, n News, slug string, there map[string]inscribedRecord) ([]string, error) {
	r, found := there[slug]
	if !published(n) || n.Live == nil {
		if found && !r.archived {
			return []string{DiffLiveThere}, nil
		}
		return nil, nil
	}
	switch {
	case !found && n.Inscribed.State == InscribedNone:
		return []string{DiffNotWritten}, nil
	case !found:
		return []string{DiffMissing}, nil
	case r.archived:
		return []string{DiffArchivedThere}, nil
	}
	var kinds []string
	if r.coreID != n.ID.String() {
		kinds = append(kinds, DiffCoreID)
	}
	if r.version == nil || *r.version != int64(n.Live.Number) {
		kinds = append(kinds, DiffCoreVersion)
	}
	foreign := n.Inscribed.Version == nil || r.item.Version != *n.Inscribed.Version
	if foreign {
		kinds = append(kinds, DiffForeignWrite)
	}
	rec, err := s.record(ctx, n, *n.Live)
	if err != nil {
		return nil, err
	}
	lastWritten := n.Inscribed.Digest != nil && r.digest == *n.Inscribed.Digest
	switch {
	case r.digest == rec.Digest:
	case lastWritten && !foreign:
		kinds = append(kinds, DiffStale)
	default:
		kinds = append(kinds, DiffData)
	}
	if len(kinds) > 1 {
		kinds = slices.DeleteFunc(kinds, func(k string) bool { return k == DiffStale })
	}
	return kinds, nil
}

// reapply gives n a job that writes core's state over inscribed's: the
// live version (written whatever inscribed holds, ReasonReapplied), or the
// record taken off. by is the audit row's who (zero: core itself, no row).
func (s *Service) reapply(ctx context.Context, n News, by Event, reason string, after time.Duration) error {
	now := s.now().UTC().Truncate(time.Microsecond)
	job := Publication{ID: uuid.New(), NewsID: n.ID, Op: PublishArchive, Reason: reason, At: now}
	var version *Version
	if published(n) && n.Live != nil {
		job.Op, version = PublishUpsert, n.Live
	} else if n.Live != nil && n.Live.State == StateLive {
		version = n.Live
	}
	if version != nil {
		job.VersionID, job.VersionNumber = &version.ID, &version.Number
	}
	var ev *Event
	if by.ActorID != nil {
		e := by
		e.ID, e.NewsID, e.OwnerTeamID, e.Kind, e.OccurredAt = uuid.New(), n.ID, n.OwnerTeamID, EventReapplied, now
		e.VersionID, e.VersionNumber, e.Source = job.VersionID, job.VersionNumber, SourcePanel
		ev = &e
	}
	return s.store.enqueue(ctx, job, now.Add(after), ev)
}

// TeamsChanged gives every published News a job (ReasonTeamChanged),
// due TeamChangedDelay later (the Team reads core keeps have the new name
// by then): a Team was renamed or moved (ADR-0065), so a byline, a Team
// code or a canonical address may read otherwise now. A record whose data
// does not change costs no write (its digest is the one written). It
// never fails the caller's request: an error is logged.
func (s *Service) TeamsChanged(ctx context.Context) {
	if s == nil || !s.Enabled() {
		return
	}
	list, err := s.store.published(ctx)
	if err != nil {
		s.logf("news publisher: a Team changed, but the published News could not be read: %v", err)
		return
	}
	for _, n := range list {
		if err := s.reapply(ctx, n, Event{}, ReasonTeamChanged, TeamChangedDelay); err != nil {
			s.logf("news publisher: a Team changed, but %s got no job: %v", n.ID, err)
		}
	}
}

// startCheck writes the report's row; a nightly one only when the night
// has none (errNightTaken).
func (s *PostgresStore) startCheck(ctx context.Context, r ConsistencyReport, night *time.Time) error {
	var day any
	if night != nil {
		day = night.Format(time.DateOnly)
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO news_consistency_checks (id, trigger, night, started_at) VALUES ($1, $2, $3::date, $4)
		ON CONFLICT (night) WHERE night IS NOT NULL DO NOTHING`, r.ID, r.Trigger, day, r.StartedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNightTaken
	}
	return nil
}

// finishCheck keeps the report.
func (s *PostgresStore) finishCheck(ctx context.Context, r ConsistencyReport) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var class *string
	if r.Error != "" {
		class = &r.Error
	}
	_, err = s.pool.Exec(ctx, `UPDATE news_consistency_checks SET finished_at = $2, report = $3::jsonb, error = $4 WHERE id = $1`,
		r.ID, r.FinishedAt, string(raw), class)
	return err
}

// lastCheck is the latest report (ErrNotFound: none yet).
func (s *PostgresStore) lastCheck(ctx context.Context) (ConsistencyReport, error) {
	var raw []byte
	var out ConsistencyReport
	var id uuid.UUID
	var trigger string
	var started time.Time
	var finished *time.Time
	err := s.pool.QueryRow(ctx, `SELECT id, trigger, started_at, finished_at, report FROM news_consistency_checks
		ORDER BY started_at DESC, id LIMIT 1`).Scan(&id, &trigger, &started, &finished, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ConsistencyReport{}, ErrNotFound
	}
	if err != nil {
		return ConsistencyReport{}, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return ConsistencyReport{}, err
		}
		return out, nil
	}
	// Still running (or a core stopped in it).
	out = ConsistencyReport{ID: id, Trigger: trigger, StartedAt: started.UTC(), FinishedAt: finished,
		Counts: map[string]int{}, Differences: []Difference{}}
	return out, nil
}

// pruneChecks deletes the reports started before before.
func (s *PostgresStore) pruneChecks(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM news_consistency_checks WHERE started_at < $1`, before)
	return tag.RowsAffected(), err
}
