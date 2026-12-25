package sessionlock_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/sessionlock"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

func hold(t *testing.T, lock *sessionlock.Lock, want bool) {
	t.Helper()
	if held, err := lock.Hold(context.Background()); err != nil || held != want {
		t.Fatalf("held %v err %v, want %v", held, err, want)
	}
}

// eventuallyHold waits for the server to end the session that held the lock.
func eventuallyHold(t *testing.T, lock *sessionlock.Lock) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		held, err := lock.Hold(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if held {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the lock never came free")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPostgresOneHolderAtATime(t *testing.T) {
	pool := testpostgres.Start(t)
	first, second, other := sessionlock.New(pool, "work"), sessionlock.New(pool, "work"), sessionlock.New(pool, "other work")
	t.Cleanup(func() { first.Release(); second.Release(); other.Release() })

	hold(t, first, true)
	hold(t, first, true)
	hold(t, second, false)
	hold(t, other, true)

	first.Release()
	first.Release()
	eventuallyHold(t, second)
	hold(t, first, false)
}

// The holder dies without giving the lock up: it is free for the others, and
// the one that lost it knows.
func TestPostgresALockGoesWithItsConnection(t *testing.T) {
	pool := testpostgres.Start(t)
	first, second := sessionlock.New(pool, "work"), sessionlock.New(pool, "work")
	t.Cleanup(func() { first.Release(); second.Release() })
	hold(t, first, true)

	endHolder(t, pool)
	eventuallyHold(t, second)
	hold(t, first, false)
}

// A busy pool does not keep the lock from being taken: it connects beside it.
func TestPostgresTheLockTakesNoPoolConnection(t *testing.T) {
	pool := testpostgres.Start(t)
	lock := sessionlock.New(pool, "work")
	t.Cleanup(lock.Release)
	hold(t, lock, true)
	if used := pool.Stat().AcquiredConns(); used != 0 {
		t.Fatalf("%d pool connections in use", used)
	}
}

func TestPostgresAnUnreachableDatabaseIsAnError(t *testing.T) {
	pool := testpostgres.Start(t)
	lock := sessionlock.New(pool, "work")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if held, err := lock.Hold(ctx); err == nil || held {
		t.Fatalf("held %v err %v", held, err)
	}
	hold(t, lock, true)
	lock.Release()
}

func endHolder(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `
		SELECT pg_terminate_backend(pid) FROM pg_locks
		WHERE locktype = 'advisory' AND granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("ended %d holders, err %v", tag.RowsAffected(), err)
	}
}
