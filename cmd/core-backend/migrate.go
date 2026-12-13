package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// migrateCommandName is the migration job (README "Migrations"):
// `core-backend migrate` applies the embedded migrations with
// DATABASE_MIGRATIONS_URL (else DATABASE_URL) and exits, from the same
// image, before the release's deploy. It opens no port and starts no worker;
// it reads no other setting. The lock and the rules are the server's
// (internal/migrate); it waits for the lock until a stop signal, and a
// migration under way is not cut off. Its last line on stdout is the
// report: {"event":"migrations","ok":true,"from":…,"to":…,"latest":…,
// "applied":[…],"recorded":[…],"ahead":false,…}; on failure "ok":false and
// "error". Exit 0 when applied (or nothing to apply), 1 when the run
// failed, 2 on a usage or configuration error.
const migrateCommandName = "migrate"

// migrationsEvent marks the report line.
const migrationsEvent = "migrations"

func runMigrate(args []string, getenv func(string) string, out io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return migrateCommand(ctx, args, getenv, out)
}

func migrateCommand(ctx context.Context, args []string, getenv func(string) string, out io.Writer) int {
	logger := slog.New(obs.NewLogHandler(out, obs.LogOptions{Service: serviceName}))
	fail := func(code int, err error) int {
		logger.Error("database migrations failed", "event", migrationsEvent, "ok", false, "error", err.Error())
		return code
	}
	if len(args) > 0 {
		return fail(2, errors.New("usage: core-backend migrate (no arguments; DATABASE_MIGRATIONS_URL or DATABASE_URL from the environment)"))
	}
	databaseURL := migrate.DatabaseURLFromEnv(getenv)
	if databaseURL == "" {
		return fail(2, errors.New("DATABASE_MIGRATIONS_URL or DATABASE_URL is required"))
	}
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		// pgx's error may quote the address, password and all.
		return fail(2, errors.New("the database address cannot be read"))
	}
	defer pool.Close()
	report, err := migrate.ApplyReport(ctx, pool)
	if err != nil {
		return fail(1, err)
	}
	logger.Info("database migrations applied", "event", migrationsEvent, "ok", true,
		"from", report.From, "to", report.To, "latest", report.Latest,
		"applied", report.Applied, "recorded", report.Recorded, "ahead", report.Ahead)
	return 0
}
