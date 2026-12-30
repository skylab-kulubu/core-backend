package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/accessrequest"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/apppref"
	"github.com/skylab-kulubu/core-backend/internal/attendancedisplay"
	"github.com/skylab-kulubu/core-backend/internal/attendancemail"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/clamd"
	"github.com/skylab-kulubu/core-backend/internal/clientconfig"
	"github.com/skylab-kulubu/core-backend/internal/clientip"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/consent"
	"github.com/skylab-kulubu/core-backend/internal/consoleaudit"
	"github.com/skylab-kulubu/core-backend/internal/coorganizermail"
	"github.com/skylab-kulubu/core-backend/internal/dashboard"
	"github.com/skylab-kulubu/core-backend/internal/doorqr"
	"github.com/skylab-kulubu/core-backend/internal/doorstaffmail"
	"github.com/skylab-kulubu/core-backend/internal/editablesites"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/eventmail"
	"github.com/skylab-kulubu/core-backend/internal/eventmessage"
	"github.com/skylab-kulubu/core-backend/internal/eventreminder"
	"github.com/skylab-kulubu/core-backend/internal/eventupdatenotify"
	"github.com/skylab-kulubu/core-backend/internal/feedback"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
	"github.com/skylab-kulubu/core-backend/internal/googlewallet"
	"github.com/skylab-kulubu/core-backend/internal/guestlink"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/health"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/mapregion"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/media/readlinksubject"
	"github.com/skylab-kulubu/core-backend/internal/mediaframe"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
	"github.com/skylab-kulubu/core-backend/internal/memlimit"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/newsnotice"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
	"github.com/skylab-kulubu/core-backend/internal/raffle"
	"github.com/skylab-kulubu/core-backend/internal/retention"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/securitynotice"
	"github.com/skylab-kulubu/core-backend/internal/sessionlock"
	"github.com/skylab-kulubu/core-backend/internal/shell"
	"github.com/skylab-kulubu/core-backend/internal/shorturl"
	"github.com/skylab-kulubu/core-backend/internal/skypass"
	"github.com/skylab-kulubu/core-backend/internal/subjectrequest"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketimage"
	"github.com/skylab-kulubu/core-backend/internal/ticketnotify"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/ticketqr"
	"github.com/skylab-kulubu/core-backend/internal/transit"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/usersync"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
	"github.com/skylab-kulubu/skykit-go/obs"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == mapCheckCommandName {
		os.Exit(runMapCheck(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == healthcheckCommandName {
		os.Exit(runHealthcheck(os.Args[2:], os.Getenv, os.Stderr))
	}
	// The migration job instead of the server (README "Migrations"): the
	// migrations, then exit; no port, no worker. Its log lines are JSON on
	// stdout like the server's.
	if len(os.Args) > 1 && os.Args[1] == migrateCommandName {
		logHandler := obs.NewLogHandler(os.Stdout, obs.LogOptions{Service: serviceName})
		slog.SetDefault(slog.New(logHandler))
		obslog.Install(logHandler)
		os.Exit(runMigrate(os.Args[2:], os.Getenv, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == formDetailsBackfillCommandName {
		os.Exit(runFormDetailsBackfill(os.Args[2:], os.Getenv, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == ytuBackfillCommandName {
		os.Exit(runYTUBackfill(os.Args[2:], os.Getenv, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == mediaLegacyReportCommandName {
		os.Exit(runMediaLegacyReport(os.Args[2:], os.Getenv, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == mediaLegacyExpireCommandName {
		os.Exit(runMediaLegacyExpire(os.Args[2:], os.Getenv, os.Stdin, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == mediaLegacyReleaseHoldCommandName {
		os.Exit(runMediaLegacyReleaseHold(os.Args[2:], os.Getenv, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == mediaLegacyAnswersCommandName {
		os.Exit(runMediaLegacyAnswers(os.Args[2:], os.Getenv, os.Stdin, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == mediaLookupCommandName {
		os.Exit(runMediaLookup(os.Args[2:], os.Getenv, os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == replayFromBackupCommandName {
		os.Exit(runReplayFromBackup(os.Args[2:], os.Getenv, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == erasureManualStepCommandName {
		os.Exit(runErasureManualStep(os.Args[2:], os.Getenv, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == mediaScanSelfTestCommandName {
		os.Exit(runMediaScanSelfTest(os.Args[2:], os.Getenv, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == mediaFrameSelfTestCommandName {
		os.Exit(runMediaFrameSelfTest(os.Args[2:], os.Getenv, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == mediaCDNPurgeSelfTestCommandName {
		os.Exit(runMediaCDNPurgeSelfTest(os.Args[2:], os.Getenv, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == groupCountReportCommandName {
		os.Exit(runGroupCountReport(os.Args[2:], os.Getenv, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == consentWithdrawCommandName {
		os.Exit(runConsentWithdraw(os.Args[2:], os.Getenv, os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == managementTermsCommandName {
		os.Exit(runManagementTerms(os.Args[2:], os.Getenv, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == teamPageNoticeCommandName {
		os.Exit(runTeamPageNotice(os.Args[2:], os.Getenv, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == teamStructureReportCommandName {
		os.Exit(runTeamStructureReport(os.Args[2:], os.Getenv, os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == guestAccountLinkCommandName {
		os.Exit(runGuestAccountLink(os.Args[2:], os.Getenv, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == clubMembershipErasureCommandName {
		os.Exit(runClubMembershipErasure(os.Args[2:], os.Getenv, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == retentionSweepCommandName {
		os.Exit(runRetentionSweep(os.Args[2:], os.Getenv, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == instagramImportCommandName {
		os.Exit(runInstagramImport(os.Args[2:], os.Getenv, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == teamHistoryImportCommandName {
		os.Exit(runTeamHistoryImport(os.Args[2:], os.Getenv, os.Stdin, os.Stdout))
	}
	// The observability contract (docs/observability.md): one JSON object
	// per log line on stdout (slog, and the log package's lines through
	// obslog's bridge), and OpenTelemetry tracing from the OTEL_*
	// variables; without OTEL_EXPORTER_OTLP_ENDPOINT no span leaves the
	// process. Before anything logs.
	logHandler := obs.NewLogHandler(os.Stdout, obs.LogOptions{Service: serviceName})
	slog.SetDefault(slog.New(logHandler))
	obslog.Install(logHandler)
	shutdownTracing, err := obs.Setup(context.Background(), obs.Config{ServiceName: serviceName})
	if err != nil {
		obslog.Fatal(err)
	}
	// A soft memory limit under the container's, so the collector works
	// harder near it instead of the kernel killing core
	// (docs/memory-limit.md). Set first: startup allocates too.
	memory := memlimit.Apply(os.Getenv, os.ReadFile, debug.SetMemoryLimit)
	log.Printf("memory limit: %s", memory)
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		obslog.Fatal("DATABASE_URL is required")
	}
	// DATABASE_MIGRATIONS_MODE: apply (unset) migrates before listening;
	// off leaves the schema to the migration job (`core-backend migrate`).
	migrationMode, err := migrate.ModeFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("database migrations at start-up: %s (%s)", migrationMode, migrate.ModeEnv)
	// A proxy list that cannot be read stops startup: continuing would either
	// believe a header any caller can write or stop believing the real proxy,
	// and both are silent until someone reads the recorded addresses.
	trustedProxies, err := clientip.RangesFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("trusted proxy ranges: %s", trustedProxies)

	// SIGTERM (Docker's stop) and SIGINT end signals; serve then shuts
	// down in order (serve.go). A signal during startup is acted on once
	// startup is through: the migrations are not cut off halfway.
	signals, releaseSignals := stopSignals()
	defer releaseSignals()
	go func() {
		// A second signal kills at once.
		<-signals.Done()
		releaseSignals()
	}()
	// The background workers' context. It is not the signal's: workers
	// keep working while requests drain, and serve cancels it after.
	// workersStopped are what shutdown waits on before the pools close.
	workers, stopWorkers := context.WithCancel(context.Background())
	defer stopWorkers()
	var workersStopped []stopping
	worker := func(name string, done <-chan struct{}) {
		workersStopped = append(workersStopped, stopped(name, done))
	}
	// The proxies TRUSTED_PROXY_RANGES names by host are looked up before
	// the first request, then again as they move (docs/client-ip-trust.md).
	// An unresolved name only means its header is not believed yet.
	firstLookup, cancelFirstLookup := context.WithTimeout(context.Background(), 3*time.Second)
	trustedProxies.Refresh(firstLookup, clientip.DNSLookup, log.Printf)
	cancelFirstLookup()
	worker("trusted proxies", trustedProxies.Watch(workers, clientip.DNSLookup, log.Printf))

	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		obslog.Fatal(err)
	}
	defer pool.Close()
	if _, err := migrate.OnStartup(context.Background(), migrationMode, pool); err != nil {
		obslog.Fatal(err)
	}
	// GET /v1/ready and the container's health check (internal/health):
	// the database answers, on a connection of readiness's own, and the
	// task is not shutting down. Migrations are done by now (with
	// DATABASE_MIGRATIONS_MODE=off, by the migration job before the deploy):
	// core listens only after this point.
	readinessDatabase, err := openReadinessDatabase(databaseURL)
	if err != nil {
		obslog.Fatal(err)
	}
	defer readinessDatabase.Close()
	readiness := health.NewReadiness(readinessDatabase, health.Options{Logf: log.Printf})

	// Where Privileged decisions come from while the roles roll out
	// (docs/authz-roles.md): the Groups by default, so a release changes
	// nothing until the mode is switched.
	roleMode, err := authz.ParseRoleMode(os.Getenv(authz.RoleModeEnv))
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("authz role mode: %s (%s)", roleMode, authz.RoleModeEnv)
	// The Group paths whose members, and their subgroups', are Privileged
	// (docs/authz-roles.md): the six roots unless set. A list core cannot
	// read stops startup.
	privilegedRoots, err := authz.PrivilegedRootsFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("authz privileged roots: %s (%s)", strings.Join(privilegedRoots, ", "), authz.PrivilegedRootsEnv)
	// The Privileged roots whose members only read (docs/authz-roles.md,
	// grup-yonetimi GY1): DK's unless set; "none" lets them write again.
	privilegedReaderRoots, err := authz.PrivilegedReaderRootsFromEnv(os.Getenv, privilegedRoots)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("authz privileged reader roots: %s (%s)", strings.Join(privilegedReaderRoots, ", "), authz.PrivilegedReaderRootsEnv)
	// Whether Leaders manage their Teams through core
	// (docs/team-delegation.md): off unless set. A value core cannot read
	// stops startup.
	teamDelegation, err := authz.ParseTeamDelegation(os.Getenv(authz.TeamDelegationEnv))
	if err != nil {
		obslog.Fatal(err)
	}
	teamDelegationOptions, err := identity.TeamDelegationOptionsFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("team delegation: %s (%s)", map[bool]string{false: "off", true: "on"}[teamDelegation], authz.TeamDelegationEnv)
	// Whether Leaders change a Sub-team's code too: off unless set, so
	// only Privileged does (docs/team-delegation.md "Team structure").
	leaderTeamCodes, err := authz.ParseLeaderTeamCodes(os.Getenv(authz.LeaderTeamCodesEnv))
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("team delegation leader codes: %s (%s)", map[bool]string{false: "off", true: "on"}[leaderTeamCodes], authz.LeaderTeamCodesEnv)
	// The panel's app assignments (docs/app-assignments.md): off unless
	// set. A value core cannot read, or an app catalogue that names
	// anything but app roles, stops startup.
	appAssignments, err := authz.ParseAppAssignments(os.Getenv(authz.AppAssignmentsEnv))
	if err != nil {
		obslog.Fatal(err)
	}
	apps, err := authz.LoadApps()
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("app assignments: %s (%s), %d apps", map[bool]string{false: "off", true: "on"}[appAssignments], authz.AppAssignmentsEnv, len(apps))
	for _, role := range authz.UnlabelledRoles(apps) {
		log.Printf("app assignments: WARN %s has no label (roleLabels); nobody is told when it changes", role)
	}
	// The team workspace (TEAM_WORKSPACE, docs/team-workspace.md, ADR
	// 0096): off unless set. It rests on Team managers, so pilot and on
	// need team delegation; a value core cannot read stops startup.
	workspaceConfig, err := workspace.ConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	taskNotices, err := teamTaskNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	workStreams, err := teamWorkNotificationsOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	newsNotices, err := newsNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	newsMail, newsMailSummary, err := newsMailOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	recordNotices, err := recordNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	resultNotices, err := competitionResultNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	membershipMails, err := clubMembershipMailsOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	membershipRenewals, err := clubMembershipRenewalsOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	// Where a person opens an account: the Account center's sign-in does it.
	registerURL, err := teaminvite.AccountCenterURL(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	// News (NEWS_WORKFLOW, docs/news-workflow.md, ADR 0099): off unless
	// set. Its Leaders are Team managers, so on needs team delegation; a
	// value core cannot read, or a surfaces register it cannot read, stops
	// startup.
	newsMode, err := news.ModeFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	newsSurfaces, err := news.LoadSurfaces()
	if err != nil {
		obslog.Fatal(err)
	}
	// The sandbox's sites live elsewhere (NEWS_SURFACE_ROOTS): the
	// canonical addresses the publisher writes follow them.
	if newsSurfaces, err = newsSurfaces.WithRoots(os.Getenv(news.SurfaceRootsEnv)); err != nil {
		obslog.Fatal(err)
	}
	// The apps launcher's catalogue (docs/shell.md): one that does not
	// read stops startup.
	shellCatalogue, err := shell.LoadCatalogue()
	if err != nil {
		obslog.Fatal(err)
	}
	// The mobile app's configuration (docs/client-config.md): one that does
	// not read stops startup.
	clientConfig, err := clientconfig.Load()
	if err != nil {
		obslog.Fatal(err)
	}
	authzPolicy := authz.DefaultPolicy()
	authzPolicy.RoleMode = roleMode
	authzPolicy.PrivilegedRoots = privilegedRoots
	authzPolicy.PrivilegedReaderRoots = privilegedReaderRoots
	authzPolicy.TeamDelegation = teamDelegation
	authzPolicy.LeaderTeamCodes = leaderTeamCodes
	authzPolicy.AppAssignments = appAssignments
	if authzPolicy.ClubMembership, err = membership.EnabledFromEnv(os.Getenv); err != nil {
		obslog.Fatal(err)
	}
	log.Printf("club memberships: %s (%s)", onOffWord(authzPolicy.ClubMembership), membership.ModeEnv)
	messagesOn, err := eventMessagesOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	authzPolicy.EventMessages = messagesOn
	// A task's submission file is uploaded only while a workspace is open.
	authzPolicy.TeamWorkspace = workspaceConfig.Enabled()
	// So is a file an Entrant hands in, while they are taken.
	if authzPolicy.CompetitionSubmissions, err = onOff(os.Getenv, "COMPETITION_SUBMISSIONS"); err != nil {
		obslog.Fatal(err)
	}
	log.Printf("competition submissions: %s (COMPETITION_SUBMISSIONS)", onOffWord(authzPolicy.CompetitionSubmissions))
	judgingOn, err := competitionJudgingOn(os.Getenv, authzPolicy.CompetitionSubmissions)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("competition judging: %s (COMPETITION_JUDGING)", onOffWord(judgingOn))
	if authzPolicy.CompetitionMetric, err = onOff(os.Getenv, "COMPETITION_METRIC"); err != nil {
		obslog.Fatal(err)
	}
	log.Printf("competition metric: %s (COMPETITION_METRIC)", onOffWord(authzPolicy.CompetitionMetric))
	flagKey, err := competitionFlagsOn(os.Getenv, log.Printf)
	if err != nil {
		obslog.Fatal(err)
	}
	// What a copied Competition cannot be scored with while it is off.
	var unscored []string
	if !judgingOn {
		unscored = append(unscored, scoring.StrategyRubric)
	}
	if !authzPolicy.CompetitionMetric {
		unscored = append(unscored, scoring.StrategyMetric)
	}
	if flagKey == nil {
		unscored = append(unscored, scoring.StrategyCTF)
	}
	teamSignupOn, err := onOff(os.Getenv, "COMPETITION_TEAM_SIGNUP")
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("competition team signup: %s (COMPETITION_TEAM_SIGNUP)", onOffWord(teamSignupOn))
	authzRoleMetrics := authz.NewRoleMetrics(log.Default(), time.Now)
	// The Team code rule every Group create and rename passes
	// (docs/team-codes.md), over the same roots.
	groupNames := teamcode.NewRules(authzPolicy)
	users := user.NewPostgresStore(pool)
	events := event.NewPostgresStore(pool).CopyCompetitionsWith(competition.CopyForEvent(unscored...))
	seasons := season.NewPostgresStore(pool)
	tickets := ticket.NewPostgresStore(pool)
	competitors := competitor.NewPostgresStore(pool)
	competitions := competition.NewPostgresStore(pool)
	// Feedback invites and mails (docs/event-feedback.md).
	feedbackInvites := feedback.NewPostgresStore(pool)
	certs := certificate.NewPostgresStore(pool)
	mediaStore := media.NewPostgresStore(pool)
	// A catalogue that breaks a hard ceiling fails the deploy here, not an
	// upload later.
	mediaPurposes, err := media.LoadCatalogue()
	if err != nil {
		obslog.Fatal(err)
	}
	blobs, cdnBase, err := media.BlobAndCDN(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	// Every Media address core builds without a base of its own (Event
	// resources, team rosters) uses the configured one too.
	media.UsePublicBase(cdnBase)
	imageAddressMode, err := media.ImageAddressModeFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	// And their image sizes (media.ConfiguredAddresses) point where the
	// Media's own do.
	media.UseImageAddressMode(imageAddressMode)
	// Private Media (MEDIA_PRIVATE_ENABLED, docs/media-lifecycle.md). Off,
	// private purposes are refused and none of its settings is read. On,
	// every setting must be right or core does not start; OpenBao itself is
	// reached only by the first private upload or read, so an OpenBao that
	// is down never stops core.
	privateConfig, err := media.PrivateConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	var privateStorage *media.PrivateStorage
	var privateMedia *media.PrivateMedia
	var privateArtifacts media.PrivateObjects
	if privateConfig.Enabled {
		privateStorage = media.NewPrivateStorage(media.NewR2(privateConfig.Bucket), transit.New(privateConfig.Transit))
		privateMedia = &media.PrivateMedia{
			Storage: privateStorage, LinkKey: privateConfig.LinkKey, LinkOrigin: privateConfig.LinkOrigin, AccessLog: mediaStore,
		}
		privateArtifacts = privateStorage
		log.Printf("private media: on (Transit key %s/%s, bucket %s, read links at %s)",
			privateConfig.Transit.Mount, privateConfig.Transit.Key, privateConfig.Bucket.Bucket, privateConfig.LinkOrigin)
	} else {
		log.Printf("private media: off (%s is not true); private purposes are refused", media.PrivateEnabledEnv)
	}
	if authzPolicy.CompetitionMetric && !privateConfig.Enabled {
		obslog.Fatalf("COMPETITION_METRIC=on needs %s=true: answer keys and predictions are private files", media.PrivateEnabledEnv)
	}
	// Work that deletes by object key alone reaches the private bucket for
	// a private object through blobs.
	publicBlobs := blobs
	blobs = media.Buckets{Public: publicBlobs, Private: privateStorage}
	mediaPurgeConfig, err := media.BlobPurgeConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	// The periodic destruction run (RETENTION_SWEEP_MODE, ADR-0062,
	// docs/retention-sweep.md): off unless set. Its mode also decides the
	// windows of the hourly cleanups of short-link clicks and of the private
	// Media access log, which only apply makes longer.
	retentionConfig, err := retention.ConfigFromEnv(os.Getenv, mediaPurgeConfig.RecoveryWindow)
	if err != nil {
		obslog.Fatal(err)
	}
	uploadStagingConfig, err := media.UploadStagingConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	uploadLimits, err := media.UploadLimitsFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	// Direct upload has its own budget, apart from single-step uploads
	// (decision Q23). It needs R2's multipart upload; a core without R2
	// answers it with 503 direct_upload_unavailable.
	directUploadLimits, err := media.DirectUploadLimitsFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	directUploads := media.DirectUploadConfig{Limiter: media.NewDirectUploadLimiter(directUploadLimits, time.Now)}
	if r2, ok := publicBlobs.(*media.R2); ok {
		directUploads.Storage = r2
	} else {
		log.Printf("media direct upload: off (no R2 configured)")
	}
	// What this side opens by Direct upload: the catalogue is the same file
	// on sandbox and production, so each side switches its purposes on.
	if directUploads.Purposes, err = media.DirectUploadPurposesFromEnv(os.Getenv, mediaPurposes); err != nil {
		obslog.Fatal(err)
	}
	log.Printf("media direct upload purposes switched on: %v (MEDIA_DIRECT_UPLOAD_PURPOSES)", directUploads.Purposes)
	// The products whose service accounts may attach Media; a product
	// without one keeps its purposes closed.
	serviceClients, err := authz.ServiceClientsFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("media service attach: products with a service client: %v", serviceClients.Products())
	// CDN cache purge (MEDIA_CDN_PURGE_*, docs/media-lifecycle.md): every
	// object the public bucket deletes, or gives new metadata, is purged
	// from Cloudflare's cache, so deleted media stops being served within
	// about a minute. Set before any worker below deletes. Settings it
	// cannot use turn it off loudly instead of stopping core.
	_, cdnPurgeMetrics, cdnPurgeStopped := startCDNPurge(workers, os.Getenv, publicBlobs, cdnBase, log.Printf)
	worker("media CDN purge", cdnPurgeStopped)
	// Malware scan (MEDIA_CLAMAV_ADDR, docs/media-lifecycle.md). Unset, a
	// purpose that needs a scan is refused, as before. Set, such a purpose's
	// uploads wait scanning and the scan worker streams each to clamd, a ZIP
	// once it is within clamd's limits (MEDIA_CLAMAV_MAX_*, which must match
	// clamd.conf); a clamd that is down never stops core (its Media wait
	// scanning).
	scanConfig, err := media.ScanConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	var mediaScans media.ScanQueue
	if scanConfig.Enabled() {
		var scanStorage media.ScanStorage
		if r2, ok := publicBlobs.(*media.R2); ok {
			scanStorage = r2
		}
		scanWorker, err := media.NewScanWorker(media.ScanWorkerConfig{
			Store: mediaStore, Scanner: clamd.New(scanConfig.Addr), Public: scanStorage, Private: privateStorage,
			Limits: scanConfig.Limits,
		})
		if err != nil {
			obslog.Fatal(err)
		}
		// Before the startup line below, which the ClamAV wizard reads as
		// the last line starting "media scan: ". The wizard also reads this
		// one against the clamd.conf it writes.
		limits := scanConfig.Limits
		log.Printf("media scan limits (clamd.conf): MaxFileSize %d MiB, MaxScanSize %d MiB, MaxFiles %d, MaxRecursion %d; ZIP check buffer %d MiB",
			limits.MaxFileSize>>20, limits.MaxScanSize>>20, limits.MaxFiles, limits.MaxRecursion, limits.MaxBuffer>>20)
		worker("media scan", scanWorker.Run(workers, log.Printf))
		mediaScans = scanWorker
		log.Printf("media scan: on (clamd at %s)", scanConfig.Addr)
	} else {
		log.Printf("media scan: off (%s is not set); purposes that need a scan are refused", media.ClamAVAddrEnv)
	}
	// Video faststart (docs/media-lifecycle.md): a video whose moov box
	// comes after its media data is rewritten with its moov in front into a
	// new object beside it (no ffmpeg, no re-encode), and its Media moves
	// there. It needs R2; without it, videos are served as they are.
	if r2, ok := publicBlobs.(*media.R2); ok {
		faststartWorker, err := media.NewFaststartWorker(media.FaststartWorkerConfig{Store: mediaStore, Storage: r2})
		if err != nil {
			obslog.Fatal(err)
		}
		worker("media faststart", faststartWorker.Run(workers, log.Printf))
		directUploads.Faststart = faststartWorker
		log.Printf("media faststart: on")
	} else {
		log.Printf("media faststart: off (no R2 configured); videos are served as they are")
	}
	worker("media blob purge", media.MaintainBlobPurge(workers, mediaStore, blobs, mediaPurgeConfig, func(err error) {
		log.Printf("media blob purge: %v", err)
	}))
	worker("media upload staging cleanup", media.MaintainUploadStaging(workers, mediaStore, blobs, uploadStagingConfig, func(err error) {
		log.Printf("media upload staging cleanup: %v", err)
	}))
	// One decode budget for everything that decodes an image, so that
	// together they hold at most its slots of decoded images in memory.
	decodeConfig, err := media.DecodeBudgetConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	decodeBudget := media.NewDecodeBudget(decodeConfig)
	log.Printf("media decode budget: %s", decodeBudget)
	// The backfills finish what an earlier release left, on one replica at a
	// time: each makes its passes under a lock of its own.
	backfillLock := func(name string) media.BackfillLock {
		return sessionlock.New(pool, "core-backend backfill "+name)
	}
	media.MaintainCoverColorBackfill(workers, backfillLock("media cover colors"), mediaStore, blobs, decodeBudget, time.Minute, func(err error) {
		log.Printf("media cover color backfill: %v", err)
	})
	media.MaintainServingPolicyBackfill(workers, backfillLock("media serving policy"), mediaStore, blobs, time.Minute, func(err error) {
		log.Printf("media serving policy backfill: %v", err)
	})
	// Video frames (MEDIA_FRAME_ADDR, docs/media-lifecycle.md): an Event
	// video with no uploaded poster gets a frame of itself, taken by the
	// frame service (ffmpeg, its own container) from a presigned GET of the
	// video. It needs R2; unset, videos without an uploaded poster have
	// none.
	frameAddr, err := media.FrameAddrFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	if r2, ok := publicBlobs.(*media.R2); ok && frameAddr != "" {
		frameClient, err := mediaframe.NewClient(frameAddr)
		if err != nil {
			obslog.Fatal(err)
		}
		frameWorker, err := media.NewFrameWorker(media.FrameWorkerConfig{
			Store: mediaStore, Storage: r2, Frames: frameClient, Catalogue: mediaPurposes, DecodeBudget: decodeBudget,
		})
		if err != nil {
			obslog.Fatal(err)
		}
		worker("media frames", frameWorker.Run(workers, log.Printf))
		log.Printf("media frames: on (frame service at %s)", frameAddr)
	} else if frameAddr != "" {
		log.Printf("media frames: off (no R2 configured); videos without an uploaded poster have none")
	} else {
		log.Printf("media frames: off (%s is not set); videos without an uploaded poster have none", media.FrameAddrEnv)
	}
	rerunImageSizes := media.MaintainImageSizeBackfill(workers, backfillLock("media image sizes"), mediaStore, blobs, mediaPurposes, decodeBudget, time.Minute, func(err error) {
		log.Printf("media image size backfill: %v", err)
	})
	certificate.MaintainAssetServingPolicyBackfill(workers, backfillLock("certificate asset serving policy"), certs, blobs, time.Minute, func(err error) {
		log.Printf("certificate template asset serving policy backfill: %v", err)
	})
	// Legacy Media core attaches get the purpose of their use (media redesign
	// ticket 08). Only the purpose changes; the blobs stay where they are.
	// The size backfill may have finished its pass before a Media got its
	// purpose, so each pass that assigns one runs it again.
	media.MaintainLegacyPurposeBackfill(workers, backfillLock("media legacy purposes"), mediaStore, mediaPurposes, time.Minute, rerunImageSizes, func(report media.LegacyPurposeReport) {
		log.Printf("media legacy purpose backfill: assigned %d, kept legacy %d (their purpose would be private) and %d (mixed uses), skipped %d, failed %d",
			report.Assigned, report.KeptPrivate, report.KeptMixed, report.Skipped, report.Failed)
	}, func(err error) {
		log.Printf("media legacy purpose backfill: %v", err)
	})
	// The access log of private Media is kept a year (decision G2), three
	// with the retention sweep in apply mode, which empties an open's
	// address after one (ADR-0062). It runs with the flag off too: rows
	// written while it was on still age out.
	media.MaintainReadLinkRetention(workers, mediaStore, time.Hour, retention.ReadLinkWindow(retentionConfig.Mode), func(err error) {
		log.Printf("media read link retention: %v", err)
	})

	dir := identity.Directory(identity.NewMemory())
	// The person card's account side (docs/user-accounts.md): Keycloak when
	// it is configured, in memory otherwise.
	var accountDir identity.AccountDirectory = identity.NewMemoryAccounts()
	// Reads the editable sites' roles; Keycloak only.
	var siteRoles editablesites.RoleReader
	// Reads the apps launcher's rules (docs/shell.md); Keycloak only.
	var shellDir shell.Directory
	// Reads whether a Group holds a realm-management role (core changes no
	// membership there, docs/team-delegation.md "Role rules"); Keycloak only.
	var adminGroups identity.KeycloakAdminGroups
	// Keycloak's account list, which the user sync pages through; Keycloak
	// only.
	var userSyncDir usersync.Directory
	// Reads the accounts whose changes are told
	// (docs/account-security-notices.md); Keycloak only.
	var securityDir securitynotice.Directory
	keycloakConfigured := strings.TrimSpace(os.Getenv("KEYCLOAK_URL")) != ""
	if keycloakConfigured {
		keycloakConfig, missing, err := keycloakFromEnv(os.Getenv)
		if len(missing) > 0 {
			obslog.Fatalf("%s required with KEYCLOAK_URL", strings.Join(missing, ", "))
		}
		if err != nil {
			obslog.Fatal(err)
		}
		if keycloakConfig.AdminURL != "" {
			log.Printf("keycloak admin REST: KEYCLOAK_ADMIN_URL %s (tokens are still verified against KEYCLOAK_URL's issuer)", keycloakConfig.AdminURL)
		}
		keycloakDirectory := identity.NewKeycloak(keycloakConfig)
		// Read-only: core holds no manage-clients; Keycloak's operator script creates the roles.
		roleContext, cancelRoleCheck := context.WithTimeout(signals, 15*time.Second)
		missingRoles, err := keycloakDirectory.MissingClientRoles(roleContext, os.Getenv("KEYCLOAK_CLIENT_ID"), identity.CertificateClientRoles)
		cancelRoleCheck()
		if warning := identity.CertificateRolesWarning(os.Getenv("KEYCLOAK_CLIENT_ID"), missingRoles, err); warning != "" {
			log.Print(warning)
		}
		// The roles live on the client tokens carry them for
		// (resource_access.core), whichever client core signs in as.
		roleContext, cancelRoleCheck = context.WithTimeout(signals, 15*time.Second)
		missingRoles, err = keycloakDirectory.MissingClientRoles(roleContext, authn.ResourceAudience, authz.PermissionRoles())
		cancelRoleCheck()
		if warning := identity.PermissionRolesWarning(authn.ResourceAudience, roleMode, missingRoles, err); warning != "" {
			log.Print(warning)
		}
		// Each Privileged root looked up by its path: found (with its id)
		// and missing in one line. It does not stop core.
		rootContext, cancelRootCheck := context.WithTimeout(signals, 15*time.Second)
		log.Print(identity.PrivilegedRootsLine(rootContext, keycloakDirectory, privilegedRoots))
		cancelRootCheck()
		dir = keycloakDirectory
		accountDir = keycloakDirectory
		siteRoles = keycloakDirectory
		shellDir = keycloakDirectory
		adminGroups = keycloakDirectory
		userSyncDir = keycloakDirectory
		securityDir = keycloakDirectory
	}
	// The organizer outside the panel names a Team "WEBLAB · Web
	// Geliştirme": the Teams' Turkish names, read from
	// the Groups at most every DefaultNamesTTL, the codes while unreadable.
	organizer.UseNames(organizer.NewNames(identity.TurkishTeamNames(dir), organizer.DefaultNamesTTL, func(err error) {
		log.Printf("organizer: team names: %v", err)
	}))
	// Whether a person may be given a client role directly
	// (docs/team-delegation.md "Role rules"): off unless set. A value core
	// cannot read stops startup.
	directUserRoles, err := identity.DirectUserRolesFromEnv()
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("direct user roles: %s (%s)", map[bool]string{false: "off", true: "on"}[directUserRoles], identity.DirectUserRolesEnv)
	// Whether a member without users:read may find Forms' seat holders
	// (GET /v1/users?role=skyforms:access, docs/team-delegation.md "Forms'
	// people picker"): on unless set off. A value core cannot read stops
	// startup.
	memberSeatSearch, err := identity.MemberSeatSearchFromEnv()
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("members' seat search: %s (%s)", map[bool]string{false: "off", true: "on"}[memberSeatSearch], identity.MemberSeatSearchEnv)
	if privateMedia != nil {
		// A reviewer who never signed in to core gets their row from
		// Keycloak when a product asks for a read link for them.
		privateMedia.Subjects = readlinksubject.New(dir, users)
	}
	// A Group overage token (ADR-0059) carries a marker instead of the
	// person's Groups; core reads them from Keycloak with its own service
	// account and keeps them a minute.
	overageGroups := identity.NewOverageGroups(dir, identity.OverageOptions{})
	// A Group write through one core process reaches the others' caches
	// through Postgres NOTIFY; each process listens on a connection of its
	// own (horizontal-scale ticket 26).
	groupCache := identity.NewSharedGroupCache(overageGroups, pool, identity.ListenConnect(pool),
		identity.SharedGroupCacheOptions{Logf: log.Printf})
	worker("group cache invalidation", groupCache.Run(workers))
	// Where Owner teams sit: with team delegation on, a Leader of a Team
	// above an Event's Owner team leads it too (ADR-0065 decision 2,
	// ekip-yetkileri ticket 12). The realm's Groups are kept a minute.
	teamTree := identity.NewTeamTree(dir, identity.TeamTreeOptions{Logf: log.Printf})
	publicResults, err := publicCompetitions(os.Getenv, competitions)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("public competition results: %s (PUBLIC_COMPETITIONS)", onOffWord(publicResults != nil))
	problemReports, err := onOff(os.Getenv, "PROBLEM_REPORTS")
	if err != nil {
		obslog.Fatal(err)
	}
	teamNotices, err := onOff(os.Getenv, "PROBLEM_REPORT_TEAM_NOTICES")
	if err != nil {
		obslog.Fatal(err)
	}
	reportApps, err := identity.LoadProblemReportApps(dir)
	if err != nil {
		obslog.Fatal(err)
	}
	if !problemReports {
		reportApps = nil
	}
	reportImages, err := problemReportImagesFromEnv(os.Getenv, problemReports, log.Printf)
	if err != nil {
		obslog.Fatal(err)
	}
	// Off, nobody uploads a screenshot and its purpose reads as unknown.
	authzPolicy.ProblemReportImages = reportImages
	// The same Groups carry the Teams' own settings (team_competition_manage).
	az := authz.NewAuthorizer(authzPolicy, authz.WithRoleMetrics(authzRoleMetrics), authz.WithTeamTree(teamTree),
		authz.WithTeamSettings(teamTree))
	// The capabilities route's editableSites: the configured Site clients
	// a person holds cms:access on, read with core's own service account: a
	// hint for the admin panel. The same answer is a CMS image's upload rule
	// (cmsImageUploaders).
	cmsSites, err := editablesites.SitesFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	var editableSites *editablesites.Sites
	switch {
	case len(cmsSites) > 0 && siteRoles == nil:
		log.Printf("%s names %d sites but Keycloak is not configured: editableSites is empty for everyone", editablesites.Env, len(cmsSites))
	case len(cmsSites) > 0:
		editableSites = editablesites.New(cmsSites, siteRoles, editablesites.Options{})
		log.Printf("editable sites: %d sites from %s", len(cmsSites), editablesites.Env)
	}
	parse := func(string) (authn.Identity, error) {
		return authn.Identity{}, authn.ErrInvalidToken
	}
	parseSelfDelete := func(string, string) (authn.Identity, error) {
		return authn.Identity{}, authn.ErrInvalidToken
	}
	parseSelfDeleteSudo := func(context.Context, string, string) (authn.Identity, error) {
		return authn.Identity{}, authn.ErrInvalidToken
	}
	// Nil until the sudo path is configured: without it there is no replay.
	var parseSelfDeleteBearer func(string) (authn.Identity, error)
	base, realm := keycloakRealmFromEnv(os.Getenv)
	jwksURL, issuer := tokenVerificationFromEnv(os.Getenv)
	if jwksURL != "" && issuer == "" {
		obslog.Fatal("cannot derive JWT issuer; set KEYCLOAK_URL and KEYCLOAK_REALM")
	}
	if jwksURL != "" && issuer != "" {
		v := authn.NewJWKS(jwksURL)
		parse = func(token string) (authn.Identity, error) {
			return authn.ParseAndVerify(token, v.Verify, issuer, authn.ResourceAudience)
		}
		parseSelfDelete = func(accessToken, idToken string) (authn.Identity, error) {
			return authn.ParseSelfDeleteContext(accessToken, idToken, v.Verify, issuer, "account-center", time.Now().UTC(), 5*time.Minute)
		}
		if introspection, ok := sudoIntrospection(os.Getenv, issuer); ok {
			if introspection.ClientID != authn.ResourceAudience {
				log.Printf("account self-delete sudo proof: KEYCLOAK_CLIENT_ID is not %q, so Keycloak will report every sudo token inactive", authn.ResourceAudience)
			}
			parseSelfDeleteSudo = func(ctx context.Context, accessToken, sudoToken string) (authn.Identity, error) {
				ident, err := authn.ParseSelfDeleteSudoContext(ctx, accessToken, sudoToken, v.Verify, introspection, issuer, "account-center", time.Now().UTC())
				if errors.Is(err, authn.ErrIntrospectionUnavailable) {
					// The error names the endpoint and the failure, never a token.
					log.Printf("account self-delete sudo proof: %v", err)
				}
				return ident, err
			}
			// A retry of a key Core already accepted is answered from the
			// stored request with the bearer verified locally: the deletion
			// closes the session the sudo proof is bound to.
			parseSelfDeleteBearer = func(accessToken string) (authn.Identity, error) {
				return authn.ParseSelfDeleteBearer(accessToken, v.Verify, issuer, "account-center", time.Now().UTC())
			}
		} else {
			log.Print("account self-delete sudo proof disabled: KEYCLOAK_CLIENT_ID and KEYCLOAK_CLIENT_SECRET are required")
		}
	}

	gateConfig, err := accessgate.ConfigFromEnv(os.Getenv, issuer)
	if err != nil {
		obslog.Fatal(err)
	}
	var gate *accessgate.RedisGate
	var gateClose []closing
	var accessProjector *account.AccessProjector
	accessMetrics := accessgate.NewMetrics()
	if gateConfig.Mode == accessgate.ModeEnforce {
		redisClient, err := accessgate.NewRedisClient(gateConfig)
		if err != nil {
			obslog.Fatal(err)
		}
		defer redisClient.Close()
		gateClose = []closing{{name: "the access gate's Redis client", close: func() { _ = redisClient.Close() }}}
		gate = accessgate.NewRedisGate(
			redisClient, gateConfig.OperationTimeout, gateConfig.RequiredReplicas, gateConfig.WaitTimeout, accessMetrics,
		)
		accessProjector = account.NewAccessProjector(users, gate, nil)
		reconciler := account.NewAccessReconciler(users, gate, nil)
		bootstrapContext, cancelBootstrap := context.WithTimeout(signals, 30*time.Second)
		if err := reconciler.RunOnce(bootstrapContext); err != nil {
			cancelBootstrap()
			if signals.Err() != nil {
				// Stopped while starting: nothing was served yet. The
				// workers already run; they stop before the deferred
				// closes take the pools.
				log.Print("account access: stop signal during the startup reconciliation; exiting")
				stopWorkers()
				waitStopped(workersStopped, time.Now().Add(shutdownTimeout), log.Printf)
				return
			}
			obslog.Fatal(err)
		}
		cancelBootstrap()
		account.MaintainAccessProjection(workers, accessProjector, reconciler, time.Minute, func(err error) {
			log.Printf("account access projection: %v", err)
		})
	}

	// Contact consents (ADR-0062, docs/contact-consents.md). Without
	// CONTACT_CONSENT_KEY none is recorded and their routes answer 503; the
	// erasure step still deletes a person's rows by account and address.
	consentConfig, err := consent.ConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	consents := consent.NewService(pool, consentConfig, nil)
	if keycloakConfigured {
		// A person's own list and withdrawal cover every address Keycloak
		// holds for them (Personal e-mail included), as erasure reads them
		// but without erasure's limit of three.
		consents.SetAddresses(account.NewPersonAddresses(identity.NewAccountIdentity(dir), users))
		// A withdrawal by address (a mail's link) also reaches the member
		// whose Personal e-mail it is: one grant per person.
		if holders, ok := dir.(consent.PersonalEmailHolders); ok {
			consents.SetPersonalEmailHolders(holders)
		}
	}
	// The public team rosters show every member unless they object
	// (team_page_objection); a Board member who objects keeps their name on
	// the Board's own roster (docs/team-page-consent.md).
	// TEAM_PAGE_CONSENT_GRACE_UNTIL is no longer read here.
	log.Printf("team pages: every member is listed unless they turned it off in Account Center")
	if consentConfig.Enabled {
		log.Printf("contact consents: on (links at %s, service clients %v, verified-address clients %v)",
			consentConfig.LinkOrigin, consentConfig.ServiceSources, consentConfig.VerifiedClients)
	} else {
		log.Printf("contact consents: off (%s is not set); none is recorded", consent.KeyEnv)
	}

	// Communication preferences (ADR 0067, docs/communication-preferences.md).
	// Without a link key version their routes answer 503; the erasure step
	// still deletes a person's rows, and the deleted teams' rows are still
	// removed once a day.
	communicationPreferenceConfig, err := commpref.ConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	communicationPreferenceStore := commpref.NewPostgresStore(pool)
	communicationPreferences := commpref.NewService(communicationPreferenceConfig, communicationPreferenceStore, dir, privilegedRoots)
	// Open and click tracking (docs/communication-preferences.md,
	// "Tracking"): the operator's mode. It needs no
	// COMMUNICATION_PREFERENCE_KEY. Since B9 nobody withdraws: the worker
	// that told SkyNotify of withdrawals is not started, and
	// COMMUNICATION_TRACKING_WITHDRAWAL_URL is not read.
	trackingMode, err := commpref.TrackingModeFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	communicationPreferences.SetTrackingMode(trackingMode)
	if err := setPhonePreferences(os.Getenv, communicationPreferences); err != nil {
		obslog.Fatal(err)
	}
	log.Printf("phone notification preferences: %s (%s)", onOffWord(communicationPreferences.Phone()), commpref.PhoneEnv)
	log.Print(commpref.TrackingStartupLine(trackingMode))
	// App preferences (ADR 0081, docs/app-preferences.md). Without a client
	// map their routes are not served; the erasure step still deletes a
	// person's rows.
	appPreferenceConfig, err := apppref.ConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	appPreferences := apppref.NewService(appPreferenceConfig, apppref.NewPostgresStore(pool))
	// The daily deleted people cleanup takes their App preferences too.
	communicationPreferences.AlsoRemoveDeletedPeopleFrom(appPreferences)
	log.Printf("app preferences: %s", appPreferenceConfig)
	if communicationPreferenceConfig.Enabled {
		log.Printf("communication preferences: on (links at %s, key versions %v, current %d)",
			communicationPreferenceConfig.LinkOrigin, communicationPreferenceConfig.KeyVersions(), communicationPreferenceConfig.CurrentKeyVersion())
	} else {
		log.Printf("communication preferences: off (neither %s nor %s<n> is set)", commpref.KeyEnv, commpref.KeyVersionEnvPrefix)
	}
	// The News audience (docs/news-audience.md): SkyNotify's service account
	// asks who a send goes to. Off with the preferences (every recipient
	// gets a signed link); private visibilities only with
	// NEWS_AUDIENCE_PRIVATE_VISIBILITY=on (ADR 0067 karar 3, second step).
	privateVisibility, err := commpref.PrivateVisibilityFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	var newsAudience *commpref.Audience
	if audienceDirectory, ok := dir.(commpref.AudienceDirectory); ok {
		newsAudience = commpref.NewAudience(communicationPreferences, audienceDirectory, users, privateVisibility)
	}
	for _, line := range commpref.AudienceStartupLines(newsAudience.Enabled(), privateVisibility) {
		log.Print(line)
	}
	// The recipient question (ADR 0072 karar 3, docs/news-audience.md
	// "Recipients"): SkyNotify asks, for the recipients a sender chose, which
	// are a person and whether the mail may go to each. The verified
	// addresses are read from Keycloak in bulk on demand, never per address.
	ytuIdentityProvider, err := commpref.YTUIdentityProviderFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	var recipients *commpref.Recipients
	if directory, ok := dir.(interface {
		commpref.AddressDirectory
		commpref.AudienceDirectory
	}); ok {
		recipients = commpref.NewRecipients(communicationPreferences, directory, directory, users, ytuIdentityProvider)
	}
	recipientsState := "off"
	if recipients.Enabled() {
		recipientsState = "on"
	}
	log.Printf("recipient question: %s (YTÜ identity provider %s)", recipientsState, ytuIdentityProvider)
	// The membership year's members in both (docs/news-audience.md "The
	// year's members").
	memberships := membership.NewPostgresStore(pool, nil)
	if authzPolicy.ClubMembership {
		newsAudience.SetYearMembership(memberships)
		recipients.SetYearMembership(memberships)
		newsAudience.SetRecipients(recipients)
	}
	log.Printf("membership year in the audience and the recipient question: %s (%s)", onOffWord(authzPolicy.ClubMembership), membership.ModeEnv)
	// Guest Tickets and certificates linked to the account their address is
	// (docs/guest-account-links.md): a new guest Ticket is written linked,
	// the user sync's pass links what the accounts' addresses now name. One
	// switch in the database, off until `core-backend guest-account-link
	// -apply`. Without Keycloak nothing is linked.
	guestLinks := guestlink.NewPostgres(pool)
	var guestOwners ticket.GuestOwners
	var guestLinker *guestlink.Linker
	if recipients != nil {
		guestOwners = guestlink.NewResolver(guestLinks, recipients, log.Printf)
		guestLinker = guestlink.NewLinker(guestLinks, recipients, log.Printf)
		if authzPolicy.ClubMembership {
			guestLinker.SetMemberships(memberships)
		}
		log.Print("guest account links: ready (the switch is in the database)")
	} else {
		log.Print("guest account links: off (no Keycloak)")
	}
	if keycloakConfigured {
		worker("communication preference cleanup", commpref.MaintainCleanup(workers, communicationPreferences, commpref.CleanupInterval, func(what string, removed int64, err error) {
			if err != nil {
				log.Printf("communication preferences: %s cleanup: %v", what, err)
				return
			}
			log.Printf("communication preferences: removed %d rows of %s", removed, what)
		}))
	}

	// SkyPass in Google Wallet (SKYPASS_GOOGLE_WALLET_*,
	// docs/skypass-google-wallet.md). Off unless enabled: the link routes
	// answer 503 and the door reads no Wallet code. Erasure withdraws a
	// person's passes either way, and fails while one is left that it
	// cannot withdraw.
	walletConfig, err := skypass.GoogleWalletConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	var walletAPI skypass.GoogleWalletAPI
	if walletConfig.Enabled {
		walletAPI = googlewallet.NewClient(walletConfig.Account, googlewallet.Options{})
		log.Printf("skypass google wallet: on (class %s, service account %s)", walletConfig.ClassID(), walletConfig.Account.ClientEmail)
	} else {
		log.Printf("skypass google wallet: off (%s is not true)", skypass.GoogleWalletEnabledEnv)
	}
	wallet := skypass.NewWallet(walletConfig, walletAPI, skypass.NewPostgresWalletStore(pool), users, skypass.WalletOptions{Logf: log.Printf})

	passKey, err := loadSkyPassKey(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	// SkyPass in Apple Wallet (SKYPASS_APPLE_WALLET_*,
	// docs/skypass-apple-wallet.md). Off unless enabled: its routes answer
	// 503 and the door reads no Apple Wallet code. Erasure ends a person's
	// pass either way.
	appleWalletConfig, err := skypass.AppleWalletConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	if appleWalletConfig.Enabled {
		log.Printf("skypass apple wallet: on (%s, certificates valid until %s)", appleWalletConfig.PassTypeID, appleWalletConfig.Credentials.ValidUntil().UTC().Format(time.DateOnly))
		if !appleWalletConfig.Credentials.ValidAt(time.Now()) {
			log.Print("WARNING: skypass apple wallet: the certificates are not valid now; no new pass is issued, the passes already on phones still open the door")
		}
	} else {
		log.Printf("skypass apple wallet: off (%s is not true)", skypass.AppleWalletEnabledEnv)
	}
	appleWallet := skypass.NewAppleWallet(appleWalletConfig, passKey, skypass.NewPostgresAppleWalletStore(pool), users, skypass.AppleWalletOptions{Logf: log.Printf})

	workerEnabled, erasureConfig, err := accountErasureStartup(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	if err := validateAccountErasureGate(workerEnabled, gateConfig.Mode); err != nil {
		obslog.Fatal(err)
	}
	selfDeletionConfig, err := accountSelfDeletionConfig(os.Getenv, workerEnabled)
	if err != nil {
		obslog.Fatal(err)
	}
	selfDeletion, err := account.NewSelfDeletion(users, accessProjector, selfDeletionConfig)
	if err != nil {
		obslog.Fatal(err)
	}
	var erasureGauges *account.ErasureGauges
	if workerEnabled {
		// The watchdog counts open, overdue (ACCOUNT_ERASURE_ALERT_AFTER) and
		// manual-intervention requests every five minutes for /v1/metrics and
		// writes one account_erasure_attention line per request that needs a
		// person. Every replica counts; the one with the lock writes.
		erasureGauges = account.NewErasureGauges()
		account.MaintainWatchdog(workers, account.NewWatchdog(users, erasureGauges, account.WatchdogConfig{
			AlertAfter:    erasureConfig.AlertAfter,
			AttentionLock: sessionlock.New(pool, "core-backend account erasure attention"),
		}), account.DefaultWatchdogInterval, func(err error) {
			log.Printf("account erasure watchdog: %v", err)
		})
		log.Printf("account erasure watchdog: alert after %s; periodic destruction interval %s",
			erasureConfig.AlertAfter, erasureConfig.PeriodicDestructionInterval)
		accountIdentity := identity.NewAccountIdentity(dir)
		// SkyNotify, CMS and Forms each get the Erasure command after logout and
		// before core is anonymized (ADR-0051): one client per registry entry,
		// each with its own core-erasure token for its own erase scope. The
		// secret source is handed on as it is and read for every token
		// request. The addresses are read afresh on every pass from Keycloak
		// and core's row, and kept nowhere.
		serviceErasure := account.NewServiceErasure(erasureConfig,
			base+"/realms/"+realm+"/protocol/openid-connect/token",
			account.NewErasureAddresses(accountIdentity, users))
		// The person is told their request was received and that it
		// completed, through SkyNotify with no record kept of it
		// (ACCOUNT_DELETION_NOTICES, off unless on). Core's own client:
		// the worker requires its credentials.
		deletionNotices, err := accountDeletionNotices(os.LookupEnv, users,
			newSkyNotify(base, realm, os.Getenv("KEYCLOAK_CLIENT_ID"), os.Getenv("KEYCLOAK_CLIENT_SECRET"), os.Getenv("SKYNOTIFY_URL"), skyNotifyTimeout))
		if err != nil {
			obslog.Fatal(err)
		}
		log.Printf("account deletion notices: %s", deletionNotices)
		worker("account erasure worker", account.Maintain(
			workers,
			account.NewWorker(users, accountIdentity, account.WorkerConfig{
				Lease:                    5 * time.Minute,
				RetryDelay:               30 * time.Second,
				MaxAttempts:              8,
				StepTimeout:              20 * time.Second,
				DeferredRetryHorizon:     uploadStagingConfig.Grace + 24*time.Hour,
				AccessBlocker:            gate,
				Services:                 serviceErasure,
				ContactConsents:          consents,
				SkyPassWallet:            skypass.WalletEraser{Apple: appleWallet, Google: wallet},
				CommunicationPreferences: communicationPreferences,
				AppPreferences:           appPreferences,
				Anonymized:               publicResults.Forget,
				Notices:                  deletionNotices,
			}, media.NewImmediateBlobEraser(mediaStore, blobs)),
			2*time.Second,
			func(err error) { log.Printf("account erasure worker: %v", err) },
		))
	} else {
		log.Print("account erasure worker disabled: ACCOUNT_ERASURE_WORKER_ENABLED is not true")
	}

	// The screen shows a News switch as SkyNotify applies it: off while the
	// person closed their address from a mail's link and did not turn it on since.
	if closures := newAddressClosures(os.Getenv, base, realm); closures != nil {
		communicationPreferences.SetAddressClosures(accountDir, closures, ytuIdentityProvider, log.Printf)
	}

	var welcomeMailer usersync.Mailer
	var sky *mail.SkyNotify
	if base != "" && realm != "" && os.Getenv("KEYCLOAK_CLIENT_ID") != "" && os.Getenv("KEYCLOAK_CLIENT_SECRET") != "" {
		sky = newSkyNotify(base, realm, os.Getenv("KEYCLOAK_CLIENT_ID"), os.Getenv("KEYCLOAK_CLIENT_SECRET"), os.Getenv("SKYNOTIFY_URL"), skyNotifyTimeout)
		followPreferences(sky, communicationPreferences)
		sky.TemplateKey = templateKey(os.LookupEnv, "SKYNOTIFY_WELCOME_TEMPLATE_KEY", mail.DefaultWelcomeTemplateKey)
		sky.CertificateTemplateKey = templateKey(os.LookupEnv, "SKYNOTIFY_CERTIFICATE_TEMPLATE_KEY", mail.DefaultCertificateTemplateKey)
		sky.AwardCertificateTemplateKey = templateKey(os.LookupEnv, "SKYNOTIFY_AWARD_CERTIFICATE_TEMPLATE_KEY", mail.DefaultAwardCertificateTemplateKey)
		// The publisher's mail when an Event's attendance closes by itself
		// (docs/certificate-rule.md); an empty key turns it off.
		sky.CertificateAutoFinalizedTemplateKey = templateKey(os.LookupEnv, "SKYNOTIFY_CERTIFICATE_AUTO_FINALIZED_TEMPLATE_KEY", mail.DefaultCertificateAutoFinalizedTemplateKey)
		membershipTemplateKeys(sky, os.LookupEnv)
		if raw := os.Getenv("SKYNOTIFY_WELCOME_TEMPLATE_ID"); raw != "" {
			tid, err := uuid.Parse(raw)
			if err != nil {
				obslog.Fatal("SKYNOTIFY_WELCOME_TEMPLATE_ID must be a UUID")
			}
			sky.TemplateID = tid
		}
		if raw := os.Getenv("SKYNOTIFY_CERTIFICATE_TEMPLATE_ID"); raw != "" {
			tid, err := uuid.Parse(raw)
			if err != nil {
				obslog.Fatal("SKYNOTIFY_CERTIFICATE_TEMPLATE_ID must be a UUID")
			}
			sky.CertificateTemplateID = tid
		}
		// Said once, at startup: a kind with neither a key nor an id drops every
		// mail of that kind, and the send path stays silent by design.
		sky.WarnUnconfiguredTemplates()
		consents.SetMailer(sky)
		if sky.WelcomeConfigured() {
			welcomeMailer = sky
		}
	}

	// The account security notices (docs/account-security-notices.md): a
	// person is told that their password, a passkey, an authenticator app or
	// an e-mail address changed, whoever changed it. Off unless
	// SECURITY_NOTIFICATION is on. Four places queue them: Keycloak's
	// credential events, the user sync's comparison of the e-mail addresses,
	// the person card's administrator writes and the console audit.
	securityNotification, err := securityNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	securityNotices, tellSecurity := prepareSecurityNotices(securityNotification, pool, securityDir, sky, log.Printf)

	// The user sync (docs/user-sync.md): every few minutes it pages through
	// Keycloak's accounts, opens the core row and Sky number of anyone core
	// has none for, fills a row's blank e-mail and names from Keycloak, and
	// sends the Welcome mail once to accounts created since
	// WELCOME_MAIL_SINCE. It is the only sender of the Welcome mail; a first
	// request (JIT) and an admin's new user wake it. One pass at a time across
	// replicas (a database advisory lock).
	userSyncConfig, err := usersync.ConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	var userSync httpx.UserSync
	switch {
	case userSyncDir == nil:
		log.Print("user sync: off (no Keycloak); no Welcome mail is sent")
	case !userSyncConfig.Enabled:
		log.Printf("user sync: %s; no Welcome mail is sent", userSyncConfig)
	default:
		syncWorker := usersync.New(userSyncDir, user.NewService(users, dir), usersync.NewPostgres(pool), welcomeMailer, userSyncConfig, log.Printf)
		if guestLinker != nil {
			syncWorker.SetGuestLinker(guestLinker)
		}
		if tellSecurity {
			syncWorker.SetAddressNotices(securityNotices)
		}
		worker("user sync", syncWorker.Run(workers))
		userSync = syncWorker
		if welcomeMailer == nil {
			log.Printf("user sync: %s; Welcome mail off (no SkyNotify welcome template)", userSyncConfig)
		} else {
			log.Printf("user sync: %s", userSyncConfig)
		}
	}
	if tellSecurity && userSync == nil {
		log.Print("account security notices: people's own e-mail changes are not told, the user sync is off")
	}

	// Membership mail (docs/team-membership-mail.md): a person added to a
	// Group or removed from one through the membership routes is told by
	// mail, worded by the Group's kind (team, Privileged, other). The change
	// is queued in the database and sent by a worker, so SkyNotify being down
	// delays the mail, never the change.
	// The privilege notice (docs/privilege-change-mail.md) rides the same
	// worker: a role mapping changed tells ADMIN, a Privileged Group's
	// membership changed tells ADMIN and that root's members.
	// MEMBERSHIP_NOTIFICATION sends the membership mail, the privilege notice
	// and the management term mails (below) to the inbox too.
	membershipNotification, err := membershipNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	teamMembership, groupRolesNotice, teamMembershipMetrics, teamMembershipStopped := startTeamMembershipMail(
		workers, membershipNotification, teammail.NewPostgresQueue(pool), teammail.NewPostgresNoticeQueue(pool), sky, dir, users, privilegedRoots, log.Printf)
	worker("team membership mail", teamMembershipStopped)
	// A member's Event status mail as a Notification (inbox and e-mail).
	eventStatusNotification, err := eventStatusNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	worker("event status mail", startEventStatusMail(workers, eventStatusNotification, events, tickets, users, sky, log.Printf))
	// A member's feedback mail as a Notification (inbox and e-mail), ticket 13.
	feedbackNotification, err := feedbackNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	worker("feedback mail", startFeedbackMail(workers, feedbackNotification, feedbackInvites, tickets, users, events, sky, log.Printf))
	// The new Ticket's Notification (docs/ticket-created-notification.md):
	// SkyNotify tells the holder by inbox and e-mail.
	ticketNotificationOn, err := ticketCreatedNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	// The ticket page (docs/ticket-page.md): TICKET_PAGE_URL unset makes no
	// link; the public routes answer either way.
	ticketPageConfig, err := ticket.PageConfigFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	if ticketPageConfig.URL == "" {
		log.Printf("ticket page: no link (%s unset)", ticket.PageURLEnv)
	} else {
		log.Printf("ticket page: on, closes %s after the Event", ticketPageConfig.Grace)
	}
	// A published Event's new time or place (docs/event-updated-notification.md):
	// SkyNotify tells its Ticket holders by inbox and e-mail.
	eventUpdatedOn, err := eventUpdatedNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	// Its other details, when the editor says to tell (event.changed).
	eventChangedOn, err := eventChangedNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	worker("event updated notification", startEventUpdatedNotification(workers, eventUpdatedOn, eventChangedOn, events, eventupdatenotify.NewPostgresQueue(pool), tickets, users, sky, ticketPageConfig, log.Printf))
	// A person added to an Event's door staff (docs/door-staff-mail.md).
	doorStaffMail, err := doorStaffMailOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	worker("door staff mail", startDoorStaffMail(workers, doorStaffMail, events, doorstaffmail.NewPostgresQueue(pool), users, sky, strings.TrimSpace(os.Getenv("PANEL_URL")), log.Printf))
	// A team or person added to, or removed from, an Event's Co-organizers
	// (docs/co-organizers.md#mails).
	coOrganizerMail, err := coOrganizerMailOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	worker("co-organizer mail", startCoOrganizerMail(workers, coOrganizerMail, events, coorganizermail.NewPostgresQueue(pool), users,
		coorganizermail.DirectoryLeaders{Teams: teamTree, Directory: dir, LeaderSubgroups: authzPolicy.LeaderSubgroups},
		sky, strings.TrimSpace(os.Getenv("PANEL_URL")), log.Printf))

	var render certificate.Renderer
	if baseURL := gotenbergURL(); baseURL != "" {
		render = &certificate.Gotenberg{BaseURL: baseURL}
	}

	doorQR, err := doorQRGate(os.Getenv, passKey)
	if err != nil {
		obslog.Fatal(err)
	}
	doorQRLimits, err := handlers.DoorQRLimitsFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("guest check-in failures: %d per address, %d per address and e-mail a minute",
		doorQRLimits.GuestFailuresPerClient, doorQRLimits.GuestFailuresPerEmail)
	ticketQR, err := ticketQRSigner(os.Getenv, passKey)
	if err != nil {
		obslog.Fatal(err)
	}
	doorScans := &ticket.DoorScanMetrics{}
	// The Team audit record (docs/team-audit.md): Group writes, and the
	// ticket actions of the panel (docs/ticket-resend.md).
	teamAudit := teamaudit.NewPostgres(pool)
	ticketSvc := ticket.NewService(tickets, events, az, users, dir, doorQR, feedbackInvites, ticketQR, doorScans, ticketPageConfig, teamAudit, guestOwners)
	var ticketPDF ticketpage.Renderer
	if g, ok := render.(*certificate.Gotenberg); ok && g != nil {
		ticketPDF = g
	}
	ticketPage := ticketpage.New(tickets, events, users, ticketQR, ticketPDF,
		&ticketpage.MediaImages{Media: mediaStore, Blobs: blobs},
		ticketpage.Config{Page: ticketPageConfig, APIOrigin: os.Getenv("PUBLIC_API_ORIGIN")})
	ticketPage.Entries = tickets
	// The image of the PDF ticket's band (docs/ticket-image.md).
	ticketImages := &ticketimage.Service{Store: &ticketimage.PostgresStore{Pool: pool}, Events: events, Authz: az,
		Linker: media.NewLinker(mediaStore), Media: mediaStore, Address: media.ConfiguredAddresses().Object}
	ticketPage.TicketImages = ticketImages.Store
	ticketPage.Authz = az
	// The Ticket's PDF with its mail (TICKET_PDF_ATTACHMENT): the ticket
	// page's PDF, drawn by the worker just before each send.
	ticketPDFAttachment, err := ticketPDFAttachmentOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	var ticketMailPDF ticketnotify.PDFs
	switch {
	case ticketPDFAttachment && ticketPDF == nil:
		log.Printf("ticket notification: PDF attachment off (TICKET_PDF_ATTACHMENT is on but there is no Gotenberg)")
	case ticketPDFAttachment:
		ticketMailPDF = ticketPage
	}
	// The waiting list's mails (docs/event-capacity.md), on the same queue.
	ticketStatusMail, err := ticketStatusMailOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	worker("ticket notification", startTicketCreatedNotification(workers, ticketNotificationOn, ticketStatusMail, tickets, ticketnotify.NewPostgresQueue(pool), events, users, sky,
		ticketPageConfig, os.Getenv("PUBLIC_API_ORIGIN"), ticketMailPDF, log.Printf))
	// The reminder the day before an Event (docs/event-reminder.md):
	// SkyNotify tells its Ticket holders by inbox and e-mail.
	eventReminder, err := eventReminderFromEnv(os.Getenv, os.LookupEnv)
	if err != nil {
		obslog.Fatal(err)
	}
	worker("event reminder", startEventReminder(workers, eventReminder, eventreminder.NewPostgresQueue(pool), events, tickets, users, sky,
		ticketPageConfig, os.Getenv("PUBLIC_API_ORIGIN"), log.Printf))
	// The door's mails (docs/attendance-mail.md): "hoş geldin" on the day's
	// first entry, "katılımın alındı" on each Session Check-in, "günün
	// özeti" once the day's last Session is over.
	attendanceMail, err := attendanceMailFromEnv(os.Getenv, os.LookupEnv)
	if err != nil {
		obslog.Fatal(err)
	}
	worker("attendance mail", startAttendanceMail(workers, attendanceMail, tickets, attendancemail.NewPostgresQueue(pool), events, users, sky, log.Printf))
	var eventMapMetrics interface{ Prometheus() string }
	mapRegions := mapregion.NewPostgresStore(pool)
	if mapWorker := startEventMaps(workers, worker, render, publicBlobs, mediaStore, mediaPurposes, decodeBudget, mapRegions); mapWorker != nil {
		eventMapMetrics = mapWorker
	}
	// The certificate's PDF with its queued mail (CERTIFICATE_PDF_ATTACHMENT):
	// read from storage just before each send.
	certificatePDFAttachment, err := certificatePDFAttachmentOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	if certificatePDFAttachment {
		log.Printf("certificate mail: PDF attachment on")
	} else {
		log.Printf("certificate mail: PDF attachment off (CERTIFICATE_PDF_ATTACHMENT is not on)")
	}
	// An account's certificate mail as a Notification (inbox and e-mail).
	certificateNotification, err := certificateNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	if certificateNotification {
		log.Printf("certificate mail: an account's goes as a Notification")
	}
	// An Award certificate's mail (docs/award-certificates.md).
	awardCertificateNotification, err := awardCertificateNotificationOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	if awardCertificateNotification {
		log.Printf("award certificate mail: on")
	} else {
		log.Printf("award certificate mail: off, it waits in the queue (AWARD_CERTIFICATE_NOTIFICATION is not on)")
	}
	// pdf-tools (PDF_TOOLS_URL, pdf-tools/README.md): places a PDF
	// background with a placement and reads and previews PDF assets. Unset,
	// those answer 503 pdf_tools_unavailable and the rest works as before.
	pdfTools := certificate.NewPDFTools(os.Getenv("PDF_TOOLS_URL"))
	if pdfTools == nil {
		log.Printf("certificate pdf-tools: off (PDF_TOOLS_URL is not set)")
	} else {
		log.Printf("certificate pdf-tools: on")
	}
	// The News purposes' upload rule is the News service's answer
	// (docs/news-workflow.md "Media"); the service is made below.
	newsAuthors := &newsUploaders{}
	// A screenshot's uploader is checked in the directory on each upload
	// (docs/problem-reports.md "Screenshots"); the identity service is made
	// below. Off, the media service has neither source.
	screenshotPeople := &reportPeople{}
	var screenshotUploaders media.ProblemReportPeople
	var screenshotApps media.ProblemReportApps
	if reportImages {
		screenshotUploaders, screenshotApps = screenshotPeople, reportApps
	}
	mediaSvc := media.NewServiceWithOptions(mediaStore, blobs, az, cdnBase, media.ServiceOptions{
		UploadStagingGrace: uploadStagingConfig.Grace,
		Catalogue:          mediaPurposes,
		ImageAddressMode:   imageAddressMode,
		DecodeBudget:       decodeBudget,
		ServiceProducts:    serviceClients.Products(),
		Private:            privateMedia,
		Direct:             directUploads,
		Scans:              mediaScans,
		CoOrganizerSeats:   events,
		NewsAuthors:        newsAuthors,
		CMSEditors:         cmsImageUploaders(editableSites),
		// The switch itself, not read back from the authorizer; both
		// sources are nil while it is off.
		ProblemReportImages: reportImages,
		ProblemReportPeople: screenshotUploaders,
		ProblemReportApps:   screenshotApps,
		CompetitionMetric:   authzPolicy.CompetitionMetric,
	})
	certSvc := certificate.NewServiceWithOptions(certs, tickets, events, users, az, render, sky, certificate.Options{
		PublicAPIOrigin:  os.Getenv("PUBLIC_API_ORIGIN"),
		VerifyOrigin:     os.Getenv("PUBLIC_VERIFY_ORIGIN"),
		PublicPageOrigin: certificatePageOrigin(os.Getenv),
		Templates:        certs,
		Jobs:             certs,
		Artifacts:        blobs,
		Assets:           certificate.MediaAssets{Media: mediaStore, Blobs: blobs},
		PrivateArtifacts: privateArtifacts,
		Media:            media.NewLinker(mediaStore),
		MailPDF:          certificatePDFAttachment,
		MailNotification: certificateNotification,
		AwardMail:        awardCertificateNotification,
		PDFTools:         pdfTools,
		Uploads:          mediaSvc,
		OwnerTeams:       ownerteam.New(teamTree, authzPolicy),
	})
	worker("certificate issuance worker", certificate.MaintainIssuance(workers, certSvc, 2*time.Second, 10, func(err error) {
		log.Printf("certificate issuance worker: %v", err)
	}))
	// The certificate mail queue (docs/certificate-mail.md): SkyNotify gets
	// each issued certificate's mail under an Idempotency-Key, again with
	// backoff while it is unreachable.
	worker("certificate mail", certificate.MaintainMails(workers, certSvc, 5*time.Second, certificate.MailBatch, func(err error) {
		log.Printf("certificate mail worker: %v", err)
	}))
	// The Award certificates of a Competition follow its last published
	// result (docs/award-certificates.md).
	worker("award certificates", certificate.MaintainAwards(workers, certSvc, 15*time.Second, func(err error) {
		log.Printf("award certificates: %v", err)
	}))
	// Automatic attendance finalization (docs/certificate-rule.md): every
	// minute, the Events whose last live Session ended an hour ago close
	// their attendance and queue their certificates. One replica plans at a
	// time (an advisory lock).
	worker("certificate auto finalize", certificate.MaintainAutoFinalize(workers, certSvc, time.Minute, func(err error) {
		log.Printf("certificate auto finalize: %v", err)
	}))
	// The mail outbox (docs/mail-outbox.md): confirmations, automatic
	// finalization and report answers are queued in the transaction that
	// makes them owed and sent here under an Idempotency-Key.
	mailDeliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindConsentConfirmation: consents}
	if d, ok := certSvc.(mailoutbox.Deliverer); ok {
		mailDeliverers[mailoutbox.KindCertificateAutoFinalized] = d
	}
	registerSecurityNotices(securityNotices, mailDeliverers)
	recordNotices = prepareRecordNotices(recordNotices, pool, recordStores{links: guestLinks, audit: teamAudit, certificates: certs, competitors: competitors}, sky, dir, mailDeliverers, log.Printf)
	prepareCompetitionResultNotices(resultNotices, pool, competitions, sky, publicResultsSite(publicResults != nil, newsSurfaces), mailDeliverers, log.Printf)
	var membershipMailer handlers.ClubMembershipMails
	if prepareClubMembershipMails(membershipMails, pool, memberships, sky, registerURL, verifiedAddresses{recipients}, mailDeliverers, log.Printf) {
		membershipMailer = memberships
	}
	renewals := prepareClubMembershipRenewals(membershipRenewals, memberships, az, teamAudit, recipients, sky, mailDeliverers, log.Printf)
	reportStore := prepareProblemReports(reportApps != nil, pool, sky, reportApps.ProblemReportAppKeys(), mailDeliverers, log.Printf)
	// The worker itself starts once the identity service the team notices
	// read leaders with exists (below).
	certificateMetrics, _ := certSvc.(interface{ Prometheus() string })
	var lists mail.Lists
	mailSnapshots := eventmail.NewPostgresSnapshotStore(pool)
	if sky != nil {
		lists = sky
		eventmail.MaintainSnapshotRetention(workers, mailSnapshots, sky, time.Hour, func(err error) {
			log.Printf("event mail snapshot retention: %v", err)
		})
		// The Events' lists follow their Tickets, so that a send scheduled
		// for later goes to the attendees of that moment
		// (docs/event-mail-list.md). One replica keeps them at a time.
		listKeeper := eventmail.NewKeeper(eventmail.NewPostgresListedEvents(pool), tickets, users, sky, sessionlock.New(pool, "core-backend event mail lists"))
		worker("event mail lists", listKeeper.Run(workers, eventmail.KeepInterval, func(err error) {
			log.Printf("event mail lists: %v", err)
		}))
	}

	urlStore := shorturl.NewPostgresStore(pool)
	if retention.HourlyHitDeletion(retentionConfig.Mode) {
		shorturl.MaintainHitRetention(workers, urlStore, time.Hour, func(err error) {
			log.Printf("short-link hit retention: %v", err)
		})
	} else {
		log.Printf("short-link hit retention: click rows are kept; the retention sweep empties their personal fields after a year (%s=apply)", retention.ModeEnv)
	}
	retentionMetrics, retentionStopped := startRetentionSweep(workers, pool, retentionConfig)
	worker("retention sweep", retentionStopped)
	// Every outbox's backlog, read every 30 seconds for /v1/metrics, and
	// the deliveries its worker gave up on (docs/outbox-metrics.md).
	outboxGauges := outbox.NewGauges(pool, outbox.Delays{EventUpdate: event.UpdateNotificationWindow,
		Attendance: ticket.AttendanceMailDelay, DoorStaff: event.DoorStaffMailDelay, CoOrganizer: event.CoOrganizerMailDelay})
	worker("outbox gauges", outbox.Maintain(workers, outboxGauges, outbox.RefreshInterval, func(err error) { log.Print(err) }))
	// core.keycloak's events (docs/integration-events.md): they wake the
	// user sync, and with Keycloak they remove a person deleted outside the
	// erasure saga and wake the deleted teams cleanup.
	// The broker's settings, the consumer's and the publisher's
	// (docs/integration-events.md, docs/core-events.md). A setting core
	// cannot read stops startup, naming the variable and never its value.
	eventsConfig := brokerConfig(os.Getenv)
	// SkyMail's club membership question (docs/club-members.md), which
	// core's member events read too.
	clubMembers := clubMembersFor(keycloakConfigured, dir, users, privilegedRoots)
	// core's own events (docs/core-events.md), EVENTS_PUBLISH_ENABLED=true:
	// nil when off.
	// core's one publishing connection (nil when the broker is off): the
	// consumer's delayed retries and core's own events, a channel each.
	publishing := publishingFor(eventsConfig)
	coreEvents := newCoreEvents(eventsConfig, publishing, pool, clubMembers, log.Printf)
	keycloakEventHandling := &keycloakHandling{realm: keycloakRoutingRealm(realm), logf: log.Printf}
	if coreEvents != nil {
		keycloakEventHandling.members = coreEvents.recorder
	}
	if userSync != nil {
		keycloakEventHandling.wakeUserSync = userSync.Wake
	}
	if keycloakConfigured {
		keycloakEventHandling.people = dir
		keycloakEventHandling.requested = erasureRequested
		keycloakEventHandling.erase = erasePreferencesIn
		keycloakEventHandling.wakeTeams = communicationPreferences.WakeTeamCleanup
	}
	if tellSecurity {
		keycloakEventHandling.credentials = securityNotices
		if !eventsConfig.Enabled {
			log.Print("account security notices: people's own password, passkey and authenticator changes are not told, EVENTS_ENABLED is not true")
		}
	}
	// core.forms' events (docs/integration-events.md "core.forms"), with
	// EVENTS_FORMS_ENABLED=true: the Ticket rule, the feedback invites, the
	// feedback forms' state.
	// Forms' internal reads (FORMS_INTERNAL_URL, core's service account):
	// the single answer read of core.forms and the pulls
	// (docs/form-pulls.md). Events and pulls share one recorder.
	formsClient := formsClientFromEnv(os.Getenv, base, realm)
	formsRecorder := &formsfeed.Recorder{
		Events: events, Record: formsRecordFunc(ticketSvc), States: feedbackInvites.ReportFormState, Logf: log.Printf,
	}
	if formsClient != nil {
		formsRecorder.Forms = formsClient
	}
	formsEvents := formsEventsRecorder(os.Getenv, formsClient, formsRecorder)
	// The form mappings (docs/form-mappings.md) build the guest of an
	// answer that names nobody, by every way in (the events, the pulls),
	// with EVENTS_FORMS_ENABLED=true only: off, such an answer is
	// no_respondent as before.
	formMappingStore := formsfeed.NewPostgresMappings(pool)
	var mappedGuests *formsfeed.MappedGuests
	if formsEvents != nil {
		mappedGuests = &formsfeed.MappedGuests{Store: formMappingStore, Events: events}
		formsRecorder.Mapped = mappedGuests
	}
	formPulls := formsfeed.NewPostgresPulls(pool)
	// The Unticketed respondents (docs/form-respondents.md): with
	// EVENTS_FORMS_ENABLED=true every answer goes between the Ticket rule
	// and them (pending answers, "Otomatik bilet gönder" off) and a linked
	// form's answers are gathered; off, answers take the rule alone as
	// before. The list and the sending answer whatever the switch says
	// (they read no Forms).
	// An Event's raffles (docs/raffle.md): attendance as the certificate
	// rule counts it, the Team audit rows on the ticket operators' basis.
	// Without the ticket service's audit rows a raffle would draw
	// unrecorded: core does not start.
	raffleAudit, ok := ticketSvc.(ticket.EventAuditor)
	if !ok {
		obslog.Fatal("raffles: the ticket service opens no event audit rows")
	}
	raffles := &raffle.Service{
		Store: raffle.NewPostgres(pool), Events: events, Authz: az, Attendance: certs, Audit: raffleAudit,
		Teams: raffle.DirectoryTeams{Dir: dir}, People: users.Accounts,
	}
	displayURL, err := attendancedisplay.URLFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	displays, displayMetrics, err := attendanceDisplays(displayURL, ticketSvc, attendancedisplay.Service{
		Store: attendancedisplay.NewPostgresStore(pool), Events: events, Gate: doorQR, People: users.Accounts,
	})
	if err != nil {
		obslog.Fatal(err)
	}
	messageStore := eventmessage.NewPostgresStore(pool)
	eventMessages, eventMessagesStopped, err := startEventMessages(workers, messagesOn, messageStore, az, raffleAudit,
		func() (eventmessage.Worker, error) {
			source, err := eventmessage.NewDeliverySource(messageStore, events, tickets, users, recipients,
				ticketPageConfig, communicationPreferenceConfig)
			if err != nil {
				return eventmessage.Worker{}, errors.New("EVENT_MESSAGES needs verified addresses, Account Center and the Ticket page")
			}
			return eventMessageDelivery(source, communicationPreferences, ticketPageConfig, sky)
		}, log.Printf)
	if err != nil {
		obslog.Fatal(err)
	}
	worker("event messages", eventMessagesStopped)
	formRespondents := &formsfeed.Respondents{
		Store: formsfeed.NewPostgresRespondents(pool), Events: events, Authz: az, Tickets: ticketSvc,
		Jobs: formsfeed.NewPostgresTicketJobs(pool),
		Capacity: func(ctx context.Context, id uuid.UUID) (event.Capacity, error) {
			return event.ReadCapacity(ctx, pool, id)
		},
		People: users.Accounts, Logf: log.Printf,
	}
	if formsEvents != nil {
		formsRecorder.Respondents = formRespondents
		// Gatherings run only with the switch on: off, a job left in
		// form_pulls must not hold the list's "collecting" nor a send-all
		// job.
		formRespondents.Pulls = formPulls
	}
	worker("respondent ticket jobs", (&formsfeed.TicketJobs{
		Queue: formRespondents.Jobs, Respondents: formRespondents, Logf: log.Printf,
	}).Run(workers))
	eventsMetrics, eventsStopped := startEvents(workers, pool, eventsConfig, publishing, keycloakEventHandling, formsEvents, coreEvents)
	// The pulls share core.forms' switch (EVENTS_FORMS_ENABLED, the one
	// switch of Forms' integration), whether or not the broker is on.
	var formPuller *formsfeed.Puller
	if formsEvents != nil {
		formPuller = &formsfeed.Puller{Queue: formPulls, Forms: formsClient, Recorder: formsRecorder, Events: events, DB: pool, Logf: log.Printf}
		worker("form pulls", formPuller.Run(workers))
	}
	formBackfills := &formsfeed.Backfills{Events: events, Authz: az, Queue: formPulls, On: formPuller != nil}
	// The form mappings (docs/form-mappings.md): saved whatever the switch
	// says; the questions are read with it on.
	formCollects := &formsfeed.Collects{Queue: formPulls, Events: events, On: formPuller != nil, Logf: log.Printf}
	formMappings := &formsfeed.Mappings{Events: events, Authz: az, Store: formMappingStore, On: formsEvents != nil, Collects: formCollects}
	// Who may link a form to an Event, or have its answers gathered again:
	// the person on the form's team in Forms, read whatever the switch says
	// (docs/form-respondents.md#who-may-link-a-form). Without Forms' client
	// a newly linked form is 503 forms_unavailable: never linked unasked.
	formAccess := &formsfeed.FormAccess{Logf: log.Printf}
	if formsClient != nil {
		formMappings.Forms = formsClient
		formBackfills.Forms = formsClient
		formAccess.Forms = formsClient
	}
	formsCounters := formsMetrics{puller: formPuller}
	if formsEvents != nil {
		formsCounters.recorder = formsRecorder
	}
	worker("integration events", eventsStopped)
	// A link to a News's page is counted for the News, whoever made it.
	urlSvc := shorturl.NewService(urlStore, az, shorturl.WithNewsPages(news.Pages{Store: news.NewPostgresStore(pool), Surfaces: newsSurfaces}))
	githubActivity := githubActivityFromEnv(os.Getenv, az, log.Printf)

	dashboardStore := dashboard.NewPostgresStore(pool)
	dashboardOptions := dashboard.Options{
		Events: events, Store: dashboardStore, Home: dashboardStore, Seasons: seasons, Authz: az, Directory: dir,
	}
	// Who is a member of the club's year, on the panel's home page and on a
	// Team's list (docs/club-membership.md "Where it shows").
	var yearMembers identity.YearMembers
	if authzPolicy.ClubMembership {
		members := membership.Members{Store: memberships, Addresses: verifiedAddresses{recipients}}
		yearMembers = members
		dashboardOptions.ClubMembership, dashboardOptions.TeamMembers = members, recipients
	}
	dashboardSvc, err := dashboard.NewService(dashboardOptions)
	if err != nil {
		obslog.Fatal(err)
	}
	// The Group writes of the identity routes go through the Team audit
	// record (docs/team-audit.md): no row, no change. Beneath it, while
	// NEWS_WORKFLOW is on, a Team renamed or moved gives the published
	// News a publisher job (ADR-0065; docs/news-workflow.md "Publisher").
	newsTeams := &newsTeamWatch{}
	auditedDir := identityDirectory(dir, teamAudit, newsMode, newsTeams, coreEvents, log.Printf)
	// Team delegation's reads (docs/team-delegation.md) go to the directory
	// itself: the Group by id with its parent, the caller's Groups, role
	// mappings. Off, its decisions refuse every Leader.
	var delegation *identity.TeamDelegation
	if reads, ok := dir.(identity.TeamReads); ok {
		teamDelegationOptions.Logf = log.Printf
		teamDelegationOptions.Base = workers
		delegation = identity.NewTeamDelegation(authzPolicy, dir, reads, teamDelegationOptions)
	}
	// The client roles nobody has classified that protection reads found,
	// on /v1/metrics (an interface holding a nil pointer is not nil).
	var delegationMetrics interface{ Prometheus() string }
	if delegation != nil {
		delegationMetrics = delegation
	}
	// With delegation on, core checks at once that it sees protection at
	// all (a Privileged root reads as protected); a failure is an ERROR line
	// and every delegated write is refused until the check passes.
	if delegation.On() {
		canaryContext, cancelCanary := context.WithTimeout(signals, 15*time.Second)
		if root, err := delegation.Canary(canaryContext); err == nil {
			log.Printf("team delegation: protection canary passed (%s)", root)
		} else {
			log.Printf("ERROR team delegation: protection canary failed: %v", err)
		}
		cancelCanary()
	}

	// Management membership terms (docs/management-membership-terms.md,
	// grup-yonetimi 11): YK, DK and Team Leader memberships end with the
	// season; core warns, marks and lists, and 30 days after the end takes
	// the holder out (MANAGEMENT_TERMS_AUTO_REMOVE, off by default).
	terms, err := startManagementTerms(workers, os.Getenv, managementTermsDeps{
		pool: pool, dir: dir, seasons: seasons, users: users, sky: sky, audit: teamAudit, az: az,
		rules:  membershipterm.Rules{PrivilegedRoots: privilegedRoots, LeaderSubgroups: authzPolicy.LeaderSubgroups},
		notify: membershipNotification,
	}, worker, log.Printf)
	if err != nil {
		obslog.Fatal(err)
	}
	if workspaceConfig.Enabled() && !delegation.On() {
		obslog.Fatalf("%s=%s needs %s=on: the workspace's Leaders are Team managers", workspace.ModeEnv, workspaceConfig.Mode, authz.TeamDelegationEnv)
	}
	log.Printf("team workspace: %s (%s), notices %s (%s)", workspaceConfig, workspace.ModeEnv, onOffWord(workspaceConfig.Notices), workspace.NoticesEnv)
	// What the Entrants hand in for a Stage (docs/competition-submissions.md).
	var competitionSubmissions *competition.Submissions
	if authzPolicy.CompetitionSubmissions {
		purpose, _ := mediaPurposes.Lookup(media.PurposeCompetitionSubmission)
		competitionSubmissions = competition.NewSubmissions(competitions, events, az, competition.NewPostgresSubmissions(pool),
			competition.SubmissionMedia{Store: mediaStore, Linker: media.NewLinker(mediaStore), Links: mediaSvc, Types: purpose.Types})
	}
	// Who scores that (docs/competition-judging.md).
	var competitionJudging *competition.Judging
	var scored []competition.Option
	if judgingOn {
		judges := competition.NewPostgresJudging(pool)
		competitionJudging = competition.NewJudging(competitionSubmissions, judges, clubMembers, users)
		scored = append(scored, competition.WithJudging(judges))
	}
	// The files of predictions core scores (docs/competition-predictions.md).
	var competitionPredictions *competition.Predictions
	if authzPolicy.CompetitionMetric {
		predictions := competition.NewPostgresPredictions(pool)
		files := competition.PredictionMedia{Store: mediaStore, Linker: media.NewLinker(mediaStore), Objects: privateStorage}
		competitionPredictions = competition.NewPredictions(competitions, events, az, predictions, files)
		scored = append(scored, competition.WithPredictions())
		worker("competition predictions", competition.NewPredictionScorer(predictions, files).Run(workers, log.Printf))
	}
	// The tasks solved by their flags (docs/competition-flags.md).
	var competitionFlags *competition.Flags
	if flagKey != nil {
		competitionFlags = competition.NewFlags(competitions, events, az, competition.NewPostgresFlags(pool, flagKey), competition.WithPublic(publicResults))
		scored = append(scored, competition.WithFlags())
	}
	workspaceStore := workspace.NewPostgresStore(pool)
	var workspaceSvc *workspace.Service
	var workNotices *workspace.NoticeJob
	if delegation != nil {
		workspaceSvc, err = workspace.NewService(workspace.Options{
			Config: workspaceConfig, Store: workspaceStore, Dir: delegation, Authz: az, Seasons: seasons, Logf: log.Printf,
			// A task's submission files (docs/team-workspace.md "Tasks").
			Files: &workspace.SubmissionFiles{Store: mediaStore, Linker: media.NewLinker(mediaStore), Links: mediaSvc},
			Audit: teamAudit,
		})
		if err != nil {
			obslog.Fatal(err)
		}
		// Before the job, which opens assignments: they queue notices.
		prepareTeamTaskNotices(taskNotices, workspaceConfig, workspaceStore, workspaceSvc, communicationPreferences, sky, mailDeliverers, log.Printf)
		workNotices = prepareTeamWorkNotices(workStreams, workspaceConfig, workspaceStore, workspaceSvc, communicationPreferences, sky, mailDeliverers, log.Printf)
		if workNotices != nil {
			worker("team work notices", workNotices.Maintain(workers, workspace.NoticeJobInterval))
		}
		// Off too: it still closes the polls past their date.
		worker("team workspace job", workspaceSvc.Maintain(workers, workspace.JobInterval))
	}
	if newsMode == news.ModeOn && !delegation.On() {
		obslog.Fatalf("%s=%s needs %s=on: the News's Leaders are Team managers", news.ModeEnv, newsMode, authz.TeamDelegationEnv)
	}
	log.Printf("news workflow: %s (%s), %d surfaces", newsMode, news.ModeEnv, len(newsSurfaces))
	var newsSvc *news.Service
	if delegation != nil {
		newsStore := news.NewPostgresStore(pool)
		newsInscribed, err := newsPublisher(os.Getenv, newsMode)
		if err != nil {
			obslog.Fatal(err)
		}
		newsHooks, noSecret, err := newsSurfaces.RevalidateHooksFromEnv(os.Getenv)
		if err != nil {
			obslog.Fatal(err)
		}
		if len(newsHooks)+len(noSecret) > 0 {
			log.Printf("news revalidation: %d sites are told about a change; not told, their secret unset: %v", len(newsHooks), noSecret)
		}
		newsSvc, err = news.NewService(news.Options{
			Mode: newsMode, Store: newsStore, Dir: delegation, Authz: az,
			Events: events, Seasons: seasons, Surfaces: newsSurfaces, Logf: log.Printf,
			// A version's Media: news_image and news_file Media the writer
			// uploaded, or that another version of the News links; the
			// publisher reads their addresses from it too.
			Media: news.MediaLookup{Media: mediaStore, Linked: newsStore,
				Addresses: media.Addresses{Base: cdnBase, Mode: imageAddressMode, Catalogue: mediaPurposes}},
			// The publisher's outbox (docs/news-workflow.md "Publisher"):
			// every transition's job in its transaction, whether a
			// publisher runs or not (without one, they wait).
			Outbox:    news.PostgresOutbox{},
			Inscribed: newsInscribed,
			// The sites told about a change (docs/news-workflow.md "Site
			// revalidation").
			Revalidate: newsHooks,
			ShortLinks: urlSvc,
			// The names of the people an answer names (people): core's
			// accounts, one read an answer.
			Names: news.AccountNames{Accounts: users},
			// Who is shown the name of a hidden Team, as GET /v1/owner-teams.
			PrivilegedRoots: privilegedRoots,
		})
		if err != nil {
			obslog.Fatal(err)
		}
		newsAuthors.svc = newsSvc
		newsTeams.news = newsSvc
		// Before the workers and the routes, which read it.
		newsSky := newSkyNotify(base, realm, os.Getenv("KEYCLOAK_CLIENT_ID"), os.Getenv("KEYCLOAK_CLIENT_SECRET"), os.Getenv("SKYNOTIFY_URL"), newsMailTimeout)
		prepareNewsMail(newsMail, newsSky.NewsSendConfigured(), newsSvc, news.Mail{Mailer: newsSky, Audiences: newsAudience,
			People: teammail.DirectoryPeople{Directory: dir, Accounts: users}, Summary: newsMailSummary, Totals: newsSky}, log.Printf)
		worker("news mail", newsSvc.RunMailer(workers))
		worker("news measures", newsSvc.RunMeasures(workers))
		// The publisher and the nightly consistency check: off with the
		// switch, or without NEWS_INSCRIBED_URL.
		worker("news publisher", newsSvc.RunPublisher(workers))
		worker("news revalidation", newsSvc.RunRevalidations(workers))
	}
	identityService := identity.NewServiceWithOptions(auditedDir, users, az, identity.Options{
		AccountErasureEnabled: workerEnabled,
		AccessProjector:       accessProjector,
		GroupCache:            groupCache,
		TeamTree:              teamTree,
		Membership:            identity.JoinMembershipNotifiers(teamMembership, managementTermsNotifier(terms)),
		GroupRoles:            groupRolesNotice,
		PrivilegedRoots:       privilegedRoots,
		People:                dir,
		GroupNames:            &groupNames,
		TeamCodes:             teamcode.NewPostgresLedger(pool),
		Delegation:            delegation,
		TeamAudit:             teamAudit,
		DirectUserRoles:       directUserRoles,
		RoleNotices:           recordNotices,
		AdminGroups:           adminGroups,
		UserSync:              userSync,
		NoMemberSeatSearch:    !memberSeatSearch,
		Apps:                  apps,
		AppAudit:              teamAudit,
		AuditRecords:          teamAudit,
		AppAssignments:        appAssignments,
		TeamPage:              &identity.TeamPageVisibility{Consents: consents},
		TeamWorkspace:         workspaceConfig.Opens,
		NewsWorkflow:          newsMode == news.ModeOn,
		ProblemReportApps:     reportApps,
		TeamLogos: media.NewTeamLogos(mediaStore,
			media.Addresses{Base: cdnBase, Mode: imageAddressMode, Catalogue: mediaPurposes}),
		YearMembers: yearMembers,
	})
	// The teams the competitors make themselves
	// (docs/competition-team-signup.md).
	var competitionTeamSignup *competition.TeamSignup
	if teamSignupOn {
		competitionTeamSignup = competition.NewTeamSignup(competitions, events, az, identityService, competition.NewPostgresTeamSignup(pool))
	}
	if newsSvc != nil {
		prepareNewsNotices(newsNotices, sky.NewsNoticeConfigured(), newsSvc, &newsnotice.Sender{
			Records: news.NewPostgresStore(pool), Mailer: sky, Directory: dir, People: teammail.DirectoryPeople{Directory: dir, Accounts: users},
			Principals: identityService, Authz: az, LeaderSubgroups: authzPolicy.LeaderSubgroups, PrivilegedRoots: privilegedRoots,
			PanelURL: os.Getenv("PANEL_URL"), Logf: log.Printf}, log.Printf)
		// The workflow's scheduler (docs/news-workflow.md "Scheduler"):
		// approved versions at their time, ends, featurings, reminders,
		// drops and the notices. Off, it does nothing.
		worker("news scheduler", newsSvc.RunScheduler(workers))
	}
	var personalReports *problemreport.Service
	var reportTeams handlers.ProblemReportTeams
	var reportImageReader handlers.ProblemReportImages
	if reportStore != nil {
		access := problemreport.NewAuthorizer(reportApps, identityService, delegation, authzPolicy)
		// The screenshots of a report are read through mediaSvc itself.
		var images media.ProblemReportImages
		if reportImages {
			screenshotPeople.src = identityService
			images, _ = mediaSvc.(media.ProblemReportImages)
		}
		personal, teams := problemReportServices(reportStore, reportApps, access, images)
		personalReports, reportTeams = personal, teams
		if images != nil {
			reportImageReader = teams
		}
	}
	// New reports tell their app's owner team leaders, at most once an hour
	// per app (PROBLEM_REPORT_TEAM_NOTICES, docs/problem-reports.md).
	var reportLeaders problemreport.TeamLeaders
	if reportStore != nil && delegation != nil {
		reportLeaders = identity.ProblemReportLeaderSource{Apps: reportApps, Teams: delegation, People: identityService}
	}
	prepareProblemReportTeamNotices(teamNotices, reportStore, reportApps.ProblemReportAppKeys(), reportLeaders, sky, os.Getenv("PANEL_URL"), mailDeliverers, log.Printf)
	mailWorker := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(pool), mailDeliverers, log.Printf)
	consents.SetKick(mailWorker.Kick)
	worker("mail outbox", mailWorker.Run(workers, mailoutbox.DefaultInterval))
	terms.UseMemberships(identityService)
	// Team invitations (docs/team-invitations.md): whoever may change a
	// Team's membership invites an e-mail address to it.
	invitations, err := startTeamInvitations(workers, os.Getenv, teamInvitationsDeps{
		pool: pool, dir: dir, users: users, accounts: accountDir, memberships: identityService, sky: sky, passKey: passKey, ytuProvider: ytuIdentityProvider,
		rules: teaminvite.Rules{PrivilegedRoots: privilegedRoots, LeaderSubgroups: authzPolicy.LeaderSubgroups},
	}, worker, log.Printf)
	if err != nil {
		obslog.Fatal(err)
	}
	// Access requests (docs/access-requests.md): a person asks to join a
	// Team, whoever may change its membership decides. A delegation that is
	// nil stays a nil interface: on, the requests then stop core.
	accessRequestsConfig := accessrequest.Config{Store: accessrequest.NewPostgresStore(pool), Memberships: identityService, Groups: dir, Accounts: users, Logf: log.Printf,
		Mail: accessrequest.MailConfig{Mailer: sky, People: teammail.DirectoryPeople{Directory: dir, Accounts: users}, Directory: dir,
			LeadersDecide: delegation.On(), LeaderSubgroups: authzPolicy.LeaderSubgroups, PrivilegedRoots: privilegedRoots}}
	if delegation != nil {
		accessRequestsConfig.Teams = delegation
	}
	accessRequests, err := startAccessRequests(workers, os.Getenv, accessRequestsConfig, worker)
	if err != nil {
		obslog.Fatal(err)
	}
	clubMembership, err := clubMemberships(authzPolicy, memberships, az, recipients, dir, teamAudit)
	if err != nil {
		obslog.Fatal(err)
	}
	// Keycloak's console changes in the same record (docs/console-audit.md,
	// KEYCLOAK_CONSOLE_AUDIT): read back from Keycloak's admin events and
	// told as the panel's are, the management terms included.
	consoleAudit, err := consoleAuditFromEnv(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	var accountNotices identity.AccountNotices
	var consoleAccountNotices consoleaudit.AccountNotices
	if tellSecurity {
		accountNotices, consoleAccountNotices = securityNotices, securityNotices
		if !consoleAudit.On {
			log.Print("account security notices: a password, credential or sign-in account an administrator changes in Keycloak's console is not told, KEYCLOAK_CONSOLE_AUDIT is not on")
		}
	}
	consoleAuditMetrics, consoleAuditStopped := startConsoleAudit(workers, consoleAudit, dir, pool, teamAudit,
		teamMembership, managementTermsNotifier(terms), groupRolesNotice, consoleAccountNotices, log.Printf)
	worker("keycloak console audit", consoleAuditStopped)
	userAccounts := identity.NewUserAccounts(identity.UserAccountOptions{
		Accounts: accountDirectory(accountDir, coreEvents, log.Printf), People: dir, Users: users, Authz: az,
		PrivilegedRoots: privilegedRoots, Audit: teamAudit, YTUProvider: ytuIdentityProvider,
		Notices: accountNotices, Logf: log.Printf,
	})

	// Access reviews (docs/access-reviews.md): once a season, whoever may
	// change a Team's membership says of each member whether it stays.
	reviewedApps := apps
	if !appAssignments {
		// Core changes no app role then, so an answer could not be acted on.
		reviewedApps = nil
	}
	reviews, err := startAccessReviews(workers, os.Getenv, accessReviewsDeps{
		pool: pool, dir: dir, seasons: seasons, users: users, teams: delegation, audit: teamAudit, az: az,
		rules: accessreview.Rules{PrivilegedRoots: privilegedRoots, LeaderSubgroups: authzPolicy.LeaderSubgroups}, apps: reviewedApps,
		members: identityService, sky: sky,
	}, worker, log.Printf)
	if err != nil {
		obslog.Fatal(err)
	}

	// The Co-organizer writes (EVENT_CO_ORGANIZERS_WRITE,
	// docs/co-organizers.md): off until the decisions, the audit record and
	// the mails ship with them.
	coOrganizersWrite, err := coOrganizersWriteOn(os.Getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	log.Printf("event co-organizers: writes %s (EVENT_CO_ORGANIZERS_WRITE)", map[bool]string{false: "off", true: "on"}[coOrganizersWrite])
	// The apps launcher of every product's header (docs/shell.md): the
	// catalogue's addresses of the deployment the realm names, each app's
	// rule read with core's service account, the admin panel's rule from
	// the authorizer's policy.
	var shellWorkspace shell.WorkspaceSource
	if workspaceSvc != nil {
		shellWorkspace = workspaceSvc
	}
	var shellNews shell.NewsSource
	if newsSvc != nil {
		shellNews = newsSvc
	}
	shellEnvironment := shell.EnvironmentOfRealm(realm)
	shellLauncher := shell.New(shellCatalogue, shellEnvironment, shellDir,
		shell.NewPanel(authzPolicy, az, shellWorkspace, shellNews), shell.Options{
			LeaderSubgroups: authzPolicy.LeaderSubgroups,
			Modules:         shell.NewModulePins(os.Getenv(shell.ModulesFileEnv), shellCatalogue, shellEnvironment),
		})
	log.Printf("apps launcher: %d apps on %s (KEYCLOAK_REALM)", len(shellLauncher.Catalogue()), shellEnvironment)
	if shellDir == nil {
		log.Print("apps launcher: Keycloak is not configured: only the apps everyone opens are answered")
	}
	deps := httpx.Deps{
		Observability: obs.NewHTTP(obs.HTTPOptions{}),
		Users:         user.NewService(users, dir),
		Identity:      identityService,
		UserAccounts:  userAccounts,
		Events: event.NewServiceWithOptions(events, az, event.ServiceOptions{
			PublicBase:       cdnBase,
			ImageAddressMode: imageAddressMode,
			FormLinks:        eventFormLinks{urls: urlSvc},
			Media:            media.NewLinker(mediaStore),
			Policy:           authzPolicy,
			Teams:            teamTree,

			CoOrganizersWrite: coOrganizersWrite,
			FormsLinked:       formCollects,
			FormAccess:        formAccess,
			OpenAccount:       ticket.AccountOpener(users, dir),
			Audit:             teamAudit,
			Groups:            dir,
		}),
		Seasons:                season.NewService(seasons, az),
		SubjectRequests:        subjectrequest.NewService(subjectrequest.NewPostgresStore(pool), az, nil),
		ProblemReports:         personalReports,
		ProblemReportTeams:     reportTeams,
		ProblemReportImages:    reportImageReader,
		Tickets:                ticketSvc,
		Competitors:            competitor.NewService(competitors, events, az, competitor.WithCompetitions(competitions)),
		Media:                  mediaSvc,
		URLs:                   urlSvc,
		Competitions:           competition.NewService(publicResults.Watch(competitions), events, az, append(scored, competition.WithOwnerTeams(ownerteam.New(teamTree, authzPolicy)), competition.WithStaffPeople(clubMembers), competition.WithPublic(publicResults))...),
		PublicCompetitions:     publicResults,
		CompetitionSubmissions: competitionSubmissions,
		CompetitionJudging:     competitionJudging,
		CompetitionPredictions: competitionPredictions,
		CompetitionTeamSignup:  competitionTeamSignup,
		CompetitionFlags:       competitionFlags,
		FeedbackInvites:        feedbackInvites,
		FeedbackSender:         feedbackInvites,
		FeedbackReminders:      feedbackInvites,
		FormBackfills:          formBackfills,
		FormMappings:           formMappings,
		FormRespondents:        formRespondents,
		Raffles:                raffles,
		EventMessages:          eventMessages,
		Certificates:           certSvc,
		SkyPass:                skypass.NewServiceWithWallets(users, az, skypass.NewSigner(passKey, skypass.DefaultTTL), wallet, appleWallet),
		SkyPassWalletMetrics:   joinedMetrics{wallet, appleWallet},
		UserSync:               userSync,
		EventMail:              eventmail.New(events, tickets, users, lists, az, mailSnapshots),
		ParseToken:             parse,
		OpenAPIIssuer:          issuer,
		AccountAccessGate:      optionalAccountAccessGate(gate),
		AccountAccessMetrics:   accessMetrics,
		AccountErasureMetrics:  optionalErasureMetrics(erasureGauges),
		MediaCDNPurgeMetrics:   cdnPurgeMetrics,
		TeamMailMetrics:        joinedMetrics{teamMembershipMetrics, consoleAuditMetrics, securityNotices, workNotices},
		AccessReviews:          reviews,
		ManagementTerms:        terms,
		TeamInvitations:        invitations,
		ClubMembershipMails:    membershipMailer,
		ClubMembershipRenewals: renewals,
		AccessRequests:         accessRequests,
		ClubMembership:         clubMembership,
		TeamDelegationMetrics:  delegationMetrics,
		RetentionMetrics:       retentionMetrics,
		EventsMetrics:          joinedMetrics{eventsMetrics, formsCounters},
		SelfDeletion:           selfDeletion,
		ParseSelfDeleteContext: parseSelfDelete,
		ParseSelfDeleteSudo:    parseSelfDeleteSudo,
		ParseSelfDeleteBearer:  parseSelfDeleteBearer,
		URLAttributionGuard: func(ctx context.Context, id uuid.UUID) (user.AttributionState, error) {
			return users.AttributionState(ctx, id)
		},
		TrustedProxies:            trustedProxies,
		MediaUploadLimiter:        media.NewUploadLimiter(uploadLimits, time.Now),
		ServiceClients:            serviceClients,
		GroupOverage:              overageGroups,
		GuestApplyMetrics:         handlers.NewGuestApplyMetrics(),
		Authz:                     az,
		EditableSites:             editableSites,
		Shell:                     shellLauncher,
		ClientConfig:              &clientConfig,
		ShellProfiles:             users,
		ManagedTeams:              delegation,
		AttendanceMail:            tickets,
		AppAssignments:            appAssignments,
		AuthzRoleMetrics:          authzRoleMetrics,
		GuestCheckInMetrics:       doorQR,
		AttendanceDisplays:        displays,
		AttendanceDisplayMetrics:  displayMetrics,
		DoorQRLimits:              &doorQRLimits,
		TicketQR:                  ticketQR,
		TicketPage:                ticketPage,
		DoorScanMetrics:           doorScans,
		Dashboard:                 dashboardSvc,
		GithubActivity:            githubActivity,
		Consents:                  consents,
		CommunicationPreferences:  communicationPreferences,
		AppPreferences:            appPreferences,
		Audience:                  newsAudience,
		Recipients:                recipients,
		ClubMembers:               clubMembers,
		TrackingWithdrawalMetrics: communicationPreferenceMetrics{communicationPreferences},
		OutboxMetrics:             outboxGauges,
		Readiness:                 readiness,
		MediaDecodeMetrics:        decodeBudget,
		MemoryMetrics:             memory,
		EventMapMetrics:           eventMapMetrics,
		AttendanceMailMetrics:     attendancemail.Metrics{},
		CertificateMetrics:        certificateMetrics,
		TicketImages:              ticketImages,
		MapRegions:                &mapregion.Service{Store: mapRegions, Authz: az, Address: media.ConfiguredAddresses().Object},
		Workspace:                 workspaceSvc,
		News:                      newsSvc,
	}
	if reportImages {
		// Read from the routes' own decision: what is logged is what runs.
		log.Print(problemReportImagesState(httpx.ProblemReportImageRoutes(deps)))
	}
	app := httpx.New(deps)

	addr := os.Getenv("PORT")
	if addr == "" {
		addr = "8080"
	}
	ln, err := net.Listen("tcp4", ":"+addr)
	if err != nil {
		obslog.Fatal(err)
	}
	if err := serve(signals, app, ln, shutdownPlan{
		Readiness:   readiness,
		HTTPDrain:   httpDrainTimeout,
		Total:       shutdownTimeout,
		StopWorkers: stopWorkers,
		Wait:        workersStopped,
		Close: append(gateClose,
			closing{name: "tracing", close: func() {
				flush, cancel := context.WithTimeout(context.Background(), tracingFlushTimeout)
				defer cancel()
				if err := shutdownTracing(flush); err != nil {
					log.Printf("shutdown: tracing: %v", err)
				}
			}},
			closing{name: "the readiness database pool", close: readinessDatabase.Close},
			closing{name: "the database pool", close: pool.Close}),
		Logf: log.Printf,
	}); err != nil {
		obslog.Fatal(err)
	}
	// serve closed what it could within the budget. A close still waiting
	// (a pool with a connection in use) must not hold the process past
	// Docker's SIGKILL, so the deferred closes do not run again.
	os.Exit(0)
}

// sudoIntrospection builds the client Core uses to ask the realm about a
// sky-account Sudo mode token: the issuer's RFC 7662 endpoint and Core's own
// confidential client, the same KEYCLOAK_CLIENT_ID/KEYCLOAK_CLIENT_SECRET pair
// Core already uses for its client-credentials token. It reports false when a
// part is missing; the intake then refuses every sudo proof.
func sudoIntrospection(getenv func(string) string, issuer string) (authn.Introspection, bool) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	clientID := getenv("KEYCLOAK_CLIENT_ID")
	clientSecret := getenv("KEYCLOAK_CLIENT_SECRET")
	if issuer == "" || strings.TrimSpace(clientID) == "" || strings.TrimSpace(clientSecret) == "" {
		return authn.Introspection{}, false
	}
	return authn.Introspection{
		URL:          issuer + "/protocol/openid-connect/token/introspect",
		ClientID:     clientID,
		ClientSecret: clientSecret,
		HTTP:         &http.Client{Timeout: authn.DefaultIntrospectionTimeout, Transport: obs.Transport(nil)},
		Timeout:      authn.DefaultIntrospectionTimeout,
	}, true
}

// startRetentionSweep starts the periodic destruction run in its mode until
// ctx is cancelled, and returns its metrics and a channel that closes once
// it has stopped; with the mode off it starts nothing, runs no query and
// returns nil metrics and a closed channel.
func startRetentionSweep(ctx context.Context, pool *pgxpool.Pool, config retention.Config) (interface{ Prometheus() string }, <-chan struct{}) {
	if config.Mode == retention.ModeOff {
		log.Printf("retention sweep: off (%s is not dry-run or apply)", retention.ModeEnv)
		stopped := make(chan struct{})
		close(stopped)
		return nil, stopped
	}
	sweeper := retention.NewSweeper(pool, config, log.Printf)
	metrics := retention.NewMetrics(pool, config, nil)
	stopped := retention.Maintain(ctx, sweeper, metrics, retention.CheckInterval, func(err error) {
		log.Printf("retention sweep: %v", err)
	})
	log.Printf("retention sweep: %s (%s), daily; periods of %s (PERIODIC_DESTRUCTION_INTERVAL)", config.Mode, retention.ModeEnv, config.Period)
	return metrics, stopped
}

// clubMembersFor answers SkyMail's club membership question
// (docs/club-members.md) only with Keycloak configured: the in-memory
// directory knows nobody, and "found": false for everyone would tell SkyMail
// to release every address. Without Keycloak the routes answer 503.
func clubMembersFor(keycloakConfigured bool, dir identity.ClubMemberDirectory, accounts identity.ClubMemberAccounts, roots []string) *identity.ClubMembers {
	if !keycloakConfigured {
		return nil
	}
	return identity.NewClubMembers(dir, accounts, roots)
}

func optionalAccountAccessGate(gate *accessgate.RedisGate) accessgate.Reader {
	if gate == nil {
		return nil
	}
	return gate
}

type eventFormLinks struct {
	urls shorturl.Service
}

func (l eventFormLinks) SyncEventForms(ctx context.Context, eventID uuid.UUID, links []event.FormLink) error {
	forms := make([]shorturl.EventForm, len(links))
	for i, link := range links {
		forms[i] = shorturl.EventForm{FormID: link.FormID, URL: link.URL, Alias: link.Alias, Label: link.Label}
	}
	return l.urls.SyncEventForms(ctx, eventID, forms)
}

func accountSelfDeletionConfig(getenv func(string) string, enabled bool) (account.SelfDeletionConfig, error) {
	config := account.SelfDeletionConfig{Enabled: enabled, ReceiptTTL: 90 * 24 * time.Hour}
	if !enabled {
		return config, nil
	}
	raw := strings.TrimSpace(getenv("ACCOUNT_DELETION_RECEIPT_KEY"))
	key, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(key) != 32 {
		return account.SelfDeletionConfig{}, errors.New("ACCOUNT_DELETION_RECEIPT_KEY must be an unpadded base64url-encoded 32-byte key when account erasure is enabled")
	}
	config.ReceiptKey = key
	return config, nil
}

// accountErasureStartup reads the erasure master flag and, when it is on, the
// Erasure command configuration. Every error names a variable, never a value.
func accountErasureStartup(getenv func(string) string) (bool, erasure.Config, error) {
	enabled, err := accountErasureWorkerEnabled(getenv)
	if err != nil {
		return false, erasure.Config{}, err
	}
	config, err := erasure.ConfigFromEnv(getenv, enabled)
	if err != nil {
		return false, erasure.Config{}, err
	}
	return enabled, config, nil
}

// optionalErasureMetrics keeps a worker that is off from publishing gauges.
// communicationPreferenceMetrics is the deleted teams cleanup's refused
// runs. The tracking withdrawals' metrics went with their worker (B9).
type communicationPreferenceMetrics struct {
	preferences *commpref.Service
}

func (m communicationPreferenceMetrics) Prometheus() string {
	return m.preferences.CleanupPrometheus()
}

func optionalErasureMetrics(gauges *account.ErasureGauges) interface{ Prometheus() string } {
	if gauges == nil {
		return nil
	}
	return gauges
}

func validateAccountErasureGate(workerEnabled bool, mode accessgate.Mode) error {
	if workerEnabled && mode != accessgate.ModeEnforce {
		return errors.New("ACCOUNT_ACCESS_GATE_MODE=enforce is required when account erasure is enabled")
	}
	return nil
}

func accountErasureWorkerEnabled(getenv func(string) string) (bool, error) {
	raw := strings.TrimSpace(getenv("ACCOUNT_ERASURE_WORKER_ENABLED"))
	switch raw {
	case "", "false":
		return false, nil
	case "true":
		for _, key := range []string{"KEYCLOAK_URL", "KEYCLOAK_REALM", "KEYCLOAK_CLIENT_ID", "KEYCLOAK_CLIENT_SECRET"} {
			if strings.TrimSpace(getenv(key)) == "" {
				return false, fmt.Errorf("%s is required when ACCOUNT_ERASURE_WORKER_ENABLED=true", key)
			}
		}
		return true, nil
	default:
		return false, fmt.Errorf("ACCOUNT_ERASURE_WORKER_ENABLED must be true or false")
	}
}

// prepareProblemReports shares one store with the HTTP services. Register
// before NewWorker copies the senders. Without a gateway, or with a
// registered app that has no notice name, the routes stay available, but
// this worker leaves pending answers unclaimed.
func prepareProblemReports(enabled bool, pool *pgxpool.Pool, sky *mail.SkyNotify, apps []string,
	deliverers map[mailoutbox.Kind]mailoutbox.Deliverer, logf func(string, ...any)) *problemreport.PostgresStore {
	if !enabled {
		return nil
	}
	store := problemreport.NewPostgresStore(pool)
	sender, err := problemreport.NewAnswerMailer(store, sky, apps)
	if err != nil {
		logf("problem reports: on (answer delivery OFF, %v)", err)
		return store
	}
	if sender != nil {
		deliverers[mailoutbox.KindProblemAnswered] = sender
	}
	logf("problem reports: on (answer delivery %s)", onOffWord(sender != nil))
	return store
}

// prepareProblemReportTeamNotices registers the team notice sender and lets
// new reports queue notices. Off, or with anything it needs missing, a new
// report queues nothing and nothing is sent: the reports work as without it.
// The link opens the panel's list of reports (problemreport.TeamNoticePanelPath):
// turn notices on only where the panel serves it.
func prepareProblemReportTeamNotices(on bool, store *problemreport.PostgresStore, apps []string, leaders problemreport.TeamLeaders, sky *mail.SkyNotify,
	panelOrigin string, deliverers map[mailoutbox.Kind]mailoutbox.Deliverer, logf func(string, ...any)) {
	if store != nil {
		store.NotifyTeams(false)
	}
	if !on {
		return
	}
	if store == nil {
		logf("problem report team notices: OFF, PROBLEM_REPORTS is not on")
		return
	}
	panel, err := problemreport.TeamNoticePanelURL(panelOrigin)
	if err != nil {
		logf("problem report team notices: OFF, %v", err)
		return
	}
	sender, err := problemreport.NewTeamNoticeMailer(store, leaders, sky, panel, apps)
	if err != nil {
		logf("problem report team notices: OFF, %v", err)
		return
	}
	deliverers[mailoutbox.KindProblemReported] = sender
	store.NotifyTeams(true)
	logf("problem report team notices: on (%s, at most one an hour per app)", mail.ProblemReportedType)
}

// skyNotifyTimeout bounds each request core makes for a mail: the token request
// to Keycloak and the post to SkyNotify.
const skyNotifyTimeout = 15 * time.Second

// The certificate mail queue sizes its leases by it.
var _ = [1]struct{}{}[skyNotifyTimeout-certificate.MailSendTimeout]

// newSkyNotify is core's SkyNotify client, which asks the realm at base for its
// token with core's own service account. The token request uses the same
// client as the post: without one, mail.ClientCredentials falls back to
// http.DefaultClient, which never gives up, and a hung mail would hold the
// user sync's pass (and so its lock) or the request that sent it. SKYNOTIFY_URL
// has no default: unset, mail is off, startup and every attempt log
// mail.URLMissingLine and skylab_skynotify_url_missing reads 1. Core keeps
// running.
func newSkyNotify(base, realm, clientID, clientSecret, skyNotifyURL string, timeout time.Duration) *mail.SkyNotify {
	origin, err := mail.APIOrigin(skyNotifyURL)
	missing := err != nil
	if missing && mail.MarkURLMissing() {
		log.Print(mail.URLMissingLine)
	}
	client := &http.Client{Timeout: timeout, Transport: obs.Transport(nil)}
	return &mail.SkyNotify{
		BaseURL:    origin,
		URLMissing: missing,
		HTTP:       client,
		Tokens: mail.ClientCredentials{
			TokenURL:     base + "/realms/" + realm + "/protocol/openid-connect/token",
			ClientID:     clientID,
			ClientSecret: clientSecret,
			HTTP:         client,
		},
	}
}

// templateKey reads a SkyNotify template key. An unset variable takes the seeded
// default, because addressing by key is what core wants everywhere. A variable
// set to an empty value opts that kind back onto its template id, which is how
// the key rollout is held back or rolled back without a code change.
func templateKey(lookup func(string) (string, bool), name, fallback string) string {
	raw, ok := lookup(name)
	if !ok {
		return fallback
	}
	return strings.TrimSpace(raw)
}

func gotenbergURL() string {
	if explicit := strings.TrimSpace(os.Getenv("GOTENBERG_URL")); explicit != "" {
		return explicit
	}
	return "http://gotenberg:3000"
}

// attendanceDisplays builds the attendance display links
// (docs/attendance-display.md); without an address for their page there are
// none, and both answers are nil interfaces.
func attendanceDisplays(address string, tickets ticket.Service, svc attendancedisplay.Service) (handlers.AttendanceDisplays, interface{ Prometheus() string }, error) {
	if address == "" {
		log.Printf("attendance displays: off (%s unset)", attendancedisplay.URLEnv)
		return nil, nil, nil
	}
	door, ok := tickets.(ticket.DoorEvents)
	if !ok {
		return nil, nil, errors.New("attendance displays: the ticket service does not read an event's door")
	}
	svc.URL, svc.Door, svc.Metrics = address, door, &attendancedisplay.Metrics{}
	log.Printf("attendance displays: on (%s set)", attendancedisplay.URLEnv)
	return &svc, svc.Metrics, nil
}

// doorQRGate builds guest check-in's door QR (docs/guest-self-check-in.md).
// Its HMAC key is derived from the SkyPass signing key, so it needs no secret
// of its own and every replica with the same SkyPass key accepts the same
// door QR, yet no door QR is ever signed with the SkyPass key itself.
func doorQRGate(getenv func(string) string, passKey *ecdsa.PrivateKey) (*doorqr.Gate, error) {
	cfg, err := doorqr.ConfigFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	gate := doorqr.NewGate(doorqr.DeriveKey(passKey.D.FillBytes(make([]byte, 32))), cfg)
	log.Printf("guest self check-in: %s=%s; session qr: %s=%s", doorqr.ModeEnv, gate.Mode(), doorqr.SessionModeEnv, gate.SessionMode())
	static := "on"
	if !gate.StaticOn() {
		static = "off"
	}
	log.Printf("static attendance qr: %s=%s", doorqr.StaticEnv, static)
	return gate, nil
}

// ticketQRSigner builds the Ticket QR's signer (docs/ticket-qr.md). Its key
// is derived from the SkyPass signing key, so it needs no secret of its own;
// TICKET_QR_PREVIOUS_JWK and TICKET_QR_PREVIOUS_UNTIL keep the codes sent
// before a planned SkyPass key rotation valid for a while (off by default).
func ticketQRSigner(getenv func(string) string, passKey *ecdsa.PrivateKey) (*ticketqr.Signer, error) {
	cfg, err := ticketqr.ConfigFromEnv(getenv, time.Now())
	if err != nil {
		return nil, err
	}
	log.Printf("ticket qr: signs under %s", cfg.Kid)
	if cfg.Previous != nil {
		log.Printf("ticket qr: the previous key %s is accepted until %s (%s)", cfg.PreviousKid, cfg.PreviousUntil.Format(time.RFC3339), ticketqr.PreviousUntilEnv)
	}
	return ticketqr.NewSigner(ticketqr.DeriveKey(passKey), cfg), nil
}

// skyPassEphemeralKeyEnv lets core start without a SkyPass key, signing with
// a random one made at start-up. Development only: every restart then
// invalidates the SkyPass and door QRs on screen, and replicas disagree.
const skyPassEphemeralKeyEnv = "SKYPASS_EPHEMERAL_KEY"

// loadSkyPassKey reads the SkyPass signing key (SKYPASS_EC_PRIVATE_KEY, or the
// legacy SKYPASS_RSA_PRIVATE_KEY): a PEM private key, its line breaks either
// real or written as \n on one line. Without one core does not start unless
// SKYPASS_EPHEMERAL_KEY=true asks for a random key. Errors name the variable,
// never its value.
func loadSkyPassKey(getenv func(string) string) (*ecdsa.PrivateKey, error) {
	for _, name := range []string{"SKYPASS_EC_PRIVATE_KEY", "SKYPASS_RSA_PRIVATE_KEY"} {
		raw := strings.TrimSpace(getenv(name))
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "\n") {
			raw = strings.ReplaceAll(raw, `\n`, "\n")
		}
		key, err := skypass.ParseSigningKey([]byte(raw))
		if err != nil {
			return nil, fmt.Errorf("%s is not a PEM private key core can use (P-256 EC, or RSA for the legacy variable)", name)
		}
		log.Printf("skypass signing key: from %s", name)
		return key, nil
	}
	switch strings.TrimSpace(getenv(skyPassEphemeralKeyEnv)) {
	case "true":
		log.Printf("WARNING: skypass signing key: none set, %s=true: a random key made at start-up. Development only: "+
			"every restart invalidates the SkyPass and door QRs on screen, and replicas do not accept each other's", skyPassEphemeralKeyEnv)
		return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "", "false":
		return nil, fmt.Errorf("SKYPASS_EC_PRIVATE_KEY is required (a P-256 PEM private key; docs/guest-self-check-in.md); "+
			"for development without one, set %s=true", skyPassEphemeralKeyEnv)
	default:
		return nil, fmt.Errorf("%s must be true or false", skyPassEphemeralKeyEnv)
	}
}

// newsUploaders is the News purposes' upload rule (media.NewsAuthors): the
// News service's answer once it is made; nobody before, and nobody without
// one (TEAM_DELEGATION off).
type newsUploaders struct {
	svc *news.Service
}

func (n *newsUploaders) NewsAuthor(ctx context.Context, p authz.Principal) bool {
	return n.svc != nil && n.svc.NewsAuthor(ctx, p)
}

// cmsImageUploaders is a CMS image's upload rule (media.CMSEditors) from the
// editable sites; nil, not knowing, when there are none to read.
func cmsImageUploaders(sites *editablesites.Sites) media.CMSEditors {
	if sites == nil {
		return nil
	}
	return siteEditors{sites: sites}
}

type siteEditors struct {
	sites *editablesites.Sites
}

// CMSEditor is whether p edits some site. Sites that could not be read are
// an error only when none of the others answers yes.
func (e siteEditors) CMSEditor(ctx context.Context, p authz.Principal) (bool, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil {
		return false, nil
	}
	sites, _, err := e.sites.For(ctx, id)
	if len(sites) > 0 {
		return true, nil
	}
	if err != nil {
		// The error names nobody (editablesites).
		log.Printf("cms image upload: cannot tell whether the uploader edits a site: %v", err)
	}
	return false, err
}

// newsPublisher is the News publisher's inscribed (docs/news-workflow.md
// "Publisher"): nil while NEWS_WORKFLOW is off or NEWS_INSCRIBED_URL
// unset (the jobs wait in the outbox), else inscribed with the
// core-news-publisher client's token from core's realm. A variable that
// does not read stops startup, naming it.
func newsPublisher(getenv func(string) string, mode news.Mode) (news.Inscribed, error) {
	if mode != news.ModeOn {
		log.Printf("news publisher: off (%s=%s)", news.ModeEnv, mode)
		return nil, nil
	}
	config, err := news.PublisherConfigFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	if config == nil {
		log.Printf("news publisher: off (%s unset): the jobs wait in news_publications", news.InscribedURLEnv)
		return nil, nil
	}
	tokenURL, ok := keycloakTokenURL(getenv)
	if !ok {
		return nil, fmt.Errorf("%s needs KEYCLOAK_URL and KEYCLOAK_REALM: the publisher's token comes from core's realm", news.InscribedURLEnv)
	}
	client := &http.Client{Timeout: news.CallTimeout, Transport: obs.Transport(nil)}
	log.Printf("news publisher: on (%s, client %s)", news.InscribedURLEnv, config.ClientID)
	return &news.HTTPInscribed{BaseURL: config.BaseURL, HTTP: client,
		Tokens: &erasure.ClientCredentials{TokenURL: tokenURL, ClientID: config.ClientID, HTTP: client, Secret: config.Secret}}, nil
}

// identityDirectory is the identity service's directory: dir beneath the
// Team audit record (identity.AuditedDirectory, which the service relies
// on to write its leader and delete rows), with watch between them while
// NEWS_WORKFLOW is on, and the member events' watch (memberWatch) while
// core's events are on (core not nil); off, nothing is put between them.
func identityDirectory(dir identity.Directory, audit teamaudit.Writer, mode news.Mode, watch *newsTeamWatch,
	core *coreEventParts, logf func(string, ...any)) identity.Directory {
	inner := dir
	if mode == news.ModeOn {
		watch.Directory = dir
		inner = watch
	}
	if core != nil {
		inner = &memberWatch{Directory: inner, marks: core.recorder, logf: logf}
	}
	return identity.AuditedDirectory(inner, audit, logf)
}

// teamNews is what newsTeamWatch tells (news.Service).
type teamNews interface {
	Enabled() bool
	TeamsChanged(ctx context.Context)
}

// newsTeamWatch tells the News publisher of a Team renamed (its code or
// display name) or moved once the directory took the write. It never
// fails the write. news is set once the News service is made (nil: none).
type newsTeamWatch struct {
	identity.Directory
	news teamNews
}

func (w *newsTeamWatch) UpdateGroup(ctx context.Context, g identity.Group) (identity.Group, error) {
	if w.news == nil || !w.news.Enabled() {
		return w.Directory.UpdateGroup(ctx, g)
	}
	ref := g.ID
	if ref == "" {
		ref = g.Path
	}
	old, oldErr := w.Directory.GetGroup(ctx, ref)
	updated, err := w.Directory.UpdateGroup(ctx, g)
	if err == nil && (oldErr != nil || teamNamed(old) != teamNamed(updated)) {
		w.news.TeamsChanged(context.WithoutCancel(ctx))
	}
	return updated, err
}

func (w *newsTeamWatch) MoveGroup(ctx context.Context, id, parentID string) (identity.Group, error) {
	moved, err := w.Directory.MoveGroup(ctx, id, parentID)
	if err == nil && w.news != nil && w.news.Enabled() {
		w.news.TeamsChanged(context.WithoutCancel(ctx))
	}
	return moved, err
}

// teamNamed is what of a Group a published News shows: its name (the
// Team code) and its display names.
func teamNamed(g identity.Group) string {
	return g.Name + "\x00" + g.Attributes["display_name_tr"] + "\x00" + g.Attributes["display_name_en"]
}
