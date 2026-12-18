package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/erasurereplay"
)

// replayFromBackupCommandName erases again, in a service restored from a dump
// taken at T, the people whose deletion requests completed at or after T
// (ADR-0053, docs/account-lifecycle.md, Replay after a restore):
//
//	CORE_SNAPSHOT_DATABASE_URL=… KEYCLOAK_SNAPSHOT_DATABASE_URL=… \
//	    core-backend replay-from-backup --service skynotify --dumped-at 2026-09-20T03:00:00Z [--apply]
//
// T is when the service dump was taken (pg_dump's snapshot, the start of the
// dump), not when it was restored: a later T would miss the requests that
// completed between the dump and the restore.
//
// It runs inside the core container, which has the rest of the environment.
// The two snapshots are the core and Keycloak dumps taken with the service
// dump at T, restored into temporary databases with no network. Their DSNs
// carry passwords, so they come from the environment, never from argv. SkyMail
// keeps nothing under an address: its replay needs neither snapshot and sends
// an empty emails list.
const replayFromBackupCommandName = "replay-from-backup"

// The variables that hold the snapshots' DSNs.
const (
	coreSnapshotDatabaseURL     = "CORE_SNAPSHOT_DATABASE_URL"
	keycloakSnapshotDatabaseURL = "KEYCLOAK_SNAPSHOT_DATABASE_URL"
)

// Exit codes beyond 0 (every request done, or resolved in a dry run), 1 (a
// request failed) and 2 (usage or configuration).
const replayExitRetryLater = 3

type replayOptions struct {
	service  erasure.Service
	dumpedAt time.Time
	realm    string
	apply    bool
}

// runReplayFromBackup wires the replay to the three databases, all read-only,
// and with --apply to the service through the core-erasure client. It prints
// counts and request ids only: never an address, a name, a subject id or a
// configuration value; a database error names its variable, never the DSN.
func runReplayFromBackup(args []string, getenv func(string) string, out io.Writer) int {
	options, code := parseReplayOptions(args, out, time.Now())
	if code != 0 {
		return code
	}
	dsns := map[string]string{}
	needed := []string{"DATABASE_URL"}
	if !options.service.NoAddresses {
		needed = append(needed, coreSnapshotDatabaseURL, keycloakSnapshotDatabaseURL)
	}
	var missing []string
	for _, name := range needed {
		if dsns[name] = strings.TrimSpace(getenv(name)); dsns[name] == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(out, "%s needs %s\n", replayFromBackupCommandName, strings.Join(missing, ", "))
		return 2
	}
	liveDSN, coreDSN, keycloakDSN := dsns["DATABASE_URL"], dsns[coreSnapshotDatabaseURL], dsns[keycloakSnapshotDatabaseURL]
	snapshots := !options.service.NoAddresses
	if snapshots && (coreDSN == liveDSN || keycloakDSN == liveDSN) {
		fmt.Fprintf(out, "%s or %s is DATABASE_URL: the snapshots are the dumps taken with the service dump, restored elsewhere\n",
			coreSnapshotDatabaseURL, keycloakSnapshotDatabaseURL)
		return 2
	}
	if snapshots && coreDSN == keycloakDSN {
		fmt.Fprintf(out, "%s and %s name the same database\n", coreSnapshotDatabaseURL, keycloakSnapshotDatabaseURL)
		return 2
	}
	var sender *erasure.Client
	if options.apply {
		tokenURL, ok := keycloakTokenURL(getenv)
		if !ok {
			fmt.Fprintln(out, "--apply needs KEYCLOAK_URL and KEYCLOAK_REALM")
			return 2
		}
		client, err := erasure.ClientFromEnv(getenv, options.service, tokenURL)
		if err != nil {
			fmt.Fprintf(out, "--apply: %v\n", err)
			return 2
		}
		sender = client
	}

	ctx, stop := commandContext()
	defer stop()
	live, err := erasurereplay.OpenReadOnly(ctx, "DATABASE_URL", liveDSN)
	if err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	defer live.Close()
	replay := erasurereplay.Replay{
		Service:  options.service,
		DumpedAt: options.dumpedAt,
		Requests: erasurereplay.LiveRequests{DB: live},
		Apply:    options.apply,
	}
	if snapshots {
		core, err := erasurereplay.OpenReadOnly(ctx, coreSnapshotDatabaseURL, coreDSN)
		if err != nil {
			fmt.Fprintln(out, err)
			return 1
		}
		defer core.Close()
		keycloak, err := erasurereplay.OpenReadOnly(ctx, keycloakSnapshotDatabaseURL, keycloakDSN)
		if err != nil {
			fmt.Fprintln(out, err)
			return 1
		}
		defer keycloak.Close()
		replay.Core = erasurereplay.PostgresCoreSnapshot{DB: core}
		replay.Keycloak = erasurereplay.PostgresKeycloakSnapshot{DB: keycloak, Realm: options.realm}
	}
	if sender != nil {
		replay.Sender = sender
	}
	return replayFromBackupCommand(ctx, out, replay)
}

func parseReplayOptions(args []string, out io.Writer, now time.Time) (replayOptions, int) {
	flags := flag.NewFlagSet(replayFromBackupCommandName, flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintf(out, "usage: %s=<dsn> %s=<dsn> core-backend %s --service <skynotify|cms|forms|skymail> --dumped-at <RFC 3339> [--keycloak-realm e-skylab] [--apply]\n",
			coreSnapshotDatabaseURL, keycloakSnapshotDatabaseURL, replayFromBackupCommandName)
		fmt.Fprintln(out, "T is when the service dump was taken (the start of the dump), not when it was restored.")
		fmt.Fprintf(out, "%s and %s are the core and Keycloak dumps taken with the service dump at T, restored into temporary databases.\n",
			coreSnapshotDatabaseURL, keycloakSnapshotDatabaseURL)
		fmt.Fprintln(out, "skymail keeps nothing under an address: it needs neither snapshot.")
		flags.PrintDefaults()
	}
	service := flags.String("service", "", "the restored service: skynotify, cms, forms or skymail")
	dumpedAt := flags.String("dumped-at", "", "T: when the service dump was taken, its start, not when it was restored (RFC 3339)")
	realm := flags.String("keycloak-realm", "e-skylab", "the realm of the people in the Keycloak dump")
	apply := flags.Bool("apply", false, "send the Erasure command; without it the command only counts")
	if err := flags.Parse(args); err != nil {
		if passesFlag(args, "restored-at") {
			fmt.Fprintf(out, "%s: --restored-at is now --dumped-at: T is when the service dump was taken, not when it was restored\n",
				replayFromBackupCommandName)
		}
		return replayOptions{}, 2
	}
	usage := func(message string) (replayOptions, int) {
		fmt.Fprintf(out, "%s: %s\n", replayFromBackupCommandName, message)
		return replayOptions{}, 2
	}
	if flags.NArg() > 0 {
		return usage("takes no arguments besides its flags")
	}
	options := replayOptions{realm: strings.TrimSpace(*realm), apply: *apply}
	var ok bool
	if options.service, ok = erasure.ServiceNamed(strings.TrimSpace(*service)); !ok {
		return usage("--service must be skynotify, cms, forms or skymail")
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(*dumpedAt))
	if err != nil {
		return usage("--dumped-at must be an RFC 3339 time, such as 2026-09-20T03:00:00Z")
	}
	if at.After(now) {
		return usage("--dumped-at is in the future")
	}
	options.dumpedAt = at
	if options.realm == "" {
		return usage("--keycloak-realm is empty")
	}
	return options, 0
}

// passesFlag reports whether args, up to a "--", pass the flag name as -name
// or --name, with or without a value after "=".
func passesFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
		if trimmed == arg {
			continue
		}
		if flagName, _, _ := strings.Cut(trimmed, "="); flagName == name {
			return true
		}
	}
	return false
}

// replayFromBackupCommand runs the replay and prints one record line per
// request (in a dry run, only the ones that need an operator) and the counts.
func replayFromBackupCommand(ctx context.Context, out io.Writer, replay erasurereplay.Replay) int {
	mode := "dry run, nothing is sent (add --apply to send)"
	if replay.Apply {
		mode = "sending the Erasure command"
	}
	fmt.Fprintf(out, "account erasure replay into %s dumped at %s: %s\n",
		replay.Service.Name, replay.DumpedAt.UTC().Format(time.RFC3339Nano), mode)
	replay.Record = func(record erasurereplay.Record) {
		if replay.Apply || record.Outcome != erasurereplay.OutcomeResolved {
			fmt.Fprintln(out, record)
		}
	}
	report, err := replay.Run(ctx)
	if err != nil {
		fmt.Fprintf(out, "%v\nnothing was replayed\n", err)
		return 1
	}

	fmt.Fprintf(out, "requests completed at or after the dump: %d\n", report.Requests)
	for n, count := range report.ByAddresses {
		fmt.Fprintf(out, "  with %d address(es) resolved: %d\n", n, count)
	}
	fmt.Fprintf(out, "subject in neither snapshot (FAIL): %d\n", report.Missing)
	fmt.Fprintf(out, "addresses unreadable (FAIL): %d\n", report.Unreadable)
	if replay.Apply {
		fmt.Fprintf(out, "done (200): %d\n", report.Done)
		fmt.Fprintf(out, "in progress (202, run again later): %d\n", report.RetryLater)
		fmt.Fprintf(out, "failed at the service (FAIL): %d\n", report.SendFailed)
	}
	fmt.Fprintf(out, "requests not completed yet whose %s ran at or after the dump (run again once they complete): %d\n",
		replay.Service.Step, report.Open)
	switch {
	case report.Failed() > 0:
		fmt.Fprintf(out, "FAIL: %d request(s) not replayed\n", report.Failed())
		return 1
	case report.RetryLater > 0 || report.Open > 0:
		fmt.Fprintln(out, "not finished: run the replay again later")
		return replayExitRetryLater
	}
	return 0
}

// keycloakTokenURL is the token endpoint of core's realm, derived from
// KEYCLOAK_URL and KEYCLOAK_REALM the way the server derives it.
func keycloakTokenURL(getenv func(string) string) (string, bool) {
	base := strings.TrimRight(strings.TrimSpace(getenv("KEYCLOAK_URL")), "/")
	realm := strings.TrimSpace(getenv("KEYCLOAK_REALM"))
	if parts := strings.SplitN(base, "/realms/", 2); len(parts) == 2 {
		base = parts[0]
		if realm == "" {
			realm = parts[1]
		}
	}
	if base == "" || realm == "" {
		return "", false
	}
	return base + "/realms/" + realm + "/protocol/openid-connect/token", true
}
