package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamhistory"
)

// teamHistoryImportCommandName imports a Team's past work from another
// tool's MariaDB dump into its workspace, instead of starting the server
// (docs/team-history-import.md):
//
//	core-backend import-team-history -source <file|-> -team <code> -season 2025-2026
//	    [-sub-team <source code>=<CODE>]… [-expect-sha256 <hex>] [-meeting-minutes 60]
//	    [-datetime-zone Europe/Istanbul] [-timestamp-zone <zone>] [-unescape-html] [-added-by <account id>]
//	    [-matches <new file>] [-leave-out <source id>,…] [-undo] [-apply]
//
// It reads the server's environment, so it runs inside the core container.
// Without -apply it writes nothing. It prints counts, and when the first and
// the last meeting were: never a person, an address, a title or a row, in
// an error neither.
const teamHistoryImportCommandName = "import-team-history"

const (
	// teamHistoryImportTimeout bounds one run: the realm's directory and
	// some hundred rows.
	teamHistoryImportTimeout = 10 * time.Minute
	// teamHistorySourceLimit is the largest source read, in memory alone.
	teamHistorySourceLimit = 64 << 20
)

type teamHistoryImportOptions struct {
	source, team, season, expectSHA string
	// subTeams are the Sub-teams' codes by the source's, both as
	// teamhistory.Code writes them.
	subTeams map[string]string
	minutes  int
	zone     *time.Location
	unescape bool
	// timestamps is the zone of the source's TIMESTAMP columns; nil: the
	// source says itself that they are UTC.
	timestamps *time.Location
	addedBy    *uuid.UUID
	// matches is the file the matched people are listed in, leftOut the
	// source's numbers of people not to import.
	matches     string
	leftOut     map[int64]bool
	undo, apply bool
}

func parseTeamHistoryImportFlags(args []string, out io.Writer) (teamHistoryImportOptions, bool) {
	o := teamHistoryImportOptions{subTeams: map[string]string{}, leftOut: map[int64]bool{}}
	var zone, timestamps, addedBy, leftOut string
	flags := flag.NewFlagSet(teamHistoryImportCommandName, flag.ContinueOnError)
	flags.SetOutput(out)
	flags.StringVar(&o.source, "source", "", "the MariaDB dump; - reads it from standard input")
	flags.StringVar(&o.team, "team", "", "the top Team's code")
	flags.StringVar(&o.season, "season", "", "the source's season whose meetings and tasks are imported (2025-2026)")
	flags.StringVar(&o.expectSHA, "expect-sha256", "", "refuse a source whose SHA-256 is not this one")
	flags.Func("sub-team", "a Sub-team the source codes otherwise: <source code>=<Sub-team code>; may be given again", func(raw string) error {
		from, to, ok := strings.Cut(raw, "=")
		if from, to = teamhistory.Code(from), teamhistory.Code(to); !ok || from == "" || to == "" {
			return errors.New("write <source code>=<Sub-team code>")
		}
		o.subTeams[from] = to
		return nil
	})
	flags.IntVar(&o.minutes, "meeting-minutes", 60, "how long a meeting was: the source keeps no end (5-720)")
	flags.StringVar(&zone, "datetime-zone", "Europe/Istanbul", "the zone of the source's DATETIME columns")
	flags.StringVar(&timestamps, "timestamp-zone", "", "the zone of the source's TIMESTAMP columns, for a source that does not say it is UTC (SET time_zone)")
	flags.BoolVar(&o.unescape, "unescape-html", false, "turn the source's HTML entities into characters")
	flags.StringVar(&addedBy, "added-by", "", "the account the notes name as having added them: an active one in the Team (default: nobody)")
	flags.StringVar(&o.matches, "matches", "", "a new file, readable by its owner alone, to list the matched people in (personal data: delete it once read)")
	flags.StringVar(&leftOut, "leave-out", "", "the source's numbers of people not to import (comma-separated)")
	flags.BoolVar(&o.undo, "undo", false, "delete what this source's import wrote, but what is in use since")
	flags.BoolVar(&o.apply, "apply", false, "write; without it the command only counts")
	if err := flags.Parse(args); err != nil {
		return o, false
	}
	if flags.NArg() > 0 || o.source == "" || o.team == "" || o.season == "" || o.minutes < 5 || o.minutes > 720 {
		fmt.Fprintf(out, "usage: %s -source <file|-> -team <code> -season 2025-2026 [-sub-team <source code>=<CODE>] [-expect-sha256 <hex>] [-meeting-minutes 60] [-datetime-zone <zone>] [-timestamp-zone <zone>] [-unescape-html] [-added-by <account id>] [-matches <new file>] [-leave-out <source id>,…] [-undo] [-apply]\n", teamHistoryImportCommandName)
		return o, false
	}
	var err error
	if o.zone, err = zoneNamed(zone); err != nil {
		fmt.Fprintln(out, "-datetime-zone: no such zone")
		return o, false
	}
	if timestamps != "" {
		if o.timestamps, err = zoneNamed(timestamps); err != nil {
			fmt.Fprintln(out, "-timestamp-zone: no such zone")
			return o, false
		}
	}
	for _, raw := range strings.FieldsFunc(leftOut, func(r rune) bool { return r == ',' }) {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			fmt.Fprintln(out, "-leave-out: write the source's numbers, comma-separated")
			return o, false
		}
		o.leftOut[id] = true
	}
	if addedBy != "" {
		id, err := uuid.Parse(addedBy)
		if err != nil {
			fmt.Fprintln(out, "-added-by: not an account id")
			return o, false
		}
		o.addedBy = &id
	}
	return o, true
}

func zoneNamed(name string) (*time.Location, error) {
	if name == "Europe/Istanbul" {
		return istanbul(), nil
	}
	return time.LoadLocation(name)
}

// teamHistoryDirectory is what the import reads of Keycloak.
type teamHistoryDirectory interface {
	WorkspaceClub(ctx context.Context) (identity.WorkspaceClub, error)
	WorkspaceSubTeams(ctx context.Context, team identity.WorkspaceGroup) ([]identity.WorkspaceGroup, error)
	WorkspaceGroup(ctx context.Context, id string) (identity.WorkspaceGroup, error)
	WorkspaceScopeMembers(ctx context.Context, g identity.WorkspaceGroup, leaders, fresh bool) ([]identity.Person, error)
}

type teamHistoryImportDeps struct {
	Pool      *pgxpool.Pool
	Directory teamHistoryDirectory
	Addresses func(ctx context.Context) (map[string]commpref.VerifiedAddress, error)
	Now       func() time.Time
}

func runTeamHistoryImport(args []string, getenv func(string) string, in io.Reader, out io.Writer) int {
	options, ok := parseTeamHistoryImportFlags(args, out)
	if !ok {
		return 2
	}
	var missing []string
	if strings.TrimSpace(getenv("DATABASE_URL")) == "" {
		missing = append(missing, "DATABASE_URL")
	}
	keycloakConfig, keycloakMissing, keycloakErr := keycloakFromEnv(getenv)
	missing = append(missing, keycloakMissing...)
	if len(missing) > 0 {
		fmt.Fprintf(out, "%s needs %s\n", teamHistoryImportCommandName, strings.Join(missing, ", "))
		return 2
	}
	privileged, rootsErr := authz.PrivilegedRootsFromEnv(getenv)
	alias, aliasErr := commpref.YTUIdentityProviderFromEnv(getenv)
	if err := errors.Join(keycloakErr, rootsErr, aliasErr); err != nil {
		fmt.Fprintf(out, "%s: %v\n", teamHistoryImportCommandName, err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, teamHistoryImportTimeout)
	defer cancel()
	pool, err := pgxpool.New(ctx, getenv("DATABASE_URL"))
	if err != nil {
		fmt.Fprintln(out, "database: cannot open the connection pool")
		return 1
	}
	defer pool.Close()
	keycloak := identity.NewKeycloak(keycloakConfig)
	policy := authz.DefaultPolicy()
	policy.PrivilegedRoots = privileged
	return teamHistoryImport(ctx, options, in, out, teamHistoryImportDeps{
		Pool: pool, Directory: identity.NewTeamDelegation(policy, keycloak, keycloak, identity.TeamDelegationOptions{}), Now: time.Now,
		Addresses: func(ctx context.Context) (map[string]commpref.VerifiedAddress, error) {
			return commpref.ReadVerifiedAddresses(ctx, keycloak, alias)
		},
	})
}

// teamHistoryImport is one run: exit 0 done, 1 stopped by an error (what it
// wrote is taken back with its one transaction), 2 refused before anything
// was written.
func teamHistoryImport(ctx context.Context, o teamHistoryImportOptions, in io.Reader, out io.Writer, deps teamHistoryImportDeps) int {
	failed := func(what string, err error) int {
		fmt.Fprintf(out, "error: %s: %s\nresult: stopped\n", what, errorKind(err))
		return 1
	}
	refused := func(why string) int {
		fmt.Fprintf(out, "refused: %s\nresult: refused, nothing written\n", why)
		return 2
	}
	source, err := readTeamHistorySource(o.source, in)
	if err != nil {
		return refused(err.Error())
	}
	sum := sha256.Sum256(source)
	digest := hex.EncodeToString(sum[:])
	fmt.Fprintf(out, "source_sha256: %s\n", digest)
	if o.expectSHA != "" && !strings.EqualFold(o.expectSHA, digest) {
		return refused("the source is not the expected one")
	}
	team, subTeams, err := teamHistoryTeams(ctx, deps.Directory, o)
	if errors.Is(err, errTeamHistoryTeam) {
		return refused(err.Error())
	}
	if err != nil {
		return failed("keycloak", err)
	}
	teamID, err := uuid.Parse(team.ID)
	if err != nil {
		return failed("keycloak", err)
	}
	seasons, err := season.NewPostgresStore(deps.Pool).ListLifecycle(ctx, lifecycle.All)
	if err != nil {
		return failed("core", err)
	}
	plan, err := teamhistory.NewPlan(string(source), teamhistory.Options{
		Team: teamID, SubTeams: subTeams, Season: o.season, Seasons: seasons, MeetingLength: time.Duration(o.minutes) * time.Minute,
		DateTimeZone: o.zone, TimestampZone: o.timestamps, UnescapeHTML: o.unescape, Now: deps.Now().UTC(),
	})
	if err != nil {
		// Its errors name a table, a column and a row's number.
		return refused(err.Error())
	}
	counts := &teamhistory.Counts{}
	if o.undo {
		fmt.Fprintf(out, "mode: undo%s\n", dryRun(o.apply))
		if err := plan.Undo(ctx, deps.Pool, o.apply, counts); err != nil {
			return failed("core", err)
		}
		printTeamHistoryCounts(out, counts)
		fmt.Fprintf(out, "result: %s\n", map[bool]string{true: "undone", false: "dry run"}[o.apply])
		return 0
	}
	fmt.Fprintf(out, "mode: import%s\n", dryRun(o.apply))
	printTeamHistoryCounts(out, plan.Counts)
	fmt.Fprintf(out, "meeting_start_hours:%s\n", startHours(plan))
	if first, last, ok := plan.Span(); ok {
		// To hold against a meeting whose time somebody knows.
		const layout = "2006-01-02 15:04"
		fmt.Fprintf(out, "meeting_first: %s\nmeeting_last: %s\n", first.In(istanbul()).Format(layout), last.In(istanbul()).Format(layout))
	}
	if err := plan.ZoneProblem(); err != nil {
		return refused(err.Error())
	}
	if plan.Refusals.Any() {
		printTeamHistoryCounts(out, plan.Refusals)
		return refused("the counts above must be settled first (docs/team-history-import.md)")
	}
	people, err := deps.Directory.WorkspaceScopeMembers(ctx, team, true, true)
	if err != nil {
		return failed("keycloak", err)
	}
	inTeam := make(map[uuid.UUID]identity.Person, len(people))
	for _, p := range people {
		inTeam[p.ID] = p
	}
	if o.addedBy != nil {
		if _, ok := inTeam[*o.addedBy]; !ok {
			return refused(teamhistory.ErrAddedBy.Error())
		}
	}
	addresses, err := deps.Addresses(ctx)
	if err != nil {
		return failed("keycloak", err)
	}
	accounts := plan.Match(addresses, inTeam, o.leftOut, counts)
	if o.matches != "" {
		if err := writeOwnerOnly(o.matches, plan.Matches(accounts, inTeam)); err != nil {
			return refused("the file of -matches cannot be made: it must be new, in a folder the command may write")
		}
	}
	err = plan.Write(ctx, deps.Pool, accounts, o.addedBy, o.apply, counts)
	switch {
	case errors.Is(err, teamhistory.ErrNobody), errors.Is(err, teamhistory.ErrFull), errors.Is(err, teamhistory.ErrAddedBy):
		printTeamHistoryCounts(out, counts)
		return refused(err.Error())
	case err != nil:
		return failed("core", err)
	}
	printTeamHistoryCounts(out, counts)
	fmt.Fprintf(out, "result: %s\n", map[bool]string{true: "applied", false: "dry run"}[o.apply])
	return 0
}

// writeOwnerOnly writes a new file only its owner reads; one that is there
// is never written over.
func writeOwnerOnly(name, text string) error {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	return errors.Join(err, file.Close())
}

func readTeamHistorySource(name string, in io.Reader) ([]byte, error) {
	if name != "-" {
		file, err := os.Open(name)
		if err != nil {
			return nil, errors.New("the source cannot be opened")
		}
		defer file.Close()
		in = file
	}
	source, err := io.ReadAll(io.LimitReader(in, teamHistorySourceLimit+1))
	switch {
	case err != nil:
		return nil, errors.New("the source cannot be read")
	case len(source) == 0:
		return nil, errors.New("the source is empty")
	case len(source) > teamHistorySourceLimit:
		return nil, errors.New("the source is larger than 64 MiB")
	}
	return source, nil
}

var errTeamHistoryTeam = errors.New("the Team or a Sub-team named is not one of the realm")

// teamHistoryTeams reads the top Team by its code and its Sub-teams by the
// source's code of them: the same letters and digits, or the -sub-team
// flag's.
func teamHistoryTeams(ctx context.Context, dir teamHistoryDirectory, o teamHistoryImportOptions) (identity.WorkspaceGroup, map[string]uuid.UUID, error) {
	none := identity.WorkspaceGroup{}
	club, err := dir.WorkspaceClub(ctx)
	if err != nil {
		return none, nil, err
	}
	var found []identity.WorkspaceGroup
	for _, t := range club.Teams {
		if strings.EqualFold(t.Code, strings.TrimSpace(o.team)) {
			found = append(found, t)
		}
	}
	if len(found) != 1 {
		return none, nil, errTeamHistoryTeam
	}
	team, err := dir.WorkspaceGroup(ctx, found[0].ID)
	if err != nil {
		return none, nil, err
	}
	groups, err := dir.WorkspaceSubTeams(ctx, team)
	if err != nil {
		return none, nil, err
	}
	byCode, twice := map[string]uuid.UUID{}, map[string]bool{}
	for _, g := range groups {
		id, err := uuid.Parse(g.ID)
		if err != nil {
			return none, nil, err
		}
		code := teamhistory.Code(g.Code)
		if _, there := byCode[code]; there {
			twice[code] = true
		}
		byCode[code] = id
	}
	for code := range twice {
		delete(byCode, code)
	}
	for from, to := range o.subTeams {
		id, ok := byCode[to]
		if !ok {
			return none, nil, errTeamHistoryTeam
		}
		byCode[from] = id
	}
	return team, byCode, nil
}

func dryRun(apply bool) string {
	if apply {
		return ""
	}
	return ", dry run (add -apply to write)"
}

func printTeamHistoryCounts(out io.Writer, counts *teamhistory.Counts) {
	for _, c := range counts.All() {
		fmt.Fprintf(out, "%s: %d\n", c.Name, c.N)
	}
}

// startHours are the hours of Istanbul's day the meetings start in, each
// with how many: 18=20 19=2.
func startHours(plan *teamhistory.Plan) string {
	var b strings.Builder
	for hour, n := range plan.StartHours() {
		if n > 0 {
			fmt.Fprintf(&b, " %02d=%d", hour, n)
		}
	}
	return b.String()
}

// errorKind says what kind of failure err is and never its text: a
// database's or Keycloak's message may quote a value or an address.
func errorKind(err error) string {
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg):
		if pg.ConstraintName != "" {
			return "SQLSTATE " + pg.Code + " (" + pg.ConstraintName + ")"
		}
		return "SQLSTATE " + pg.Code
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "interrupted"
	case errors.Is(err, identity.ErrNotFound):
		return "not found"
	}
	return "cannot be reached or read"
}
