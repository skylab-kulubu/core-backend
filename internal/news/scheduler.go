package news

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// SchedulerInterval is how often the scheduler looks (spec §7.4: a
// scheduled version goes out within the minute).
const SchedulerInterval = 30 * time.Second

// sweepBatch is how many records one sweep takes in a pass at most; the
// rest wait for the next pass.
const sweepBatch = 200

// SchedulerReport is what one pass did.
type SchedulerReport struct {
	Published, Expired, FeaturedEnded, Reminded, Dropped int
	// Failed: records whose step failed (logged, passed over until the
	// next pass).
	Failed                                     int
	NoticesSent, NoticesUnsent, NoticesRetried int
	NoticesFailed                              int
}

func (r SchedulerReport) any() bool { return r != SchedulerReport{} }

func (r SchedulerReport) String() string {
	return fmt.Sprintf("%d published, %d expired, %d featuring ended, %d reminded, %d dropped, %d failed; notices %d sent, %d unsent, %d tried again, %d given up",
		r.Published, r.Expired, r.FeaturedEnded, r.Reminded, r.Dropped, r.Failed, r.NoticesSent, r.NoticesUnsent, r.NoticesRetried,
		r.NoticesFailed)
}

// The scheduler's picks: each selects records whose time came, one at a
// time, locked and skipped while another core holds one (store.sweep).
const (
	// An approved version whose time came (an approval is the only way
	// in: news_versions_approval_check).
	pickDue = `JOIN news_versions v ON v.id = n.pending_version_id
		WHERE v.state = 'approved' AND v.approval = 'approved' AND (v.approved_publish_at IS NULL OR v.approved_publish_at <= $1)
		  AND n.archived_at IS NULL AND n.trashed_at IS NULL
		  AND NOT (n.id = ANY($2::uuid[]))
		ORDER BY v.approved_publish_at NULLS FIRST, n.id`
	// A published News past its end; never an imported one (Imported: a
	// past duyuru stays, its end told by expiresAt).
	pickExpired = `JOIN news_versions v ON v.id = n.live_version_id
		WHERE v.expires_at <= $1 AND n.expired_at IS NULL AND n.unpublished_at IS NULL AND n.archived_at IS NULL
		  AND n.trashed_at IS NULL AND n.source <> 'import'
		  AND NOT (n.id = ANY($2::uuid[]))
		ORDER BY v.expires_at, n.id`
	// A published News whose featuring ended.
	pickFeaturedEnded = `JOIN news_versions v ON v.id = n.live_version_id
		WHERE v.approved_featured_until <= $1 AND v.featured_ended_at IS NULL AND n.expired_at IS NULL
		  AND n.unpublished_at IS NULL AND n.archived_at IS NULL AND n.trashed_at IS NULL
		  AND NOT (n.id = ANY($2::uuid[]))
		ORDER BY v.approved_featured_until, n.id`
	// A version waiting 48 hours, not reminded yet.
	pickReminder = `JOIN news_versions v ON v.id = n.pending_version_id
		WHERE v.state IN ('leader_review', 'in_review') AND v.reminded_at IS NULL
		  AND COALESCE(v.leader_reviewed_at, v.submitted_at) <= $1::timestamptz - interval '48 hours'
		  AND n.archived_at IS NULL AND n.trashed_at IS NULL
		  AND NOT (n.id = ANY($2::uuid[]))
		ORDER BY v.submitted_at, n.id`
	// A version waiting seven days.
	pickDrop = `JOIN news_versions v ON v.id = n.pending_version_id
		WHERE v.state IN ('leader_review', 'in_review')
		  AND COALESCE(v.leader_reviewed_at, v.submitted_at) <= $1::timestamptz - interval '7 days'
		  AND n.archived_at IS NULL AND n.trashed_at IS NULL
		  AND NOT (n.id = ANY($2::uuid[]))
		ORDER BY v.submitted_at, n.id`
)

// Pass runs the scheduler once (spec §7.2, §7.4): approved versions whose
// time came go live (never one without an approval), published News past
// their end leave the surfaces, featurings end, versions waiting 48 hours
// are reminded and those waiting seven days go back to their authors; then
// the due notices go out. Two cores may run it at once: each record is
// taken by one. A record whose step fails is logged, counted and passed
// over until the next pass; the other records, the other steps, the
// notices and the pruning go on. The error joins every failure. The clock
// is the Service's (Options.Now).
func (s *Service) Pass(ctx context.Context) (SchedulerReport, error) {
	var report SchedulerReport
	if !s.Enabled() {
		return report, nil
	}
	var errs []error
	for _, step := range []struct {
		name  string
		pick  string
		count *int
		fn    func(w *wtx) error
	}{
		{"publish", pickDue, &report.Published, s.publishDue},
		{"expire", pickExpired, &report.Expired, s.expire},
		{"end featuring", pickFeaturedEnded, &report.FeaturedEnded, s.endFeatured},
		{"remind", pickReminder, &report.Reminded, s.remind},
		{"drop", pickDrop, &report.Dropped, s.drop},
	} {
		var skip []uuid.UUID
		for i := 0; i < sweepBatch && ctx.Err() == nil; i++ {
			now := s.now().UTC().Truncate(time.Microsecond)
			took, err := s.store.sweep(ctx, step.pick, now, skip, s.outbox, step.fn)
			if errors.Is(err, errNoSweep) {
				// The record changed under the pick: nothing to do there.
				skip = append(skip, took)
				continue
			}
			if err != nil {
				err = fmt.Errorf("%s %s: %w", step.name, took, err)
				s.logf("news scheduler: %v", err)
				errs = append(errs, err)
				if took == uuid.Nil {
					break
				}
				report.Failed++
				s.metrics.add("failed")
				skip = append(skip, took)
				continue
			}
			if took == uuid.Nil {
				break
			}
			*step.count++
		}
	}
	s.metrics.addN("published", report.Published)
	s.metrics.addN("expired", report.Expired)
	s.metrics.addN("featured_ended", report.FeaturedEnded)
	s.metrics.addN("reminded", report.Reminded)
	s.metrics.addN("dropped", report.Dropped)
	if err := s.deliverNotices(ctx, &report); err != nil {
		errs = append(errs, fmt.Errorf("notices: %w", err))
	}
	if _, err := s.store.pruneNotices(ctx, s.now().UTC().Add(-noticeKeep)); err != nil {
		errs = append(errs, fmt.Errorf("pruning notices: %w", err))
	}
	return report, errors.Join(errs...)
}

var systemActor = Event{ActorBasis: BasisSystem, Source: SourceSystem}

// publishDue puts an approved version live at its time ("Yayına al").
func (s *Service) publishDue(w *wtx) error {
	if w.n.Pending == nil {
		return errNoSweep
	}
	v := *w.n.Pending
	if err := w.goLive(v, ReasonPublished, systemActor); err != nil {
		return err
	}
	if err := s.leaveRemoved(w, v); err != nil {
		return err
	}
	return w.tellSubmitter(NoticePublished, v, "", nil, false)
}

// expire takes a published News past its end off the surfaces ("Süre
// doldu"): the publisher archives it in inscribed.
func (s *Service) expire(w *wtx) error {
	if w.n.Live == nil {
		return errNoSweep
	}
	live := *w.n.Live
	if err := w.exec(`UPDATE news SET expired_at = $2 WHERE id = $1`, w.n.ID, w.now); err != nil {
		return err
	}
	if err := w.publication(PublishArchive, ReasonExpired, &live); err != nil {
		return err
	}
	return w.versionEvent(EventExpired, live, systemActor)
}

// endFeatured ends the featuring at its time: the publisher writes the
// record again with featured false.
func (s *Service) endFeatured(w *wtx) error {
	if w.n.Live == nil {
		return errNoSweep
	}
	live := *w.n.Live
	if err := w.exec(`UPDATE news_versions SET featured_ended_at = $2 WHERE id = $1`, live.ID, w.now); err != nil {
		return err
	}
	if err := w.publication(PublishUpsert, ReasonFeaturedEnded, &live); err != nil {
		return err
	}
	return w.versionEvent(EventFeaturedEnded, live, systemActor)
}

// remind tells a version's queue again after 48 hours.
func (s *Service) remind(w *wtx) error {
	if w.n.Pending == nil {
		return errNoSweep
	}
	v := *w.n.Pending
	if err := w.exec(`UPDATE news_versions SET reminded_at = $2 WHERE id = $1`, v.ID, w.now); err != nil {
		return err
	}
	n := Notice{Kind: NoticeReminder, VersionID: &v.ID, VersionNumber: &v.Number, Audience: AudienceApprovers, Decision: v.State}
	if v.State == StateLeaderReview && w.n.OwnerTeamID != nil {
		n.Audience, n.TeamID = AudienceLeaders, w.n.OwnerTeamID
	}
	if err := w.remindSites(v); err != nil {
		return err
	}
	return w.notice(n)
}

// drop gives a version waiting seven days back to its author ("Düştü").
func (s *Service) drop(w *wtx) error {
	if w.n.Pending == nil {
		return errNoSweep
	}
	v := *w.n.Pending
	if err := w.exec(`UPDATE news_versions SET state = 'dropped', updated_at = $2 WHERE id = $1`, v.ID, w.now); err != nil {
		return err
	}
	if err := w.setPending(nil); err != nil {
		return err
	}
	if err := w.copyToDraft(v, v.SubmittedBy); err != nil {
		return err
	}
	why := "no decision in seven days"
	ev := systemActor
	ev.Note = &why
	if err := w.versionEvent(EventDropped, v, ev); err != nil {
		return err
	}
	return w.tellSubmitter(NoticeDropped, v, "", nil, false)
}

// RunScheduler runs Pass every SchedulerInterval until ctx is cancelled;
// the channel closes once it has stopped. Off, it does nothing.
func (s *Service) RunScheduler(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !s.Enabled() {
			return
		}
		ticker := time.NewTicker(SchedulerInterval)
		defer ticker.Stop()
		for {
			report, err := s.Pass(ctx)
			if err != nil && ctx.Err() == nil {
				s.logf("news scheduler: %v", err)
			}
			// What the pass did, a failed one too: the failure's line
			// alone would hide what went out beside it.
			if report.any() {
				s.logf("news scheduler: %s", report)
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

// metrics count what the workflow did since the start (Prometheus).
type metrics struct {
	mu          sync.Mutex
	transitions map[string]int64
	notices     map[[2]string]int64
	// publications: the publisher's jobs by outcome since the start;
	// queue: the outbox as the last pass read it; consistency: the last
	// check's differences by kind, when it ended and whether it failed.
	publications map[string]int64
	queue        *QueueStats
	differences  map[string]int
	checkedAt    *time.Time
	checkFailed  bool
	// revalidations: the messages to the sites by outcome since the start.
	revalidations RevalidateReport
}

func newMetrics() *metrics {
	return &metrics{transitions: map[string]int64{}, notices: map[[2]string]int64{}, publications: map[string]int64{}}
}

// publisherAdd counts a publisher pass.
func (m *metrics) publisherAdd(r PublisherReport) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for outcome, n := range map[string]int{"written": r.Written, "archived": r.Archived, "unchanged": r.Unchanged,
		"skipped": r.Skipped, "superseded": r.Superseded, "retried": r.Retried, "stopped": r.Stopped, "drift": r.Drifts,
		"recreated": r.Recreated, "missing": r.Missing} {
		if n > 0 {
			m.publications[outcome] += int64(n)
		}
	}
}

// revalidated counts a RevalidatePass.
func (m *metrics) revalidated(r RevalidateReport) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revalidations.Sent += r.Sent
	m.revalidations.Retried += r.Retried
	m.revalidations.GaveUp += r.GaveUp
}

func (m *metrics) setQueue(q QueueStats) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queue = &q
}

func (m *metrics) setConsistency(r ConsistencyReport) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.differences = map[string]int{}
	for _, d := range r.Differences {
		m.differences[d.Kind]++
	}
	at := r.StartedAt
	if r.FinishedAt != nil {
		at = *r.FinishedAt
	}
	m.checkedAt, m.checkFailed = &at, r.Error != ""
}

func (m *metrics) add(kind string) { m.addN(kind, 1) }

func (m *metrics) addN(kind string, n int) {
	if n == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.transitions[kind] += int64(n)
}

func (m *metrics) notice(kind, outcome string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notices[[2]string{kind, outcome}]++
}

// Prometheus is the workflow's counters: skylab_news_transitions_total by
// what the scheduler and the restrictive changes did, and
// skylab_news_notices_total by kind and outcome (unsent: no Notify yet).
// Off, nothing.
func (s *Service) Prometheus() string {
	if s == nil || !s.Enabled() {
		return ""
	}
	m := s.metrics
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	b.WriteString("# TYPE skylab_news_transitions_total counter\n")
	kinds := make([]string, 0, len(m.transitions))
	for k := range m.transitions {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		fmt.Fprintf(&b, "skylab_news_transitions_total{kind=%q} %d\n", k, m.transitions[k])
	}
	b.WriteString("# TYPE skylab_news_notices_total counter\n")
	keys := make([][2]string, 0, len(m.notices))
	for k := range m.notices {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i][0]+keys[i][1] < keys[j][0]+keys[j][1] })
	for _, k := range keys {
		fmt.Fprintf(&b, "skylab_news_notices_total{kind=%q,outcome=%q} %d\n", k[0], k[1], m.notices[k])
	}
	if !s.PublisherOn() {
		return b.String()
	}
	b.WriteString("# TYPE skylab_news_publications_total counter\n")
	outcomes := make([]string, 0, len(m.publications))
	for k := range m.publications {
		outcomes = append(outcomes, k)
	}
	sort.Strings(outcomes)
	for _, k := range outcomes {
		fmt.Fprintf(&b, "skylab_news_publications_total{outcome=%q} %d\n", k, m.publications[k])
	}
	if len(s.revalidate) > 0 {
		b.WriteString("# TYPE skylab_news_revalidations_total counter\n")
		fmt.Fprintf(&b, "skylab_news_revalidations_total{outcome=\"sent\"} %d\n", m.revalidations.Sent)
		fmt.Fprintf(&b, "skylab_news_revalidations_total{outcome=\"retried\"} %d\n", m.revalidations.Retried)
		fmt.Fprintf(&b, "skylab_news_revalidations_total{outcome=\"given_up\"} %d\n", m.revalidations.GaveUp)
	}
	if q := m.queue; q != nil {
		b.WriteString("# TYPE skylab_news_publications_pending gauge\n")
		fmt.Fprintf(&b, "skylab_news_publications_pending %d\n", q.Pending)
		b.WriteString("# TYPE skylab_news_publications_failing gauge\n")
		fmt.Fprintf(&b, "skylab_news_publications_failing %d\n", q.Failing)
		b.WriteString("# TYPE skylab_news_publications_stopped gauge\n")
		fmt.Fprintf(&b, "skylab_news_publications_stopped %d\n", q.Stopped)
		b.WriteString("# TYPE skylab_news_publications_oldest_pending_seconds gauge\n")
		fmt.Fprintf(&b, "skylab_news_publications_oldest_pending_seconds %d\n", int64(q.Oldest.Seconds()))
	}
	if m.checkedAt != nil {
		b.WriteString("# TYPE skylab_news_consistency_differences gauge\n")
		kinds := make([]string, 0, len(m.differences))
		for k := range m.differences {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		for _, k := range kinds {
			fmt.Fprintf(&b, "skylab_news_consistency_differences{kind=%q} %d\n", k, m.differences[k])
		}
		b.WriteString("# TYPE skylab_news_consistency_checked_timestamp_seconds gauge\n")
		fmt.Fprintf(&b, "skylab_news_consistency_checked_timestamp_seconds %d\n", m.checkedAt.Unix())
		failed := 0
		if m.checkFailed {
			failed = 1
		}
		b.WriteString("# TYPE skylab_news_consistency_failed gauge\n")
		fmt.Fprintf(&b, "skylab_news_consistency_failed %d\n", failed)
	}
	return b.String()
}
