// Package sessionlock lets one replica of core at a time do a piece of
// background work, with a PostgreSQL session advisory lock on a connection
// of its own.
package sessionlock

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// holdTimeout bounds one Hold: the connection and one question.
const holdTimeout = 10 * time.Second

// Lock is one named lock. It connects beside the pool, so work done on the
// pool under the lock never waits for the connection the lock takes. The
// lock is the session's: a holder that dies loses it with its connection.
// A Lock is for one goroutine.
type Lock struct {
	config *pgx.ConnConfig
	name   string
	conn   *pgx.Conn
}

// New returns the lock called name in pool's database. It does not connect.
func New(pool *pgxpool.Pool, name string) *Lock {
	config := pool.Config().ConnConfig
	// A holder whose machine is gone closes nothing; the server finds out
	// within a minute.
	config.RuntimeParams["tcp_keepalives_idle"] = "30"
	config.RuntimeParams["tcp_keepalives_interval"] = "10"
	config.RuntimeParams["tcp_keepalives_count"] = "3"
	return &Lock{config: config, name: name}
}

// Hold reports whether this Lock holds the lock, taking it if it is free. It
// never waits for another holder. A lock held already is asked after: one
// lost with its connection is tried for again.
func (l *Lock) Hold(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, holdTimeout)
	defer cancel()
	if l.conn != nil {
		if l.conn.Ping(ctx) == nil {
			return true, nil
		}
		l.Release()
	}
	conn, err := pgx.ConnectConfig(ctx, l.config)
	if err != nil {
		return false, err
	}
	l.conn = conn
	var held bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, l.name).Scan(&held); err != nil {
		l.Release()
		return false, err
	}
	if !held {
		l.Release()
	}
	return held, nil
}

// Release gives the lock up by closing its connection. Without the lock it
// does nothing.
func (l *Lock) Release() {
	if l.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = l.conn.Close(ctx)
	l.conn = nil
}
