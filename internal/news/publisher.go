package news

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// The publisher (spec §9.1, ADR 0099; docs/news-workflow.md
// "Publisher"): it takes the outbox's jobs and makes inscribed's record of
// each News what core says it is now: the live version written whole with
// inscribed's version check, or taken off (archived). Every core runs it;
// a News is published by one at a time, its jobs in their order, the
// newest superseding the older ones.

// The publisher's times.
const (
	// PublisherInterval is how often it looks for due jobs.
	PublisherInterval = 10 * time.Second
	// publisherLease is how long a core holds a job it took: longer than
	// the few calls a job makes (CallTimeout each), which jobBudget bounds.
	publisherLease = 2 * time.Minute
	jobBudget      = publisherLease - 30*time.Second
	// TeamChangedDelay is how long after a Team's rename its News are
	// written again: the Team reads core keeps (a minute, TEAM_DELEGATION's
	// cache) have the new name by then.
	TeamChangedDelay = 90 * time.Second
	// publisherBatch is how many jobs one pass takes at most.
	publisherBatch = 100
	// SyncFailingAfter is how long a News's job fails before the panel
	// says "Yayın bekliyor" and YK is told (news.sync-failing).
	SyncFailingAfter = time.Hour
	// jobKeep is how long a finished job is kept.
	jobKeep = 30 * 24 * time.Hour
	// mediaFollowUpsMax is how many times the publisher looks again for a
	// file still being scanned (the scan ends long before: clean, or
	// rejected and never written).
	mediaFollowUpsMax = 12
)

// retryAfter is the pause before the next attempt of a job that failed
// attempts times: 1, 2, 5, 10, 30 minutes, then hourly (spec §9.1).
func retryAfter(attempts int) time.Duration {
	steps := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute}
	if attempts >= 1 && attempts <= len(steps) {
		return steps[attempts-1]
	}
	return time.Hour
}

// mediaFollowUpAfter is when the publisher looks again for files still
// being scanned, the n-th time: 2 minutes, doubling, at most an hour.
func mediaFollowUpAfter(n int) time.Duration {
	wait := 2 * time.Minute
	for i := 0; i < n && wait < time.Hour; i++ {
		wait *= 2
	}
	return min(wait, time.Hour)
}

// stops are the failures a retry does not mend: the publisher's
// credentials (401 after a new token, 403: the client or the collection's
// rule), the record's address moved or taken in inscribed (core chose the
// slug: someone else changed it), the collection gone. The job stops and
// YK is told; a newer job, or the consistency check's re-apply, takes its
// place once a person has fixed it.
var stops = map[string]bool{FailUnauthorized: true, FailForbidden: true, FailMoved: true, FailAlias: true, FailTaken: true,
	FailNotFound: true}

// PublisherReport is what one pass of the publisher did.
type PublisherReport struct {
	Written, Archived, Unchanged, Skipped, Superseded int
	// Retried: attempts that failed and wait; Stopped: jobs that stopped.
	Retried, Stopped int
	// Drifts, Recreated, Missing: the alarms (a record someone else wrote,
	// one gone from inscribed).
	Drifts, Recreated, Missing int
}

func (r PublisherReport) any() bool { return r != PublisherReport{} }

func (r PublisherReport) String() string {
	return fmt.Sprintf("%d written, %d archived, %d unchanged, %d skipped, %d superseded, %d retried, %d stopped; alarms: %d drift, %d recreated, %d missing",
		r.Written, r.Archived, r.Unchanged, r.Skipped, r.Superseded, r.Retried, r.Stopped, r.Drifts, r.Recreated, r.Missing)
}

// PublisherOn reports whether the publisher runs: the switch on and
// inscribed configured (NEWS_INSCRIBED_URL). Without inscribed the jobs
// wait in the outbox.
func (s *Service) PublisherOn() bool { return s.Enabled() && s.inscribed != nil }

// PublishPass takes the due jobs until none is left (or publisherBatch):
// each the newest of its News, its older ones superseded. A job whose
// attempt fails waits (retryAfter) or stops; the others go on. The error
// joins what could not be recorded.
func (s *Service) PublishPass(ctx context.Context) (PublisherReport, error) {
	var report PublisherReport
	if !s.PublisherOn() {
		return report, nil
	}
	var errs []error
	var skip []uuid.UUID
	for i := 0; i < publisherBatch && ctx.Err() == nil; i++ {
		now := s.now().UTC().Truncate(time.Microsecond)
		lease := now.Add(publisherLease)
		j, superseded, err := s.store.claimJob(ctx, now, lease, skip)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("claiming a job: %w", err))
			break
		}
		report.Superseded += superseded
		skip = append(skip, j.NewsID)
		if err := s.runJob(ctx, j, lease, &report); err != nil {
			errs = append(errs, fmt.Errorf("job %s of %s: %w", j.ID, j.NewsID, err))
		}
	}
	s.metrics.publisherAdd(report)
	return report, errors.Join(errs...)
}

// runJob makes one attempt of j and records it.
func (s *Service) runJob(ctx context.Context, j job, lease time.Time, report *PublisherReport) error {
	n, err := s.store.Get(ctx, j.NewsID)
	if err != nil {
		return s.failed(ctx, j, lease, "core", 0, jobResult{}, report)
	}
	// One attempt ends well inside its lease: no other core takes the job
	// while this one still writes.
	attempt, cancel := context.WithTimeout(ctx, jobBudget)
	r, err := s.publish(attempt, j, n)
	cancel()
	if ctx.Err() != nil {
		// Stopping: the job goes back as it was.
		return s.store.releaseJob(context.WithoutCancel(ctx), j, lease)
	}
	if err != nil {
		class, status := classOf(err)
		var ie *InscribedError
		if !errors.As(err, &ie) {
			// core's own reads (Keycloak, the Media, the database): retried.
			class, status = "core", 0
			s.logf("news publisher: %s: %v", j.NewsID, err)
		}
		return s.failed(ctx, j, lease, class, status, r, report)
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	for i := range r.Events {
		r.Events[i].ID, r.Events[i].NewsID, r.Events[i].OwnerTeamID = uuid.New(), n.ID, n.OwnerTeamID
		r.Events[i].OccurredAt, r.Events[i].ActorBasis, r.Events[i].Source = now, BasisSystem, SourceSystem
		r.Events[i].VersionID, r.Events[i].VersionNumber = j.VersionID, j.VersionNumber
		if r.Written != nil {
			r.Events[i].VersionID, r.Events[i].VersionNumber = &r.Written.ID, &r.Written.Number
		}
	}
	if changesReaders(r.Outcome) {
		r.Revalidate = s.revalidateKeys()
	}
	held, err := s.store.finishJob(ctx, j, lease, now, r)
	if err != nil || !held {
		if err == nil {
			s.logf("news publisher: job %s of %s: the lease ran out; another core took it", j.ID, j.NewsID)
		}
		return err
	}
	switch r.Outcome {
	case OutcomeWritten, OutcomeLostResponse, OutcomeDrift, OutcomeRecreated:
		report.Written++
	case OutcomeArchived, OutcomeMissing:
		report.Archived++
	case OutcomeUnchanged:
		report.Unchanged++
	case OutcomeSkipped:
		report.Skipped++
	}
	switch r.Outcome {
	case OutcomeDrift:
		report.Drifts++
		s.logf("news publisher: ALARM %s: inscribed's record %s was written by someone else; core wrote its own again", n.ID, r.Slug)
	case OutcomeRecreated:
		report.Recreated++
		s.logf("news publisher: ALARM %s: inscribed had no record %s; core wrote it again", n.ID, r.Slug)
	case OutcomeMissing:
		report.Missing++
		s.logf("news publisher: ALARM %s: inscribed had no record %s to take off", n.ID, r.Slug)
	}
	return nil
}

// failed records a failed attempt: retried after retryAfter, or stopped.
func (s *Service) failed(ctx context.Context, j job, lease time.Time, class string, status int, tried jobResult,
	report *PublisherReport) error {
	now := s.now().UTC().Truncate(time.Microsecond)
	stopped := stops[class]
	next := now.Add(retryAfter(j.Attempts))
	var ev *Event
	if stopped {
		next = now
		why := "the publisher stopped: " + class
		ev = &Event{ID: uuid.New(), NewsID: j.NewsID, VersionID: j.VersionID, VersionNumber: j.VersionNumber, Kind: EventSyncStopped,
			OccurredAt: now, ActorBasis: BasisSystem, Source: SourceSystem, Note: &why,
			Sync: map[string]any{"op": j.Op, "class": class, "status": status}}
		if n, err := s.store.Get(ctx, j.NewsID); err == nil {
			ev.OwnerTeamID = n.OwnerTeamID
		}
	}
	held, told, err := s.store.failJob(ctx, j, lease, now, failure{class: class, status: status, next: next, stopped: stopped,
		data: tried.Data, digest: tried.Digest, expected: tried.Expected}, SyncFailingAfter, ev)
	if err != nil || !held {
		return err
	}
	if stopped {
		report.Stopped++
		outbox.GaveUp(outbox.NewsPublications, outbox.Refused, 1)
		s.logf("news publisher: ALARM %s: job stopped (%s %d): a person has to look; re-apply after", j.NewsID, class, status)
	} else {
		report.Retried++
	}
	if told {
		s.logf("news publisher: ALARM %s: publication failing since an hour or more (%s): YK told", j.NewsID, class)
	}
	return nil
}

// publish makes inscribed's record of n what core says it is now: the live
// version written (published) or the record taken off (anything else).
// The job says only that n changed; the record's state decides.
func (s *Service) publish(ctx context.Context, j job, n News) (jobResult, error) {
	slug := ""
	switch {
	case n.Inscribed.PublishedSlug != nil:
		slug = *n.Inscribed.PublishedSlug
	case n.Slug != nil:
		slug = *n.Slug
	}
	if slug == "" {
		// Never approved: inscribed has nothing of it.
		return jobResult{Outcome: OutcomeSkipped}, nil
	}
	if published(n) && n.Live != nil {
		return s.publishLive(ctx, j, n, slug)
	}
	return s.publishOff(ctx, n, slug, j)
}

// publishLive writes the live version whole (spec §9.1 "Idempotent
// yazma"): with the version core last saw, else none (a record core never
// wrote). A 409 on the version (an answer lost, or a write someone else
// made) reads the record: the same data is done; other data is drift, and
// core's is written over it with the version read (what was found is kept
// with the job, and YK is told). An archived record is restored first. A
// record gone from inscribed is written again (inscribed creates it
// whatever version is sent). A record core never wrote is read before it
// is touched: one another wrote (its coreId is not the News) is neither
// restored nor overwritten; the job stops. A record this attempt restored
// is archived again when the attempt fails after it: readers never get
// the old data back.
func (s *Service) publishLive(ctx context.Context, j job, n News, slug string) (jobResult, error) {
	live := *n.Live
	rec, err := s.record(ctx, n, live)
	if err != nil {
		return jobResult{}, err
	}
	out := jobResult{Slug: slug, Data: rec.JSON, Digest: rec.Digest, State: InscribedLive, Written: &live}
	if rec.Waiting > 0 {
		follow, err := s.mediaFollowUp(ctx, live.ID)
		if err != nil {
			return out, err
		}
		out.FollowUp = follow
	}
	known := n.Inscribed.State != InscribedNone && n.Inscribed.Version != nil
	if !j.Force && known && n.Inscribed.State == InscribedLive && n.Inscribed.Digest != nil && *n.Inscribed.Digest == rec.Digest {
		out.Outcome, out.Version = OutcomeUnchanged, n.Inscribed.Version
		return out, nil
	}
	var version *int64
	if known {
		v := *n.Inscribed.Version
		version = &v
	}
	out.Expected = version
	// What core wrote, or tried to, since inscribed last answered: a
	// record holding one of these is core's own write, not drift.
	ours := map[string]bool{rec.Digest: true}
	if n.Inscribed.Digest != nil {
		ours[*n.Inscribed.Digest] = true
	}
	for _, d := range j.Tried {
		ours[d] = true
	}
	var undo *int64
	restored := false
	fail := func(err error) (jobResult, error) {
		if undo != nil {
			if _, aerr := s.inscribed.Archive(context.WithoutCancel(ctx), slug, *undo); aerr != nil {
				s.logf("news publisher: %s: %s was restored but not written, and archiving it again failed: %v", n.ID, slug, aerr)
			}
		}
		return out, err
	}
	restore := func(at int64) error {
		item, err := s.inscribed.Restore(ctx, slug, at)
		if c, _ := classOf(err); c == FailConflict {
			cur, gerr := s.inscribed.Get(ctx, slug)
			if gerr != nil {
				return gerr
			}
			item, err = s.inscribed.Restore(ctx, slug, cur.Version)
		}
		if err != nil {
			return err
		}
		v := item.Version
		version, undo, restored = &v, &v, true
		return nil
	}
	owned := func(cur InscribedItem) error {
		if !known && !coreRecord(cur.Data, n.ID) {
			return &InscribedError{Status: 409, Class: FailTaken}
		}
		return nil
	}
	if n.Inscribed.State == InscribedArchived && known {
		if err := restore(*n.Inscribed.Version); err != nil {
			if c, _ := classOf(err); c != FailNotFound {
				return fail(err)
			}
			// Gone from inscribed: written anew.
			version = nil
		}
	}
	var found *InscribedItem
	for try := 0; try < 4; try++ {
		item, err := s.inscribed.Put(ctx, slug, rec.JSON, version)
		if err == nil {
			undo = nil
			out.Version = &item.Version
			switch {
			case found != nil:
				out.Outcome, out.Found = OutcomeDrift, []byte(found.Data)
			case known && !restored && version != nil && item.Version <= *version:
				// inscribed created the record anew: it was gone.
				out.Outcome = OutcomeRecreated
			default:
				out.Outcome = OutcomeWritten
			}
			ev := s.syncEvent(out, j)
			if found != nil {
				ev.Sync["foundVersion"], ev.Sync["foundDigest"] = found.Version, dataDigest(found.Data)
			}
			out.Events = append(out.Events, ev)
			return out, nil
		}
		class, _ := classOf(err)
		switch {
		case class == FailArchived:
			// Archived there: read first when core never wrote it, then
			// restored with the version inscribed named.
			var ie *InscribedError
			errors.As(err, &ie)
			at := ie.Version
			if !known || at == nil {
				cur, gerr := s.inscribed.Get(ctx, slug)
				if gerr != nil {
					return fail(gerr)
				}
				if err := owned(cur); err != nil {
					return fail(err)
				}
				at = &cur.Version
			}
			if err := restore(*at); err != nil {
				return fail(err)
			}
			continue
		case class == FailConflict, class == FailInvalid && version == nil:
			// The version core sent is not inscribed's (or the record is
			// there when core thought it was not): read it.
			cur, gerr := s.inscribed.Get(ctx, slug)
			if gerr != nil {
				if c, _ := classOf(gerr); c == FailNotFound && class == FailInvalid {
					// No record: the 400 was the data's (the collection's
					// fields): the definition is not v3.
					return fail(err)
				}
				return fail(gerr)
			}
			got := dataDigest(cur.Data)
			if got == rec.Digest {
				// The write went through; its answer was lost.
				if cur.IsArchived {
					if err := restore(cur.Version); err != nil {
						return fail(err)
					}
					cur.Version = *version
				}
				undo = nil
				out.Outcome, out.Version = OutcomeLostResponse, &cur.Version
				out.Events = append(out.Events, s.syncEvent(out, j))
				return out, nil
			}
			if err := owned(cur); err != nil {
				return fail(err)
			}
			if !ours[got] && found == nil {
				c := cur
				found = &c
			}
			if cur.IsArchived {
				if err := restore(cur.Version); err != nil {
					return fail(err)
				}
				continue
			}
			v := cur.Version
			version = &v
			continue
		}
		return fail(err)
	}
	return fail(&InscribedError{Class: FailConflict})
}

// publishOff takes the record off the readers (spec §9.1: archived in
// inscribed, never deleted): with the version core last saw; a record core
// never wrote is read first (an answer lost may have created it).
func (s *Service) publishOff(ctx context.Context, n News, slug string, j job) (jobResult, error) {
	out := jobResult{Slug: slug, State: InscribedArchived}
	var version *int64
	if n.Inscribed.Version != nil {
		v := *n.Inscribed.Version
		version = &v
	}
	out.Expected = version
	switch n.Inscribed.State {
	case InscribedArchived:
		// A re-apply does not trust what core last left: the record may have
		// been brought back in inscribed since.
		if !j.Force {
			out.Outcome, out.Version = OutcomeUnchanged, version
			return out, nil
		}
	case InscribedNone:
		cur, err := s.inscribed.Get(ctx, slug)
		if c, _ := classOf(err); err != nil && c == FailNotFound {
			out.Outcome, out.State, out.Version = OutcomeUnchanged, InscribedNone, nil
			return out, nil
		} else if err != nil {
			return jobResult{}, err
		}
		if !coreRecord(cur.Data, n.ID) {
			// Not core's record: never taken off by core.
			return jobResult{}, &InscribedError{Status: 409, Class: FailTaken}
		}
		if cur.IsArchived {
			out.Outcome, out.Version = OutcomeArchived, &cur.Version
			out.Events = append(out.Events, s.syncEvent(out, j))
			return out, nil
		}
		version = &cur.Version
	}
	for try := 0; try < 3; try++ {
		if version == nil {
			return jobResult{}, &InscribedError{Class: FailConflict}
		}
		item, err := s.inscribed.Archive(ctx, slug, *version)
		if err == nil {
			out.Outcome, out.Version = OutcomeArchived, &item.Version
			out.Events = append(out.Events, s.syncEvent(out, j))
			return out, nil
		}
		class, _ := classOf(err)
		var ie *InscribedError
		errors.As(err, &ie)
		switch class {
		case FailArchived:
			// Archived already (an answer lost, or twice).
			out.Outcome, out.Version = OutcomeArchived, version
			if ie.Version != nil {
				out.Version = ie.Version
			}
			out.Events = append(out.Events, s.syncEvent(out, j))
			return out, nil
		case FailNotFound:
			// Nothing to take off: inscribed lost it. An alarm; readers do
			// not get it, which is what core wanted.
			out.Outcome, out.State, out.Version = OutcomeMissing, InscribedNone, nil
			out.Events = append(out.Events, s.syncEvent(out, j))
			return out, nil
		case FailConflict:
			cur, gerr := s.inscribed.Get(ctx, slug)
			if gerr != nil {
				return jobResult{}, gerr
			}
			if cur.IsArchived {
				out.Outcome, out.Version = OutcomeArchived, &cur.Version
				out.Events = append(out.Events, s.syncEvent(out, j))
				return out, nil
			}
			v := cur.Version
			version = &v
			continue
		}
		return jobResult{}, err
	}
	return jobResult{}, &InscribedError{Class: FailConflict}
}

// coreRecord reports whether inscribed's data names the News id as its
// coreId: a record core wrote.
func coreRecord(data []byte, id uuid.UUID) bool {
	var d struct {
		CoreID string `json:"coreId"`
	}
	return json.Unmarshal(data, &d) == nil && d.CoreID == id.String()
}

// mediaFollowUp is when to look again for files still being scanned: nil
// once the publisher has looked mediaFollowUpsMax times.
func (s *Service) mediaFollowUp(ctx context.Context, versionID uuid.UUID) (*time.Time, error) {
	n, err := s.store.mediaFollowUps(ctx, versionID)
	if err != nil || n >= mediaFollowUpsMax {
		return nil, err
	}
	at := s.now().UTC().Add(mediaFollowUpAfter(n))
	return &at, nil
}

// syncEvent is the audit row of a job's result (news_events.sync):
// inscribed's version, the outcome, the reason. Drift, a record written
// again and one missing are the alarms the record keeps.
func (s *Service) syncEvent(r jobResult, j job) Event {
	kind := EventSynced
	switch r.Outcome {
	case OutcomeDrift:
		kind = EventSyncDrift
	case OutcomeRecreated:
		kind = EventSyncRecreated
	case OutcomeMissing:
		kind = EventSyncMissing
	case OutcomeArchived:
		kind = EventSyncArchived
	}
	sync := map[string]any{"op": j.Op, "reason": j.Reason, "outcome": r.Outcome, "slug": r.Slug}
	if r.Version != nil {
		sync["inscribedVersion"] = *r.Version
	}
	if r.Expected != nil {
		sync["expectedVersion"] = *r.Expected
	}
	if r.Digest != "" {
		sync["digest"] = r.Digest
	}
	return Event{Kind: kind, Sync: sync}
}

// RunPublisher runs PublishPass every PublisherInterval, the nightly
// consistency check and the outbox's upkeep, until ctx is cancelled; the
// channel closes once it has stopped. Off (the switch, or no inscribed),
// it does nothing.
func (s *Service) RunPublisher(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !s.PublisherOn() {
			return
		}
		ticker := time.NewTicker(PublisherInterval)
		defer ticker.Stop()
		for {
			report, err := s.PublishPass(ctx)
			if err != nil && ctx.Err() == nil {
				s.logf("news publisher: %v", err)
			}
			if report.any() {
				s.logf("news publisher: %s", report)
			}
			if ctx.Err() == nil {
				s.upkeep(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

// upkeep reads the outbox's gauges, runs the night's consistency check
// once (whichever core starts it first) and deletes old jobs and reports.
func (s *Service) upkeep(ctx context.Context) {
	now := s.now().UTC()
	if stats, err := s.store.queueStats(ctx, now); err != nil {
		s.logf("news publisher: queue: %v", err)
	} else {
		s.metrics.setQueue(stats)
	}
	if report, ran, err := s.NightlyCheck(ctx); err != nil {
		s.logf("news consistency: %v", err)
	} else if ran {
		s.logf("news consistency: %s", report.Summary())
	}
	if _, err := s.store.pruneJobs(ctx, now.Add(-jobKeep)); err != nil {
		s.logf("news publisher: pruning jobs: %v", err)
	}
	if _, err := s.store.pruneChecks(ctx, now.Add(-checkKeep)); err != nil {
		s.logf("news consistency: pruning reports: %v", err)
	}
}
