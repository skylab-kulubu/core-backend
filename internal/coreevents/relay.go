package coreevents

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/events"
)

// Publisher sends one message and says whether the broker confirmed it
// (events.Publisher, which opens its connection and channel when it needs
// them).
type Publisher interface {
	Publish(ctx context.Context, m events.Publishing) error
}

const (
	// DefaultPoll is how often a relay looks at the outbox without being
	// woken: the other replicas' rows, and rows waiting for a retry.
	DefaultPoll = 2 * time.Second
	// DefaultBatch is how many rows one pass takes.
	DefaultBatch = 20
	// MaxRetryWait is the longest wait before a row is tried again.
	MaxRetryWait = 5 * time.Minute
)

// RetryWait is the wait before a row's next try after its attempts-th
// failure: 1 s doubling, at most MaxRetryWait. A row is never given up.
func RetryWait(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 10 {
		return MaxRetryWait
	}
	return min(time.Second<<(attempts-1), MaxRetryWait)
}

// Relay publishes the outbox. Every replica runs one: a pass takes its rows
// with FOR UPDATE SKIP LOCKED, publishes them one at a time and, in the same
// transaction, deletes each one the broker confirmed and puts the others
// off. A row confirmed whose delete is lost (the transaction fails after the
// ack) is published again: consumers drop the repeat by its id.
type Relay struct {
	db        *pgxpool.Pool
	publisher Publisher
	logf      func(string, ...any)
	poll      time.Duration
	batch     int
	wake      chan struct{}

	mu        sync.Mutex
	published map[string]int64
	failures  map[string]int64
	pending   int64
	oldest    float64
	readFails int64
}

// RelayOptions are a Relay's settings; zero values take the defaults.
type RelayOptions struct {
	Poll  time.Duration
	Batch int
	Logf  func(format string, args ...any)
}

// NewRelay publishes db's outbox through publisher.
func NewRelay(db *pgxpool.Pool, publisher Publisher, options RelayOptions) *Relay {
	r := &Relay{
		db: db, publisher: publisher, logf: options.Logf, poll: options.Poll, batch: options.Batch,
		wake: make(chan struct{}, 1), published: map[string]int64{}, failures: map[string]int64{},
	}
	if r.poll <= 0 {
		r.poll = DefaultPoll
	}
	if r.batch <= 0 {
		r.batch = DefaultBatch
	}
	if r.logf == nil {
		r.logf = func(string, ...any) {}
	}
	return r
}

// Wake asks for a pass now (rows were just committed).
func (r *Relay) Wake() {
	if r == nil {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run makes passes until ctx ends: when woken, every poll, and at once again
// after a pass that took a full batch. The channel closes when it stops.
func (r *Relay) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(r.poll)
		defer ticker.Stop()
		for ctx.Err() == nil {
			taken, err := r.Pass(ctx)
			if err != nil && ctx.Err() == nil {
				r.logf(`{"event":"core_events_relay_failed","level":"warn","error":%q}`, err.Error())
			}
			r.observe(ctx)
			if err == nil && taken == r.batch {
				continue
			}
			select {
			case <-ctx.Done():
			case <-ticker.C:
			case <-r.wake:
			}
		}
	}()
	return done
}

// Pass publishes the due rows of one batch and returns how many it took. A
// failure that is the broker's or the connection's (none could be opened,
// the broker blocks it, no answer in time, the channel closed) puts the row
// off and leaves the rest of the batch for the next pass.
func (r *Relay) Pass(ctx context.Context) (int, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, `SELECT id, type, body, created_at, attempts FROM core_event_outbox
		WHERE next_attempt_at <= clock_timestamp()
		ORDER BY created_at, id
		LIMIT $1
		FOR UPDATE SKIP LOCKED`, r.batch)
	if err != nil {
		return 0, err
	}
	type row struct {
		id       uuid.UUID
		kind     string
		body     []byte
		created  time.Time
		attempts int
	}
	var batch []row
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.id, &x.kind, &x.body, &x.created, &x.attempts); err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for i, x := range batch {
		err := r.publisher.Publish(ctx, events.Publishing{ID: x.id.String(), RoutingKey: x.kind, Type: CloudType(x.kind), Body: x.body, Time: x.created})
		if err == nil {
			if _, err := tx.Exec(ctx, `DELETE FROM core_event_outbox WHERE id = $1`, x.id); err != nil {
				return i, err
			}
			r.count(r.published, x.kind)
			r.logf(`{"event":"core_event_published","type":%q,"id":%q}`, x.kind, x.id.String())
			continue
		}
		reason := events.PublishFailure(err)
		r.count(r.failures, reason)
		wait := RetryWait(x.attempts + 1)
		if _, dbErr := tx.Exec(ctx, `UPDATE core_event_outbox
			SET attempts = attempts + 1, next_attempt_at = clock_timestamp() + make_interval(secs => $2), last_error = $3
			WHERE id = $1`, x.id, wait.Seconds(), reason); dbErr != nil {
			return i, dbErr
		}
		r.logf(`{"event":"core_event_publish_failed","level":"warn","type":%q,"id":%q,"reason":%q,"attempts":%d,"retry_in":%q}`,
			x.kind, x.id.String(), reason, x.attempts+1, wait.String())
		if ctx.Err() != nil || reason == "not_connected" || reason == "blocked" || reason == "closed" || reason == "timeout" {
			// The broker or the channel: the rest wait for the next
			// pass, untouched.
			break
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("coreevents: outbox commit: %w", err)
	}
	return len(batch), nil
}

func (r *Relay) count(m map[string]int64, key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m[key]++
}

// observe reads how many rows wait and the oldest one's age, for the
// metrics.
func (r *Relay) observe(ctx context.Context) {
	pending, oldest, err := Backlog(ctx, r.db)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			r.readFails++
		}
		return
	}
	r.pending, r.oldest = pending, oldest
}

// Backlog is how many rows wait in the outbox and the age of the oldest, in
// seconds (0 when none).
func Backlog(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (int64, float64, error) {
	var pending int64
	var oldest float64
	err := q.QueryRow(ctx, `SELECT count(*), COALESCE(EXTRACT(EPOCH FROM clock_timestamp() - min(created_at)), 0)::float8
		FROM core_event_outbox`).Scan(&pending, &oldest)
	return pending, oldest, err
}

// Prometheus is the relay's metrics: published and failed publishes, the
// outbox's backlog and its oldest row's age (the watch's alarm).
func (r *Relay) Prometheus() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	b.WriteString("# TYPE skylab_core_events_published_total counter\n")
	for _, t := range Types {
		fmt.Fprintf(&b, "skylab_core_events_published_total{type=%q} %d\n", t, r.published[t])
	}
	b.WriteString("# TYPE skylab_core_events_publish_failures_total counter\n")
	for _, reason := range events.PublishFailures {
		fmt.Fprintf(&b, "skylab_core_events_publish_failures_total{reason=%q} %d\n", reason, r.failures[reason])
	}
	fmt.Fprintf(&b, "# TYPE skylab_core_events_outbox_pending gauge\nskylab_core_events_outbox_pending %d\n", r.pending)
	fmt.Fprintf(&b, "# TYPE skylab_core_events_outbox_oldest_age_seconds gauge\nskylab_core_events_outbox_oldest_age_seconds %.0f\n", r.oldest)
	fmt.Fprintf(&b, "# TYPE skylab_core_events_outbox_read_failures_total counter\nskylab_core_events_outbox_read_failures_total %d\n", r.readFails)
	return b.String()
}
