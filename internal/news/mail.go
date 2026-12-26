package news

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
)

// "Publish and e-mail" (docs/news-workflow.md "E-mail"): who may ask for
// which audience, the count and the test. The sending is mailer.go's.

// Mailer hands a News e-mail to SkyNotify (mail.SkyNotify).
type Mailer interface {
	SendNews(ctx context.Context, key string, send mail.NewsSend) (mail.NewsSent, error)
	NewsSendStatus(ctx context.Context, id uuid.UUID) (mail.NewsSendStatus, error)
	SendNewsTest(ctx context.Context, key, email, name string, vars map[string]any) error
}

// Audiences counts who a send reaches (commpref.Audience).
type Audiences interface {
	Enabled() bool
	Resolve(ctx context.Context, req commpref.AudienceRequest, after uuid.UUID, limit int, countOnly bool) (commpref.AudiencePage, error)
	// CurrentYear is the membership year whose members an e-mail may go to.
	CurrentYear(ctx context.Context) (commpref.AudienceYear, error)
}

// MailPeople reads a person's Primary address (teammail.DirectoryPeople).
type MailPeople interface {
	Recipient(ctx context.Context, id uuid.UUID) (teammail.Recipient, teammail.SkipReason, error)
}

// Mail is what the News e-mails need.
type Mail struct {
	Mailer    Mailer
	Audiences Audiences
	People    MailPeople
	// Summary: the sites have News pages, so a summary has somewhere to read
	// on. Without them SkyNotify sends the whole text instead.
	Summary bool
	// Totals reads what came of a News's e-mails (measures_job.go); nil, nothing
	// is read.
	Totals MailTotals
}

// SendMailWith turns the e-mails on (NEWS_MAIL), before anything runs. Without
// it no request is taken, and what waits is given up after a day.
func (s *Service) SendMailWith(m Mail) { s.mail = &m }

// sentFormat is what a mail asked for in format goes as.
func (m *Mail) sentFormat(format string) string {
	if format == EmailFormatSummary && !m.Summary {
		return EmailFormatFull
	}
	return format
}

// MailCapabilities are the News e-mails in the capabilities.
type MailCapabilities struct {
	Enabled bool `json:"enabled"`
	// Summary false: a summary goes as the whole text, the sites have no page
	// to read on yet.
	Summary bool `json:"summary"`
	// YearMembers is the membership year whose members the caller may e-mail;
	// null for whoever may not choose them, while there is no year, and while
	// the club memberships are off.
	YearMembers *commpref.AudienceYear `json:"yearMembers"`
}

func (s *Service) mailCapabilities() MailCapabilities {
	if s.mail == nil {
		return MailCapabilities{}
	}
	return MailCapabilities{Enabled: true, Summary: s.mail.Summary}
}

// choosesAny reports whether c may e-mail anyone: everyone registered, the
// year's members, any Team.
func (c *caller) choosesAny() bool { return c.manage || c.approve }

// currentYear is the year whose members an e-mail may go to now.
func (s *Service) currentYear(ctx context.Context) (commpref.AudienceYear, error) {
	if s.mail.Audiences == nil {
		return commpref.AudienceYear{}, errYearUnavailable
	}
	year, err := s.mail.Audiences.CurrentYear(ctx)
	switch {
	case errors.Is(err, commpref.ErrYearMembersOff), errors.Is(err, commpref.ErrYearNotSet):
		return year, errYearUnavailable
	case err != nil:
		return year, unavailable(err)
	}
	return year, nil
}

// yearStands is the year of an audience of its members, refused unless it is
// today's: the e-mail never goes to another year's members, nor to everyone.
func (s *Service) yearStands(ctx context.Context, a EmailAudience) (commpref.AudienceYear, error) {
	if a.SeasonID == nil {
		return commpref.AudienceYear{}, fieldProblem(422, CodeFieldInvalid, "email", "the year's members name their year (seasonId)")
	}
	year, err := s.currentYear(ctx)
	if err == nil && year.SeasonID != *a.SeasonID {
		err = errYearChanged
	}
	return year, err
}

// request is the e-mail v asks for: as its Leader passed it on, else as it was
// written; nil when none.
func (v Version) request() *Email {
	if v.LeaderEmail != nil {
		return requested(v.LeaderEmail)
	}
	return requested(v.Email)
}

func (a EmailAudience) empty() bool { return !a.All && !a.YearMembers && len(a.TeamIDs) == 0 }

// key names the audience: the same Teams in any order are one, and each
// year's members their own.
func (a EmailAudience) key() string {
	switch {
	case a.All:
		return "members"
	case a.YearMembers && a.SeasonID != nil:
		return "year_members:" + a.SeasonID.String()
	case a.YearMembers:
		return "year_members"
	}
	ids := idStrings(a.TeamIDs)
	slices.Sort(ids)
	return "teams:" + strings.Join(slices.Compact(ids), ",")
}

// mailKey is the Idempotency-Key of a version's send to an audience.
func mailKey(newsID uuid.UUID, number int, audienceKey string) string {
	sum := sha256.Sum256([]byte(audienceKey))
	return "news:" + newsID.String() + ":v" + itoa(number) + ":" + hex.EncodeToString(sum[:6])
}

// The e-mail's refusals and warning.
const (
	CodeEmailOff                = "news_email_off"
	CodeEmailAudienceNotAllowed = "news_email_audience_not_allowed"
	CodeEmailAudienceRequired   = "news_email_audience_required"
	CodeEmailDecisionRequired   = "news_email_decision_required"
	CodeEmailAlreadySent        = "news_email_already_sent"
	CodeEmailSending            = "news_email_sending"
	CodeEmailTestLimit          = "news_email_test_limit"
	CodeEmailNoAddress          = "news_email_no_address"
	CodeEmailUnavailable        = "news_email_unavailable"
	CodeEmailYearUnavailable    = "news_email_year_unavailable"
	CodeEmailYearChanged        = "news_email_year_changed"

	// WarnEmailOff: the approval left the e-mail out, e-mails are off.
	WarnEmailOff = CodeEmailOff
)

var (
	errEmailOff         = fieldProblem(409, CodeEmailOff, "email", "News e-mails are off")
	errAudienceRequired = fieldProblem(422, CodeEmailAudienceRequired, "email", "say who the e-mail goes to")
	errAlreadySent      = fieldProblem(409, CodeEmailAlreadySent, "email", "this News already went, or is about to go, to this audience")
	errNoStatement      = fieldProblem(422, CodeIncomplete, "email", "say that the e-mail's purpose is not promotion (commercialContentAbsent)")
	errYearUnavailable  = fieldProblem(409, CodeEmailYearUnavailable, "email", "there is no membership year to e-mail the members of")
	errYearChanged      = fieldProblem(409, CodeEmailYearChanged, "email", "the audience's membership year is not the current one: choose the audience again")
)

// email checks a draft's request. What the writer did not change passes: a
// Leader's edit keeps what YK asked for.
func (k check) email(ctx context.Context, next *Content) error {
	e := next.Email
	if e != nil && e.Requested && e.Format == "" {
		// A duyuru is short; a haber is read on the site.
		if e.Format = EmailFormatSummary; k.kind == KindDuyuru {
			e.Format = EmailFormatFull
		}
	}
	if err := email(e); err != nil {
		return err
	}
	if requested(e) == nil || sameJSON(e, k.before.Email) {
		return nil
	}
	if k.s.mail == nil {
		return errEmailOff
	}
	if k.before.Email == nil || !sameJSON(e.Audience, k.before.Email.Audience) {
		if err := k.s.emailAudience(ctx, k.c, k.basis, e.Audience); err != nil {
			return err
		}
	}
	if k.basis != BasisMember && e.Audience.empty() {
		return fieldProblem(422, CodeFieldInvalid, "email", "a request names its audience")
	}
	if k.news == nil {
		return nil
	}
	return k.s.store.mailFree(ctx, k.s.store.pool, *k.news, e.Audience)
}

// emailAudience refuses an audience the caller may not choose: YK chooses any,
// a Leader Teams they lead (their own and those below), a member none: the
// Leader chooses as they pass the version on. The year's members are refused
// to anyone once their year is not today's.
func (s *Service) emailAudience(ctx context.Context, c *caller, basis string, a EmailAudience) error {
	refused := func(why string) error { return fieldProblem(422, CodeEmailAudienceNotAllowed, "email", why) }
	yk := c.choosesAny()
	switch {
	case a.empty():
		return nil
	case !yk && basis == BasisMember:
		return refused("the Team's Leader chooses who the e-mail goes to")
	case !yk && (a.All || a.YearMembers):
		return refused("a Leader e-mails their own Teams; YK every member")
	case a.YearMembers:
		_, err := s.yearStands(ctx, a)
		return err
	}
	for _, id := range a.TeamIDs {
		g, found, err := c.team(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return fieldProblem(422, CodeTeamInvalid, "email", "an audience's Team is no Team")
		}
		if yk {
			continue
		}
		t, err := c.teamAccess(ctx, g)
		if err != nil {
			return err
		}
		if !t.Leader {
			return refused("a Leader e-mails their own Teams")
		}
	}
	return nil
}

// submittableEmail checks the request again as its version is submitted: the
// rights may have changed since it was written.
func (s *Service) submittableEmail(ctx context.Context, c *caller, a Access, n News) error {
	e := requested(n.Draft.Email)
	switch {
	case e == nil:
		return nil
	case s.mail == nil:
		return errEmailOff
	case !e.CommercialContentAbsent:
		return errNoStatement
	case a.Basis != BasisMember && e.Audience.empty():
		return errAudienceRequired
	}
	if a.Basis != BasisMember {
		if err := s.emailAudience(ctx, c, a.Basis, e.Audience); err != nil {
			return err
		}
	}
	return s.store.mailFree(ctx, s.store.pool, n.ID, e.Audience)
}

// ForwardInput is the Leader's "YK'ya ilet": the decision, and the audience of
// a member's e-mail request, which the member may not choose.
type ForwardInput struct {
	VersionID uuid.UUID     `json:"versionId"`
	Note      string        `json:"note"`
	Email     *ForwardEmail `json:"email"`
}

// ForwardEmail is what the Leader adds to a member's request.
type ForwardEmail struct {
	Audience EmailAudience `json:"audience"`
}

// forwardable checks the audience a Leader passes a version on with.
func (s *Service) forwardable(ctx context.Context, p authz.Principal, id uuid.UUID, e *ForwardEmail) error {
	if e == nil {
		return nil
	}
	c := s.callerOf(p)
	_, a, err := s.read(ctx, c, id)
	if err != nil || !a.LeaderReview {
		// Refused with the decision itself.
		return err
	}
	if s.mail == nil {
		return errEmailOff
	}
	if e.Audience.empty() {
		return errAudienceRequired
	}
	if err := email(&Email{Audience: e.Audience}); err != nil {
		return err
	}
	return s.emailAudience(ctx, c, BasisLeader, e.Audience)
}

// passOn is the request a version goes to YK with (leader_email), nil when it
// is the version's own.
func (s *Service) passOn(w *wtx, v Version, in *ForwardEmail) (*Email, error) {
	e := requested(v.Email)
	switch {
	case e == nil && in != nil:
		return nil, fieldProblem(422, CodeEmailNotRequested, "email", "the version asks for no e-mail")
	case e == nil || s.mail == nil:
		return nil, nil
	}
	out := *e
	if in != nil {
		out.Audience = in.Audience
	}
	if out.Audience.empty() {
		return nil, errAudienceRequired
	}
	if err := w.store.mailFree(w.ctx, w.tx, w.n.ID, out.Audience); err != nil {
		return nil, err
	}
	if in == nil {
		return nil, nil
	}
	return &out, nil
}

// approvableYear refuses the approval of an e-mail to the members of a year
// that is not today's. It reads the year before the approval's transaction;
// SkyNotify asks for the audience by the year again as the e-mail goes.
func (s *Service) approvableYear(ctx context.Context, p authz.Principal, id uuid.UUID, in ApproveInput) error {
	if s.mail == nil || in.Email == nil || !in.Email.Approved {
		return nil
	}
	n, a, err := s.read(ctx, s.callerOf(p), id)
	if err != nil || !a.Approve || n.Pending == nil || n.Pending.ID != in.VersionID {
		// Refused with the decision itself.
		return err
	}
	if e := n.Pending.request(); e != nil && e.Audience.YearMembers {
		_, err = s.yearStands(ctx, e.Audience)
	}
	return err
}

// approvedMail is the request the approval keeps: nil when there is none, YK
// took it off, or e-mails are off (the answer warns). With e-mails on, an
// approval that does not answer the request is refused.
func (s *Service) approvedMail(w *wtx, v Version, in *EmailDecision) (*Email, string, error) {
	e := v.request()
	switch {
	case e == nil && in != nil && in.Approved:
		return nil, "", fieldProblem(422, CodeEmailNotRequested, "email", "the version asks for no e-mail")
	case e == nil:
		return nil, EmailDecisionNone, nil
	case in != nil && !in.Approved:
		return nil, EmailDecisionRemoved, nil
	case s.mail == nil && in != nil:
		return nil, "", errEmailOff
	case s.mail == nil:
		w.warnings = append(w.warnings, Warning{Code: WarnEmailOff, Field: "email", Detail: "News e-mails are off: approved without the e-mail"})
		return nil, EmailDecisionRemoved, nil
	case in == nil:
		// Whoever approves was not shown the request, or did not answer it.
		return nil, "", fieldProblem(422, CodeEmailDecisionRequired, "email", "the version asks for an e-mail: approve it or take it off")
	case e.Audience.empty():
		return nil, "", errAudienceRequired
	case !e.CommercialContentAbsent:
		return nil, "", errNoStatement
	}
	return e, EmailDecisionApproved, w.store.mailFree(w.ctx, w.tx, w.n.ID, e.Audience)
}

// takeable reports whether a published News has an e-mail that has not gone,
// and whether one is on its way (EmailSend.Sending), with which none is taken
// back.
func takeable(mails []EmailSend) (waits, sending bool) {
	for _, m := range mails {
		// One approved for later goes with its version, not with the live one.
		waits = waits || m.State == MailPending || m.State == MailWaiting && m.CreatedAt != nil
		sending = sending || m.Sending
	}
	return waits, sending
}

// teamNamesTimeout is how long an answer waits for the names of its e-mails'
// Teams, all together.
const teamNamesTimeout = 3 * time.Second

// emailTeams names the Teams of every e-mail audience in v, for whoever reads
// it. One Keycloak no longer has, one it does not name in teamNamesTimeout and
// a hidden one the caller may not see (seesTeam) are left out: the News is
// answered all the same.
func (s *Service) emailTeams(ctx context.Context, c *caller, v View) map[uuid.UUID]*TeamRef {
	var ids []uuid.UUID
	for _, version := range []*Version{v.Draft, v.Pending, v.Live, v.LastDecided} {
		if version == nil {
			continue
		}
		for _, e := range []*Email{version.Email, version.LeaderEmail, version.ApprovedEmail} {
			if e != nil {
				ids = append(ids, e.Audience.TeamIDs...)
			}
		}
	}
	for _, m := range v.EmailSends {
		ids = append(ids, m.Audience.TeamIDs...)
	}
	ctx, cancel := context.WithTimeout(ctx, teamNamesTimeout)
	defer cancel()
	out := map[uuid.UUID]*TeamRef{}
	for _, id := range ids {
		g, found, err := c.team(ctx, id)
		if err != nil {
			s.logf("news: the e-mail's Teams of %s are not named: %v", v.ID, err)
			break
		}
		if found && s.seesTeam(c, g) {
			out[id] = refOf(g)
		}
	}
	return out
}

// seesTeam reports whether c may be shown the Team g: a listed one is
// everyone's, a hidden one theirs who are in it (or in a Team below it) and
// theirs who read every Team (GET /v1/owner-teams). From the token alone.
func (s *Service) seesTeam(c *caller, g identity.WorkspaceGroup) bool {
	return g.Listed || slices.ContainsFunc(c.p.Groups, g.Contains) ||
		identity.ReadsOwnerTeams(s.az, c.p, s.privilegedRoots)
}

// withdrawMail takes back a mail that has not gone (withdrawEmail) and reports
// whether there was one. One already gone, or handed over without an answer
// yet, cannot be taken back.
func (w *wtx) withdrawMail(live *Email, ev Event) (bool, error) {
	mails, err := w.store.mails(w.ctx, w.tx, w.n.ID)
	if err != nil {
		return false, err
	}
	waits, sending := takeable(mails)
	if sending {
		return false, fieldProblem(409, CodeEmailSending, "withdrawEmail", "the e-mail is going out")
	}
	sent := slices.ContainsFunc(mails, func(m EmailSend) bool {
		return m.State == MailSent && live != nil && m.Audience.key() == live.Audience.key()
	})
	if !waits && sent {
		return false, fieldProblem(409, CodeEmailAlreadySent, "withdrawEmail", "the e-mail went already")
	}
	return waits, w.cancelMails(ev)
}

// EmailCount answers GET /v1/news/{id}/email/count.
type EmailCount struct {
	Audience EmailAudience `json:"audience"`
	// Year names the year of the year's members; absent on the others.
	Year    *commpref.AudienceYear   `json:"year,omitempty"`
	Counts  commpref.AudienceCounts  `json:"counts"`
	Skipped commpref.AudienceSkipped `json:"skipped"`
	// Format is what was asked for; SentFormat what goes: a summary goes as the
	// whole text while the sites have no page to read on.
	Format     string `json:"format"`
	SentFormat string `json:"sentFormat"`
	// AlreadySent: the News went, or is about to go, to this audience.
	AlreadySent bool `json:"alreadySent"`
}

// mailVersion reads what the count and the test speak of: the version which
// names, for whoever writes, reviews or approves the News.
func (s *Service) mailVersion(ctx context.Context, c *caller, id uuid.UUID, which string) (News, Access, Version, error) {
	n, a, err := s.read(ctx, c, id)
	if err != nil {
		return n, a, Version{}, err
	}
	if !a.Write && !a.LeaderReview && !a.Approve {
		return n, a, Version{}, writable(a)
	}
	if s.mail == nil {
		return n, a, Version{}, errEmailOff
	}
	v, err := versionOf(n, which)
	if err != nil {
		return n, a, Version{}, err
	}
	out := *v
	// An approved version's request is YK's; the rest ask with their own.
	if out.Email = v.request(); v.Approval != "" {
		out.Email = v.Terms().Email
	}
	if out.Email == nil {
		out.Email = &Email{Format: EmailFormatSummary}
		if n.Kind == KindDuyuru {
			out.Email.Format = EmailFormatFull
		}
	}
	return n, a, out, nil
}

// EmailCount counts who the e-mail reaches: the version's audience, or the one
// the caller asks about, which they may choose.
func (s *Service) EmailCount(ctx context.Context, p authz.Principal, id uuid.UUID, which string, asked *EmailAudience) (EmailCount, error) {
	c := s.callerOf(p)
	n, a, v, err := s.mailVersion(ctx, c, id, which)
	if err != nil {
		return EmailCount{}, err
	}
	audience := v.Email.Audience
	if asked != nil {
		if err := email(&Email{Audience: *asked}); err != nil {
			return EmailCount{}, err
		}
		if asked.YearMembers && asked.SeasonID == nil && c.choosesAny() {
			// Today's: what the answer names, and the request then does.
			year, err := s.currentYear(ctx)
			if err != nil {
				return EmailCount{}, err
			}
			asked.SeasonID = &year.SeasonID
		}
		if audience = *asked; !sameJSON(audience, v.Email.Audience) {
			if err := s.emailAudience(ctx, c, a.Basis, audience); err != nil {
				return EmailCount{}, err
			}
		}
	}
	if audience.empty() {
		return EmailCount{}, errAudienceRequired
	}
	if s.mail.Audiences == nil || !s.mail.Audiences.Enabled() {
		return EmailCount{}, problem(503, CodeEmailUnavailable, "the audience cannot be read")
	}
	req := commpref.AudienceRequest{Type: commpref.AudienceMembers, Kind: commpref.Kind(n.Kind), Visibility: commpref.VisibilityPublic, WithoutAccount: true}
	switch {
	case audience.All:
	case audience.YearMembers:
		if req.Type = commpref.AudienceYearMembers; audience.SeasonID != nil {
			req.SeasonID = *audience.SeasonID
		}
	default:
		req.Type, req.Teams = commpref.AudienceTeams, idStrings(audience.TeamIDs)
	}
	page, err := s.mail.Audiences.Resolve(ctx, req, uuid.Nil, 1, true)
	switch {
	case errors.Is(err, commpref.ErrUnknownTeam):
		return EmailCount{}, fieldProblem(422, CodeTeamInvalid, "email", "an audience's Team is no Team")
	case errors.Is(err, commpref.ErrYearMembersOff), errors.Is(err, commpref.ErrYearNotSet):
		return EmailCount{}, errYearUnavailable
	case errors.Is(err, commpref.ErrYearChanged):
		return EmailCount{}, errYearChanged
	case err != nil:
		return EmailCount{}, unavailable(err)
	}
	out := EmailCount{Audience: audience, Year: page.Year, Counts: page.Counts, Skipped: page.Skipped, Format: v.Email.Format,
		SentFormat: s.mail.sentFormat(v.Email.Format)}
	switch err := s.store.mailFree(ctx, s.store.pool, id, audience); {
	case errors.Is(err, errAlreadySent):
		out.AlreadySent = true
	case err != nil:
		return EmailCount{}, err
	}
	return out, nil
}

// EmailTest answers POST /v1/news/{id}/email/test.
type EmailTest struct {
	SentTo     string `json:"sentTo"`
	SentFormat string `json:"sentFormat"`
}

// The tests one person may ask for.
const (
	emailTests       = 3
	emailTestsWindow = time.Minute
	emailTestBudget  = 30 * time.Second
	testSubject      = "[Deneme] "
	clubSite         = "https://yildizskylab.com/"
)

// EmailTest mails the version to the caller's own Primary address, as its
// readers would get it.
func (s *Service) EmailTest(ctx context.Context, p authz.Principal, id uuid.UUID, which string) (EmailTest, error) {
	c := s.callerOf(p)
	n, a, v, err := s.mailVersion(ctx, c, id, which)
	if err != nil {
		return EmailTest{}, err
	}
	to, skip, err := s.mail.People.Recipient(ctx, c.id)
	if err != nil {
		return EmailTest{}, unavailable(err)
	}
	if skip != "" || to.Email == "" {
		return EmailTest{}, problem(409, CodeEmailNoAddress, "your account has no Primary e-mail")
	}
	rec, err := s.record(ctx, n, v)
	if err != nil {
		return EmailTest{}, err
	}
	format := s.mail.sentFormat(v.Email.Format)
	vars, err := s.testVariables(ctx, c, n, v, rec, format)
	if err != nil {
		return EmailTest{}, err
	}
	ev := actor(c, a)
	if ev.ActorBasis == "" {
		ev = approver(c)
	}
	ev.ID, ev.NewsID, ev.OwnerTeamID, ev.Kind = uuid.New(), id, n.OwnerTeamID, EventEmailTest
	ev.VersionID, ev.VersionNumber, ev.OccurredAt = &v.ID, &v.Number, s.now().UTC().Truncate(time.Microsecond)
	ev.Source, ev.CorrelationID = sourceOf(ctx), correlationID(ctx)
	ok, err := s.store.takeEmailTest(ctx, ev)
	if err != nil {
		return EmailTest{}, err
	}
	if !ok {
		return EmailTest{}, problem(429, CodeEmailTestLimit, "at most three tests a minute")
	}
	sendCtx, cancel := context.WithTimeout(ctx, emailTestBudget)
	defer cancel()
	if err := s.mail.Mailer.SendNewsTest(sendCtx, "core:news-test:"+ev.ID.String(), to.Email, to.FullName, vars); err != nil {
		s.logf("news mail: test of %s not sent: %v", id, err)
		return EmailTest{}, problem(503, CodeEmailUnavailable, "the mail service did not take the test")
	}
	return EmailTest{SentTo: to.Email, SentFormat: format}, nil
}

// testVariables are the club.news template's, as SkyNotify writes them of the
// record.
func (s *Service) testVariables(ctx context.Context, c *caller, n News, v Version, rec record, format string) (map[string]any, error) {
	var data struct {
		Title, Summary, Body, HeroImage, HeroAlt, CanonicalURL string
		CTA                                                    struct{ Href, Label string }
	}
	if err := json.Unmarshal(rec.JSON, &data); err != nil {
		return nil, err
	}
	kind, label := "Haber", "Haberler"
	if n.Kind == KindDuyuru {
		kind, label = "Duyuru", "Duyurular"
	}
	subject := v.Email.Subject
	if subject == "" {
		if subject = data.Title; n.Kind == KindDuyuru {
			subject = "Duyuru: " + data.Title
		}
	}
	preheader := v.Email.Preheader
	if preheader == "" {
		preheader = data.Summary
	}
	reason, category := commpref.MembersReason, "Kulüp geneli · "+label
	if v.Email.Audience.YearMembers {
		year, err := s.yearStands(ctx, v.Email.Audience)
		if err != nil {
			return nil, err
		}
		reason = commpref.YearMembersReason(year.Label)
	}
	if ids := v.Email.Audience.TeamIDs; len(ids) > 0 {
		g, found, err := c.team(ctx, ids[0])
		if err != nil {
			return nil, err
		}
		if found {
			reason, category = g.Code+" ekibinde olduğun için", g.Code+" · "+label
		}
	}
	more := clubSite
	if s.mail.Summary && data.CanonicalURL != "" {
		more = data.CanonicalURL
	}
	if data.CTA.Href != "" && data.CTA.Label == "" {
		data.CTA.Label = "Bağlantıyı aç"
	}
	vars := map[string]any{"Subject": testSubject + subject, "Preheader": preheader, "Title": data.Title, "Summary": data.Summary,
		"BodyHtml": "", "FullBody": format == EmailFormatFull, "HeroUrl": data.HeroImage, "HeroAlt": data.HeroAlt,
		"CtaHref": data.CTA.Href, "CtaLabel": data.CTA.Label, "ReadMoreUrl": more, "KindLabel": kind,
		"AudienceReason": reason, "CategoryLabel": category}
	if format == EmailFormatFull {
		vars["BodyHtml"] = data.Body
	}
	return vars, nil
}
