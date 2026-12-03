package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/instagramimport"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// instagramImportCommandName imports the club's past Events from the
// reviewed Instagram plan instead of starting the server
// (docs/instagram-import.md):
//
//	core-backend import-instagram -plan <plan.json> -media <package folder> -actor <person id or e-mail>
//	    [-since YYYY-MM-DD] [-expect-sha256 <hex>] [-part events|news] [-apply]
//
// -part news imports the plan's News instead (ticket 19,
// instagram_import_news.go).
//
// It reads the same environment as the server, so it runs inside the core
// container. Without -apply it writes nothing and prints the counts.
const instagramImportCommandName = "import-instagram"

// instagramImportOptions are the command's flags.
type instagramImportOptions struct {
	plan, media, actor, expectSHA string
	since                         time.Time
	optionalTeams                 map[string]bool
	skipTeams, apply              bool

	// part is what is imported: events (the default) or news.
	part string
}

func parseInstagramImportFlags(args []string, out io.Writer) (instagramImportOptions, bool) {
	var o instagramImportOptions
	var since string
	flags := flag.NewFlagSet(instagramImportCommandName, flag.ContinueOnError)
	flags.SetOutput(out)
	flags.StringVar(&o.plan, "plan", "", "the reviewed plan (paket/plan.json)")
	flags.StringVar(&o.media, "media", "", "the package folder the plan's image paths start from (paket/)")
	flags.StringVar(&o.actor, "actor", "", "the importing person: core id, or the e-mail of exactly one active account")
	flags.StringVar(&since, "since", "", "leave out the Events that start before this day (YYYY-MM-DD, Istanbul)")
	flags.StringVar(&o.expectSHA, "expect-sha256", "", "refuse a plan whose SHA-256 is not this one")
	var optional string
	flags.StringVar(&optional, "optional-teams", "", "co-organizer codes left out with a warning when not a Team of the realm (comma-separated); any other unknown code stops the run")
	flags.BoolVar(&o.skipTeams, "skip-co-organizers", false, "check the co-organizer teams but write none (counted as left out)")
	flags.StringVar(&o.part, "part", instagramImportPartEvents, "what to import: events, or news (after the events)")
	flags.BoolVar(&o.apply, "apply", false, "write; without it the command only counts")
	if err := flags.Parse(args); err != nil {
		return o, false
	}
	if flags.NArg() > 0 || o.plan == "" || o.media == "" || o.actor == "" ||
		o.part != instagramImportPartEvents && o.part != instagramImportPartNews {
		fmt.Fprintf(out, "usage: %s -plan <plan.json> -media <folder> -actor <id|e-mail> [-since YYYY-MM-DD] [-expect-sha256 <hex>] [-part events|news] [-apply]\n", instagramImportCommandName)
		return o, false
	}
	o.optionalTeams = map[string]bool{}
	for _, code := range strings.Split(optional, ",") {
		if code = strings.ToUpper(strings.TrimSpace(code)); code != "" {
			o.optionalTeams[code] = true
		}
	}
	if since != "" {
		day, err := time.ParseInLocation(time.DateOnly, since, istanbul())
		if err != nil {
			fmt.Fprintf(out, "-since %q is not a day (YYYY-MM-DD)\n", since)
			return o, false
		}
		o.since = day
	}
	return o, true
}

// istanbul is the club's time zone; a fixed +03:00 where the image has no
// zone database (Türkiye keeps +03:00 all year).
func istanbul() *time.Location {
	if loc, err := time.LoadLocation("Europe/Istanbul"); err == nil {
		return loc
	}
	return time.FixedZone("+03", 3*60*60)
}

// instagramImportDeps are what the command writes with: the database's
// stores and services, and the Media service over the public bucket.
type instagramImportDeps struct {
	Users   instagramImportUsers
	Events  instagramimport.EventService
	Stored  instagramimport.EventReader
	Media   instagramimport.MediaReader
	Uploads instagramimport.MediaUploader
	// CoOrganizers writes the Co-organizer teams; Why says why not.
	CoOrganizers bool
	Why          string
	// KnownTeam tells whether a code is a Team of the realm; TeamCodes
	// lists them (printed when the plan names an unknown one). Nil without
	// Keycloak.
	KnownTeam func(code string) bool
	TeamCodes func() []string
	// ActorCheck refuses an actor who may not write what the import
	// writes, as the panel would decide for them (mayImport); nil checks
	// nothing (a test).
	ActorCheck func(ctx context.Context, actor uuid.UUID) error
	Now        func() time.Time
	Pacer      *instagramimport.Pacer
}

// instagramImportUsers finds the importing person (the user store).
type instagramImportUsers interface {
	CanAttribute(ctx context.Context, id uuid.UUID) (bool, error)
	FindByEmail(ctx context.Context, email string) ([]user.User, error)
}

// runInstagramImport wires the import to core's database, the public bucket
// and, for the Co-organizer teams, Keycloak (read only: the realm's Groups).
// It prints counts and ids only, never a name, a place or a setting.
func runInstagramImport(args []string, getenv func(string) string, out io.Writer) int {
	options, ok := parseInstagramImportFlags(args, out)
	if !ok {
		return 2
	}
	if strings.TrimSpace(getenv("DATABASE_URL")) == "" {
		fmt.Fprintf(out, "%s needs DATABASE_URL\n", instagramImportCommandName)
		return 2
	}
	// A stop (Ctrl-C, docker stop) ends the run between two writes; the
	// same command goes on from there.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := pgxpool.New(ctx, getenv("DATABASE_URL"))
	if err != nil {
		fmt.Fprintln(out, "database: cannot open the connection pool")
		return 1
	}
	defer pool.Close()
	if options.part == instagramImportPartNews {
		return runInstagramNewsImport(ctx, options, pool, getenv, out)
	}
	deps, err := instagramImportWiring(pool, getenv)
	if err != nil {
		fmt.Fprintf(out, "%s: %v\n", instagramImportCommandName, err)
		return 2
	}
	return instagramImportCommand(ctx, options, out, deps)
}

func instagramImportWiring(pool *pgxpool.Pool, getenv func(string) string) (instagramImportDeps, error) {
	catalogue, err := media.LoadCatalogue()
	if err != nil {
		return instagramImportDeps{}, err
	}
	blobs, cdnBase, err := media.BlobAndCDN(getenv)
	if err != nil {
		return instagramImportDeps{}, err
	}
	// The images must reach the bucket the site reads: never the memory
	// store core falls back to when R2 is not configured.
	if _, ok := blobs.(*media.R2); !ok {
		return instagramImportDeps{}, errors.New("media: R2 is not configured; the images would go nowhere")
	}
	media.UsePublicBase(cdnBase)
	addressMode, err := media.ImageAddressModeFromEnv(getenv)
	if err != nil {
		return instagramImportDeps{}, err
	}
	media.UseImageAddressMode(addressMode)
	staging, err := media.UploadStagingConfigFromEnv(getenv)
	if err != nil {
		return instagramImportDeps{}, err
	}
	decoding, err := media.DecodeBudgetConfigFromEnv(getenv)
	if err != nil {
		return instagramImportDeps{}, err
	}
	policy, err := instagramImportPolicy(getenv)
	if err != nil {
		return instagramImportDeps{}, err
	}
	az := operatorAuthorizer{authz.NewAuthorizer(policy)}
	mediaStore := media.NewPostgresStore(pool)
	mediaSvc := media.NewServiceWithOptions(mediaStore, media.Buckets{Public: blobs}, az, cdnBase, media.ServiceOptions{
		UploadStagingGrace: staging.Grace,
		Catalogue:          catalogue,
		ImageAddressMode:   addressMode,
		DecodeBudget:       media.NewDecodeBudget(decoding),
	})
	coOrganizers, err := coOrganizersWriteOn(getenv)
	if err != nil {
		return instagramImportDeps{}, err
	}
	why := "on"
	if !coOrganizers {
		why = "off (EVENT_CO_ORGANIZERS_WRITE is not on)"
	}
	eventOptions := event.ServiceOptions{
		PublicBase: cdnBase, ImageAddressMode: addressMode, Media: media.NewLinker(mediaStore), Policy: policy,
		CoOrganizersWrite: coOrganizers,
	}
	var knownTeam func(string) bool
	var teamCodes func() []string
	users := user.NewPostgresStore(pool)
	// Without Keycloak the actor's authority cannot be read: refused.
	actorCheck := func(context.Context, uuid.UUID) error {
		return errors.New("Keycloak is not configured: the actor's authority cannot be read")
	}
	keycloakConfig, missing, keycloakErr := keycloakFromEnv(getenv)
	if len(missing) > 0 || keycloakErr != nil {
		// Without the realm's Groups no team can be checked or named a
		// Co-organizer: a plan that names one is refused.
		if coOrganizers {
			coOrganizers, why = false, "off (Keycloak is not configured)"
		}
	} else {
		keycloak := identity.NewKeycloak(keycloakConfig)
		tree := identity.NewTeamTree(keycloak, identity.TeamTreeOptions{})
		// The actor's authority as a token of theirs would carry it now
		// (identity.PrincipalFor), decided by the server's policy.
		decide := authz.NewAuthorizer(policy, authz.WithTeamTree(tree), authz.WithTeamSettings(tree))
		people := identity.NewService(keycloak, users, decide)
		actorCheck = func(ctx context.Context, actor uuid.UUID) error {
			p, err := people.PrincipalFor(ctx, actor)
			if err != nil {
				return err
			}
			if !mayImport(decide, p) {
				return errors.New("may not create YK's Events and upload their images (YK, or event:manage)")
			}
			return nil
		}
		// A Team as the Event service's Co-organizer rule reads one: a
		// Group below the members' root, not a Leader subgroup.
		knownTeam = func(code string) bool {
			path, ok := tree.TeamPath(code)
			if !ok {
				return false
			}
			team, role, ok := authz.TeamOf(path, policy.PrivilegedRoots, policy.LeaderSubgroups)
			return ok && role == "" && team == path
		}
		teamCodes = func() []string {
			var codes []string
			for _, name := range tree.SubTeams(authz.MembersRoot) {
				if knownTeam(name) && !slices.Contains(codes, name) {
					codes = append(codes, name)
				}
			}
			sort.Strings(codes)
			return codes
		}
		if coOrganizers {
			eventOptions.Teams = tree
			eventOptions.Audit = teamaudit.NewPostgres(pool)
			eventOptions.Groups = keycloak
		}
	}
	events := event.NewPostgresStore(pool)
	return instagramImportDeps{
		Users:        users,
		Events:       event.NewServiceWithOptions(events, az, eventOptions),
		Stored:       events,
		Media:        mediaStore,
		Uploads:      mediaSvc,
		CoOrganizers: coOrganizers,
		Why:          why,
		KnownTeam:    knownTeam,
		TeamCodes:    teamCodes,
		ActorCheck:   actorCheck,
		Now:          time.Now,
		Pacer:        instagramimport.NewPacer(),
	}, nil
}

// instagramImportPolicy is the authorization policy as the server reads it
// from the environment, as far as the import's decision on its actor goes
// (mayImport): the role mode, the Privileged roots and their readers, team
// delegation.
func instagramImportPolicy(getenv func(string) string) (authz.Policy, error) {
	policy := authz.DefaultPolicy()
	var err error
	if policy.RoleMode, err = authz.ParseRoleMode(getenv(authz.RoleModeEnv)); err != nil {
		return policy, err
	}
	if policy.PrivilegedRoots, err = authz.PrivilegedRootsFromEnv(getenv); err != nil {
		return policy, err
	}
	if policy.PrivilegedReaderRoots, err = authz.PrivilegedReaderRootsFromEnv(getenv, policy.PrivilegedRoots); err != nil {
		return policy, err
	}
	if policy.TeamDelegation, err = authz.ParseTeamDelegation(getenv(authz.TeamDelegationEnv)); err != nil {
		return policy, err
	}
	return policy, nil
}

// mayImport reports whether p may write what the import writes, as the
// panel decides for a person: create an Event of YK and upload an Event's
// images.
func mayImport(az authz.Authorizer, p authz.Principal) bool {
	return az.Allow(p, authz.Resource{Type: authz.TypeEvent, OwnerTeam: instagramimport.OwnerTeam}, authz.Create) &&
		az.Allow(p, authz.Resource{Type: authz.TypeMedia, MediaUploader: authz.MediaUploaderEventEditor, MediaOwner: authz.ProductCore}, authz.Upload)
}

// operatorAuthorizer is the import's authority for its writes. Whoever runs
// the command in the core container holds core's database and bucket
// already, the plan is the reviewed decision of YK, and the actor's own
// authority was checked before anything is written (mayImport, read from
// Keycloak). It decides for this command's process only: the records name
// -actor as their publisher and their images' uploader, and every other
// rule of the Event and Media services (the Media's purpose and state, the
// Team media library, the Co-organizer team rules) holds.
type operatorAuthorizer struct{ authz.Authorizer }

func (operatorAuthorizer) Allow(authz.Principal, authz.Resource, authz.Action) bool { return true }
func (operatorAuthorizer) Permitted(authz.Principal, string) bool                   { return true }

func instagramImportCommand(ctx context.Context, o instagramImportOptions, out io.Writer, deps instagramImportDeps) int {
	runAt := deps.Now().UTC()
	data, err := os.ReadFile(o.plan)
	if err != nil {
		fmt.Fprintf(out, "plan: cannot read %s\n", o.plan)
		return 2
	}
	plan, err := instagramimport.ReadPlan(data, runAt)
	if err != nil {
		fmt.Fprintln(out, err)
		return 2
	}
	if o.expectSHA != "" && !strings.EqualFold(o.expectSHA, plan.SHA256) {
		fmt.Fprintf(out, "plan: sha256 %s is not the expected %s\n", plan.SHA256, o.expectSHA)
		return 2
	}
	pkg, err := instagramimport.OpenPackage(o.media)
	if err != nil {
		fmt.Fprintf(out, "package: cannot open %s\n", o.media)
		return 2
	}
	defer pkg.Close()
	actor, err := findImportActor(ctx, deps.Users, o.actor)
	if err != nil {
		fmt.Fprintf(out, "actor: %v\n", err)
		return 2
	}
	if deps.ActorCheck != nil {
		if err := deps.ActorCheck(ctx, actor); err != nil {
			fmt.Fprintf(out, "actor: %v\n", err)
			return 2
		}
	}
	if o.apply {
		fmt.Fprintln(out, "Instagram import, events")
	} else {
		fmt.Fprintln(out, "Instagram import, events: dry run (add -apply to write)")
	}
	fmt.Fprintf(out, "plan_sha256: %s\n", plan.SHA256)
	fmt.Fprintf(out, "run_at: %s\n", runAt.Format(time.RFC3339))
	fmt.Fprintf(out, "actor: %s\n", actor)
	sinceText := "none"
	if !o.since.IsZero() {
		sinceText = o.since.Format(time.DateOnly)
	}
	fmt.Fprintf(out, "since: %s\n", sinceText)
	coOrganizers, why := deps.CoOrganizers, deps.Why
	if o.skipTeams {
		coOrganizers, why = false, "off (-skip-co-organizers)"
	}
	fmt.Fprintf(out, "co_organizers: %s\n", why)
	// Every file of the package is read and checked before anything is
	// written: a wrong one stops the run here, not halfway.
	images, total, err := pkg.CheckFiles(plan)
	if err != nil {
		fmt.Fprintf(out, "package: %v\n", err)
		return 2
	}
	fmt.Fprintf(out, "package_images: %d\n", images)
	fmt.Fprintf(out, "package_bytes: %d\n", total)
	principal := authz.Principal{ID: actor.String()}
	// The Team audit rows of the Co-organizer teams name the person and,
	// as their correlation, the plan.
	ctx = teamaudit.WithActor(ctx, teamaudit.Actor{
		ID: actor, Client: instagramImportCommandName, CorrelationID: instagramImportCommandName + ":" + plan.SHA256[:16],
	})
	importer := instagramimport.EventImport{
		Events: deps.Events, Stored: deps.Stored, Media: deps.Media, Actor: principal,
		CoOrganizers: coOrganizers, KnownTeam: deps.KnownTeam, OptionalTeams: o.optionalTeams, Since: o.since,
		Logf: func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) },
	}
	if o.apply {
		pacer := deps.Pacer
		pacer.Waited = func(d time.Duration) {
			fmt.Fprintf(out, "waiting %s: at most %d uploads in %s\n", d.Round(time.Second), pacer.Limit, pacer.Window)
		}
		importer.Upload = &instagramimport.Uploader{Media: deps.Uploads, Package: pkg, Pacer: pacer, Actor: principal}
	}
	report, runErr := importer.Run(ctx, plan, o.apply)
	printInstagramImportReport(out, plan, report, importer.Upload)
	if runErr != nil {
		fmt.Fprintf(out, "stopped: %v\n", runErr)
		if errors.Is(runErr, instagramimport.ErrUnknownTeam) && deps.TeamCodes != nil {
			// The realm's Team codes, for correcting the plan.
			fmt.Fprintf(out, "known_team_codes: %s\n", strings.Join(deps.TeamCodes(), " "))
		}
		fmt.Fprintln(out, "result: stopped (the same command goes on from here)")
		if errors.Is(runErr, instagramimport.ErrPlan) {
			return 2
		}
		return 1
	}
	if o.apply {
		fmt.Fprintln(out, "result: applied")
	} else {
		fmt.Fprintln(out, "result: dry run")
	}
	return 0
}

func printInstagramImportReport(out io.Writer, plan instagramimport.Plan, r instagramimport.EventReport, upload *instagramimport.Uploader) {
	fmt.Fprintf(out, "events_plan: %d\n", r.Plan)
	fmt.Fprintf(out, "events_before_since: %d\n", r.BeforeSince)
	fmt.Fprintf(out, "events_create: %d\n", r.Create)
	fmt.Fprintf(out, "events_finish: %d\n", r.Finish)
	fmt.Fprintf(out, "events_done: %d\n", r.Done)
	fmt.Fprintf(out, "events_archived: %d\n", r.Archived)
	fmt.Fprintf(out, "images: %d\n", r.Images)
	uploaded := 0
	if upload != nil {
		uploaded = upload.Uploaded
	}
	fmt.Fprintf(out, "images_uploaded: %d\n", uploaded)
	fmt.Fprintf(out, "images_withheld_no_consent: %d\n", plan.Withheld)
	fmt.Fprintf(out, "co_organizer_teams: %d\n", r.Teams)
	fmt.Fprintf(out, "co_organizer_teams_left_out: %d\n", r.TeamsLeftOut)
	fmt.Fprintf(out, "co_organizer_team_codes_found: %s\n", strings.Join(r.FoundCodes, " "))
	fmt.Fprintf(out, "co_organizer_teams_unknown_left_out: %d\n", r.TeamsUnknown)
	if len(r.UnknownCodes) > 0 {
		fmt.Fprintf(out, "unknown_optional_team_codes: %s\n", strings.Join(r.UnknownCodes, " "))
	}
	fmt.Fprintf(out, "news_rows_not_imported: %d\n", len(plan.News))
}

// findImportActor is the importing person: an id, or the e-mail of exactly
// one active account; either an account core may attribute activity to.
func findImportActor(ctx context.Context, users instagramImportUsers, value string) (uuid.UUID, error) {
	if id, err := uuid.Parse(value); err == nil {
		ok, err := users.CanAttribute(ctx, id)
		if err != nil {
			return uuid.Nil, err
		}
		if !ok {
			return uuid.Nil, errors.New("not an active core account")
		}
		return id, nil
	}
	if !strings.Contains(value, "@") {
		return uuid.Nil, errors.New("give a core id or an e-mail address")
	}
	found, err := users.FindByEmail(ctx, value)
	if err != nil {
		return uuid.Nil, err
	}
	var ids []uuid.UUID
	for _, u := range found {
		if ok, err := users.CanAttribute(ctx, u.ID); err != nil {
			return uuid.Nil, err
		} else if ok {
			ids = append(ids, u.ID)
		}
	}
	if len(ids) != 1 {
		return uuid.Nil, fmt.Errorf("the e-mail names %d active accounts, not exactly one", len(ids))
	}
	return ids[0], nil
}
