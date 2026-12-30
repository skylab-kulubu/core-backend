package httpx

import (
	"context"
	"errors"
	"log"
	"reflect"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/etag"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/accessrequest"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/apppref"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/clientconfig"
	"github.com/skylab-kulubu/core-backend/internal/clientip"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/consent"
	"github.com/skylab-kulubu/core-backend/internal/dashboard"
	"github.com/skylab-kulubu/core-backend/internal/editablesites"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/eventmail"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/health"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mapregion"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
	"github.com/skylab-kulubu/core-backend/internal/middlewares"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/openapi"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/shell"
	"github.com/skylab-kulubu/core-backend/internal/shorturl"
	"github.com/skylab-kulubu/core-backend/internal/skypass"
	"github.com/skylab-kulubu/core-backend/internal/subjectrequest"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketimage"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/ticketqr"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// UserSync is the user sync (docs/user-sync.md): JIT wakes it when it opens a
// row, and /v1/metrics carries its counters.
type UserSync interface {
	Wake()
	Prometheus() string
}

type Deps struct {
	Users    user.Service
	Identity identity.Service
	// UserAccounts serves the person card's account routes
	// (docs/user-accounts.md) and writes PATCH /v1/users/{id}'s names to
	// Keycloak; nil leaves them out.
	UserAccounts *identity.UserAccounts
	Events       event.Service
	Seasons      season.Service
	Tickets      ticket.Service
	Competitors  competitor.Service
	Competitions competition.Service
	// FeedbackInvites reads the Events' feedback invite counts; nil leaves
	// GET /v1/events/{id}/feedback out.
	FeedbackInvites handlers.FeedbackCounter
	// FeedbackSender sends a feedback form at once ("Şimdi gönder"); nil
	// leaves its two routes out.
	FeedbackSender handlers.FeedbackSender
	// FeedbackReminders cancels the reminders of a feedback form the panel
	// closed; nil leaves its two routes out.
	FeedbackReminders handlers.FeedbackReminders
	// FormBackfills serves POST /v1/events/{id}/forms/{formId}/backfill
	// (docs/form-pulls.md); nil leaves it out.
	FormBackfills handlers.FormBackfills
	// FormMappings serves the form mapping routes under
	// /v1/events/{id}/forms/{formId} (docs/form-mappings.md); nil leaves
	// them out.
	FormMappings handlers.FormMappings
	// FormRespondents serves the Unticketed respondent routes under
	// /v1/events/{id}/respondents (docs/form-respondents.md); nil leaves
	// them out.
	FormRespondents handlers.FormRespondents
	// EventMessages serves the organizer and Ticket holder views. Nil
	// while EVENT_MESSAGES is off or the worker is unavailable.
	EventMessages handlers.EventMessages
	// Raffles serves an Event's raffles under /v1/events/{id}/raffles
	// (docs/raffle.md); nil leaves them out.
	Raffles                handlers.Raffles
	Media                  media.Service
	URLs                   shorturl.Service
	Certificates           certificate.Service
	SkyPass                skypass.Service
	UserSync               UserSync
	EventMail              eventmail.Service
	ParseToken             func(string) (authn.Identity, error)
	URLAttributionGuard    handlers.URLAttributionGuard
	AccountAccessGate      accessgate.Reader
	AccountAccessMetrics   *accessgate.Metrics
	SelfDeletion           handlers.AccountDeletionService
	ParseSelfDeleteContext func(string, string) (authn.Identity, error)
	// ParseSelfDeleteSudo verifies the self-delete bearer with a sky-account
	// Sudo mode token (`X-Sky-Sudo`) instead of a fresh ID token. Nil refuses
	// every sudo proof.
	ParseSelfDeleteSudo func(context.Context, string, string) (authn.Identity, error)
	// ParseSelfDeleteBearer verifies the self-delete bearer alone, with the
	// sudo path's local rules, so a retry of an idempotency key Core already
	// accepted is answered after the deletion closed the session its sudo
	// proof is bound to. Nil (or a nil ParseSelfDeleteSudo) turns that off.
	ParseSelfDeleteBearer func(string) (authn.Identity, error)

	// TrustedProxies are the peers allowed to speak for a client through
	// `X-Forwarded-For`. An empty value falls back to clientip.Default();
	// a set one also serves its metrics on /v1/metrics.
	TrustedProxies clientip.Ranges

	// AccountErasureMetrics are the account erasure watchdog's gauges. Nil
	// while the erasure worker is off.
	AccountErasureMetrics interface{ Prometheus() string }

	// RetentionMetrics are the periodic destruction run's metrics
	// (docs/retention-sweep.md). Nil while RETENTION_SWEEP_MODE is off.
	RetentionMetrics interface{ Prometheus() string }

	// EventsMetrics are the Integration events consumer's state and
	// counters and its records' cleanup (docs/integration-events.md),
	// served on /v1/metrics. Nil leaves them out.
	EventsMetrics interface{ Prometheus() string }

	// MediaCDNPurgeMetrics are the media CDN purge's counters. Nil while
	// the purge is off.
	MediaCDNPurgeMetrics interface{ Prometheus() string }

	// TeamMailMetrics are the team membership mail's counters
	// (docs/team-membership-mail.md). Nil publishes none.
	TeamMailMetrics interface{ Prometheus() string }

	// AccessReviews keeps the access reviews (docs/access-reviews.md,
	// ACCESS_REVIEWS_MODE); off, its routes are not served.
	AccessReviews *accessreview.Service
	// ManagementTerms keeps the management membership terms
	// (docs/management-membership-terms.md): its metrics on /v1/metrics,
	// the capabilities' expiredManagementMemberships and, in apply mode,
	// the /v1/management-memberships routes. Nil serves none of them.
	ManagementTerms *membershipterm.Service
	// TeamInvitations serves the team invitations while TEAM_INVITATIONS is
	// on (docs/team-invitations.md).
	TeamInvitations *teaminvite.Service
	// ClubMembershipMails sends a club membership's mail again
	// (docs/club-membership.md "Mails"); nil while the mails are off, and
	// the route is not served.
	ClubMembershipMails handlers.ClubMembershipMails
	// ClubMembershipRenewals sends the mail that asks last year's members to
	// renew (docs/club-membership.md "The renewal mail"). Nil serves no route:
	// 404.
	ClubMembershipRenewals handlers.ClubMembershipRenewals
	// AccessRequests serves the requests to join a Team, and the
	// capabilities' pendingAccessRequests, while ACCESS_REQUESTS is on
	// (docs/access-requests.md).
	AccessRequests *accessrequest.Service
	// ClubMembership serves the yearly club memberships, nil while
	// CLUB_MEMBERSHIP is off (docs/club-membership.md).
	ClubMembership handlers.Memberships

	// TeamDelegationMetrics count the client roles nobody has classified
	// that team delegation's protection reads found
	// (docs/team-delegation.md). Nil publishes none.
	TeamDelegationMetrics interface{ Prometheus() string }

	// MediaUploadLimiter is each person's single-step upload budget. Nil
	// uses media.DefaultUploadLimits.
	MediaUploadLimiter *media.UploadLimiter

	// ServiceClients are the products' service clients: a service
	// account's token of one of them speaks for its product. Nil configures
	// none.
	ServiceClients authz.ServiceClients

	// MediaLookupsPerMinute is each product's address lookup budget. Zero
	// uses handlers.DefaultMediaLookupsPerMinute.
	MediaLookupsPerMinute int

	// GuestApplyMetrics counts Guest apply requests by caller class and
	// outcome, and serves them on /v1/metrics. Nil counts into nothing.
	GuestApplyMetrics *handlers.GuestApplyMetrics

	// SkyPassWalletMetrics are SkyPass in Google Wallet's and Apple Wallet's
	// counters (docs/skypass-google-wallet.md, docs/skypass-apple-wallet.md),
	// served on /v1/metrics. Nil leaves them out.
	SkyPassWalletMetrics interface{ Prometheus() string }

	// TicketPage answers the ticket page's public routes
	// (/v1/public/tickets/{key}, docs/ticket-page.md). Nil serves none.
	TicketPage *ticketpage.Service
	// TicketImages answers /v1/events/{id}/ticket-image, the image of the
	// PDF ticket's band (docs/ticket-image.md). Nil serves none.
	TicketImages *ticketimage.Service
	// MapRegions are the club's map regions (/v1/map-regions,
	// docs/event-map.md). Nil serves none.
	MapRegions *mapregion.Service
	// TicketQR is the Ticket QR's signer: its public keys join the JWKS.
	// Nil publishes only SkyPass's.
	TicketQR *ticketqr.Signer
	// DoorScanMetrics counts Ticket QR scans by outcome
	// (skylab_door_scans_total). Nil counts none.
	DoorScanMetrics interface{ Prometheus() string }
	// GuestCheckInMetrics counts guest self check-ins by door QR presence
	// and outcome, and serves them on /v1/metrics
	// (docs/guest-self-check-in.md). Nil leaves them out.
	GuestCheckInMetrics interface{ Prometheus() string }

	// AttendanceDisplays are the Events' attendance display links and their
	// screens (docs/attendance-display.md), their metrics
	// AttendanceDisplayMetrics; nil (ATTENDANCE_DISPLAY_URL unset) leaves
	// the routes out.
	AttendanceDisplays       handlers.AttendanceDisplays
	AttendanceDisplayMetrics interface{ Prometheus() string }
	// DoorQRLimits are the door QR routes' budgets. Nil uses
	// handlers.DefaultDoorQRLimits.
	DoorQRLimits *handlers.DoorQRLimits

	// GroupOverage reads the Groups of a person whose token carries the
	// Group overage marker instead of the groups claim (ADR-0059), and
	// serves its counters on /v1/metrics. Nil refuses every marked token
	// with 503; tokens with their groups claim do not use it.
	GroupOverage *identity.OverageGroups

	// Dashboard answers the admin panel's summary
	// (docs/dashboard-summary.md). Nil leaves the route out.
	Dashboard dashboard.Service

	// Authz is the authorizer every service decides with; the capabilities
	// route answers from it (docs/authz-roles.md). Nil leaves
	// /v1/users/me/capabilities unserved: 404.
	Authz authz.Authorizer

	// EditableSites answers the capabilities route's editableSites: the
	// configured Site clients the caller holds cms:access on, a hint for
	// the UI (docs/authz-roles.md). Nil answers an empty list.
	EditableSites *editablesites.Sites

	// Shell answers the apps of GET /v1/users/me/shell, the launcher of
	// every product's header (docs/shell.md). Nil answers no app.
	Shell *shell.Launcher
	// ClientConfig is the mobile app's configuration (GET /v1/client-config,
	// docs/client-config.md). Nil serves the file carried in the binary.
	ClientConfig *clientconfig.Config

	// ShellProfiles reads the profile picture GET /v1/users/me/shell
	// answers, without writing the person's record (the user store). Nil
	// answers no picture.
	ShellProfiles handlers.ShellProfileSource

	// ManagedTeams answers the capabilities route's managedTeams: the Teams
	// the caller is a Leader of, read from Keycloak
	// (docs/team-delegation.md). Nil answers an empty list. It also answers
	// GET /v1/users/{sub}/teams; nil, that route is 503.
	ManagedTeams *identity.TeamDelegation

	// AttendanceMail answers the capabilities route's features: whether a
	// scan queues the door's mails now (docs/attendance-mail.md). Nil
	// answers both off.
	AttendanceMail handlers.AttendanceMailSource

	// AppAssignments mounts the app assignment routes (APP_ASSIGNMENTS=on,
	// docs/app-assignments.md). Off they are not served: 404.
	AppAssignments bool

	// AuthzRoleMetrics are the role mode and its disagreements, served on
	// /v1/metrics. Nil serves nothing.
	AuthzRoleMetrics *authz.RoleMetrics

	// GithubActivity is the club's GitHub activity for the admin dashboard
	// (docs/github-activity.md). Nil (its settings unset) leaves
	// /v1/dashboard/github-activity unserved: 404.
	GithubActivity handlers.GithubActivitySource

	// SubjectRequests is the register of KVKK md. 11 data subject requests
	// (docs/subject-requests.md). Nil leaves /v1/subject-requests unserved.
	SubjectRequests subjectrequest.Service

	// PublicCompetitions serves the published competition results to anyone
	// (docs/public-competitions.md). Nil (PUBLIC_COMPETITIONS off) answers
	// its routes 404.
	PublicCompetitions *competition.Public

	// CompetitionSubmissions serves what the Entrants hand in for a Stage
	// (docs/competition-submissions.md). Nil (COMPETITION_SUBMISSIONS off)
	// leaves its routes unserved.
	CompetitionSubmissions *competition.Submissions

	// CompetitionJudging serves who judges a Competition and what its judges
	// do, and answers the panel's competition.judge
	// (docs/competition-judging.md). Nil (COMPETITION_JUDGING off) leaves its
	// routes unserved and the key out.
	CompetitionJudging *competition.Judging

	// CompetitionPredictions serves the files of predictions of a Stage and its
	// answer key (docs/competition-predictions.md). Nil (COMPETITION_METRIC off)
	// leaves its routes unserved.
	CompetitionPredictions *competition.Predictions

	// CompetitionTeamSignup serves the teams competitors make themselves
	// (docs/competition-team-signup.md). Nil (COMPETITION_TEAM_SIGNUP off)
	// leaves its routes unserved.
	CompetitionTeamSignup *competition.TeamSignup

	// CompetitionFlags serves the tasks solved by their flags
	// (docs/competition-flags.md). Nil (COMPETITION_CTF off, or without its
	// key) leaves its routes unserved.
	CompetitionFlags *competition.Flags

	// ProblemReports serves a person's own reports when PROBLEM_REPORTS is on.
	ProblemReports *problemreport.Service
	// ProblemReportTeams shares the same switch. It also supplies the
	// panel's two problemReport keys in the capabilities answer.
	ProblemReportTeams handlers.ProblemReportTeams
	// ProblemReportImages is provided only when reports can accept private
	// screenshots and the record-scoped reader is ready.
	ProblemReportImages handlers.ProblemReportImages

	// Consents keeps contact consents (docs/contact-consents.md). Nil or
	// off (CONTACT_CONSENT_KEY unset) answers its routes 503 and records
	// no Guest apply consent.
	Consents *consent.Service

	// CommunicationPreferences keeps the Announcement preference
	// (docs/communication-preferences.md). Nil or off (COMMUNICATION_PREFERENCE_KEY unset)
	// answers its routes 503.
	CommunicationPreferences *commpref.Service

	// AppPreferences keeps App preferences (docs/app-preferences.md, ADR
	// 0081). Nil or off (APP_PREFERENCE_CLIENTS unset) leaves its routes
	// unserved: 404.
	AppPreferences *apppref.Service

	// Audience resolves a News send's audience for SkyNotify's service account
	// (docs/news-audience.md). Nil or off answers POST /v1/audiences/resolve
	// 503.
	Audience *commpref.Audience

	// Recipients answers SkyNotify's service account, for the recipients a
	// sender chose, which are a person and whether the mail may go to each
	// (docs/news-audience.md, "Recipients"). Nil or off answers POST
	// /v1/audiences/recipients/resolve 503.
	Recipients *commpref.Recipients

	// ClubMembers answers SkyMail's service account: who of the people it
	// names is a Member, in YK and enabled, and who is in YK
	// (docs/club-members.md). Nil answers POST /v1/members/resolve, GET
	// /v1/members/yk and GET /v1/members 503.
	ClubMembers *identity.ClubMembers

	// TrackingWithdrawalMetrics are the tracking withdrawals' counters and
	// backlog (docs/communication-preferences.md, "Tracking"), served on
	// /v1/metrics. Nil leaves them out.
	TrackingWithdrawalMetrics interface{ Prometheus() string }

	// OutboxMetrics are every outbox's backlog and give-ups in the same
	// families (docs/outbox-metrics.md), served on /v1/metrics. Nil leaves
	// them out.
	OutboxMetrics interface{ Prometheus() string }

	// MediaDecodeMetrics are the media decode budget's state and counters
	// (docs/media-lifecycle.md, "Decode budget"), served on /v1/metrics.
	// Nil leaves them out.
	MediaDecodeMetrics interface{ Prometheus() string }

	// MemoryMetrics are core's soft memory limit, its container's limit and
	// the memory the Go runtime holds (docs/memory-limit.md), served on
	// /v1/metrics. Nil leaves them out.
	MemoryMetrics interface{ Prometheus() string }

	// AttendanceMailMetrics is the day's summary's counter
	// (docs/attendance-mail.md), served on /v1/metrics. Nil leaves it out.
	AttendanceMailMetrics interface{ Prometheus() string }

	// EventMapMetrics are the Event map worker's counters
	// (docs/event-map.md), served on /v1/metrics. Nil leaves them out.
	EventMapMetrics interface{ Prometheus() string }

	// CertificateMetrics are the automatic attendance finalization's
	// counters (docs/certificate-rule.md), served on /v1/metrics. Nil
	// leaves them out.
	CertificateMetrics interface{ Prometheus() string }

	// Workspace is the team workspace (docs/team-workspace.md): its routes
	// while TEAM_WORKSPACE is pilot or on, and the capabilities' workspace
	// field. Nil, or off, serves none: 404.
	Workspace *workspace.Service

	// News is the News workflow's foundation (docs/news-workflow.md): its
	// routes while NEWS_WORKFLOW is on, and the capabilities' news field.
	// Nil, or off, serves none: 404.
	News *news.Service

	// Readiness is GET /v1/ready's database and shutdown check, asked
	// before the account access gate (internal/health). Nil leaves the
	// gate's check alone. /v1/health (liveness) asks nothing.
	Readiness *health.Readiness

	// Observability is the HTTP observability (skykit-go obs,
	// docs/observability.md): the first middleware, before recover, and its
	// families and the Go runtime's on /v1/metrics. Nil still runs a
	// middleware of its own (the request id, the access line) and serves
	// none of those families.
	Observability *obs.HTTP

	// OpenAPIIssuer is the realm core verifies tokens against; GET
	// /v1/openapi.json names it in the OAuth addresses. Empty leaves the
	// production realm the document was built with.
	OpenAPIIssuer string
}

// A nil concrete service can still be carried by a non-nil interface.
// Enable upload, submission and reading together or leave all three off.
func problemReportUploads(deps Deps) (handlers.ProblemReportUploads, error) {
	nilDep := func(dep any) bool {
		value := reflect.ValueOf(dep)
		switch value.Kind() {
		case reflect.Invalid:
			return true
		case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
			return value.IsNil()
		}
		return false
	}
	if deps.ProblemReports == nil {
		return nil, errors.New("PROBLEM_REPORTS is off")
	}
	if !deps.ProblemReports.ImagesEnabled() {
		return nil, errors.New("the report service takes no screenshots")
	}
	if nilDep(deps.ProblemReportImages) || !deps.ProblemReportImages.ImagesEnabled() {
		return nil, errors.New("the team report reader is not ready: it needs the directory's team reads")
	}
	uploads, ok := deps.Media.(handlers.ProblemReportUploads)
	if !ok || nilDep(uploads) {
		return nil, errors.New("the media service cannot take them")
	}
	if ready, ok := uploads.(interface{ ProblemReportImagesReadiness() error }); ok {
		switch err := ready.ProblemReportImagesReadiness(); {
		case errors.Is(err, media.ErrPurposeUnknown):
			return nil, errors.New("the media service has the switch off")
		case errors.Is(err, media.ErrPurposeNeedsScanner), errors.Is(err, media.ErrPrivateMediaDisabled):
			return nil, err
		case err != nil:
			return nil, errors.New("the media service cannot check who uploads")
		}
	}
	if !uploads.ProblemReportImagesEnabled() {
		return nil, errors.New("the media service is not ready")
	}
	return uploads, nil
}

// ProblemReportImageRoutes is nil when New serves the screenshot routes
// (docs/problem-reports.md "Screenshots"), otherwise why it does not: the
// same decision, for core's startup log.
func ProblemReportImageRoutes(deps Deps) error {
	_, err := problemReportUploads(deps)
	return err
}

func New(deps Deps) *fiber.App {
	if deps.ParseToken == nil {
		deps.ParseToken = func(string) (authn.Identity, error) {
			return authn.Identity{}, authn.ErrInvalidToken
		}
	}
	trustedProxies := deps.TrustedProxies
	if trustedProxies.Empty() {
		trustedProxies = clientip.Default()
	}
	// The edge proxy discards a caller-supplied `X-Forwarded-For` and writes
	// its own, so the header is only worth reading when the connection came
	// from one of the trusted proxies, which TRUSTED_PROXY_RANGES may name by
	// host (their addresses move). That decision is clientip's alone: Fiber
	// believes no forwarded header, and c.IP() is the socket's address.
	app := fiber.New(fiber.Config{
		ErrorHandler: handlers.ErrorHandler,
		// Fiber's 4 MiB default rejected media the service accepts. Leave room
		// for the multipart envelope around the largest allowed file.
		BodyLimit: handlers.UploadBody,
		// Fiber's 4 KiB read buffer also caps the request headers, and an
		// admin's bearer (past 3 KB) plus the browser's .yildizskylab.com
		// cookies ran over it: every call answered 431. 16 KiB matches
		// Node's default, which the Next.js frontends already accept.
		ReadBufferSize: 16 << 10,
		// Fiber hands out route parameters, query values, headers and bodies
		// that share the request's bytes, which it reuses for the next
		// request: one kept in a cache or a counter past the handler turned
		// into another request's value. Immutable makes them copies. Uploads
		// are not copied (FormFile and MultipartForm read the request
		// itself); a JSON body is copied on every c.Body() call, so a check
		// that only needs the body's length or bytes within the handler
		// reads it without a copy (handlers.requestBody).
		Immutable: true,
	})
	// First, before recover: it sees a recovered panic's 500, and its
	// X-Request-Id (the caller's when valid, else a new one) is the
	// request's id everywhere after it (obs.RequestID).
	httpObs := deps.Observability
	if httpObs == nil {
		httpObs = obs.NewHTTP(obs.HTTPOptions{})
	}
	app.Use(httpObs.Middleware())
	app.Use(recover.New())
	// Every route that takes a body names the most it reads, ahead of its
	// budgets and its handler: the server's limit above is sized for
	// uploads, and Immutable makes each c.Body() call a copy. A route whose
	// handler has a finer limit of its own (an attendee import, a News
	// write) takes the next size up, so the handler's own answer stays.
	body16K := handlers.BodyLimit(handlers.SmallBody)
	body256K := handlers.BodyLimit(handlers.MediumBody)
	body1M := handlers.BodyLimit(handlers.LargeBody)
	body4M := handlers.BodyLimit(handlers.ListBody)
	body6M := handlers.BodyLimit(handlers.ImportBody)
	bodyUpload := handlers.BodyLimit(handlers.UploadBody)

	me := handlers.NewMeHandler(deps.Users, deps.Media)
	ident := handlers.NewIdentityHandler(deps.Identity)
	if deps.UserAccounts != nil {
		ident.WithAccounts(deps.UserAccounts)
	}
	teams := handlers.NewTeamHandler(deps.Identity)
	events := handlers.NewEventHandler(deps.Events)
	seasons := handlers.NewSeasonHandler(deps.Seasons, deps.Events)
	schedule := handlers.NewScheduleHandler(deps.Events)
	tickets := handlers.NewTicketHandler(deps.Tickets).WithMediaAddresses(func() media.Addresses {
		if deps.Media == nil {
			return media.Addresses{}
		}
		return deps.Media.Addresses()
	})
	competitors := handlers.NewCompetitorHandler(deps.Competitors)
	mediaH := handlers.NewMediaHandler(deps.Media).TrustProxies(trustedProxies)
	urls := handlers.NewURLHandler(deps.URLs, deps.ParseToken, deps.URLAttributionGuard).TrustProxies(trustedProxies)
	var wakeUserSync middlewares.Waker
	if deps.UserSync != nil {
		wakeUserSync = deps.UserSync
	}
	jit := middlewares.NewJIT(deps.Users, wakeUserSync)
	uploadLimiter := deps.MediaUploadLimiter
	if uploadLimiter == nil {
		uploadLimiter = media.NewUploadLimiter(media.DefaultUploadLimits(), time.Now)
	}
	// One budget per person across every single-step upload route. Direct
	// upload (/v1/uploads) stays off it: it has its own budget, kept by the
	// media service (decision Q23), since its bytes never pass through core.
	limitUploads := handlers.LimitMediaUploads(uploadLimiter)
	var certs *handlers.CertificateHandler
	if deps.Certificates != nil {
		certs = handlers.NewCertificateHandler(deps.Certificates)
	}
	var pass *handlers.SkyPassHandler
	if deps.SkyPass != nil {
		pass = handlers.NewSkyPassHandler(deps.SkyPass, deps.Tickets)
		if deps.TicketQR != nil {
			pass.WithTicketQRKeys(deps.TicketQR)
		}
	}

	app.Get("/v1/health", serveHealth)
	// The OpenAPI document (ADR-0102), public: a budget per client, an ETag.
	app.Get("/v1/openapi.json", perClientLimit(trustedProxies), etag.New(), serveOpenAPI(openapi.Document(deps.OpenAPIIssuer)))
	// The mobile app's configuration (docs/client-config.md): public and the
	// same to anyone, ahead of Bearer so an expired token never stands
	// between an old build and its update screen. A budget per client, an
	// ETag.
	if clientConfig, ok := clientConfigOf(deps.ClientConfig); ok {
		app.Get(handlers.ClientConfigPath, perClientLimit(trustedProxies), etag.New(), handlers.NewClientConfigHandler(clientConfig).Get)
	}
	if deps.AccountAccessMetrics != nil || deps.AccountErasureMetrics != nil || deps.GroupOverage != nil || deps.GuestApplyMetrics != nil ||
		deps.GuestCheckInMetrics != nil || deps.AttendanceDisplayMetrics != nil || deps.MediaCDNPurgeMetrics != nil || deps.AuthzRoleMetrics != nil || deps.RetentionMetrics != nil || deps.AccessReviews != nil ||
		deps.SkyPassWalletMetrics != nil || deps.MediaDecodeMetrics != nil || deps.MemoryMetrics != nil || deps.TeamMailMetrics != nil ||
		deps.TeamDelegationMetrics != nil || deps.TrackingWithdrawalMetrics != nil || deps.UserSync != nil || deps.Readiness != nil ||
		deps.EventsMetrics != nil || deps.ManagementTerms != nil || deps.TeamInvitations.Enabled() || deps.AccessRequests.Enabled() || deps.AppPreferences.Enabled() || deps.DoorScanMetrics != nil ||
		deps.EventMapMetrics != nil || deps.AttendanceMailMetrics != nil || deps.CertificateMetrics != nil || deps.OutboxMetrics != nil || deps.News != nil && deps.News.Enabled() {
		// Internal only: the edge answers it 404, and so does core to a request
		// that came through it or from another host (middlewares.InternalOnly).
		app.Get("/v1/metrics", middlewares.InternalOnly(), func(c fiber.Ctx) error {
			c.Set(fiber.HeaderCacheControl, "no-store")
			c.Set(fiber.HeaderContentType, "text/plain; version=0.0.4; charset=utf-8")
			text := deps.AccountAccessMetrics.Prometheus()
			text += mail.URLMissingPrometheus()
			if deps.AccountErasureMetrics != nil {
				text += deps.AccountErasureMetrics.Prometheus()
			}
			text += deps.GroupOverage.Prometheus()
			text += deps.GuestApplyMetrics.Prometheus()
			if deps.GuestCheckInMetrics != nil {
				text += deps.GuestCheckInMetrics.Prometheus()
			}
			if deps.AttendanceDisplayMetrics != nil {
				text += deps.AttendanceDisplayMetrics.Prometheus()
			}
			if deps.DoorScanMetrics != nil {
				text += deps.DoorScanMetrics.Prometheus()
			}
			if deps.MediaCDNPurgeMetrics != nil {
				text += deps.MediaCDNPurgeMetrics.Prometheus()
			}
			text += deps.AuthzRoleMetrics.Prometheus()
			if deps.RetentionMetrics != nil {
				text += deps.RetentionMetrics.Prometheus()
			}
			if deps.SkyPassWalletMetrics != nil {
				text += deps.SkyPassWalletMetrics.Prometheus()
			}
			if deps.MediaDecodeMetrics != nil {
				text += deps.MediaDecodeMetrics.Prometheus()
			}
			if deps.MemoryMetrics != nil {
				text += deps.MemoryMetrics.Prometheus()
			}
			if deps.EventMapMetrics != nil {
				text += deps.EventMapMetrics.Prometheus()
			}
			if deps.AttendanceMailMetrics != nil {
				text += deps.AttendanceMailMetrics.Prometheus()
			}
			if deps.CertificateMetrics != nil {
				text += deps.CertificateMetrics.Prometheus()
			}
			if !deps.TrustedProxies.Empty() {
				text += deps.TrustedProxies.Prometheus()
			}
			if deps.AccessReviews != nil {
				text += deps.AccessReviews.Prometheus()
			}
			if deps.TeamMailMetrics != nil {
				text += deps.TeamMailMetrics.Prometheus()
			}
			if deps.ManagementTerms != nil {
				text += deps.ManagementTerms.Prometheus()
			}
			text += deps.TeamInvitations.Prometheus()
			text += deps.AccessRequests.Prometheus()
			if deps.TeamDelegationMetrics != nil {
				text += deps.TeamDelegationMetrics.Prometheus()
			}
			if deps.News != nil {
				text += deps.News.Prometheus()
			}
			if deps.URLs != nil {
				text += deps.URLs.Prometheus()
			}
			if deps.TrackingWithdrawalMetrics != nil {
				text += deps.TrackingWithdrawalMetrics.Prometheus()
			}
			if deps.UserSync != nil {
				text += deps.UserSync.Prometheus()
			}
			if deps.EventsMetrics != nil {
				text += deps.EventsMetrics.Prometheus()
			}
			if deps.AppPreferences.Enabled() {
				text += deps.AppPreferences.Metrics().Prometheus()
			}
			if deps.OutboxMetrics != nil {
				text += deps.OutboxMetrics.Prometheus()
			}
			text += deps.Readiness.Prometheus()
			if deps.Observability != nil {
				text += deps.Observability.Prometheus() + obs.RuntimePrometheus()
			}
			return c.SendString(text)
		})
	}
	app.Get("/v1/ready", serveReady(deps))
	app.Get("/v1/go/:alias/qr", urls.QR)
	// skyl.app's files for the mobile app (docs/app-links.md), ahead of
	// /v1/go/:alias/:channel, which would take them for a link.
	app.Get(handlers.AppLinksApplePath, handlers.AppLinksApple)
	app.Get(handlers.AppLinksAndroidPath, handlers.AppLinksAndroid)
	if certs != nil {
		// These routes are unauthenticated, so the budget has to follow the
		// person holding the certificate link (perClientLimit).
		publicCertificateLimit := perClientLimit(trustedProxies)
		app.Get("/v1/go/c/:serial", publicCertificateLimit, certs.PublicPage)
		app.Get("/c/:serial", publicCertificateLimit, certs.ShortPublicPage)
		app.Get("/v1/public/certificates/:serial", publicCertificateLimit, certs.PublicVerify)
		app.Get("/v1/certificates/verify/:serial/pdf", publicCertificateLimit, certs.Download)
		app.Get("/v1/certificates/verify/:serial/qr", publicCertificateLimit, certs.QR)
		app.Get("/v1/certificates/verify/:serial", publicCertificateLimit, certs.Verify)
	}
	if deps.TicketPage != nil {
		// The ticket page's routes take no sign-in: the key in the path is
		// the right to read, so the budget follows the client, and the PDF
		// has a budget per key too (docs/ticket-page.md).
		page := handlers.NewTicketPageHandler(deps.TicketPage)
		publicTicketLimit := perClientLimit(trustedProxies)
		app.Get("/v1/public/tickets/:key", publicTicketLimit, page.Page)
		// The mail's QR image comes through a few mail providers' proxy
		// addresses: a budget of its own, larger.
		app.Get("/v1/public/tickets/:key/qr.png", perClientLimitOf(trustedProxies, handlers.TicketQRsPerClientMinute, nil), page.QR)
		app.Get("/v1/public/tickets/:key/pdf", publicTicketLimit, handlers.TicketPDFLimit(), page.PDF)
		// The page polls its own check-ins on the Event's day: many
		// holders behind one address at the door, so a large budget per
		// client and a small one per key.
		app.Get("/v1/public/tickets/:key/check-ins", perClientLimitOf(trustedProxies, handlers.TicketCheckInsPerClientMinute, nil), handlers.TicketCheckInsLimit(), page.CheckIns)
		// The holder cancels from the page (kontenjan-iptal-hatirlatma 03):
		// the key is the right, a small budget per client.
		app.Post("/v1/public/tickets/:key/cancel", body16K, perClientLimitOf(trustedProxies, handlers.TicketCancelsPerClientMinute, nil), page.Cancel)
	}
	if deps.AttendanceDisplays != nil {
		// An attendance display's screen takes no sign-in: the key in the
		// path is the right to read. A budget per client address, and one
		// per link (docs/attendance-display.md).
		app.Get("/v1/attendance-displays/:displayKey/current", perClientLimit(trustedProxies), handlers.AttendanceDisplayLimit(),
			handlers.NewAttendanceDisplayHandler(deps.AttendanceDisplays).Current)
	}
	// The calendar feed (docs/public-events.md): no sign-in, the same to
	// anyone. A budget per client address, and an ETag a subscriber's
	// client revalidates with.
	app.Get("/v1/public/events.ics", perClientLimit(trustedProxies), etag.New(), events.Calendar)
	// The published competition results (docs/public-competitions.md), the
	// same to anyone too: one budget per client address for all.
	publicResults := handlers.NewPublicCompetitionHandler(deps.PublicCompetitions)
	publicResultsLimit, publicResultsETag := perClientLimit(trustedProxies), etag.New(etag.Config{Weak: true})
	app.Get("/v1/public/competitions", publicResultsLimit, publicResultsETag, publicResults.List)
	app.Get("/v1/public/competitions/:slug", publicResultsLimit, publicResultsETag, publicResults.Get)
	// The table is read again and again while a contest runs: a budget of its
	// own, larger.
	app.Get("/v1/public/competitions/:slug/leaderboard", perClientLimitOf(trustedProxies, handlers.PublicTablesPerClientMinute, nil),
		publicResultsETag, publicResults.Leaderboard)
	if deps.News != nil && deps.News.Enabled() {
		// What a Team pinned on its own site (docs/news-workflow.md): the
		// site reads it, the same to anyone.
		app.Get("/v1/news/pinned", perClientLimit(trustedProxies), etag.New(), handlers.NewNewsHandler(deps.News).Pinned)
	}
	app.Get("/v1/public/series/:slug", publicResultsLimit, publicResultsETag, publicResults.Series)
	app.Get("/v1/public/series/:slug/leaderboard", publicResultsLimit, publicResultsETag, publicResults.SeriesLeaderboard)
	app.Get("/v1/public/series/:slug/competitions", publicResultsLimit, publicResultsETag, publicResults.SeriesCompetitions)
	if pass != nil {
		app.Get("/v1/skypass/jwks", pass.JWKS)
		// The same keys under the door's name: SkyPass's and the Ticket
		// QR's (docs/ticket-qr.md).
		app.Get("/v1/door/jwks", pass.DoorJWKS)
	}
	if deps.SelfDeletion != nil {
		selfDeletion := handlers.NewAccountDeletionHandler(deps.SelfDeletion, deps.ParseSelfDeleteContext, deps.ParseSelfDeleteSudo, deps.ParseSelfDeleteBearer)
		app.Post("/v1/account-deletion-requests/self", body16K, selfDeletion.Begin)
		app.Get("/v1/account-deletion-requests/status", selfDeletion.Status)
		app.Post("/v1/account-deletion-requests/status/retry", body16K, selfDeletion.Retry)
	}
	// Guest apply takes a token but does not require one on the internal
	// network (docs/guest-apply.md): an invalid token leaves the request
	// anonymous, so the route stays ahead of Bearer, which would answer it
	// 401. A request without a usable token from the edge is answered 404
	// like an internal route. A valid token meets the same account access
	// gate and Group overage step as on every other route.
	parseToken := authn.WithServiceProducts(deps.ParseToken, deps.ServiceClients)
	guestApply := handlers.NewGuestApply(deps.GuestApplyMetrics, handlers.DefaultGuestApplyLimits(), log.Default())
	guestApplyRoute := []any{
		middlewares.OptionalBearer(parseToken),
		middlewares.AccountAccessGate(deps.AccountAccessGate, deps.AccountAccessMetrics),
		middlewares.GroupOverage(deps.GroupOverage),
		guestApply.HideFromEdge,
		// After HideFromEdge: the edge's request without a token is still
		// answered 404 like an internal route, whatever its size.
		body16K,
	}
	for _, limit := range guestApply.Limits() {
		guestApplyRoute = append(guestApplyRoute, limit)
	}
	// Contact consents (docs/contact-consents.md): the confirm and withdraw
	// pages need no sign-in, the signed token in the link is the permission.
	// Their budget follows the opener's address. A withdrawal has a budget
	// of its own, larger: a mail provider's RFC 8058 one-click POSTs come
	// from a few of its addresses for all its users, and pages opened from
	// the same address must not use it up. A forged token costs one HMAC.
	consents := handlers.NewConsentHandler(deps.Consents)
	consentPageLimit := perClientLimit(trustedProxies)
	app.Get(consent.WithdrawPath, consentPageLimit, consents.WithdrawPage)
	app.Post(consent.WithdrawPath, body16K, perClientLimitOf(trustedProxies, consentWithdrawLimit, nil), consents.Withdraw)
	app.Get(consent.ConfirmPath, consentPageLimit, consents.ConfirmPage)
	app.Post(consent.ConfirmPath, body16K, consentPageLimit, consents.Confirm)
	guestApplyRoute = append(guestApplyRoute, consents.GuestApplyConsents)
	// The unsubscribe link of every News mail (docs/communication-preferences.md):
	// no sign-in, the signed token in the link is the permission. The same
	// budgets as the consent pages, for the same reasons (a mail provider's
	// one-click POSTs come from a few of its addresses).
	communicationPreferences := handlers.NewCommunicationPreferenceHandler(deps.CommunicationPreferences)
	app.Get(commpref.UnsubscribePath, perClientLimit(trustedProxies), communicationPreferences.UnsubscribePage)
	app.Post(commpref.UnsubscribePath, body16K, perClientLimitOf(trustedProxies, consentWithdrawLimit, nil), communicationPreferences.Unsubscribe)
	if deps.TeamInvitations.Enabled() {
		// The decline link of a team invitation's mail
		// (docs/team-invitations.md): no sign-in, the key in it is the
		// permission, and it only declines.
		app.Post(handlers.TeamInvitationDeclinePath, body16K, perClientLimitOf(trustedProxies, handlers.TeamInvitationDeclinesPerClientMinute, nil),
			handlers.NewTeamInvitationsHandler(deps.TeamInvitations).DeclineByLink)
	}
	app.Post("/v1/events/:eventId/applications/guest", guestApply.Observe, append(guestApplyRoute, tickets.ApplyGuest)...)
	// A read link opens a private Media without a sign-in: the token in it is
	// the permission (docs/media-lifecycle.md). The budget follows the
	// opener's address, like the public certificate routes.
	app.Get("/v1/media/:id/content", perClientLimit(trustedProxies), mediaH.Content)
	reportUploads, _ := problemReportUploads(deps)
	if reportUploads != nil {
		// Remove the query before even a failed bearer or account check.
		app.Use("/v1/problem-reports/:reportId/images", handlers.ProtectProblemReportImages)
		app.Use("/v1/problem-reports/images/:mediaId/status", handlers.ProtectProblemReportImages)
		mediaH.EnableProblemReportImages()
	}
	app.Use(middlewares.Bearer(parseToken))
	app.Use(middlewares.AccountAccessGate(deps.AccountAccessGate, deps.AccountAccessMetrics))
	// The routes another service calls with an application permission: a
	// service account's token with one of core's client roles; a person's
	// token is refused whatever it carries. They are public /v1 routes like
	// the rest (the callers still reach core over the Docker network,
	// ADR-0016), each with a budget per service client. Before the Group
	// overage step and JIT: a service account has neither.
	//
	// SkyNotify's service account with communication-preferences:read: whom a
	// send may track (docs/communication-preferences.md, "Tracking").
	app.Post(handlers.TrackingResolvePath, body256K, handlers.LimitServiceClient(handlers.ServiceRoutePerClientMinute, "tracking_resolve_rate_limited"),
		handlers.NewTrackingResolveHandler(deps.Audience).Resolve)
	// SkyNotify's service account with audience:read: which recipients a
	// sender chose are a person, and whether the mail may go to each (ADR
	// 0072 karar 3).
	app.Post(handlers.RecipientsResolvePath, body1M, handlers.LimitServiceClient(handlers.ServiceRoutePerClientMinute, "recipients_resolve_rate_limited"),
		handlers.NewRecipientsResolveHandler(deps.Recipients).Resolve)
	// SkyNotify's service account with audience:read (Team mail, ADR-0067
	// addendum of 2026-11-08) and Forms' with users:read (owner team,
	// ADR-0075 addendum of 2026-11-08): which Teams a person is in and
	// leads, read with TEAM_DELEGATION on or off.
	var personTeams handlers.PersonTeamsSource
	if deps.ManagedTeams != nil {
		personTeams = deps.ManagedTeams
	}
	app.Get(handlers.PersonTeamsPath, handlers.LimitServiceClient(handlers.ServiceRoutePerClientMinute, "person_teams_rate_limited"),
		handlers.NewPersonTeamsHandler(personTeams).Get)
	// SkyMail's service account with members:read: who is a Member, in YK
	// and enabled, who is in YK, and which Members a name finds
	// (docs/club-members.md); one budget per client for the three routes.
	clubMembers := handlers.NewClubMembersHandler(deps.ClubMembers)
	clubMembersLimit := handlers.LimitClubMembers(0)
	app.Post(handlers.ClubMembersResolvePath, body16K, clubMembersLimit, clubMembers.Resolve)
	app.Get(handlers.ClubMembersYKPath, clubMembersLimit, clubMembers.YK)
	app.Get(handlers.ClubMembersSearchPath, clubMembersLimit, clubMembers.Search)
	// A product's service account with consent:record; SkyNotify's with
	// consent:audience:read (docs/contact-consents.md). One budget per
	// client for the five routes.
	consentsLimit := handlers.LimitServiceClient(handlers.ServiceRoutePerClientMinute, "consents_rate_limited")
	app.Post("/v1/consents", body16K, consentsLimit, consents.Record)
	app.Post("/v1/consents/withdrawals", body16K, consentsLimit, consents.WithdrawForAddress)
	app.Post("/v1/consents/lookup", body1M, consentsLimit, consents.Lookup)
	app.Get("/v1/consents/audience", consentsLimit, consents.Audience)
	app.Post("/v1/consents/renewal-requests", body256K, consentsLimit, consents.RequestRenewal)
	// SkyNotify's service account with audience:read: who a News send goes
	// to (docs/news-audience.md).
	app.Post("/v1/audiences/resolve", body16K, handlers.LimitServiceClient(handlers.ServiceRoutePerClientMinute, "audience_resolve_rate_limited"),
		handlers.NewAudienceHandler(deps.Audience).Resolve)
	app.Get("/", handlers.ShortLinkBareRoot)
	app.Get("/v1/go", handlers.ShortLinkRoot)
	app.Get("/v1/go/:alias", urls.Redirect)
	app.Get("/v1/go/:alias/:channel", urls.RedirectChannel)
	// The header of every product (docs/shell.md): a person's token from
	// any client whose audience has core. Before the Group overage step and
	// JIT: it reads the person's Groups and roles from Keycloak itself, and
	// neither opens nor syncs their record from the token.
	app.Get(handlers.ShellPath, handlers.NewShellHandler(shellAppsSource(deps.Shell), deps.ShellProfiles, func() media.Addresses {
		if deps.Media == nil {
			return media.Addresses{}
		}
		return deps.Media.Addresses()
	}).Get)
	// Before JIT and every product route: a Group overage token gets its
	// Groups, or the request stops here. The short-link hops above use no
	// Group and keep working while Keycloak is unreachable.
	app.Use(middlewares.GroupOverage(deps.GroupOverage))
	app.Use(jit.Handle)

	if pass != nil {
		app.Post("/v1/skypass/card-bind", body16K, pass.BindCard)
		app.Delete("/v1/skypass/card-bind", body16K, pass.UnbindCard)
		app.Get("/v1/skypass/card", pass.LookupCard)
		app.Post("/v1/skypass/qr", body16K, pass.Mint)
		app.Post("/v1/skypass/verify", body16K, pass.Verify)
		// SkyPass in Google Wallet (docs/skypass-google-wallet.md) and
		// Apple Wallet (docs/skypass-apple-wallet.md): off answers the
		// status with available false and the rest 503.
		app.Get("/v1/skypass/wallet", pass.WalletStatus)
		walletLimit := handlers.SkyPassWalletLimit()
		app.Post("/v1/skypass/wallet/google", body16K, walletLimit, pass.GoogleWalletLink)
		app.Delete("/v1/skypass/wallet/google", body16K, walletLimit, pass.RevokeGoogleWallet)
		appleWalletLimit := handlers.SkyPassWalletLimit()
		app.Post("/v1/skypass/wallet/apple", body16K, appleWalletLimit, pass.AppleWalletPass)
		app.Delete("/v1/skypass/wallet/apple", body16K, appleWalletLimit, pass.RevokeAppleWallet)
	}

	if deps.GithubActivity != nil {
		app.Get("/v1/dashboard/github-activity", handlers.NewGithubActivityHandler(deps.GithubActivity).Get)
	}

	if deps.ProblemReports != nil {
		personal := deps.ProblemReports
		if reportUploads == nil {
			// Without the whole screenshot flow a report takes no mediaIds,
			// refused with its other invalid fields as with the switch off.
			personal = personal.WithoutImages()
		}
		reports := handlers.NewProblemReportHandler(personal, deps.ProblemReportTeams)
		noStore := func(c fiber.Ctx) error {
			c.Set(fiber.HeaderCacheControl, "no-store")
			return c.Next()
		}
		// A 2000-character description can exceed 16 KiB in escaped JSON.
		app.Post("/v1/problem-reports", noStore, body256K, reports.Create)
		// Keep the personal list ahead of /:id.
		app.Get("/v1/problem-reports/me", noStore, reports.Mine)
		if reportUploads != nil {
			images := handlers.NewProblemReportImageHandler(deps.ProblemReportImages, reportUploads, trustedProxies)
			// Each answer reads the person from Keycloak: a budget per person.
			app.Get("/v1/problem-reports/images/:mediaId/status", handlers.ProblemReportImageStatusLimit(), images.Status)
			app.Post("/v1/problem-reports/:reportId/images/links", body16K, images.Links)
			app.Get("/v1/problem-reports/:reportId/images/:mediaId/content", images.Content)
		}
		if deps.ProblemReportTeams != nil {
			app.Get("/v1/problem-reports", noStore, reports.List)
			app.Get("/v1/problem-reports/:id", noStore, reports.Detail)
			app.Patch("/v1/problem-reports/:id", noStore, body1M, reports.Patch)
		}
	}

	if deps.SubjectRequests != nil {
		requests := handlers.NewSubjectRequestHandler(deps.SubjectRequests)
		app.Get("/v1/subject-requests", requests.List)
		app.Post("/v1/subject-requests", body16K, requests.Create)
		app.Get("/v1/subject-requests/:id", requests.Get)
		app.Patch("/v1/subject-requests/:id", body16K, requests.Update)
	}

	app.Get("/v1/users/me/consents", consents.Mine)
	app.Post("/v1/users/me/consents", body16K, consents.GrantMine)
	app.Delete("/v1/users/me/consents/:purpose", body16K, consents.WithdrawMine)
	app.Get("/v1/users/me/communication-preferences", communicationPreferences.Mine)
	app.Put("/v1/users/me/communication-preferences", body256K, communicationPreferences.Update)
	// App preferences (ADR 0081): a person's token only; the token's azp
	// picks the namespace. Off, none is served.
	if deps.AppPreferences.Enabled() {
		// The service keeps each person's write budget, after it decided
		// the client may write.
		appPreferences := handlers.NewAppPreferenceHandler(deps.AppPreferences)
		app.Get(handlers.AppPreferencePath, appPreferences.Summary)
		app.Get(handlers.AppPreferencePath+"/:app", appPreferences.Get)
		app.Delete(handlers.AppPreferencePath+"/:app", body16K, appPreferences.Reset)
		app.Put(handlers.AppPreferencePath+"/:app/:key", body16K, appPreferences.Put)
		app.Delete(handlers.AppPreferencePath+"/:app/:key", body16K, appPreferences.DeleteKey)
	}

	app.Get("/v1/users/me", me.GetMe)
	app.Put("/v1/users/me", body16K, me.PutMe)
	app.Patch("/v1/users/me", body16K, me.PatchMe)
	if deps.Authz != nil {
		capabilities := handlers.NewCapabilitiesHandler(deps.Authz, editableSitesSource(deps.EditableSites))
		if deps.ProblemReports != nil && deps.ProblemReportTeams != nil {
			capabilities.WithProblemReports(deps.ProblemReportTeams)
		}
		if deps.CompetitionJudging != nil {
			capabilities.WithCompetitionJudging(deps.CompetitionJudging)
		}
		if deps.ManagedTeams != nil {
			capabilities.WithManagedTeams(deps.ManagedTeams)
		}
		if deps.ManagementTerms != nil {
			capabilities.WithExpiredMemberships(deps.ManagementTerms)
		}
		if deps.AccessReviews.On() {
			capabilities.WithAccessReviews(deps.AccessReviews)
		}
		if deps.AccessRequests.Enabled() {
			capabilities.WithAccessRequests(deps.AccessRequests)
		}
		if deps.AttendanceMail != nil {
			capabilities.WithAttendanceMail(deps.AttendanceMail)
		}
		if deps.Competitions != nil {
			capabilities.WithCompetitionCopy()
		}
		if deps.ClubMembershipMails != nil {
			capabilities.WithMembershipMails()
		}
		if deps.ClubMembershipRenewals != nil {
			capabilities.WithMembershipRenewals()
		}
		if deps.Workspace != nil {
			capabilities.WithWorkspace(deps.Workspace)
			// Mounted with the workspace's routes below.
			if deps.Workspace.Config().Enabled() {
				capabilities.WithClubOverview()
			}
		}
		if deps.News != nil {
			capabilities.WithNews(deps.News)
		}
		app.Get("/v1/users/me/capabilities", capabilities.Get)
	}
	// News (docs/news-workflow.md): mounted only while NEWS_WORKFLOW is
	// on, so off answers every route 404.
	if deps.News != nil && deps.News.Enabled() {
		nh := handlers.NewNewsHandler(deps.News)
		app.Post("/v1/news", body1M, nh.Create)
		app.Get("/v1/news", nh.List)
		// The publisher's consistency check (ticket 10), ahead of /:id.
		app.Get("/v1/news/consistency-check", nh.LastConsistencyCheck)
		app.Post("/v1/news/consistency-check", body1M, nh.ConsistencyCheck)
		// The five-at-once count and the surfaces' register, ahead of /:id.
		// A surface's featured News (?surface=) are a public read: a budget
		// per client address and an ETag, as the sites' ended Events; YK's
		// list on the same path keeps neither.
		notPublicFeatured := func(c fiber.Ctx) bool { return !handlers.PublicFeaturedQuery(c) }
		app.Get("/v1/news/featured", perClientLimitOf(trustedProxies, perClientMinute, notPublicFeatured),
			etag.New(etag.Config{Next: notPublicFeatured}), nh.Featured)
		app.Get("/v1/news/surfaces", nh.Surfaces)
		// Another Team's site: what it is asked and what it shows.
		app.Get("/v1/news/surface-requests", nh.SiteRequests)
		app.Get("/v1/news/sites/:surface", nh.SiteNews)
		// What came of the News, ahead of /:id.
		app.Get("/v1/news/measures", nh.ListMeasures)
		app.Get("/v1/news/measures/summary", nh.MeasuresSummary)
		app.Get("/v1/news/:id", nh.Get)
		app.Patch("/v1/news/:id/draft", body1M, nh.PatchDraft)
		app.Post("/v1/news/:id/trash", body1M, nh.Trash)
		app.Get("/v1/news/:id/preview", nh.Preview)
		app.Get("/v1/news/:id/measures", nh.Measures)
		app.Get("/v1/news/:id/short-link", nh.ShortLink)
		app.Put("/v1/news/:id/short-link", body16K, nh.EnsureShortLink)
		// The workflow (ticket 09).
		app.Post("/v1/news/:id/submit", body1M, nh.Submit)
		app.Post("/v1/news/:id/withdraw", body1M, nh.Withdraw)
		app.Post("/v1/news/:id/review/forward", body1M, nh.Forward)
		app.Post("/v1/news/:id/review/return", body1M, nh.LeaderReturn)
		app.Post("/v1/news/:id/review/reject", body1M, nh.LeaderReject)
		app.Post("/v1/news/:id/approve", body1M, nh.Approve)
		app.Post("/v1/news/:id/return", body1M, nh.Return)
		app.Post("/v1/news/:id/reject", body1M, nh.Reject)
		app.Post("/v1/news/:id/restrict", body1M, nh.Restrict)
		app.Post("/v1/news/:id/unpublish", body1M, nh.Unpublish)
		app.Post("/v1/news/:id/archive", body1M, nh.Archive)
		app.Post("/v1/news/:id/unarchive", body1M, nh.Unarchive)
		app.Get("/v1/news/:id/versions", nh.Versions)
		app.Get("/v1/news/:id/versions/:n", nh.Version)
		app.Post("/v1/news/:id/versions/:n/restore", body1M, nh.RestoreVersion)
		app.Get("/v1/news/:id/diff", nh.Diff)
		app.Get("/v1/news/:id/events", nh.Events)
		app.Get("/v1/news/:id/email/count", nh.EmailCount)
		app.Post("/v1/news/:id/email/test", body16K, nh.EmailTest)
		// "Görseli kaldır" (ticket 11).
		app.Post("/v1/news/:id/media/:mediaId/remove", body1M, nh.RemoveMedia)
		app.Get("/v1/news/:id/surface-requests/:surface/preview", nh.SiteRequestPreview)
		app.Post("/v1/news/:id/surface-requests/:surface/accept", body16K, nh.AcceptSurface)
		app.Post("/v1/news/:id/surface-requests/:surface/decline", body16K, nh.DeclineSurface)
		app.Post("/v1/news/:id/surfaces/:surface/remove", body16K, nh.RemoveFromSite)
		app.Put("/v1/news/:id/surfaces/:surface/pin", body16K, nh.PinOnSite)
		app.Delete("/v1/news/:id/surfaces/:surface/pin", body16K, nh.UnpinOnSite)
	}
	// The team workspace (docs/team-workspace.md): mounted only while
	// TEAM_WORKSPACE is pilot or on, so off answers every route 404.
	if deps.Workspace != nil && deps.Workspace.Config().Enabled() {
		ws := handlers.NewWorkspaceHandler(deps.Workspace)
		app.Get("/v1/users/me/work", ws.MyWork)
		app.Post("/v1/workspaces/check-in", body16K, ws.CheckIn)
		app.Get("/v1/workspaces/:groupId", ws.Get)
		app.Get("/v1/workspaces/:groupId/report", ws.Report)
		app.Get("/v1/workspaces/:groupId/members/:userId/progress", ws.Progress)
		app.Get("/v1/workspaces/:groupId/status-updates", ws.StatusUpdates)
		app.Post("/v1/workspaces/:groupId/status-updates", body16K, ws.WriteStatus)
		app.Get("/v1/club/workspaces", ws.ClubOverview)
		app.Get("/v1/club/workspaces.csv", ws.ClubOverviewCSV)
		app.Get("/v1/workspaces/:groupId/exports/:file", ws.Export)
		app.Get("/v1/workspaces/:groupId/meeting-series", ws.ListSeries)
		app.Post("/v1/workspaces/:groupId/meeting-series", body16K, ws.CreateSeries)
		app.Patch("/v1/workspaces/:groupId/meeting-series/:seriesId", body16K, ws.UpdateSeries)
		app.Delete("/v1/workspaces/:groupId/meeting-series/:seriesId", body16K, ws.ArchiveSeries)
		app.Get("/v1/workspaces/:groupId/meetings", ws.ListMeetings)
		app.Post("/v1/workspaces/:groupId/meetings", body256K, ws.CreateMeeting)
		app.Get("/v1/workspaces/:groupId/meetings/:meetingId", ws.GetMeeting)
		app.Patch("/v1/workspaces/:groupId/meetings/:meetingId", body256K, ws.UpdateMeeting)
		app.Post("/v1/workspaces/:groupId/meetings/:meetingId/cancel", body16K, ws.CancelMeeting)
		app.Post("/v1/workspaces/:groupId/meetings/:meetingId/restore", body16K, ws.RestoreMeeting)
		app.Post("/v1/workspaces/:groupId/meetings/:meetingId/open", body16K, ws.OpenAttendance)
		app.Post("/v1/workspaces/:groupId/meetings/:meetingId/close", body16K, ws.CloseAttendance)
		app.Get("/v1/workspaces/:groupId/meetings/:meetingId/code", ws.Code)
		app.Get("/v1/workspaces/:groupId/meetings/:meetingId/attendance", ws.Attendance)
		app.Get("/v1/workspaces/:groupId/meetings/:meetingId/attendance/changes", ws.AttendanceChanges)
		app.Put("/v1/workspaces/:groupId/meetings/:meetingId/attendance/:userId", body16K, ws.Mark)
		app.Put("/v1/workspaces/:groupId/meetings/:meetingId/absence-notice", body16K, ws.PutNotice)
		app.Delete("/v1/workspaces/:groupId/meetings/:meetingId/absence-notice", body16K, ws.DeleteNotice)
		app.Get("/v1/workspaces/:groupId/minutes", ws.SearchMinutes)
		app.Get("/v1/workspaces/:groupId/meetings/:meetingId/minutes", ws.GetMinutes)
		app.Put("/v1/workspaces/:groupId/meetings/:meetingId/minutes", body256K, ws.WriteMinutes)
		app.Post("/v1/workspaces/:groupId/meetings/:meetingId/minutes/publish", body16K, ws.PublishMinutes)
		app.Post("/v1/workspaces/:groupId/meetings/:meetingId/minutes/action-items", body256K, ws.CreateActionItem)
		app.Get("/v1/workspaces/:groupId/polls", ws.ListPolls)
		app.Post("/v1/workspaces/:groupId/polls", body256K, ws.CreatePoll)
		app.Get("/v1/workspaces/:groupId/polls/:pollId", ws.GetPoll)
		app.Patch("/v1/workspaces/:groupId/polls/:pollId", body256K, ws.UpdatePoll)
		app.Put("/v1/workspaces/:groupId/polls/:pollId/vote", body16K, ws.Vote)
		app.Post("/v1/workspaces/:groupId/polls/:pollId/close", body256K, ws.ClosePoll)
		app.Post("/v1/workspaces/:groupId/polls/:pollId/archive", body16K, ws.ArchivePoll)
		app.Post("/v1/workspaces/:groupId/polls/:pollId/restore", body16K, ws.RestorePoll)
		app.Post("/v1/workspaces/:groupId/polls/:pollId/options", body16K, ws.AddPollOption)
		app.Delete("/v1/workspaces/:groupId/polls/:pollId/options/:optionId", body16K, ws.RemovePollOption)
		app.Post("/v1/workspaces/:groupId/polls/:pollId/options/:optionId/to-task", body16K, ws.PollOptionToTask)
		app.Get("/v1/workspaces/:groupId/courses", ws.ListCourses)
		app.Post("/v1/workspaces/:groupId/courses", body256K, ws.CreateCourse)
		app.Patch("/v1/workspaces/:groupId/courses/:courseId", body256K, ws.UpdateCourse)
		app.Get("/v1/workspaces/:groupId/courses/:courseId/progress", ws.CourseProgress)
		app.Post("/v1/workspaces/:groupId/courses/:courseId/modules", body256K, ws.CreateModule)
		app.Patch("/v1/workspaces/:groupId/modules/:moduleId", body256K, ws.UpdateModule)
		app.Put("/v1/workspaces/:groupId/modules/:moduleId/progress", body16K, ws.CompleteModule)
		app.Delete("/v1/workspaces/:groupId/modules/:moduleId/progress", body16K, ws.ReopenModule)
		app.Get("/v1/workspaces/:groupId/resources", ws.ListResources)
		app.Post("/v1/workspaces/:groupId/resources", body256K, ws.CreateResource)
		app.Get("/v1/workspaces/:groupId/resources/:resourceId", ws.GetResource)
		app.Patch("/v1/workspaces/:groupId/resources/:resourceId", body256K, ws.UpdateResource)
		app.Delete("/v1/workspaces/:groupId/resources/:resourceId", body16K, ws.ArchiveResource)
		app.Post("/v1/workspaces/:groupId/resources/:resourceId/link", body16K, ws.ResourceFileLink)
		app.Get("/v1/workspaces/:groupId/notices", ws.ListNotices)
		app.Post("/v1/workspaces/:groupId/notices", body16K, ws.CreateNotice)
		app.Patch("/v1/workspaces/:groupId/notices/:noticeId", body16K, ws.UpdateNotice)
		app.Delete("/v1/workspaces/:groupId/notices/:noticeId", body16K, ws.ArchiveNotice)
		app.Get("/v1/workspaces/:groupId/tasks", ws.ListTasks)
		app.Post("/v1/workspaces/:groupId/tasks", body256K, ws.CreateTask)
		app.Get("/v1/workspaces/:groupId/tasks/:taskId", ws.GetTask)
		app.Patch("/v1/workspaces/:groupId/tasks/:taskId", body256K, ws.UpdateTask)
		app.Post("/v1/workspaces/:groupId/tasks/:taskId/publish", body16K, ws.PublishTask)
		app.Post("/v1/workspaces/:groupId/tasks/:taskId/archive", body16K, ws.ArchiveTask)
		app.Post("/v1/workspaces/:groupId/tasks/:taskId/restore", body16K, ws.RestoreTask)
		app.Post("/v1/workspaces/:groupId/tasks/:taskId/extensions", body16K, ws.ExtendTask)
		app.Post("/v1/workspaces/:groupId/tasks/:taskId/submission", body256K, ws.Submit)
		app.Get("/v1/workspaces/:groupId/tasks/:taskId/assignments", ws.ListAssignments)
		app.Get("/v1/workspaces/:groupId/tasks/:taskId/assignments/:userId", ws.GetAssignment)
		app.Patch("/v1/workspaces/:groupId/tasks/:taskId/assignments/:userId", body16K, ws.UpdateAssignment)
		app.Post("/v1/workspaces/:groupId/tasks/:taskId/assignments/:userId/review", body16K, ws.Review)
		app.Get("/v1/workspaces/:groupId/tasks/:taskId/assignments/:userId/comments", ws.Comments)
		app.Post("/v1/workspaces/:groupId/tasks/:taskId/assignments/:userId/comments", body16K, ws.AddComment)
		app.Post("/v1/workspaces/:groupId/tasks/:taskId/assignments/:userId/files/:mediaId/link", body16K, ws.FileLink)
	}
	app.Get("/v1/users/me/managed-groups", ident.ManagedGroups)
	// The Team audit record, for the audit:read role (docs/team-audit.md).
	app.Get("/v1/team-audit-records", ident.TeamAuditRecords)
	app.Post("/v1/users/me/profile-picture", bodyUpload, limitUploads, me.ProfilePicture)
	app.Delete("/v1/users/me/profile-picture", body16K, me.DeleteProfilePicture)
	app.Get("/v1/users", ident.ListUsers)
	// The panel's paged user list from core's own rows
	// (docs/user-accounts.md "The user list"); ahead of /v1/users/:id.
	app.Get("/v1/users/directory", ident.UserDirectory)
	app.Post("/v1/users", body16K, ident.CreateUser)
	app.Get("/v1/users/:id", ident.GetUser)
	app.Patch("/v1/users/:id", body16K, ident.PatchUser)
	app.Delete("/v1/users/:id", body16K, ident.DeleteUser)
	app.Post("/v1/users/:id/logout", body16K, ident.LogoutAllSessions)
	app.Post("/v1/users/:id/client-roles", body16K, ident.AddUserExtraRole)
	app.Delete("/v1/users/:id/client-roles", body16K, ident.RemoveUserExtraRole)
	// The person's Keycloak account from the person card
	// (docs/user-accounts.md): read by users:manage and Privileged readers,
	// changed by users:manage alone, never on the caller's own account.
	if deps.UserAccounts != nil {
		accounts := handlers.NewUserAccountHandler(deps.UserAccounts)
		app.Get("/v1/users/:id/account", accounts.Account)
		app.Put("/v1/users/:id/enabled", body16K, accounts.SetEnabled)
		app.Post("/v1/users/:id/password", body16K, accounts.SetPassword)
		app.Post("/v1/users/:id/password-reset-mail", body16K, accounts.SendPasswordMail)
		app.Put("/v1/users/:id/email", body16K, accounts.ChangeEmail)
		app.Post("/v1/users/:id/email/verify", body16K, accounts.VerifyEmail)
		app.Post("/v1/users/:id/email/verification-mail", body16K, accounts.SendVerificationMail)
		app.Put("/v1/users/:id/email/primary", body16K, accounts.SetPrimary)
		app.Put("/v1/users/:id/required-actions", body16K, accounts.SetRequiredActions)
		app.Delete("/v1/users/:id/credentials/:credentialId", body16K, accounts.DeleteCredential)
		app.Delete("/v1/users/:id/identity-providers/:provider", body16K, accounts.UnlinkIdentity)
		app.Delete("/v1/users/:id/lockout", body16K, accounts.ClearLockout)
	}
	app.Get("/v1/client-roles", ident.ListClientRoles)

	app.Get("/v1/groups", ident.ListGroups)
	app.Post("/v1/groups", body16K, ident.CreateGroup)
	app.Get("/v1/groups/:groupId", ident.GetGroup)
	app.Patch("/v1/groups/:groupId", body256K, ident.UpdateGroup)
	app.Delete("/v1/groups/:groupId", body16K, ident.DeleteGroup)
	app.Put("/v1/groups/:groupId/settings", body16K, ident.SetTeamSettings)
	app.Patch("/v1/groups/:groupId/profile", body16K, ident.SetTeamProfile)
	app.Post("/v1/groups/:groupId/children", body16K, ident.CreateSubTeam)
	app.Put("/v1/groups/:groupId/code", body16K, ident.ChangeTeamCode)
	app.Get("/v1/groups/:groupId/leaders", ident.TeamLeaders)
	app.Post("/v1/groups/:groupId/leaders", body16K, ident.AddTeamLeader)
	app.Delete("/v1/groups/:groupId/leaders/:userId", body16K, ident.RemoveTeamLeader)
	app.Post("/v1/groups/:groupId/move", body16K, ident.MoveTeam)
	app.Get("/v1/groups/:groupId/move-preview", ident.MoveTeamPreview)
	app.Get("/v1/groups/:groupId/members", ident.Members)
	app.Get("/v1/groups/:groupId/member-candidates", ident.MemberCandidates)
	app.Get("/v1/groups/:groupId/member-check/:userId", ident.MemberCheck)
	app.Post("/v1/groups/:groupId/members", body16K, ident.AddMember)
	app.Delete("/v1/groups/:groupId/members/:userId", body16K, ident.RemoveMember)
	app.Get("/v1/groups/:groupId/client-roles", ident.GroupClientRoles)
	app.Put("/v1/groups/:groupId/client-roles", body16K, ident.SetGroupClientRoles)

	noStore := func(c fiber.Ctx) error {
		c.Set(fiber.HeaderCacheControl, "no-store")
		return c.Next()
	}
	// Team invitations (docs/team-invitations.md): served only while they
	// are on (TEAM_INVITATIONS).
	if deps.TeamInvitations.Enabled() {
		invitations := handlers.NewTeamInvitationsHandler(deps.TeamInvitations)
		app.Post("/v1/groups/:groupId/invitations", noStore, body16K, invitations.Create)
		app.Get("/v1/groups/:groupId/invitations", noStore, invitations.List)
		app.Post("/v1/invitations/:id/resend", noStore, body16K, invitations.Resend)
		app.Delete("/v1/invitations/:id", noStore, body16K, invitations.Revoke)
		app.Get("/v1/users/me/invitations", noStore, invitations.Mine)
		app.Post("/v1/users/me/invitations/:id/accept", noStore, body16K, invitations.Accept)
		app.Post("/v1/users/me/invitations/:id/decline", noStore, body16K, invitations.Decline)
	}

	// Access requests (docs/access-requests.md): served only while they are
	// on (ACCESS_REQUESTS).
	if deps.AccessRequests.Enabled() {
		requests := handlers.NewAccessRequestsHandler(deps.AccessRequests)
		app.Get("/v1/access-requests/targets", noStore, requests.Targets)
		app.Post("/v1/users/me/access-requests", noStore, body16K, requests.Create)
		app.Get("/v1/users/me/access-requests", noStore, requests.Mine)
		app.Delete("/v1/users/me/access-requests/:id", noStore, body16K, requests.Cancel)
		app.Get("/v1/access-requests", noStore, requests.List)
		app.Post("/v1/access-requests/:id/approve", noStore, body16K, requests.Approve)
		app.Post("/v1/access-requests/:id/deny", noStore, body16K, requests.Deny)
	}

	// Yearly club memberships (docs/club-membership.md): served only while
	// they are on (CLUB_MEMBERSHIP).
	if deps.ClubMembership != nil {
		memberships := handlers.NewMembershipHandler(deps.ClubMembership, log.Default())
		app.Get("/v1/memberships/years", noStore, memberships.Years)
		app.Put("/v1/seasons/:id/membership", noStore, body16K, memberships.SetYear)
		app.Get("/v1/memberships/people", noStore, memberships.People)
		app.Get("/v1/memberships", noStore, memberships.List)
		app.Post("/v1/memberships", noStore, body16K, memberships.Record)
		app.Post("/v1/memberships/:id/cancel", noStore, body16K, memberships.Cancel)
		app.Get("/v1/users/me/membership", noStore, memberships.Mine)
		app.Get("/v1/users/:id/memberships", noStore, memberships.Of)
	}

	// Management membership terms (docs/management-membership-terms.md):
	// served only while they are kept (MANAGEMENT_TERMS_MODE=apply).
	if deps.ManagementTerms != nil && deps.ManagementTerms.Mode() == membershipterm.ModeApply {
		terms := handlers.NewManagementTermsHandler(deps.ManagementTerms)
		app.Get("/v1/management-memberships", terms.List)
		app.Post("/v1/management-memberships/:termId/extend", body16K, terms.Extend)
		app.Post("/v1/management-memberships/:termId/handover", body16K, terms.Handover)
		app.Delete("/v1/management-memberships/:termId", body16K, terms.Remove)
	}

	// Access reviews (docs/access-reviews.md): served only while they run
	// (ACCESS_REVIEWS_MODE is dry-run or apply).
	if deps.AccessReviews.On() {
		reviews := handlers.NewAccessReviewsHandler(deps.AccessReviews)
		app.Get("/v1/access-reviews", reviews.List)
		app.Post("/v1/access-reviews", body16K, reviews.Start)
		app.Get("/v1/access-reviews/:reviewId/items", reviews.Items)
		app.Put("/v1/access-reviews/:reviewId/decisions", body256K, reviews.Decide)
		app.Post("/v1/access-reviews/:reviewId/close", body16K, reviews.Close)
		app.Post("/v1/access-reviews/:reviewId/apply", body16K, reviews.Apply)
	}

	if deps.AppAssignments {
		apps := handlers.NewAppsHandler(deps.Identity)
		app.Get("/v1/apps", apps.List)
		app.Get("/v1/apps/:clientId/assignments", apps.Assignments)
		app.Post("/v1/apps/:clientId/assignments", body16K, apps.Assign)
		app.Delete("/v1/apps/:clientId/assignments", body16K, apps.Unassign)
		app.Get("/v1/apps/:clientId/audit", apps.Audit)
		app.Get("/v1/apps/:clientId/targets", apps.Targets)
	}

	if deps.Dashboard != nil {
		dashboardHandler := handlers.NewDashboardHandler(deps.Dashboard)
		app.Get("/v1/dashboard/summary", dashboardHandler.Summary)
		app.Get("/v1/dashboard/event-stats", dashboardHandler.EventStats)
	}

	// The map regions read the caller (docs/event-map.md, "Regions"), so
	// they come after Bearer like every signed-in route.
	if deps.MapRegions != nil {
		regions := handlers.NewMapRegionHandler(deps.MapRegions)
		app.Get("/v1/map-regions", regions.List)
		app.Post("/v1/map-regions", body16K, regions.Request)
		app.Post("/v1/map-regions/:id/retry", body16K, regions.Retry)
		app.Post("/v1/map-regions/:id/retire", body16K, regions.Retire)
	}

	// The team routes are public and each read reaches Keycloak: one budget
	// per client address for the three (perClientLimit).
	teamsLimit := perClientLimit(trustedProxies)
	app.Get("/v1/teams", teamsLimit, teams.List)
	app.Get("/v1/teams/:team/members", teamsLimit, teams.Members)
	app.Get("/v1/teams/:team/leaders", teamsLimit, teams.Leaders)
	// The panel's Owner team pickers: every Team, listed on the sites or
	// not, for who may create an Event or reads as Privileged.
	app.Get("/v1/owner-teams", teams.OwnerTeams)

	// The Event themes' catalogue (docs/event-theme.md): public, the same
	// for everyone.
	app.Get("/v1/event-themes", handlers.EventThemes)
	// The ended Events (?period=past, docs/public-events.md) are the sites'
	// public read: a budget per client address and an ETag, as the
	// calendar feed. The panel's and the apps' lists on the same path keep
	// neither.
	notPast := func(c fiber.Ctx) bool { return !handlers.PastEventsQuery(c) }
	app.Get("/v1/events", perClientLimitOf(trustedProxies, perClientMinute, notPast), etag.New(etag.Config{Next: notPast}), events.List)
	app.Get("/v1/events/active", events.ListActive)
	app.Get("/v1/events/places", events.Places)
	app.Post("/v1/events", body1M, events.Create)
	app.Get("/v1/events/:id", events.Get)
	app.Put("/v1/events/:id", body1M, events.Update)
	app.Patch("/v1/events/:id", body1M, events.Patch)
	app.Delete("/v1/events/:id", body16K, events.Delete)
	app.Post("/v1/events/:id/restore", body16K, events.Restore)
	app.Post("/v1/events/:id/publish", body16K, events.Publish)
	app.Post("/v1/events/:id/unpublish", body16K, events.Unpublish)
	app.Post("/v1/events/:id/cancel", body16K, events.Cancel)
	app.Post("/v1/events/:id/uncancel", body16K, events.Uncancel)
	app.Post("/v1/events/:id/copy", body16K, events.Copy)
	app.Get("/v1/events/:id/certificate-rule", events.CertificateRule)
	app.Put("/v1/events/:id/certificate-rule", body16K, events.SetCertificateRule)
	app.Get("/v1/events/:id/organizers", events.Organizers)
	app.Put("/v1/events/:id/organizers", body16K, events.SetOrganizers)
	if deps.FeedbackInvites != nil && deps.Authz != nil {
		feedbackH := handlers.NewFeedbackHandler(deps.Events, deps.Authz, deps.FeedbackInvites)
		app.Get("/v1/events/:id/feedback", feedbackH.Counts)
		if deps.FeedbackSender != nil {
			feedbackH.SendWith(deps.FeedbackSender)
			app.Post("/v1/events/:id/feedback/send", body16K, feedbackH.SendEventNow)
			app.Post("/v1/sessions/:id/feedback/send", body16K, feedbackH.SendSessionNow)
		}
		if deps.FeedbackReminders != nil {
			feedbackH.RemindWith(deps.FeedbackReminders)
			app.Post("/v1/events/:id/feedback/close", body16K, feedbackH.CloseEvent)
			app.Post("/v1/sessions/:id/feedback/close", body16K, feedbackH.CloseSession)
		}
	}
	if deps.FormBackfills != nil {
		app.Post("/v1/events/:id/forms/:formId/backfill", body16K, handlers.NewFormBackfillHandler(deps.FormBackfills, log.Default()).Request)
	}
	if deps.FormMappings != nil {
		formMappings := handlers.NewFormMappingHandler(deps.FormMappings, log.Default())
		app.Get("/v1/events/:id/forms/:formId/questions", formMappings.Questions)
		app.Get("/v1/events/:id/forms/:formId/mapping", formMappings.Get)
		app.Put("/v1/events/:id/forms/:formId/mapping", body16K, formMappings.Put)
		app.Delete("/v1/events/:id/forms/:formId/mapping", body16K, formMappings.Delete)
	}
	if deps.EventMessages != nil {
		messages := handlers.NewEventMessageHandler(deps.EventMessages)
		noStore := func(c fiber.Ctx) error {
			c.Set(fiber.HeaderCacheControl, "no-store")
			return c.Next()
		}
		app.Get("/v1/events/:eventId/messages", messages.List)
		app.Post("/v1/events/:eventId/messages", noStore, body16K, messages.Send)
		app.Post("/v1/events/:eventId/messages/:messageId/cancel", noStore, body16K, messages.Cancel)
	}
	if deps.Raffles != nil {
		raffles := handlers.NewRaffleHandler(deps.Raffles)
		app.Post("/v1/events/:id/raffles/preview", body256K, raffles.Preview)
		app.Get("/v1/events/:id/raffles", raffles.List)
		app.Post("/v1/events/:id/raffles", body256K, raffles.Draw)
		app.Get("/v1/events/:id/raffles/:raffleId", raffles.Get)
		app.Get("/v1/events/:id/raffles/:raffleId/verification", raffles.Verification)
		app.Post("/v1/events/:id/raffles/:raffleId/forfeits", body16K, raffles.Forfeit)
	}
	if deps.FormRespondents != nil {
		respondents := handlers.NewFormRespondentHandler(deps.FormRespondents)
		app.Get("/v1/events/:id/respondents", respondents.List)
		app.Post("/v1/events/:id/respondents/tickets/preview", body256K, respondents.Preview)
		app.Post("/v1/events/:id/respondents/tickets", body256K, respondents.Send)
		app.Get("/v1/events/:id/respondents/ticket-jobs/:jobId", respondents.Job)
	}
	app.Post("/v1/events/:id/images", body256K, events.AddImages)
	app.Delete("/v1/events/:id/images", body256K, events.RemoveImages)
	app.Post("/v1/events/:id/files", body256K, events.AddEventFiles)
	app.Delete("/v1/events/:id/files", body256K, events.RemoveEventFiles)
	app.Put("/v1/events/:id/files/order", body256K, events.OrderEventFiles)
	app.Post("/v1/events/:id/videos", body256K, events.AddEventVideos)
	app.Delete("/v1/events/:id/videos", body256K, events.RemoveEventVideos)
	app.Put("/v1/events/:id/videos/order", body256K, events.OrderEventVideos)
	app.Put("/v1/events/:id/videos/:mediaId/poster", body16K, events.SetVideoPoster)
	app.Delete("/v1/events/:id/videos/:mediaId/poster", body16K, events.ClearVideoPoster)
	if deps.TicketImages != nil {
		ticketImages := handlers.NewTicketImageHandler(deps.TicketImages)
		app.Get("/v1/events/:id/ticket-image", ticketImages.Get)
		app.Put("/v1/events/:id/ticket-image", body16K, ticketImages.Put)
	}
	if deps.TicketPage != nil {
		// The Event's PDF ticket with a sample holder (docs/ticket-page.md).
		app.Post("/v1/events/:id/ticket-preview", body16K, handlers.TicketPreviewLimit(), handlers.NewTicketPageHandler(deps.TicketPage).Preview)
	}
	app.Get("/v1/events/:eventId/days", schedule.ListDays)
	app.Post("/v1/events/:eventId/applications/me", body16K, tickets.Apply)
	app.Post("/v1/events/:eventId/applications/users/:userId", body16K, tickets.ApplyForOther)
	app.Get("/v1/events/:eventId/assignable-users", tickets.ListAssignableUsers)
	app.Get("/v1/events/:eventId/tickets", tickets.ListByEvent)
	app.Get("/v1/door/events", tickets.ListDoorEvents)
	app.Get("/v1/events/:eventId/door-attendees", tickets.SearchDoorAttendees)
	if deps.EventMail != nil {
		mailList := handlers.NewEventMailHandler(deps.EventMail)
		app.Post("/v1/events/:eventId/mail-list", body256K, mailList.Sync)
	}
	if certs != nil {
		app.Get("/v1/events/:eventId/certificates", certs.ListByEvent)
		app.Get("/v1/events/:eventId/certificates/summary", certs.Summary)
		app.Get("/v1/events/:eventId/certificates/attendance", certs.Attendance)
		app.Post("/v1/events/:eventId/certificates/rescan", body16K, certs.Rescan)
		app.Post("/v1/events/:eventId/certificates/mail/resend", body16K, certs.ResendEventMails)
		app.Get("/v1/events/:eventId/certificates/template", certs.Resolve)
		app.Get("/v1/events/:eventId/certificate-template", certs.EventTemplate)
		app.Post("/v1/events/:eventId/certificate-template", body1M, certs.CreateEventTemplate)
		app.Post("/v1/events/:eventId/certificates/preview", body16K, certs.PreviewEvent)
		app.Get("/v1/events/:eventId/certificate-batches", certs.ListBatches)
		app.Post("/v1/events/:eventId/certificates/issue", body16K, certs.Issue)
		app.Post("/v1/events/:eventId/certificates/finalize", body16K, certs.Finalize)
		app.Post("/v1/events/:eventId/certificates/recompute", body16K, certs.Recompute)
		app.Get("/v1/certificates/me", certs.Mine)
		app.Get("/v1/certificate-templates", certs.ListTemplates)
		app.Post("/v1/certificate-templates", body1M, certs.CreateTemplate)
		app.Get("/v1/certificate-templates/:id", certs.GetTemplate)
		app.Put("/v1/certificate-templates/:id", body1M, certs.UpdateTemplate)
		app.Post("/v1/certificate-templates/:id/publish", body16K, certs.PublishTemplate)
		app.Post("/v1/certificate-templates/:id/preview", body16K, certs.PreviewTemplate)
		app.Get("/v1/certificate-assets/:id/info", certs.AssetInfo)
		app.Get("/v1/certificate-assets/:id/preview", certs.AssetPreview)
		app.Get("/v1/certificate-assets/:id/text", certs.AssetText)
		app.Post("/v1/certificate-assets/:id/text-conversion", body256K, certs.ConvertAssetText)
		app.Get("/v1/certificate-fonts", certs.ListFonts)
		app.Post("/v1/certificate-fonts", body16K, certs.CreateFont)
		app.Get("/v1/certificate-fonts/:id/file", certs.FontFile)
		app.Delete("/v1/certificate-fonts/:id", body16K, certs.ArchiveFont)
		app.Get("/v1/certificate-template-bindings", certs.ListBindings)
		app.Put("/v1/certificate-template-bindings", body16K, certs.SetBinding)
		app.Delete("/v1/certificate-template-bindings/:scope/:scopeKey", body16K, certs.ClearBinding)
		app.Get("/v1/certificate-batches/:id", certs.GetBatch)
		app.Post("/v1/certificate-batches/:id/retry", body16K, certs.RetryBatch)
		app.Get("/v1/competitions/:id/certificates", certs.AwardCertificates)
		app.Post("/v1/competitions/:id/results/:version/certificates", body16K, certs.IssueAwards)
		app.Get("/v1/competitions/:id/awards/:awardId/certificate-preview", certs.PreviewAward)
		app.Post("/v1/certificates/:serial/revoke", body16K, certs.Revoke)
		app.Post("/v1/certificates/:serial/reissue", body16K, certs.Reissue)
		app.Post("/v1/certificates/:serial/mail/resend", body16K, certs.ResendMail)
	}
	app.Get("/v1/events/:eventId/competitors", competitors.ListByEvent)
	app.Get("/v1/events/:eventId/competitors/winner", competitors.Winner)
	app.Delete("/v1/events/:eventId/season", body16K, seasons.UnassignEvent)

	if deps.ClubMembershipMails != nil {
		app.Post("/v1/memberships/:id/resend-mail", noStore, body16K, handlers.NewClubMembershipMailHandler(deps.ClubMembershipMails, deps.Authz).Resend)
	}
	if deps.ClubMembershipRenewals != nil {
		renewals := handlers.NewClubMembershipRenewalHandler(deps.ClubMembershipRenewals, log.Default())
		app.Get("/v1/memberships/renewal-mail", noStore, renewals.Preview)
		app.Post("/v1/memberships/renewal-mail", noStore, body16K, renewals.Send)
	}

	app.Get("/v1/seasons", seasons.List)
	app.Post("/v1/seasons", body16K, seasons.Create)
	app.Get("/v1/seasons/:id", seasons.Get)
	app.Put("/v1/seasons/:id", body16K, seasons.Update)
	app.Patch("/v1/seasons/:id", body16K, seasons.Patch)
	app.Delete("/v1/seasons/:id", body16K, seasons.Delete)
	app.Post("/v1/seasons/:id/restore", body16K, seasons.Restore)
	app.Get("/v1/seasons/:id/events", seasons.ListEvents)
	app.Post("/v1/seasons/:id/events/:eventId", body16K, seasons.AssignEvent)

	app.Post("/v1/event-days", body16K, schedule.CreateDay)
	app.Get("/v1/event-days/:id", schedule.GetDay)
	app.Put("/v1/event-days/:id", body16K, schedule.UpdateDay)
	app.Delete("/v1/event-days/:id", body16K, schedule.DeleteDay)
	app.Post("/v1/event-days/:id/restore", body16K, schedule.RestoreDay)
	app.Get("/v1/event-days/:id/sessions", schedule.ListSessions)
	app.Get("/v1/event-days/:id/current-session", schedule.CurrentSession)

	app.Post("/v1/sessions", body1M, schedule.CreateSession)
	app.Get("/v1/sessions/:id/qr", schedule.SessionQR)
	app.Get("/v1/sessions/:id", schedule.GetSession)
	app.Put("/v1/sessions/:id", body1M, schedule.UpdateSession)
	app.Delete("/v1/sessions/:id", body16K, schedule.DeleteSession)
	app.Post("/v1/sessions/:id/restore", body16K, schedule.RestoreSession)

	app.Get("/v1/tickets/me", tickets.Mine)
	app.Get("/v1/tickets/user/:userId/event/:eventId", tickets.ByUserEvent)
	app.Get("/v1/tickets/:id", tickets.Get)
	// The panel's "Bileti yeniden gönder" and "Bağlantıyı yenile"
	// (docs/ticket-resend.md).
	app.Post("/v1/tickets/:id/notification", body16K, tickets.ResendTicket)
	app.Post("/v1/tickets/:id/access-key/rotate", body16K, tickets.RenewTicketLink)
	// An operator's cancellation and its taking back
	// (docs/ticket-cancellation.md).
	app.Post("/v1/tickets/:id/cancel", body16K, tickets.CancelTicket)
	app.Post("/v1/tickets/:id/restore", body16K, tickets.RestoreTicket)
	// An operator's "Öne al" off the waiting list (docs/event-capacity.md).
	app.Post("/v1/tickets/:id/promote", body16K, tickets.PromoteTicket)
	// An operator's attendee import: a list from another product's form
	// turned into Tickets, previewed first (docs/attendee-import.md).
	app.Post("/v1/events/:eventId/attendee-imports/preview", body4M, tickets.PreviewImport)
	app.Post("/v1/events/:eventId/attendee-imports", body4M, tickets.ImportAttendees)
	// The attendee export: a report of the Event's attendees as an XLSX or
	// CSV file, for a reader of its Tickets (docs/attendee-export.md).
	var standings handlers.StandingsReader
	if deps.Certificates != nil {
		standings = deps.Certificates
	}
	app.Post("/v1/events/:eventId/exports", body4M, handlers.NewExportHandler(deps.Tickets, standings).Export)
	app.Get("/v1/tickets", tickets.List)
	app.Post(handlers.TicketSearchPath, body16K, tickets.Search)
	// Deprecated: the forms service's old HTTP report, checked and answered
	// 204, never read. Forms' core.forms events write the Tickets; the route
	// and ticket:forms go once Forms stops sending it
	// (docs/form-response-tickets.md).
	app.Post("/v1/forms/:formId/responses", bodyUpload, tickets.RecordFormResponse)
	app.Post("/v1/tickets/:ticketId/sessions/:sessionId/check-in", body16K, tickets.CheckIn)
	app.Delete("/v1/tickets/:ticketId/sessions/:sessionId/check-in", body16K, tickets.UndoCheckIn)
	app.Post("/v1/sessions/:sessionId/check-in/me", body16K, tickets.CheckInMe)
	// Guest check-in takes no sign-in; failures are budgeted per address and
	// e-mail, then per address, and the door QR caps how many guests one
	// token lets in (docs/guest-self-check-in.md).
	doorQRLimits := handlers.DefaultDoorQRLimits()
	if deps.DoorQRLimits != nil {
		doorQRLimits = *deps.DoorQRLimits
	}
	app.Post("/v1/sessions/:sessionId/check-in/guest", body16K,
		doorQRLimits.GuestCheckInEmailLimit(trustedProxies),
		doorQRLimits.GuestCheckInLimit(trustedProxies), tickets.CheckInGuest)
	app.Post("/v1/sessions/:sessionId/door-qr", body16K, doorQRLimits.MintLimit(), tickets.MintDoorQR)
	if deps.AttendanceDisplays != nil {
		displays := handlers.NewAttendanceDisplayHandler(deps.AttendanceDisplays)
		app.Post("/v1/events/:id/attendance-displays", body16K, displays.Create)
		app.Get("/v1/events/:id/attendance-displays", displays.List)
		app.Delete("/v1/events/:id/attendance-displays/:displayId", body16K, displays.Revoke)
	}
	app.Post("/v1/sessions/:sessionId/check-in/resolve", body16K, tickets.ResolveAndCheckIn)
	app.Get("/v1/sessions/:sessionId/check-ins", tickets.DoorActivity)
	app.Delete("/v1/sessions/:sessionId/check-ins/:checkInId", body16K, tickets.UndoCheckInByID)
	// The Event's door without a Session: Venue entry (docs/venue-entry.md).
	app.Post("/v1/events/:eventId/entries/resolve", body16K, tickets.ResolveEntry)
	app.Get("/v1/events/:eventId/entries/summary", tickets.EntrySummary)
	app.Get("/v1/events/:eventId/door-staff/stats", tickets.DoorStaffStats)
	// The door staff with their names, for who assigns them.
	app.Get("/v1/events/:eventId/door-staff", tickets.DoorStaff)
	app.Get("/v1/events/:eventId/entries", tickets.ListEntries)
	app.Delete("/v1/events/:eventId/entries/:entryId", body16K, tickets.UndoEntry)
	// Walk-in at the door (docs/walk-in.md): a person with no Ticket
	// registered by who may take check-ins there, budgeted per subject.
	walkInLimits := handlers.DefaultWalkInLimits().Handlers()
	app.Post(handlers.WalkInPath, body16K, append(walkInLimits, tickets.WalkIn)...)
	if pass != nil {
		// One route for whatever the door scanned (docs/ticket-qr.md):
		// check-in/scan is its name, check-in/skypass the old one the
		// released sky-app calls, kept as is.
		app.Post("/v1/sessions/:sessionId/check-in/skypass", body16K, pass.CheckInSessionSkyPass)
		app.Post("/v1/sessions/:sessionId/check-in/scan", body16K, pass.CheckInSession)
		app.Post("/v1/events/:eventId/entries/scan", body16K, pass.EnterEvent)
	}

	app.Get("/v1/competitors", competitors.List)
	app.Get("/v1/competitors/me", competitors.Mine)
	app.Get("/v1/competitors/leaderboard/team/:ownerTeam", competitors.LeaderboardByTeam)
	app.Get("/v1/competitors/leaderboard/season/:seasonId/team/:ownerTeam", competitors.LeaderboardBySeason)
	app.Get("/v1/competitors/user/:userId", competitors.ListByUser)
	app.Get("/v1/competitors/team/:ownerTeam", competitors.ListByOwnerTeam)
	app.Post("/v1/competitors", body16K, competitors.Create)
	app.Get("/v1/competitors/:id", competitors.Get)
	app.Put("/v1/competitors/:id", body16K, competitors.Update)
	app.Delete("/v1/competitors/:id", body16K, competitors.Delete)
	app.Post("/v1/competitors/:id/reinstate", body16K, competitors.Reinstate)

	// Ahead of /v1/competitions/:id, which would read "my-teams" as an id.
	if deps.CompetitionTeamSignup != nil {
		teams := handlers.NewCompetitionTeamSignupHandler(deps.CompetitionTeamSignup)
		app.Get("/v1/competitions/my-teams", teams.Mine)
		app.Post("/v1/competitions/:id/teams", body16K, handlers.LimitTeamSignup(), teams.Open)
		app.Post("/v1/competitions/:id/teams/join", body16K, handlers.LimitTeamSignup(), teams.Join)
		app.Post("/v1/competitions/:id/teams/mine/leave", body16K, handlers.LimitTeamSignup(), teams.Leave)
		app.Post("/v1/competitions/:id/teams/mine/invite", body16K, handlers.LimitTeamSignup(), teams.Invite)
		app.Delete("/v1/competitions/:id/teams/mine/invite", body16K, handlers.LimitTeamSignup(), teams.DropInvite)
	}
	// The competition module (ADR-0068, docs/competitions.md); nil serves
	// none of its routes.
	if deps.Competitions != nil {
		comps := handlers.NewCompetitionHandler(deps.Competitions)
		app.Get("/v1/events/:eventId/competitions", comps.ListByEvent)
		app.Post("/v1/events/:eventId/competitions", body256K, comps.Create)
		app.Post("/v1/events/:eventId/competitions/copy", body16K, comps.Copy)
		// Both ahead of /:id, which would read "me" as an id.
		app.Get("/v1/competitions/me", comps.Mine)
		app.Get("/v1/competitions/mine-staff", comps.MyStaffCompetitions)
		app.Get("/v1/competitions/:id", comps.Get)
		app.Patch("/v1/competitions/:id", body256K, comps.Update)
		app.Post("/v1/competitions/:id/open", body16K, comps.OpenCompetition)
		app.Post("/v1/competitions/:id/start", body16K, comps.StartCompetition)
		app.Post("/v1/competitions/:id/close", body16K, comps.CloseCompetition)
		app.Post("/v1/competitions/:id/reopen", body16K, comps.ReopenCompetition)
		app.Post("/v1/competitions/:id/cancel", body16K, comps.CancelCompetition)
		app.Post("/v1/competitions/:id/archive", body16K, comps.Archive)
		app.Post("/v1/competitions/:id/restore", body16K, comps.Restore)
		app.Get("/v1/competitions/:id/history", comps.History)
		app.Get("/v1/competitions/:id/entrants", comps.Entrants)
		app.Post("/v1/competitions/:id/entrants", body256K, comps.AddEntrants)
		app.Patch("/v1/competitions/:id/entrants/:entrantId", body256K, comps.ChangeEntrant)
		app.Post("/v1/competitions/:id/entrants/import", body4M, comps.ImportEntrants)
		app.Post("/v1/competitions/:id/entrants/from-attendance", body16K, comps.AddEntrantsFromAttendance)
		app.Post("/v1/competitions/:id/entrants/:entrantId/withdraw", body16K, comps.WithdrawEntrant)
		app.Post("/v1/competitions/:id/entrants/:entrantId/disqualify", body16K, comps.DisqualifyEntrant)
		app.Post("/v1/competitions/:id/entrants/:entrantId/reinstate", body16K, comps.ReinstateEntrant)
		app.Get("/v1/competitions/:id/entrant-candidates", comps.EntrantCandidates)
		app.Get("/v1/competitions/:id/staff", comps.Staff)
		app.Post("/v1/competitions/:id/staff", body16K, comps.GrantStaff)
		app.Delete("/v1/competitions/:id/staff/:userId", body16K, comps.RevokeStaff)
		app.Get("/v1/competitions/:id/staff-candidates", handlers.LimitStaffCandidates(), comps.StaffCandidates)
		app.Post("/v1/competitions/:id/scores", body16K, comps.SetScore)
		app.Post("/v1/competitions/:id/scores/bulk", body256K, comps.SetScores)
		app.Get("/v1/competitions/:id/entries", comps.Entries)
		app.Post("/v1/competitions/:id/entries/:entryId/revoke", body16K, comps.RevokeEntry)
		app.Get("/v1/competition-strategies", comps.Strategies)
		app.Put("/v1/competitions/:id/composite", body16K, comps.SetComposite)
		app.Get("/v1/competitions/:id/advancements", comps.Advancements)
		app.Post("/v1/competitions/:id/advancements/:advancementId/revoke", body16K, comps.RevokeAdvancement)
		app.Post("/v1/competitions/:id/stages", body16K, comps.AddStage)
		app.Patch("/v1/competitions/:id/stages/:stageId", body16K, comps.UpdateStage)
		app.Post("/v1/competitions/:id/stages/:stageId/archive", body16K, comps.ArchiveStage)
		app.Post("/v1/competitions/:id/stages/:stageId/advance", body16K, comps.Advance)
		app.Get("/v1/competitions/:id/stages/:stageId/items", comps.Items)
		app.Post("/v1/competitions/:id/stages/:stageId/items", body16K, comps.CreateItem)
		app.Patch("/v1/competitions/:id/stages/:stageId/items/:itemId", body16K, comps.UpdateItem)
		app.Post("/v1/competitions/:id/stages/:stageId/verdicts", body16K, comps.AddVerdict)
		app.Get("/v1/competitions/:id/adjustments", comps.Adjustments)
		app.Post("/v1/competitions/:id/adjustments", body16K, comps.Adjust)
		app.Post("/v1/competitions/:id/adjustments/:adjustmentId/revoke", body16K, comps.RevokeAdjustment)
		app.Post("/v1/competitions/:id/entries/:entryId/restore", body16K, comps.RestoreEntry)
		app.Get("/v1/competitions/:id/imports", comps.Imports)
		app.Post("/v1/competitions/:id/imports", body6M, comps.ImportResults)
		app.Post("/v1/competitions/:id/imports/preview", body6M, comps.PreviewImport)
		app.Post("/v1/competitions/:id/imports/:importId/revert", body16K, comps.RevertImport)
		app.Get("/v1/competitions/:id/leaderboard", comps.Leaderboard)
		app.Get("/v1/competitions/:id/leaderboard.csv", comps.ExportLeaderboard)
		app.Get("/v1/competitions/:id/me/leaderboard", publicResults.MyLeaderboard)
		app.Get("/v1/competitions/:id/awards", comps.Awards)
		app.Post("/v1/competitions/:id/awards", body16K, comps.CreateAward)
		app.Patch("/v1/competitions/:id/awards/:awardId", body16K, comps.UpdateAward)
		app.Delete("/v1/competitions/:id/awards/:awardId", body16K, comps.DeleteAward)
		app.Post("/v1/competitions/:id/awards/:awardId/archive", body16K, comps.ArchiveAward)
		app.Post("/v1/competitions/:id/awards/:awardId/restore", body16K, comps.RestoreAward)
		app.Post("/v1/competitions/:id/awards/:awardId/recipients", body16K, comps.GiveAward)
		app.Delete("/v1/competitions/:id/awards/:awardId/recipients/:entrantId", body16K, comps.TakeAward)
		app.Get("/v1/competitions/:id/results/preview", comps.PreviewResult)
		app.Get("/v1/competitions/:id/results", comps.Results)
		app.Post("/v1/competitions/:id/results", body16K, comps.PublishResult)
		app.Get("/v1/competitions/:id/results/:version", comps.Result)
		app.Put("/v1/competitions/:id/series", body16K, comps.SetSeries)
		app.Get("/v1/series", comps.ListSeries)
		app.Post("/v1/series", body16K, comps.CreateSeries)
		app.Get("/v1/series/:id", comps.GetSeries)
		app.Patch("/v1/series/:id", body16K, comps.UpdateSeries)
		app.Put("/v1/series/:id/periods", body256K, comps.SetSeriesPeriods)
		app.Post("/v1/series/:id/archive", body16K, comps.ArchiveSeries)
		app.Post("/v1/series/:id/restore", body16K, comps.RestoreSeries)
		app.Post("/v1/series/:id/names/:entrantId/hide", body16K, comps.HideSeriesName)
		app.Post("/v1/series/:id/names/:entrantId/show", body16K, comps.ShowSeriesName)
		app.Get("/v1/series/:id/history", comps.SeriesHistory)
		app.Post("/v1/series/:id/competitions", body16K, comps.CreateInSeries)
		app.Get("/v1/series/:id/leaderboard", comps.SeriesLeaderboard)
		app.Post("/v1/competitions/:id/results/names/:entrantId/hide", body16K, comps.HideResultName)
	}
	if deps.CompetitionSubmissions != nil {
		submissions := handlers.NewCompetitionSubmissionHandler(deps.CompetitionSubmissions)
		app.Get("/v1/competitions/:id/stages/:stageId/submission-settings", submissions.Settings)
		app.Put("/v1/competitions/:id/stages/:stageId/submission-settings", body16K, submissions.SetSettings)
		app.Get("/v1/competitions/:id/stages/:stageId/submissions/mine", submissions.Mine)
		app.Get("/v1/competitions/:id/stages/:stageId/submissions", submissions.List)
		app.Post("/v1/competitions/:id/stages/:stageId/submissions", body16K, submissions.Submit)
		app.Post("/v1/competitions/:id/stages/:stageId/submissions/:submissionId/status", body16K, submissions.SetStatus)
		app.Delete("/v1/competitions/:id/stages/:stageId/submissions/:submissionId/content", body16K, submissions.RemoveContent)
		app.Post("/v1/competitions/:id/stages/:stageId/submissions/:submissionId/files/:mediaId/link", body16K, submissions.FileLink)
	}
	if deps.CompetitionFlags != nil {
		flags := handlers.NewCompetitionFlagHandler(deps.CompetitionFlags)
		app.Get("/v1/competitions/:id/stages/:stageId/tasks/mine", flags.Mine)
		app.Get("/v1/competitions/:id/stages/:stageId/tasks", flags.Tasks)
		app.Get("/v1/competitions/:id/stages/:stageId/attempts", flags.Attempts)
		app.Put("/v1/competitions/:id/stages/:stageId/items/:itemId/flags", body256K, flags.SetFlags)
		app.Put("/v1/competitions/:id/stages/:stageId/items/:itemId/hints", body256K, flags.SetHints)
		app.Post("/v1/competitions/:id/stages/:stageId/items/:itemId/attempts", body16K, handlers.LimitFlagCalls(), flags.Try)
		app.Post("/v1/competitions/:id/stages/:stageId/items/:itemId/hints/:hintId/open", body16K, handlers.LimitFlagCalls(), flags.OpenHint)
	}
	if deps.CompetitionJudging != nil {
		judging := handlers.NewCompetitionJudgingHandler(deps.CompetitionJudging)
		app.Get("/v1/competitions/:id/judges", judging.Judges)
		app.Post("/v1/competitions/:id/judges", body16K, judging.Assign)
		app.Delete("/v1/competitions/:id/judges/:judgeId", body16K, judging.Revoke)
		app.Patch("/v1/competitions/:id/judges/:judgeId", body16K, judging.ExcludeScores)
		app.Get("/v1/competitions/:id/stages/:stageId/judging", judging.Progress)
		app.Get("/v1/competitions/:id/judge-candidates", handlers.LimitStaffCandidates(), judging.Candidates)
		app.Get("/v1/judging/queue", judging.Queue)
		app.Get("/v1/judging/submissions/:id", judging.Submission)
		app.Put("/v1/judging/submissions/:id/scores", body16K, judging.Score)
		app.Post("/v1/judging/submissions/:id/recuse", body16K, judging.Recuse)
		app.Post("/v1/judging/submissions/:id/files/:mediaId/link", body16K, judging.FileLink)
	}

	if deps.CompetitionPredictions != nil {
		predictions := handlers.NewCompetitionPredictionHandler(deps.CompetitionPredictions)
		app.Get("/v1/competitions/:id/stages/:stageId/metric-key", predictions.Key)
		app.Put("/v1/competitions/:id/stages/:stageId/metric-key", body16K, predictions.SetKey)
		app.Get("/v1/competitions/:id/stages/:stageId/predictions/mine", predictions.Mine)
		app.Get("/v1/competitions/:id/stages/:stageId/predictions", predictions.List)
		app.Post("/v1/competitions/:id/stages/:stageId/predictions", body16K, predictions.Submit)
		app.Put("/v1/competitions/:id/stages/:stageId/predictions/final", body16K, predictions.Select)
	}

	app.Post("/v1/media", bodyUpload, limitUploads, mediaH.Upload)
	// The address lookup: a product's service account asks which Media the
	// addresses its content stores name (docs/media-lifecycle.md).
	app.Post("/v1/media/lookup", body1M, handlers.LimitMediaLookups(deps.MediaLookupsPerMinute), mediaH.LookUp)
	app.Get("/v1/media", mediaH.List)
	app.Get("/v1/media/:id", mediaH.Get)
	app.Delete("/v1/media/:id", body16K, mediaH.Delete)
	app.Post("/v1/media/:id/restore", body16K, mediaH.Restore)
	// The service attach API: another product's service account links Media
	// to its own records (docs/media-lifecycle.md).
	app.Post("/v1/media/:id/attachments", body16K, mediaH.Attach)
	// The owning product's five-minute read link to one of its private Media.
	app.Post("/v1/media/:id/links", body16K, mediaH.IssueReadLink)
	app.Delete("/v1/media/:id/attachments/:attachmentId", body16K, mediaH.Detach)
	// Direct upload of large Media: the browser sends the parts straight to
	// storage (docs/media-lifecycle.md).
	app.Post("/v1/uploads", body16K, mediaH.StartUpload)
	app.Post("/v1/uploads/:id/parts", body16K, mediaH.UploadParts)
	app.Post("/v1/uploads/:id/complete", body256K, mediaH.CompleteUpload)

	app.Post("/v1/urls", body16K, urls.Create)
	app.Get("/v1/urls", urls.ListMine)
	app.Get("/v1/urls/all", urls.ListAll)
	app.Get("/v1/urls/availability", urls.Availability)
	app.Get("/v1/urls/forms/:formId", urls.FormLink)
	app.Put("/v1/urls/forms/:formId", body16K, urls.EnsureFormLink)
	app.Patch("/v1/urls/forms/:formId", body16K, urls.RenameFormLink)
	app.Get("/v1/urls/forms/:formId/stats", urls.FormStats)
	app.Get("/v1/urls/:id/hits", urls.ListHits)
	app.Get("/v1/urls/:id/stats", urls.LinkStats)
	app.Patch("/v1/urls/:id", body16K, urls.Update)
	app.Delete("/v1/urls/:id", body16K, urls.Delete)
	app.Post("/v1/urls/:id/restore", body16K, urls.Restore)

	return app
}

// perClientLimit is the budget of an unauthenticated route: 120 requests a
// minute for each client address. Keying on the default c.IP() would put
// every visitor behind the edge proxy in one bucket and let a single caller
// exhaust it for everyone. An address that cannot be resolved shares one
// bucket on purpose: unattributable traffic is limited together rather than
// exempted.
func perClientLimit(trustedProxies clientip.Ranges) fiber.Handler {
	return perClientLimitOf(trustedProxies, perClientMinute, nil)
}

// perClientMinute is perClientLimit's budget a minute per client address.
const perClientMinute = 120

// consentWithdrawLimit is a withdrawal's budget a minute per client address
// (one-click POSTs of a mail provider share a few addresses).
const consentWithdrawLimit = 600

// perClientLimitOf is perClientLimit with max requests a minute, in a budget
// of its own. A request skip picks (nil for none) passes without spending
// it: a route whose other requests have no budget. A spent budget is a 429
// problem (rate_limited, Retry-After), as every other budget answers.
func perClientLimitOf(trustedProxies clientip.Ranges, max int, skip func(fiber.Ctx) bool) fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        max,
		Expiration: time.Minute,
		KeyGenerator: func(c fiber.Ctx) string {
			return clientip.FromCtx(c, trustedProxies)
		},
		Next:         skip,
		LimitReached: handlers.ClientAddressLimitReached(max),
	})
}

// editableSitesSource keeps an unset Deps.EditableSites a nil interface, so
// the capabilities handler neither asks it nor logs for it.
func editableSitesSource(sites *editablesites.Sites) handlers.EditableSitesSource {
	if sites == nil {
		return nil
	}
	return sites
}

// clientConfigOf is the mobile app's configuration: deps', or the file
// carried in the binary when deps has none (a test). main reads it and
// stops startup on a file it cannot read.
func clientConfigOf(c *clientconfig.Config) (clientconfig.Config, bool) {
	if c != nil {
		return *c, true
	}
	loaded, err := clientconfig.Load()
	return loaded, err == nil
}

// shellAppsSource keeps an unset Deps.Shell a nil interface, so the shell
// handler neither asks it nor logs for it.
func shellAppsSource(launcher *shell.Launcher) handlers.ShellAppsSource {
	if launcher == nil {
		return nil
	}
	return launcher
}
