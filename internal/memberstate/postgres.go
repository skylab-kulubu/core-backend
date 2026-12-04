package memberstate

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
)

// Execer is what a mark is written with: the pool, or a transaction whose
// change the mark belongs to.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Mark records that each of subs is to be read again: at once (delay 0), or
// not before delay from now (a mark before a write to Keycloak, which the
// read must not overtake). A later mark of the same person moves it on
// (generation), so a read that started before it does not take it away. An
// immediate mark brings a delayed one forward; a delayed mark puts an
// immediate one off, never further than delay.
func Mark(ctx context.Context, q Execer, subs []uuid.UUID, delay time.Duration) error {
	for _, sub := range subs {
		if sub == uuid.Nil {
			continue
		}
		var err error
		if delay > 0 {
			_, err = q.Exec(ctx, `INSERT INTO member_state_checks (sub, due_at)
				VALUES ($1, clock_timestamp() + make_interval(secs => $2))
				ON CONFLICT (sub) DO UPDATE
				SET generation = member_state_checks.generation + 1, requested_at = clock_timestamp(),
					due_at = GREATEST(member_state_checks.due_at, EXCLUDED.due_at)`, sub, delay.Seconds())
		} else {
			_, err = q.Exec(ctx, `INSERT INTO member_state_checks (sub)
				VALUES ($1)
				ON CONFLICT (sub) DO UPDATE
				SET generation = member_state_checks.generation + 1, requested_at = clock_timestamp(),
					due_at = LEAST(member_state_checks.due_at, clock_timestamp())`, sub)
		}
		if err != nil {
			return fmt.Errorf("memberstate: mark: %w", err)
		}
	}
	return nil
}

// Store is the record in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore keeps the record in pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// check is a mark a reader has leased.
type check struct {
	sub        uuid.UUID
	generation int64
	attempts   int
}

// lease takes at most limit due marks for lease: another reader skips them
// until it ends.
func (s *Store) lease(ctx context.Context, limit int, lease time.Duration) ([]check, error) {
	rows, err := s.pool.Query(ctx, `WITH due AS (
			SELECT sub FROM member_state_checks
			WHERE due_at <= clock_timestamp() AND (leased_until IS NULL OR leased_until < clock_timestamp())
			ORDER BY due_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE member_state_checks c SET leased_until = clock_timestamp() + make_interval(secs => $2)
		FROM due WHERE c.sub = due.sub
		RETURNING c.sub, c.generation, c.attempts`, limit, lease.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []check
	for rows.Next() {
		var c check
		if err := rows.Scan(&c.sub, &c.generation, &c.attempts); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// postpone gives the leased marks back after a read that failed, each to be
// tried again after RetryWait.
func (s *Store) postpone(ctx context.Context, checks []check) error {
	for _, c := range checks {
		if _, err := s.pool.Exec(ctx, `UPDATE member_state_checks
			SET attempts = attempts + 1, leased_until = NULL, due_at = clock_timestamp() + make_interval(secs => $2)
			WHERE sub = $1`, c.sub, RetryWait(c.attempts+1).Seconds()); err != nil {
			return err
		}
	}
	return nil
}

// RetryWait is the wait before a mark whose read failed attempts times is
// read again: 5 s doubling, at most 5 minutes. A mark is never given up.
func RetryWait(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 8 {
		return 5 * time.Minute
	}
	return min(5*time.Second<<(attempts-1), 5*time.Minute)
}

// record writes what a says of c's person, with its events, in one
// transaction, and takes the mark away unless a newer one came meanwhile
// (then it is read again). It returns the event types it wrote.
func (s *Store) record(ctx context.Context, c check, a Answer, at time.Time) ([]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var stored *State
	var st State
	err = tx.QueryRow(ctx, `SELECT member, yk, erasing, version FROM member_states WHERE sub = $1 FOR UPDATE`, c.sub).
		Scan(&st.Member, &st.YK, &st.Erasing, &st.Version)
	switch {
	case err == nil:
		stored = &st
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	next, types := Next(stored, a)
	changed := (stored == nil) != (next == nil) ||
		(stored != nil && next != nil && (stored.Member != next.Member || stored.YK != next.YK || stored.Erasing != next.Erasing))
	if changed {
		var version int64
		if err := tx.QueryRow(ctx, `SELECT nextval('member_state_version')`).Scan(&version); err != nil {
			return nil, err
		}
		if next == nil {
			if _, err := tx.Exec(ctx, `DELETE FROM member_states WHERE sub = $1`, c.sub); err != nil {
				return nil, err
			}
		} else if _, err := tx.Exec(ctx, `INSERT INTO member_states (sub, member, yk, erasing, version, changed_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (sub) DO UPDATE SET member = EXCLUDED.member, yk = EXCLUDED.yk, erasing = EXCLUDED.erasing,
				version = EXCLUDED.version, changed_at = EXCLUDED.changed_at`,
			c.sub, next.Member, next.YK, next.Erasing, version, at); err != nil {
			return nil, err
		}
		if len(types) > 0 {
			list := make([]coreevents.Event, 0, len(types))
			for _, t := range types {
				list = append(list, coreevents.Event{Type: t, Time: at, Data: Data{Sub: c.sub.String(), Version: version}})
			}
			if _, err := coreevents.Insert(ctx, tx, list...); err != nil {
				return nil, err
			}
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM member_state_checks WHERE sub = $1 AND generation = $2`, c.sub, c.generation)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		// Marked again while it was read: read again.
		if _, err := tx.Exec(ctx, `UPDATE member_state_checks SET leased_until = NULL WHERE sub = $1`, c.sub); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if !changed {
		return nil, nil
	}
	return types, nil
}

// baselined is when the first pass recorded everyone (zero: not yet).
func (s *Store) baselined(ctx context.Context) (time.Time, error) {
	var at *time.Time
	err := s.pool.QueryRow(ctx, `SELECT baseline_at FROM member_state_runs`).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && at == nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return *at, nil
}

// reconciled is when the last hourly pass ran (zero: never).
func (s *Store) reconciled(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (time.Time, error) {
	var at *time.Time
	err := q.QueryRow(ctx, `SELECT reconciled_at FROM member_state_runs`).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && at == nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return *at, nil
}

// baseline records everyone in tree with no event, once: the first pass.
// It returns how many it recorded; 0 and no error when a pass did it
// already.
func (s *Store) baseline(ctx context.Context, tree []TreeMember, at time.Time) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `INSERT INTO member_state_runs (singleton) VALUES (true) ON CONFLICT DO NOTHING`); err != nil {
		return 0, err
	}
	var done *time.Time
	if err := tx.QueryRow(ctx, `SELECT baseline_at FROM member_state_runs FOR UPDATE`).Scan(&done); err != nil {
		return 0, err
	}
	if done != nil {
		return 0, nil
	}
	n := 0
	for _, p := range tree {
		state := State{Member: p.Member, YK: p.YK, Erasing: p.Erasing}
		if !state.any() {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO member_states (sub, member, yk, erasing, version, changed_at)
			VALUES ($1, $2, $3, $4, nextval('member_state_version'), $5)
			ON CONFLICT (sub) DO NOTHING`, p.Sub, state.Member, state.YK, state.Erasing, at); err != nil {
			return 0, err
		}
		n++
	}
	if _, err := tx.Exec(ctx, `UPDATE member_state_runs SET baseline_at = $1, reconciled_at = $1`, at); err != nil {
		return 0, err
	}
	return n, tx.Commit(ctx)
}

// recorded is everyone with a row.
func (s *Store) recorded(ctx context.Context) (map[uuid.UUID]State, error) {
	rows, err := s.pool.Query(ctx, `SELECT sub, member, yk, erasing, version FROM member_states`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]State{}
	for rows.Next() {
		var sub uuid.UUID
		var st State
		if err := rows.Scan(&sub, &st.Member, &st.YK, &st.Erasing, &st.Version); err != nil {
			return nil, err
		}
		out[sub] = st
	}
	return out, rows.Err()
}

// backlog is how many marks wait and the age of the oldest request, in
// seconds (0 when none).
func (s *Store) backlog(ctx context.Context) (int64, float64, error) {
	var pending int64
	var oldest float64
	err := s.pool.QueryRow(ctx, `SELECT count(*), COALESCE(EXTRACT(EPOCH FROM clock_timestamp() - min(requested_at)), 0)::float8
		FROM member_state_checks`).Scan(&pending, &oldest)
	return pending, oldest, err
}
