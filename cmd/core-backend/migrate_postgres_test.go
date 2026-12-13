package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// The job applies every migration with DATABASE_MIGRATIONS_URL (here the
// server's DATABASE_URL answers nobody), reports them, and the second run
// applies nothing.
func TestMigrateCommandAppliesThenFindsNothingToDo(t *testing.T) {
	pool := testpostgres.Start(t)
	env := migrateEnv(map[string]string{
		"DATABASE_URL":            "postgres://nobody@127.0.0.1:1/none?connect_timeout=1",
		"DATABASE_MIGRATIONS_URL": pool.Config().ConnString(),
	})
	var out bytes.Buffer
	if code := migrateCommand(context.Background(), nil, env, &out); code != 0 {
		t.Fatalf("first run: exit %d\n%s", code, out.String())
	}
	first := migrateReport(t, out.String())
	applied, _ := first["applied"].([]any)
	if first["ok"] != true || first["from"] != float64(0) || first["to"] == float64(0) || first["to"] != first["latest"] ||
		first["ahead"] != false || len(applied) == 0 {
		t.Fatalf("first report %v", first)
	}

	out.Reset()
	if code := migrateCommand(context.Background(), nil, env, &out); code != 0 {
		t.Fatalf("second run: exit %d\n%s", code, out.String())
	}
	again := migrateReport(t, out.String())
	if again["ok"] != true || again["from"] != first["to"] || again["to"] != first["to"] ||
		len(again["applied"].([]any)) != 0 || len(again["recorded"].([]any)) != 0 {
		t.Fatalf("second report %v", again)
	}
}

// While another process holds the migrations' lock the job waits, then
// finds the schema as that process left it.
func TestMigrateCommandWaitsForTheLock(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, migrate.LockName); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- migrateCommand(ctx, nil, migrateEnv(map[string]string{"DATABASE_URL": pool.Config().ConnString()}), &out)
	}()
	select {
	case code := <-done:
		t.Fatalf("ran while the lock was held: exit %d\n%s", code, out.String())
	case <-time.After(1500 * time.Millisecond):
	}
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, migrate.LockName); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 || migrateReport(t, out.String())["ok"] != true {
			t.Fatalf("exit %d\n%s", code, out.String())
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("still waiting after the lock was released")
	}
}

// A stop signal while it waits for the lock ends the job with 1 and
// nothing applied.
func TestMigrateCommandStopsWaitingOnASignal(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, migrate.LockName); err != nil {
		t.Fatal(err)
	}
	stopped, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var out bytes.Buffer
	if code := migrateCommand(stopped, nil, migrateEnv(map[string]string{"DATABASE_URL": pool.Config().ConnString()}), &out); code != 1 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.schema_migrations') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Fatalf("schema_migrations exists=%v %v", exists, err)
	}
}
