package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// erasureRedispatchCommandName publishes a deletion request's erasure event
// once more (docs/account-lifecycle.md, Replies that do not come). A service
// that does not reply leaves the request under erase_<service>_awaiting_reply,
// and after ACCOUNT_ERASURE_REPLY_TIMEOUT in manual intervention under
// erase_<service>_reply_timeout. The operator fixes the cause, then runs this
// inside the core container, under either code:
//
//	core-backend erasure-redispatch --request <request_id>
//
// The worker publishes a new event for the request: a service that is done
// already answers from its receipt. The command takes only the request id,
// never the subject or an address.
const erasureRedispatchCommandName = "erasure-redispatch"

// erasureRedispatchExitRefused: the request does not wait for a reply, or
// there is none; nothing changed.
const erasureRedispatchExitRefused = 3

func runErasureRedispatch(args []string, getenv func(string) string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet(erasureRedispatchCommandName, flag.ContinueOnError)
	flags.SetOutput(errOut)
	request := flags.String("request", "", "the deletion request's id (request_id), never the subject")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(errOut, "%s takes no argument beyond its flags\n", erasureRedispatchCommandName)
		return 2
	}
	requestID, err := uuid.Parse(strings.TrimSpace(*request))
	if err != nil {
		fmt.Fprintln(errOut, "--request must be the deletion request's id (a UUID)")
		return 2
	}
	if strings.TrimSpace(getenv("DATABASE_URL")) == "" {
		fmt.Fprintf(errOut, "%s needs DATABASE_URL\n", erasureRedispatchCommandName)
		return 2
	}
	ctx, stop := commandContext()
	defer stop()
	pool, err := pgxpool.New(ctx, getenv("DATABASE_URL"))
	if err != nil {
		fmt.Fprintln(errOut, "database: cannot open the connection pool")
		return 1
	}
	defer pool.Close()
	return erasureRedispatchCommand(ctx, out, errOut, time.Now().UTC(), requestID, user.NewPostgresStore(pool).RequestErasureRedispatch)
}

func erasureRedispatchCommand(ctx context.Context, out, errOut io.Writer, now time.Time, requestID uuid.UUID,
	redispatch func(context.Context, uuid.UUID, time.Time) error) int {
	err := redispatch(ctx, requestID, now)
	switch {
	case errors.Is(err, user.ErrNotFound):
		fmt.Fprintf(errOut, "no deletion request with request_id=%s; nothing changed\n", requestID)
		return erasureRedispatchExitRefused
	case errors.Is(err, user.ErrOperatorStepRefused):
		fmt.Fprintf(errOut, "request_id=%s waits for no reply (erase_<service>_awaiting_reply or erase_<service>_reply_timeout), or the worker holds it right now: run it again in a minute; nothing changed\n", requestID)
		return erasureRedispatchExitRefused
	case err != nil:
		fmt.Fprintf(errOut, "database: %v; most likely nothing changed: run it again (exit 3 then means it was asked for)\n", err)
		return 1
	}
	fmt.Fprintf(out, "request_id=%s is back to pending; the worker publishes its erasure event once more\n", requestID)
	return 0
}
