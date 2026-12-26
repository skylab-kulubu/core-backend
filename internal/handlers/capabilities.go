package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/editablesites"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membershipterm"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// EditableSitesSource answers the sites a person may edit in the CMS and
// whether the answer was remembered (editablesites.Sites). A non-nil error
// says some sites could not be read; the list is still the answer.
type EditableSitesSource interface {
	For(ctx context.Context, userID uuid.UUID) ([]editablesites.Site, bool, error)
}

// ManagedTeamsSource answers the Teams a person is a Leader of, read from
// Keycloak (identity.TeamDelegation), and whether the answer was
// remembered. A non-nil error says some could not be read; the list is
// still the answer. Empty with team delegation off.
type ManagedTeamsSource interface {
	ManagedTeams(ctx context.Context, userID uuid.UUID) ([]identity.ManagedTeam, bool, error)
}

// CapabilitiesHandler answers what the caller may do, from the authorizer
// that decides their requests (docs/authz-roles.md), and which sites they
// may edit in the CMS, a hint for the UI that decides nothing.
type CapabilitiesHandler struct {
	az             authz.Authorizer
	sites          EditableSitesSource
	teams          ManagedTeamsSource
	expired        ExpiredMembershipsSource
	attendance     AttendanceMailSource
	workspace      WorkspaceCapabilitiesSource
	news           NewsCapabilitiesSource
	reports        ProblemReportTeams
	reviews        AccessReviewSource
	judging        CompetitionJudgingSource
	accessRequests AccessRequestsSource
	// competitionCopy is whether core serves the Competition copy route.
	competitionCopy bool
	// clubOverview is whether core serves the club's Team overview.
	clubOverview bool
	// membershipMails is whether core serves the route that sends a club
	// membership's mail again.
	membershipMails bool
	// membershipRenewals is whether core serves the renewal mail's routes.
	membershipRenewals bool
	logger             *log.Logger
}

// AccessReviewSource answers the open access review as a reviewer's menu
// shows it (accessreview.Service, docs/access-reviews.md); nil when none is
// open or the person answers nothing in it.
type AccessReviewSource interface {
	PendingFor(ctx context.Context, p authz.Principal) (*accessreview.Pending, error)
	Mode() accessreview.Mode
}

// WithAccessReviews answers accessReview from source and features'
// accessReviews true; without it, while the reviews are off, every caller's
// are null and false.
func (h *CapabilitiesHandler) WithAccessReviews(source AccessReviewSource) *CapabilitiesHandler {
	h.reviews = source
	return h
}

// WithProblemReports adds the panel's two problemReport keys only while
// the feature is on. These decisions never authorize a later request.
func (h *CapabilitiesHandler) WithProblemReports(source ProblemReportTeams) *CapabilitiesHandler {
	h.reports = source
	return h
}

// CompetitionJudgingSource answers whether a person judges a Competition now
// (competition.Judging, docs/competition-judging.md).
type CompetitionJudgingSource interface {
	JudgesNow(ctx context.Context, p authz.Principal) (bool, error)
}

// WithCompetitionJudging adds competition.judge from source: the panel's menu
// for judges. Without it, while judging is off, there is no such key.
func (h *CapabilitiesHandler) WithCompetitionJudging(source CompetitionJudgingSource) *CapabilitiesHandler {
	h.judging = source
	return h
}

// WithNews answers the news field from source (docs/news-workflow.md);
// without it the news reads off.
func (h *CapabilitiesHandler) WithNews(source NewsCapabilitiesSource) *CapabilitiesHandler {
	h.news = source
	return h
}

// WithWorkspace answers the workspace field from source
// (docs/team-workspace.md); without it the workspace reads off.
func (h *CapabilitiesHandler) WithWorkspace(source WorkspaceCapabilitiesSource) *CapabilitiesHandler {
	h.workspace = source
	return h
}

// AttendanceMailSource answers which of the door's mails core queues now
// (ticket.PostgresStore.AttendanceMailOn, docs/attendance-mail.md).
type AttendanceMailSource interface {
	AttendanceMailOn() (welcome, recorded, summary bool)
}

// WithAttendanceMail answers features from source; without it the
// door's mails read off.
func (h *CapabilitiesHandler) WithAttendanceMail(source AttendanceMailSource) *CapabilitiesHandler {
	h.attendance = source
	return h
}

// WithCompetitionCopy answers that core serves
// POST /v1/events/{eventId}/competitions/copy; without it the feature reads
// off.
func (h *CapabilitiesHandler) WithCompetitionCopy() *CapabilitiesHandler {
	h.competitionCopy = true
	return h
}

// WithClubOverview answers that core serves GET /v1/club/workspaces.
func (h *CapabilitiesHandler) WithClubOverview() *CapabilitiesHandler {
	h.clubOverview = true
	return h
}

// WithMembershipMails answers that core serves
// POST /v1/memberships/{id}/resend-mail; without it membership.mail is false
// for everyone.
func (h *CapabilitiesHandler) WithMembershipMails() *CapabilitiesHandler {
	h.membershipMails = true
	return h
}

// WithMembershipRenewals answers that core serves
// /v1/memberships/renewal-mail; without it membership.renewalMail is false
// for everyone.
func (h *CapabilitiesHandler) WithMembershipRenewals() *CapabilitiesHandler {
	h.membershipRenewals = true
	return h
}

// capabilityFeatures says whether core sends what an Event's switches ask
// for, whether it reviews access, whether Teams have notices, and which routes a
// client may find missing it serves: the same for every caller, a hint for
// the panel that decides nothing.
type capabilityFeatures struct {
	// AttendanceWelcomeMail and AttendanceRecordedMail are whether a scan
	// queues the door's "hoş geldin" and "katılımın alındı" mails now;
	// off, an Event's attendanceWelcomeMail/attendanceRecordedMail is kept
	// but sends nothing. AttendanceSummaryMail is whether the day's
	// summary is planned once the day's last Session is over.
	AttendanceWelcomeMail  bool `json:"attendanceWelcomeMail"`
	AttendanceRecordedMail bool `json:"attendanceRecordedMail"`
	AttendanceSummaryMail  bool `json:"attendanceSummaryMail"`
	// AccessReviews is whether core serves the access reviews' routes
	// (ACCESS_REVIEWS_MODE is not off), a review open or not.
	AccessReviews bool `json:"accessReviews"`
	// AccessReviewsTrial is whether a review started now is a trial that
	// takes nobody out (ACCESS_REVIEWS_MODE is dry-run).
	AccessReviewsTrial bool `json:"accessReviewsTrial"`
	// CompetitionCopy is whether core serves
	// POST /v1/events/{eventId}/competitions/copy; who may copy is in the
	// caller's competition.manage.
	CompetitionCopy bool `json:"competitionCopy"`
	// ClubOverview is whether core serves GET /v1/club/workspaces; who may
	// read it is in the caller's workspace.clubOverview.
	ClubOverview bool `json:"clubOverview"`
	// TeamNotices is whether the workspaces have notices
	// (TEAM_NOTICES is on and TEAM_WORKSPACE not off): the panel offers
	// "Ekip notu" only then.
	TeamNotices bool `json:"teamNotices"`
} //	@name	CapabilityFeatures

// ExpiredMembershipsSource answers a person's management memberships whose
// term has expired while they are still in the Group
// (membershipterm.Service, docs/management-membership-terms.md). Empty
// unless the terms are kept (MANAGEMENT_TERMS_MODE=apply).
type ExpiredMembershipsSource interface {
	ExpiredFor(ctx context.Context, userID uuid.UUID) ([]membershipterm.ExpiredMembership, error)
}

// WithExpiredMemberships answers expiredManagementMemberships from source;
// without it every caller's list is empty.
func (h *CapabilitiesHandler) WithExpiredMemberships(source ExpiredMembershipsSource) *CapabilitiesHandler {
	h.expired = source
	return h
}

// AccessRequestsSource counts the access requests waiting for a caller's
// decision (accessrequest.Service, docs/access-requests.md).
type AccessRequestsSource interface {
	PendingFor(ctx context.Context, p authz.Principal) (int, error)
}

// WithAccessRequests answers pendingAccessRequests from source; without it
// the answer has no such field.
func (h *CapabilitiesHandler) WithAccessRequests(source AccessRequestsSource) *CapabilitiesHandler {
	h.accessRequests = source
	return h
}

// NewCapabilitiesHandler answers from az, and the editable sites from sites;
// nil sites answers every caller an empty list.
func NewCapabilitiesHandler(az authz.Authorizer, sites EditableSitesSource) *CapabilitiesHandler {
	return &CapabilitiesHandler{az: az, sites: sites, logger: log.Default()}
}

// WithManagedTeams answers managedTeams from teams; without it every
// caller's list is empty.
func (h *CapabilitiesHandler) WithManagedTeams(teams ManagedTeamsSource) *CapabilitiesHandler {
	h.teams = teams
	return h
}

// capabilitiesAnswer is authz.Capabilities with the editable sites and the
// managed Teams.
type capabilitiesAnswer struct {
	authz.Capabilities
	// ManagedTeams are the Teams the caller is a Leader of, read from
	// Keycloak's current membership with core's service account
	// (docs/team-delegation.md), in path order. A hint for the admin
	// panel's "Ekiplerim" menu: core decides every request. Empty with
	// team delegation off, and when Keycloak cannot be read.
	ManagedTeams []identity.ManagedTeam `json:"managedTeams"`
	// EditableSites are the Site clients the caller holds cms:access on, in
	// the configured order. Only a hint for which "Düzenle" links to show:
	// the CMS decides every edit. Empty when Keycloak cannot be read.
	EditableSites []editablesites.Site `json:"editableSites"`
	// ExpiredManagementMemberships are the caller's YK, DK and Team Leader
	// memberships whose term has expired (they are still in the Group):
	// the panel's banner. A hint: the term decides
	// nothing. Empty when the terms are off or cannot be read.
	ExpiredManagementMemberships []membershipterm.ExpiredMembership `json:"expiredManagementMemberships"`
	// PendingAccessRequests is how many waiting access requests the caller
	// may decide: the panel's badge. Absent while ACCESS_REQUESTS is off, 0
	// when they cannot be read, and at most half a minute old.
	PendingAccessRequests *int `json:"pendingAccessRequests,omitempty"`
	// Features are what is on for every caller (capabilityFeatures).
	Features capabilityFeatures `json:"features"`
	// Workspace is the team workspace's switch, the caller's workspaces
	// with their role, and whether they see the club overview
	// (docs/team-workspace.md): the panel's "İşlerim" and "Ekibim"
	// menu. A hint: every request is decided again.
	Workspace workspace.Capabilities `json:"workspace"`
	// News is the News switch, the Teams whose News the caller writes and
	// reviews, whether they approve and manage, whether a News may be e-mailed,
	// and the surfaces they may
	// target (docs/news-workflow.md): the panel's News menu. A hint: every
	// request is decided again.
	News news.Capabilities `json:"news"`
	// AccessReview is the open access review the caller answers in, and how
	// many items wait for them (docs/access-reviews.md); null when there is
	// none, and when it cannot be read. A hint: every answer is decided
	// again.
	AccessReview *accessreview.Pending `json:"accessReview"`
} //	@name	MyCapabilities

// Get answers GET /v1/users/me/capabilities. It is the caller's own answer,
// so no cache keeps it.
//
//	@Summary		Yeteneklerimi getir
//	@Description	Girişli kişinin panelde ne yapabileceği, core'un yetki kararlarından: izinler (permissions, can), ekip başına yetenekler, Lideri olduğu ekipler, CMS'te düzenleyebileceği siteler, süresi dolmuş yönetim üyelikleri, kapı e-postalarının, erişim gözden geçirmesinin ve ekip notlarının açık olup olmadığı ile yarışma kopyalama ucunun varlığı (features), ekip çalışma alanı ve Haber yetenekleri, açık erişim gözden geçirmesi (accessReview: karar verebileceği yanıtsız kalemlerin sayısıyla; yoksa null). Yalnız arayüz ipucudur; her istek yeniden karar verilir. Okunamayan kısım boş döner, yanıt yine 200. Yanıt önbelleğe alınmaz.
//	@Description	PROBLEM_REPORTS açıkken can içinde problemReport.read ve problemReport.manage bulunur. Güncel yetkiler okunamazsa ikisi de false döner. Kapalıyken bu iki anahtar yoktur.
//	@Description	COMPETITION_JUDGING açıkken can içinde competition.judge bulunur: kişinin jürisinde olduğu ve şu an değerlendirilen bir yarışma vardır. Okunamazsa false; kapalıyken bu anahtar yoktur.
//	@Description	membership.mail, üyelik postasını yeniden gönderme ucunun açık olduğunu ve kişinin onu kullanabildiğini söyler; üyelik ya da üyelik postaları kapalıyken false döner.
//	@Description	membership.renewalMail, üyelik yenileme postası ucunun açık olduğunu ve kişinin onu kullanabildiğini söyler.
//	@ID				getMyCapabilities
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	capabilitiesAnswer
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/users/me/capabilities [get]
func (h *CapabilitiesHandler) Get(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		if errors.Is(err, fiber.ErrUnauthorized) {
			return problem(c, fiber.StatusUnauthorized, "Unauthorized")
		}
		return err
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	caps := h.az.Capabilities(p)
	can := map[string]bool{}
	maps.Copy(can, caps.Can)
	caps.Can = can
	// membership.record is the authorizer's answer to the same question, not
	// counted as a request's.
	_, mayMail := mayResendMembershipMail(p, can["membership.record"])
	can["membership.mail"] = h.membershipMails && mayMail
	can["membership.renewalMail"] = h.membershipRenewals && !p.ServiceAccount && can["membership.manage"]
	if h.reports != nil {
		access, err := h.reports.CapabilitiesFor(c.Context(), p)
		if err != nil && !errors.Is(err, problemreport.ErrForbidden) {
			h.logRead(c, "problem_report_teams", "teams", 0, problemreport.ErrUnavailable)
		}
		can["problemReport.read"] = err == nil && access.Read
		can["problemReport.manage"] = err == nil && access.Manage
	}
	if h.judging != nil {
		judges, err := h.judging.JudgesNow(c.Context(), p)
		if err != nil {
			h.logRead(c, "competition_judging", "competitions", 0, err)
		}
		can["competition.judge"] = judges
	}
	return c.JSON(capabilitiesAnswer{
		Capabilities: caps, EditableSites: h.editableSites(c, p), ManagedTeams: h.managedTeams(c, p),
		ExpiredManagementMemberships: h.expiredMemberships(c, p), PendingAccessRequests: h.pendingAccessRequests(c, p), Features: h.features(), Workspace: h.workspaceOf(c, p),
		News: h.newsOf(c, p), AccessReview: h.accessReview(c, p),
	})
}

// accessReview never fails the answer: a read that fails answers null and
// is logged.
func (h *CapabilitiesHandler) accessReview(c fiber.Ctx, p authz.Principal) *accessreview.Pending {
	if h.reviews == nil || p.ServiceAccount || p.Product != "" {
		return nil
	}
	pending, err := h.reviews.PendingFor(c.Context(), p)
	if err != nil {
		h.logRead(c, "access_review", "teams", 0, err)
		return nil
	}
	return pending
}

// pendingAccessRequests never fails the answer: a count that cannot be read
// is 0, and the read is logged.
func (h *CapabilitiesHandler) pendingAccessRequests(c fiber.Ctx, p authz.Principal) *int {
	if h.accessRequests == nil {
		return nil
	}
	n, err := h.accessRequests.PendingFor(c.Context(), p)
	if err != nil {
		h.logRead(c, "access_requests", "requests", 0, err)
	}
	return &n
}

// newsOf never fails the answer: Teams that cannot be read answer none,
// and the read is logged.
func (h *CapabilitiesHandler) newsOf(c fiber.Ctx, p authz.Principal) news.Capabilities {
	if h.news == nil {
		return news.Capabilities{Mode: news.ModeOff, WritableTeams: []news.WritableTeam{}, ReviewTeams: []news.TeamRef{},
			Surfaces: []news.ProjectedTarget{}}
	}
	got, err := h.news.CapabilitiesFor(c.Context(), p)
	if err != nil {
		h.logRead(c, "news_teams", "teams", len(got.WritableTeams), err)
	}
	return got
}

// workspaceOf never fails the answer: Teams that cannot be read answer
// none, and the read is logged.
func (h *CapabilitiesHandler) workspaceOf(c fiber.Ctx, p authz.Principal) workspace.Capabilities {
	if h.workspace == nil {
		return workspace.Capabilities{Mode: workspace.ModeOff, Teams: []workspace.WorkTeam{}}
	}
	got, err := h.workspace.CapabilitiesFor(c.Context(), p)
	if got.Teams == nil {
		got.Teams = []workspace.WorkTeam{}
	}
	if err != nil {
		h.logRead(c, "workspace_teams", "teams", len(got.Teams), err)
	}
	return got
}

// features reads what is on; what has no source is off.
func (h *CapabilitiesHandler) features() capabilityFeatures {
	out := capabilityFeatures{AccessReviews: h.reviews != nil, AccessReviewsTrial: h.reviews != nil && h.reviews.Mode() == accessreview.ModeDryRun,
		CompetitionCopy: h.competitionCopy, ClubOverview: h.clubOverview,
		TeamNotices: h.workspace != nil && h.workspace.NoticesOn()}
	if h.attendance != nil {
		out.AttendanceWelcomeMail, out.AttendanceRecordedMail, out.AttendanceSummaryMail = h.attendance.AttendanceMailOn()
	}
	return out
}

// expiredMemberships never fails the answer: a read that fails answers an
// empty list and is logged, as editableSites is.
func (h *CapabilitiesHandler) expiredMemberships(c fiber.Ctx, p authz.Principal) []membershipterm.ExpiredMembership {
	out := []membershipterm.ExpiredMembership{}
	if h.expired == nil || p.ServiceAccount || p.Product != "" {
		return out
	}
	userID, err := uuid.Parse(p.ID)
	if err != nil {
		return out
	}
	expired, err := h.expired.ExpiredFor(c.Context(), userID)
	if err != nil {
		if h.logger != nil {
			obslog.Printf(c.Context(), h.logger, `{"event":"expired_management_memberships","correlation_id":%q,"outcome":"unavailable"}`, obs.RequestID(c))
		}
		return out
	}
	if expired != nil {
		out = expired
	}
	return out
}

// managedTeams never fails the answer: Teams that cannot be read are left
// out and the read is logged, as editableSites is. A service account
// leads no Team.
func (h *CapabilitiesHandler) managedTeams(c fiber.Ctx, p authz.Principal) []identity.ManagedTeam {
	if h.teams == nil || p.ServiceAccount || p.Product != "" {
		return []identity.ManagedTeam{}
	}
	userID, err := uuid.Parse(p.ID)
	if err != nil {
		return []identity.ManagedTeam{}
	}
	teams, cached, err := h.teams.ManagedTeams(c.Context(), userID)
	if teams == nil {
		teams = []identity.ManagedTeam{}
	}
	if err != nil || !cached {
		h.logRead(c, "managed_teams", "teams", len(teams), err)
	}
	return teams
}

// editableSites never fails the answer: a site that cannot be read is left
// out and logged. A service account edits no site.
func (h *CapabilitiesHandler) editableSites(c fiber.Ctx, p authz.Principal) []editablesites.Site {
	if h.sites == nil || p.ServiceAccount {
		return []editablesites.Site{}
	}
	userID, err := uuid.Parse(p.ID)
	if err != nil {
		return []editablesites.Site{}
	}
	sites, cached, err := h.sites.For(c.Context(), userID)
	if sites == nil {
		sites = []editablesites.Site{}
	}
	// A remembered answer was logged when it was read, its failure too.
	if !cached {
		h.logRead(c, "editable_sites", "sites", len(sites), err)
	}
	return sites
}

// logRead writes one JSON line per read of a person's sites or Teams: the
// event, the request's correlation id, the outcome and how many came back
// (under countKey). The person and what came back never appear; err names
// nobody.
func (h *CapabilitiesHandler) logRead(c fiber.Ctx, eventName, countKey string, count int, err error) {
	if h.logger == nil {
		return
	}
	event := struct {
		Event         string `json:"event"`
		CorrelationID string `json:"correlation_id"`
		Outcome       string `json:"outcome"`
		Sites         *int   `json:"sites,omitempty"`
		Teams         *int   `json:"teams,omitempty"`
		Error         string `json:"error,omitempty"`
	}{Event: eventName, CorrelationID: obs.RequestID(c), Outcome: "fetched"}
	if countKey == "teams" {
		event.Teams = &count
	} else {
		event.Sites = &count
	}
	if err != nil {
		event.Outcome = "unavailable"
		event.Error = err.Error()
	}
	if payload, marshalErr := json.Marshal(event); marshalErr == nil {
		obslog.Print(c.Context(), h.logger, string(payload))
	}
}
