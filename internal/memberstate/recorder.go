package memberstate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// Directory is what the recorder reads people with (identity.ClubMembers):
// a person now, as POST /v1/members/resolve answers, and everyone in the
// club's trees.
type Directory interface {
	Resolve(ctx context.Context, subs []uuid.UUID) ([]identity.ClubMemberStatus, error)
	Tree(ctx context.Context) ([]identity.ClubTreeMember, error)
}

const (
	// WriteGrace is how long a mark made before a write to Keycloak waits:
	// longer than the write can take (each Keycloak request ends at 30 s),
	// so the read never comes before the write it is for.
	WriteGrace = 2 * time.Minute
	// ReconcileInterval is how often the club's trees are compared with
	// the record (the safety net).
	ReconcileInterval = time.Hour
	// reconcileTick is how often a replica looks whether the pass is due.
	reconcileTick = time.Minute
	// reconcileWakeGap is the least time between two passes a wake asks
	// for (a deleted or moved Group).
	reconcileWakeGap = 30 * time.Second
	// checkPoll is how often marks are looked at without a wake.
	checkPoll = 2 * time.Second
	// checkBatch is how many marks one read takes (the most one Resolve
	// answers).
	checkBatch = identity.MaxClubMemberSubs
	// checkLease is how long a reader holds its marks. Its reads of
	// Keycloak end at three quarters of it, leaving the rest to record what
	// they answered or put the marks off.
	checkLease = 2 * time.Minute
	// lockName names the session advisory lock of the hourly pass.
	lockName = "core-backend member states"
)

// Recorder reads marked people and records what changed, with its events,
// and runs the hourly pass. Every replica runs one; the marks are leased,
// the pass is one replica's at a time.
type Recorder struct {
	store    *Store
	pool     *pgxpool.Pool
	dir      Directory
	relay    interface{ Wake() }
	logf     func(string, ...any)
	now      func() time.Time
	wake     chan struct{}
	pass     chan struct{}
	interval time.Duration
	lease    time.Duration

	mu       sync.Mutex
	changes  map[string]int64
	failures int64
	runs     map[string]int64
	marked   int
}

// Options are a Recorder's settings.
type Options struct {
	// Relay is woken when events were written (coreevents.Relay).
	Relay interface{ Wake() }
	Logf  func(format string, args ...any)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Interval replaces ReconcileInterval; tests shorten it.
	Interval time.Duration
	// Lease replaces the marks' lease (2 minutes); tests shorten it.
	Lease time.Duration
}

// NewRecorder records in pool what dir says.
func NewRecorder(pool *pgxpool.Pool, dir Directory, options Options) *Recorder {
	r := &Recorder{
		store: NewStore(pool), pool: pool, dir: dir, relay: options.Relay, logf: options.Logf, now: options.Now,
		wake: make(chan struct{}, 1), pass: make(chan struct{}, 1), interval: options.Interval, lease: options.Lease,
		changes: map[string]int64{}, runs: map[string]int64{},
	}
	if r.logf == nil {
		r.logf = func(string, ...any) {}
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.interval <= 0 {
		r.interval = ReconcileInterval
	}
	if r.lease <= 0 {
		r.lease = checkLease
	}
	return r
}

// MarkBefore marks sub before a write to Keycloak changes their Groups: the
// mark is durable, and read only once the write is surely over. An error
// (the database) should stop the write, as the Team audit record's does.
func (r *Recorder) MarkBefore(ctx context.Context, sub uuid.UUID) error {
	if r == nil {
		return nil
	}
	return Mark(ctx, r.pool, []uuid.UUID{sub}, WriteGrace)
}

// MarkAfter marks sub to be read at once, after a write to Keycloak (it
// brings MarkBefore's mark forward), and wakes the reader.
func (r *Recorder) MarkAfter(ctx context.Context, sub uuid.UUID) error {
	if r == nil {
		return nil
	}
	if err := Mark(ctx, r.pool, []uuid.UUID{sub}, 0); err != nil {
		return err
	}
	r.Wake()
	return nil
}

// MarkIn marks subs in q, a transaction whose change they belong to (a
// consumed Keycloak event). Wake after it commits.
func (r *Recorder) MarkIn(ctx context.Context, q Execer, subs ...uuid.UUID) error {
	if r == nil {
		return nil
	}
	return Mark(ctx, q, subs, 0)
}

// Wake asks for a read of the marks now.
func (r *Recorder) Wake() {
	if r == nil {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// WakeReconcile asks for the hourly pass now (a Group deleted or moved: its
// members get no event of their own), at most every 30 seconds.
func (r *Recorder) WakeReconcile() {
	if r == nil {
		return
	}
	select {
	case r.pass <- struct{}{}:
	default:
	}
}

// Run reads marks and runs the hourly pass until ctx ends. The channel
// closes once both have stopped.
func (r *Recorder) Run(ctx context.Context) <-chan struct{} {
	if err := SetEnabled(ctx, r.pool, true); err != nil {
		// The erasure request's trigger marks nobody until a later start
		// says so; the hourly pass still finds an erasure.
		r.logf(`{"event":"member_state_enable_failed","level":"warn","error":%q}`, err.Error())
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { r.readLoop(ctx) })
	wg.Go(func() { r.passLoop(ctx) })
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}

func (r *Recorder) readLoop(ctx context.Context) {
	ticker := time.NewTicker(checkPoll)
	defer ticker.Stop()
	for ctx.Err() == nil {
		n, err := r.ReadMarks(ctx)
		if err != nil && ctx.Err() == nil {
			r.logf(`{"event":"member_state_read_failed","level":"warn","error":%q}`, err.Error())
		}
		if err == nil && n == checkBatch {
			continue
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-r.wake:
		}
	}
}

func (r *Recorder) passLoop(ctx context.Context) {
	ticker := time.NewTicker(reconcileTick)
	defer ticker.Stop()
	// A wake that comes within reconcileWakeGap of the last forced pass is
	// put off until the gap is over, never dropped.
	var deferred <-chan time.Time
	var lastForced time.Time
	force := false // a missing baseline runs whatever force says
	for ctx.Err() == nil {
		if force {
			lastForced = r.now()
		}
		if _, err := r.Reconcile(ctx, force); err != nil && ctx.Err() == nil {
			r.logf(`{"event":"member_state_pass_failed","level":"warn","error":%q}`, err.Error())
		}
		force = r.waitPass(ctx, ticker.C, &deferred, lastForced)
	}
}

// waitPass waits for the next pass: the tick (not forced), a wake (forced,
// or put off until reconcileWakeGap after lastForced), or the wake put off
// before (forced).
func (r *Recorder) waitPass(ctx context.Context, tick <-chan time.Time, deferred *<-chan time.Time, lastForced time.Time) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-tick:
			return false
		case <-*deferred:
			*deferred = nil
			return true
		case <-r.pass:
			wait := reconcileWakeGap - r.now().Sub(lastForced)
			if wait <= 0 {
				return true
			}
			if *deferred == nil {
				*deferred = time.After(wait)
			}
		}
	}
}

// ReadMarks reads at most one batch of due marks and records what changed.
// Before the first pass recorded everyone, it reads none (a person without
// a row is not known yet). One person core cannot answer for, or whose
// change cannot be recorded, is put off alone: when the batch's question
// fails, each person is asked on their own. A Keycloak that does not answer
// (identity.ErrClubMembersUnreachable) puts off everyone not answered yet at
// its first failure, and every question ends at three quarters of the lease:
// a Keycloak that hangs never keeps the marks past their lease. It returns
// how many marks it took.
func (r *Recorder) ReadMarks(ctx context.Context) (int, error) {
	base, err := r.store.baselined(ctx)
	if err != nil || base.IsZero() {
		return 0, err
	}
	// Taken before the lease is: never later than the database's own end.
	leaseEnd := time.Now().Add(r.lease)
	checks, err := r.store.lease(ctx, checkBatch, r.lease)
	if err != nil || len(checks) == 0 {
		return 0, err
	}
	readCtx, cancel := context.WithDeadline(ctx, leaseEnd.Add(-r.lease/4))
	defer cancel()
	unreachable := func(err error) bool {
		return errors.Is(err, identity.ErrClubMembersUnreachable) || readCtx.Err() != nil
	}
	var firstErr error
	failed := func(c check, err error) {
		r.count(func() { r.failures++ })
		r.putOff(ctx, c)
		if firstErr == nil {
			firstErr = err
		}
	}
	answers, err := r.resolve(readCtx, checks)
	switch {
	case err != nil && unreachable(err):
		// Nobody would be answered: the batch waits whole.
		answers = make([]*identity.ClubMemberStatus, len(checks))
		for _, c := range checks {
			failed(c, err)
		}
	case err != nil:
		// Asked one by one: only who cannot be answered waits.
		answers = make([]*identity.ClubMemberStatus, len(checks))
		for i, c := range checks {
			one, oneErr := r.resolve(readCtx, checks[i:i+1])
			if oneErr == nil {
				answers[i] = one[0]
				continue
			}
			failed(c, oneErr)
			if unreachable(oneErr) {
				for _, rest := range checks[i+1:] {
					failed(rest, oneErr)
				}
				break
			}
		}
	}
	at := r.now().UTC()
	wrote := false
	for i, c := range checks {
		a := answers[i]
		if a == nil {
			continue
		}
		types, err := r.store.record(ctx, c, Answer{Found: a.Found, Erasing: a.Erasing, Member: a.Member, YK: a.YK,
			Disabled: a.Found && !a.Erasing && !a.Enabled}, at)
		switch {
		case errors.Is(err, errLeaseLost):
			continue
		case err != nil:
			r.count(func() { r.failures++ })
			r.putOff(ctx, c)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, t := range types {
			r.count(func() { r.changes[t]++ })
			wrote = true
			r.logf(`{"event":"member_state_changed","type":%q,"subject":%q}`, coreevents.CloudType(t), c.sub.String())
		}
	}
	if wrote && r.relay != nil {
		r.relay.Wake()
	}
	return len(checks), firstErr
}

// resolve asks core's question for checks' people (identity's errors name
// nobody): one answer each, in order.
func (r *Recorder) resolve(ctx context.Context, checks []check) ([]*identity.ClubMemberStatus, error) {
	subs := make([]uuid.UUID, len(checks))
	for i, c := range checks {
		subs[i] = c.sub
	}
	got, err := r.dir.Resolve(ctx, subs)
	if err != nil {
		return nil, err
	}
	if len(got) != len(subs) {
		return nil, fmt.Errorf("memberstate: %d answers for %d people", len(got), len(subs))
	}
	out := make([]*identity.ClubMemberStatus, len(got))
	for i := range got {
		if got[i].Sub != subs[i] {
			return nil, errors.New("memberstate: an answer about someone else")
		}
		out[i] = &got[i]
	}
	return out, nil
}

// putOff gives c back for a later read, logging a failure to do so (the
// lease then runs out and the mark is read again anyway).
func (r *Recorder) putOff(ctx context.Context, c check) {
	if err := r.store.postpone(context.WithoutCancel(ctx), c); err != nil {
		r.logf(`{"event":"member_state_postpone_failed","level":"warn","error":%q}`, err.Error())
	}
}

// Reconcile runs the hourly pass when it is due, or with force, holding its
// lock: the first time it records everyone in the club's trees and
// publishes nothing; afterwards it marks everyone the trees and the record
// disagree on. ran is false when it was not due or another replica holds
// the lock. A failed read of the trees marks nobody.
func (r *Recorder) Reconcile(ctx context.Context, force bool) (ran bool, err error) {
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, lockName).Scan(&locked); err != nil {
		return false, err
	}
	if !locked {
		return false, nil
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, lockName)
	}()
	base, err := r.store.baselined(ctx)
	if err != nil {
		return false, err
	}
	last, err := r.store.reconciled(ctx, conn)
	if err != nil {
		return false, err
	}
	now := r.now().UTC()
	if !force && !base.IsZero() && now.Sub(last) < r.interval {
		return false, nil
	}
	read, err := r.dir.Tree(ctx)
	if err != nil {
		r.count(func() { r.runs["failed"]++ })
		return true, err
	}
	tree := make([]TreeMember, len(read))
	for i, p := range read {
		tree[i] = TreeMember{Sub: p.Sub, Member: p.Member, YK: p.YK, Erasing: p.Erasing, Disabled: p.Disabled}
	}
	if base.IsZero() {
		n, err := r.store.baseline(ctx, tree, now)
		if err != nil {
			r.count(func() { r.runs["failed"]++ })
			return true, err
		}
		r.count(func() { r.runs["baseline"]++; r.marked = 0 })
		r.logf(`{"event":"member_state_baseline","recorded":%d}`, n)
		r.Wake()
		return true, nil
	}
	recorded, err := r.store.recorded(ctx)
	if err != nil {
		r.count(func() { r.runs["failed"]++ })
		return true, err
	}
	stale := Stale(tree, recorded)
	if err := Mark(ctx, r.pool, stale, 0); err != nil {
		r.count(func() { r.runs["failed"]++ })
		return true, err
	}
	if _, err := r.pool.Exec(ctx, `UPDATE member_state_runs SET reconciled_at = $1`, now); err != nil {
		return true, err
	}
	r.count(func() { r.runs["ok"]++; r.marked = len(stale) })
	r.logf(`{"event":"member_state_pass","people":%d,"recorded":%d,"marked":%d}`, len(tree), len(recorded), len(stale))
	if len(stale) > 0 {
		r.Wake()
	}
	return true, nil
}

func (r *Recorder) count(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

// Prometheus is the recorder's metrics: the changes it recorded (one per
// event written), failed reads, the hourly pass's runs and how many it
// marked last. The marks waiting and the oldest one's age are the outbox
// families' (internal/outbox: member_state_checks).
func (r *Recorder) Prometheus() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	b.WriteString("# TYPE skylab_member_state_changes_total counter\n")
	for _, t := range coreevents.MemberTypes {
		fmt.Fprintf(&b, "skylab_member_state_changes_total{type=%q} %d\n", coreevents.CloudType(t), r.changes[t])
	}
	fmt.Fprintf(&b, "# TYPE skylab_member_state_read_failures_total counter\nskylab_member_state_read_failures_total %d\n", r.failures)
	b.WriteString("# TYPE skylab_member_state_passes_total counter\n")
	for _, result := range []string{"baseline", "ok", "failed"} {
		fmt.Fprintf(&b, "skylab_member_state_passes_total{result=%q} %d\n", result, r.runs[result])
	}
	fmt.Fprintf(&b, "# TYPE skylab_member_state_pass_marked gauge\nskylab_member_state_pass_marked %d\n", r.marked)
	return b.String()
}
