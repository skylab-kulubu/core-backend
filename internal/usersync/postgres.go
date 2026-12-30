package usersync

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// LockName names the session advisory lock one pass holds, so the replicas
// of a release pass one at a time.
const LockName = "core-backend user sync"

// Postgres is Rows on core's database.
type Postgres struct {
	pool *pgxpool.Pool
}

// NewPostgres builds the rows on pool.
func NewPostgres(pool *pgxpool.Pool) *Postgres {
	return &Postgres{pool: pool}
}

// Lock holds a connection of its own for the pass, since the lock is the
// session's. Release unlocks and gives the connection back; when the unlock
// fails it closes the connection instead, which ends the session and so the
// lock.
func (p *Postgres) Lock(ctx context.Context) (func(), bool, error) {
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	closeConn := func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Hijack().Close(closeCtx)
	}
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, LockName).Scan(&locked); err != nil {
		closeConn()
		return nil, false, err
	}
	if !locked {
		conn.Release()
		return nil, false, nil
	}
	release := func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var unlocked bool
		if err := conn.QueryRow(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, LockName).Scan(&unlocked); err != nil || !unlocked {
			closeConn()
			return
		}
		conn.Release()
	}
	return release, true, nil
}

func (p *Postgres) States(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]State, error) {
	out := make(map[uuid.UUID]State, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id, email, first_name, last_name, school_email, sky_number, account_state = 'active', welcome_sent_at IS NOT NULL
		  FROM users
		 WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var st State
		if err := rows.Scan(&id, &st.Email, &st.FirstName, &st.LastName, &st.SchoolEmail, &st.SkyNumber, &st.Active, &st.Welcomed); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}

func (p *Postgres) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := p.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	return now, err
}

// Follow decides each column under the row's lock: a deletion or a profile
// write it waited for is seen by the WHERE clause.
func (p *Postgres) Follow(ctx context.Context, id uuid.UUID, in Profile, readAt time.Time) (Profile, bool, error) {
	var out Profile
	err := p.pool.QueryRow(ctx, `
		UPDATE users SET
			email = CASE WHEN $2 <> '' AND (email = '' OR updated_at < $6) THEN $2 ELSE email END,
			first_name = CASE WHEN $3 <> '' AND (first_name = '' OR updated_at < $6) THEN $3 ELSE first_name END,
			last_name = CASE WHEN $4 <> '' AND (last_name = '' OR updated_at < $6) THEN $4 ELSE last_name END,
			school_email = CASE WHEN $5 <> '' AND (school_email = '' OR updated_at < $6) THEN $5 ELSE school_email END,
			updated_at = now()
		 WHERE id = $1
		   AND account_state = 'active'
		   AND (($2 <> '' AND email <> $2 AND (email = '' OR updated_at < $6))
		     OR ($3 <> '' AND first_name <> $3 AND (first_name = '' OR updated_at < $6))
		     OR ($4 <> '' AND last_name <> $4 AND (last_name = '' OR updated_at < $6))
		     OR ($5 <> '' AND school_email <> $5 AND (school_email = '' OR updated_at < $6)))
		RETURNING email, first_name, last_name, school_email`,
		id, in.Email, in.FirstName, in.LastName, in.SchoolEmail, readAt).Scan(&out.Email, &out.FirstName, &out.LastName, &out.SchoolEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return Profile{}, false, nil
	}
	if err != nil {
		return Profile{}, false, err
	}
	return out, true, nil
}

// TryWelcome notes the first try in one statement: the row is locked, its
// note before the statement read, and set when it had none.
func (p *Postgres) TryWelcome(ctx context.Context, id uuid.UUID) (user.User, WelcomeTry, bool, error) {
	var u user.User
	var try WelcomeTry
	err := p.pool.QueryRow(ctx, `
		WITH before AS (
			SELECT id, welcome_tried_at FROM users WHERE id = $1 FOR UPDATE
		)
		UPDATE users u SET welcome_tried_at = COALESCE(u.welcome_tried_at, clock_timestamp()),
		                   welcome_try_id = COALESCE(u.welcome_try_id, gen_random_uuid())
		  FROM before b
		 WHERE u.id = b.id
		   AND u.welcome_sent_at IS NULL
		   AND u.email <> ''
		   AND u.account_state = 'active'
		RETURNING u.id, u.email, u.first_name, u.last_name, u.username, u.school_email, u.sky_number, u.created_at,
		          u.welcome_tried_at, u.welcome_try_id, b.welcome_tried_at IS NULL`, id).Scan(
		&u.ID, &u.Email, &u.FirstName, &u.LastName, &u.Username, &u.SchoolEmail, &u.SkyNumber, &u.CreatedAt, &try.At, &try.ID, &try.First)
	if errors.Is(err, pgx.ErrNoRows) {
		return user.User{}, WelcomeTry{}, false, nil
	}
	if err != nil {
		return user.User{}, WelcomeTry{}, false, err
	}
	return u, try, true, nil
}

func (p *Postgres) MarkWelcome(ctx context.Context, id uuid.UUID) error {
	_, err := p.pool.Exec(ctx, `
		UPDATE users SET welcome_sent_at = clock_timestamp(), welcome_tried_at = NULL, welcome_try_id = NULL
		 WHERE id = $1 AND welcome_sent_at IS NULL`, id)
	return err
}

func (p *Postgres) ExpireWelcomeTries(ctx context.Context, before time.Time) (int, error) {
	tag, err := p.pool.Exec(ctx, `
		UPDATE users SET welcome_sent_at = clock_timestamp(), welcome_tried_at = NULL, welcome_try_id = NULL
		 WHERE welcome_tried_at IS NOT NULL AND welcome_tried_at <= $1 AND welcome_sent_at IS NULL`, before)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func (p *Postgres) ForgetWelcomeTry(ctx context.Context, id uuid.UUID, at time.Time) error {
	_, err := p.pool.Exec(ctx, `
		UPDATE users SET welcome_tried_at = NULL, welcome_try_id = NULL
		 WHERE id = $1 AND welcome_tried_at = $2 AND welcome_sent_at IS NULL`, id, at)
	return err
}
