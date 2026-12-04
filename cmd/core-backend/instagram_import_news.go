package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/instagramimport"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The import's parts (-part): the Events (ticket 03) and the News (ticket
// 19), run one after the other with the same plan and package.
const (
	instagramImportPartEvents = "events"
	instagramImportPartNews   = "news"
)

// The News import's wait for the publisher (per News): it runs a
// publisher pass itself and looks every poll until inscribed has the
// News, at most wait.
const (
	instagramNewsWait = 5 * time.Minute
	instagramNewsPoll = 2 * time.Second
)

// instagramNewsService is what the News import asks of core's News
// service.
type instagramNewsService interface {
	instagramimport.NewsService
	CanImport(p authz.Principal) bool
	Enabled() bool
	PublisherOn() bool
	PublishPass(ctx context.Context) (news.PublisherReport, error)
}

// instagramNewsDeps are what the News import writes with.
type instagramNewsDeps struct {
	Users instagramImportUsers
	// Principal is the importing person as Keycloak reads them now
	// (identity's PrincipalFor): their Groups and core's roles.
	Principal func(ctx context.Context, id uuid.UUID) (authz.Principal, error)
	News      instagramNewsService
	Uploads   instagramimport.MediaUploader
	// TeamID finds a related Team's Group id by its code (nil: none is
	// found).
	TeamID func(ctx context.Context, code string) (uuid.UUID, bool, error)
	Now    func() time.Time
	Pacer  *instagramimport.Pacer
	// Sleep waits between two looks at the publisher; Wait and Poll bound
	// them.
	Sleep      func(ctx context.Context, d time.Duration) error
	Wait, Poll time.Duration
}

// runInstagramNewsImport wires the News import to core's database, the
// public bucket, Keycloak (the person's rights, the related Teams) and
// core's News service with its publisher, as the server makes them.
func runInstagramNewsImport(ctx context.Context, options instagramImportOptions, pool *pgxpool.Pool, getenv func(string) string,
	out io.Writer) int {
	deps, err := instagramNewsWiring(pool, getenv, out)
	if err != nil {
		fmt.Fprintf(out, "%s: %v\n", instagramImportCommandName, err)
		return 2
	}
	return instagramNewsCommand(ctx, options, out, deps)
}

func instagramNewsWiring(pool *pgxpool.Pool, getenv func(string) string, out io.Writer) (instagramNewsDeps, error) {
	// The Media upload as the Events': R2 only, the reviewed catalogue.
	base, err := instagramImportWiring(pool, getenv)
	if err != nil {
		return instagramNewsDeps{}, err
	}
	keycloakConfig, missing, err := keycloakFromEnv(getenv)
	if len(missing) > 0 {
		return instagramNewsDeps{}, fmt.Errorf("%s needed: the importing person's rights are read from Keycloak", strings.Join(missing, ", "))
	}
	if err != nil {
		return instagramNewsDeps{}, err
	}
	policy := authz.DefaultPolicy()
	if policy.RoleMode, err = authz.ParseRoleMode(getenv(authz.RoleModeEnv)); err != nil {
		return instagramNewsDeps{}, err
	}
	if policy.PrivilegedRoots, err = authz.PrivilegedRootsFromEnv(getenv); err != nil {
		return instagramNewsDeps{}, err
	}
	if policy.PrivilegedReaderRoots, err = authz.PrivilegedReaderRootsFromEnv(getenv, policy.PrivilegedRoots); err != nil {
		return instagramNewsDeps{}, err
	}
	if policy.TeamDelegation, err = authz.ParseTeamDelegation(getenv(authz.TeamDelegationEnv)); err != nil {
		return instagramNewsDeps{}, err
	}
	delegationOptions, err := identity.TeamDelegationOptionsFromEnv(getenv)
	if err != nil {
		return instagramNewsDeps{}, err
	}
	keycloak := identity.NewKeycloak(keycloakConfig)
	tree := identity.NewTeamTree(keycloak, identity.TeamTreeOptions{})
	// The server's authorizer: the person's own rights decide the News
	// (news:manage, news:approve), never the command's.
	az := authz.NewAuthorizer(policy, authz.WithTeamTree(tree), authz.WithTeamSettings(tree))
	delegation := identity.NewTeamDelegation(policy, keycloak, keycloak, delegationOptions)
	mode, err := news.ModeFromEnv(getenv)
	if err != nil {
		return instagramNewsDeps{}, err
	}
	surfaces, err := news.LoadSurfaces()
	if err != nil {
		return instagramNewsDeps{}, err
	}
	if surfaces, err = surfaces.WithRoots(getenv(news.SurfaceRootsEnv)); err != nil {
		return instagramNewsDeps{}, err
	}
	inscribed, err := newsPublisher(getenv, mode)
	if err != nil {
		return instagramNewsDeps{}, err
	}
	catalogue, err := media.LoadCatalogue()
	if err != nil {
		return instagramNewsDeps{}, err
	}
	_, cdnBase, err := media.BlobAndCDN(getenv)
	if err != nil {
		return instagramNewsDeps{}, err
	}
	addressMode, err := media.ImageAddressModeFromEnv(getenv)
	if err != nil {
		return instagramNewsDeps{}, err
	}
	newsStore := news.NewPostgresStore(pool)
	mediaStore := media.NewPostgresStore(pool)
	svc, err := news.NewService(news.Options{
		Mode: mode, Store: newsStore, Dir: delegation, Authz: az,
		Events: event.NewPostgresStore(pool), Seasons: season.NewPostgresStore(pool), Surfaces: surfaces,
		Media: news.MediaLookup{Media: mediaStore, Linked: newsStore,
			Addresses: media.Addresses{Base: cdnBase, Mode: addressMode, Catalogue: catalogue}},
		Outbox: news.PostgresOutbox{}, Inscribed: inscribed,
		// The publisher's lines: ids, slugs and failure classes.
		Logf: func(format string, args ...any) { fmt.Fprintf(out, "publisher: "+format+"\n", args...) },
	})
	if err != nil {
		return instagramNewsDeps{}, err
	}
	users := user.NewPostgresStore(pool)
	people := identity.NewServiceWithOptions(keycloak, users, az, identity.Options{})
	teamID := func(ctx context.Context, code string) (uuid.UUID, bool, error) {
		path, ok := tree.TeamPath(code)
		if !ok {
			return uuid.Nil, false, nil
		}
		g, err := keycloak.GetGroup(ctx, path)
		if errors.Is(err, identity.ErrNotFound) {
			return uuid.Nil, false, nil
		}
		if err != nil {
			return uuid.Nil, false, err
		}
		// A Team as a News's related Team is one: the News service's own
		// read of it.
		if _, err := delegation.WorkspaceGroup(ctx, g.ID); errors.Is(err, identity.ErrNotFound) {
			return uuid.Nil, false, nil
		} else if err != nil {
			return uuid.Nil, false, err
		}
		id, err := uuid.Parse(g.ID)
		return id, err == nil, nil
	}
	return instagramNewsDeps{
		Users: base.Users, Principal: people.PrincipalFor, News: svc, Uploads: base.Uploads, TeamID: teamID,
		Now: time.Now, Pacer: base.Pacer, Sleep: instagramSleep, Wait: instagramNewsWait, Poll: instagramNewsPoll,
	}, nil
}

func instagramSleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// instagramNewsCommand imports the plan's News (ticket 19). It prints
// counts and ids only, never a title, a text or a name.
func instagramNewsCommand(ctx context.Context, o instagramImportOptions, out io.Writer, deps instagramNewsDeps) int {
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
	rows, err := instagramimport.ReadNews(plan, runAt)
	if err != nil {
		fmt.Fprintln(out, err)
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
	principal, err := deps.Principal(ctx, actor)
	if err != nil {
		fmt.Fprintf(out, "actor: rights not read (%v)\n", err)
		return 2
	}
	if o.apply {
		fmt.Fprintln(out, "Instagram import, news")
	} else {
		fmt.Fprintln(out, "Instagram import, news: dry run (add -apply to write)")
	}
	fmt.Fprintf(out, "plan_sha256: %s\n", plan.SHA256)
	fmt.Fprintf(out, "run_at: %s\n", runAt.Format(time.RFC3339))
	fmt.Fprintf(out, "actor: %s\n", actor)
	if !deps.News.CanImport(principal) {
		fmt.Fprintln(out, "actor_rights: missing")
		fmt.Fprintln(out, "actor: the importing person needs news:manage and news:approve (YK or ADMIN)")
		return 2
	}
	fmt.Fprintln(out, "actor_rights: news:manage news:approve")
	onOff := map[bool]string{false: "off", true: "on"}
	fmt.Fprintf(out, "news_workflow: %s\n", onOff[deps.News.Enabled()])
	fmt.Fprintf(out, "publisher: %s\n", onOff[deps.News.PublisherOn()])
	sinceText := "none"
	if !o.since.IsZero() {
		sinceText = o.since.Format(time.DateOnly)
	}
	fmt.Fprintf(out, "since: %s\n", sinceText)
	images, total, err := pkg.CheckNewsFiles(rows)
	if err != nil {
		fmt.Fprintf(out, "package: %v\n", err)
		return 2
	}
	fmt.Fprintf(out, "package_images: %d\n", images)
	fmt.Fprintf(out, "package_bytes: %d\n", total)
	if o.apply && !deps.News.PublisherOn() {
		// Without the publisher the News would stay in core, out of
		// inscribed's order: nothing is written.
		fmt.Fprintln(out, "stopped: NEWS_WORKFLOW is not on or the publisher is not configured (NEWS_INSCRIBED_URL); nothing written")
		fmt.Fprintln(out, "result: stopped")
		return 2
	}
	// The audit rows name the plan (their correlation id and notes).
	ctx = news.WithCorrelationID(ctx, instagramImportCommandName+":"+plan.SHA256[:16])
	importer := instagramimport.NewsImport{
		News: deps.News, Actor: principal, Plan: plan.SHA256, TeamID: deps.TeamID, Since: o.since,
		Logf: func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) },
	}
	if o.apply {
		pacer := deps.Pacer
		pacer.Waited = func(d time.Duration) {
			fmt.Fprintf(out, "waiting %s: at most %d uploads in %s\n", d.Round(time.Second), pacer.Limit, pacer.Window)
		}
		importer.Upload = &instagramimport.Uploader{Media: deps.Uploads, Package: pkg, Pacer: pacer, Actor: authz.Principal{ID: actor.String()}}
		importer.Published = func(ctx context.Context, id uuid.UUID) error {
			return waitInscribed(ctx, deps, id)
		}
	}
	report, runErr := importer.Run(ctx, rows, o.apply)
	printInstagramNewsReport(out, rows, report, importer.Upload)
	if runErr != nil {
		fmt.Fprintf(out, "stopped: %v\n", runErr)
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

// waitInscribed runs the publisher and waits until inscribed has the News
// id: its record live there. A job that stopped ends the wait at once; one
// that fails is tried again by the publisher (1, 2, 5 minutes) while the
// wait lasts (deps.Wait). Either way the same command goes on later.
func waitInscribed(ctx context.Context, deps instagramNewsDeps, id uuid.UUID) error {
	deadline := deps.Now().Add(deps.Wait)
	for {
		// The publisher of this process takes the due jobs as every core's
		// does (the server's may take it first: the state below tells). A
		// pass's error may be another News's job: this News's own job
		// state below decides, never the pass's.
		if _, err := deps.News.PublishPass(ctx); err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		st, err := deps.News.ImportState(ctx, id)
		if err != nil {
			return fmt.Errorf("news %s: read: %w", id, err)
		}
		switch {
		case st.InscribedLive:
			return nil
		case st.JobState == "stopped":
			return fmt.Errorf("news %s: its publication stopped (%s): inscribed refused it", id, st.JobError)
		case !deps.Now().Before(deadline) && st.JobError != "":
			return fmt.Errorf("news %s: not in inscribed after %s: its publication failed %d times (%s); the publisher tries again on its own",
				id, deps.Wait, st.JobAttempts, st.JobError)
		case !deps.Now().Before(deadline):
			return fmt.Errorf("news %s: not in inscribed after %s", id, deps.Wait)
		}
		if err := deps.Sleep(ctx, deps.Poll); err != nil {
			return err
		}
	}
}

func printInstagramNewsReport(out io.Writer, plan instagramimport.NewsPlan, r instagramimport.NewsReport, upload *instagramimport.Uploader) {
	fmt.Fprintf(out, "news_plan: %d\n", r.Plan+len(plan.Skipped))
	fmt.Fprintf(out, "news_skipped: %d\n", len(plan.Skipped))
	for _, why := range plan.Skipped {
		fmt.Fprintf(out, "  news_skipped_row %s\n", why)
	}
	fmt.Fprintf(out, "news_before_since: %d\n", r.BeforeSince)
	fmt.Fprintf(out, "news_create: %d\n", r.Create)
	kinds := []string{}
	for _, k := range []string{news.KindHaber, news.KindDuyuru} {
		kinds = append(kinds, fmt.Sprintf("%s %d", k, r.Kinds[k]))
	}
	fmt.Fprintf(out, "news_create_kinds: %s\n", strings.Join(kinds, ", "))
	fmt.Fprintf(out, "news_finish: %d\n", r.Finish)
	fmt.Fprintf(out, "news_waiting_inscribed: %d\n", r.Waiting)
	fmt.Fprintf(out, "news_done: %d\n", r.Done)
	fmt.Fprintf(out, "news_archived: %d\n", r.Archived)
	fmt.Fprintf(out, "news_unpublished: %d\n", r.Unpublished)
	for _, why := range r.LeftOut {
		fmt.Fprintf(out, "  news_left_out_row %s\n", why)
	}
	fmt.Fprintf(out, "news_published: %d\n", r.Published)
	fmt.Fprintf(out, "news_out_of_order: %d\n", r.OutOfOrder)
	fmt.Fprintf(out, "images: %d\n", r.Images)
	uploaded := 0
	if upload != nil {
		uploaded = upload.Uploaded
	}
	fmt.Fprintf(out, "images_uploaded: %d\n", uploaded)
	fmt.Fprintf(out, "images_withheld_no_consent: %d\n", plan.Withheld)
	fmt.Fprintf(out, "related_teams: %d\n", r.RelatedTeams)
	fmt.Fprintf(out, "related_teams_unknown_left_out: %d\n", r.RelatedUnknown)
	codes := slices.Clone(r.UnknownCodes)
	slices.Sort(codes)
	fmt.Fprintf(out, "related_team_codes_unknown: %s\n", strings.Join(codes, " "))
	fmt.Fprintf(out, "news_too_many_related_teams: %d\n", r.TooManyTeams)
}
