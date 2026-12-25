package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// clubMembershipErasureCommandName takes the accounts erased already out of
// the club memberships: `core-backend erase-club-memberships [-apply]`
// (docs/club-membership.md "Going back a release"). It reads the same
// environment as the server, so it runs inside the core container.
const clubMembershipErasureCommandName = "erase-club-memberships"

// runClubMembershipErasure counts, and with -apply clears, what a release
// that does not know the memberships left of the accounts it erased. It
// prints numbers only. It exits 0 when it is done, 1 when the database
// cannot be read or written, 2 for a command it cannot run.
func runClubMembershipErasure(args []string, getenv func(string) string, out io.Writer) int {
	flags := flag.NewFlagSet(clubMembershipErasureCommandName, flag.ContinueOnError)
	flags.SetOutput(out)
	apply := flags.Bool("apply", false, "clear them; without it the command only counts them")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(out, "%s takes no argument but -apply\n", clubMembershipErasureCommandName)
		return 2
	}
	if strings.TrimSpace(getenv("DATABASE_URL")) == "" {
		fmt.Fprintf(out, "%s needs DATABASE_URL\n", clubMembershipErasureCommandName)
		return 2
	}
	ctx, cancel := commandContext()
	defer cancel()
	pool, err := pgxpool.New(ctx, getenv("DATABASE_URL"))
	if err != nil {
		fmt.Fprintln(out, "database: cannot open the connection pool")
		return 1
	}
	defer pool.Close()
	return eraseLeftClubMemberships(ctx, user.NewPostgresStore(pool), *apply, out)
}

func eraseLeftClubMemberships(ctx context.Context, users *user.PostgresStore, apply bool, out io.Writer) int {
	left, err := users.EraseLeftClubMemberships(ctx, time.Now().UTC(), apply)
	if err != nil {
		fmt.Fprintf(out, "core: %v\n", err)
		return 1
	}
	if apply {
		fmt.Fprintln(out, "club memberships of erased accounts, cleared")
	} else {
		fmt.Fprintln(out, "club memberships of erased accounts, dry run (add -apply to clear)")
	}
	fmt.Fprintf(out, "erased accounts: %d\n", left.Accounts)
	fmt.Fprintf(out, "memberships that held one as the member: %d\n", left.Members)
	fmt.Fprintf(out, "places that named one who took, recorded, cancelled or set: %d\n", left.Actors)
	return 0
}
