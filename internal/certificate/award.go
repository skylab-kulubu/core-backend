package certificate

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// What a certificate is of: taking part in an Event, or an Award of a
// Competition's published result (docs/award-certificates.md).
const (
	KindParticipation = "participation"
	KindAward         = "award"
)

// DefaultAwardTemplateID is the club's template of an Award certificate,
// where no bound template prints the Award.
var DefaultAwardTemplateID = uuid.MustParse("7a1e0b9e-8b79-4f84-a6d2-2cf2bd4e8f02")

// CertificateAward is what an Award certificate prints of its Award, as it
// was issued. Rank is the holder's place in the published version, a team's
// for its members.
type CertificateAward struct {
	CompetitionID   uuid.UUID `json:"competitionId"`
	ResultID        uuid.UUID `json:"-"`
	AwardID         uuid.UUID `json:"awardId"`
	Title           string    `json:"title"`
	Rank            int       `json:"rank"`
	CompetitionName string    `json:"competitionName"`
	TeamName        string    `json:"teamName,omitempty"`
}

func (c Certificate) kind() string {
	if c.Award != nil {
		return KindAward
	}
	return KindParticipation
}

func (c Certificate) publicAward() *PublicAward {
	if c.Award == nil {
		return nil
	}
	return &PublicAward{Title: c.Award.Title, CompetitionName: c.Award.CompetitionName, TeamName: c.Award.TeamName}
}

// AwardCompetition is a Competition as its Award certificates see it.
type AwardCompetition struct {
	ID, EventID uuid.UUID
	Name        string
	Cancelled   bool
	// Results are its published versions' ids, the first version's first.
	Results []uuid.UUID
	// SyncedResult is the version its Award certificates stand on, nil
	// while none was asked for.
	SyncedResult *uuid.UUID
	Awards       []AwardTitle
}

// AwardTitle is an Award by its title now.
type AwardTitle struct {
	ID    uuid.UUID
	Title string
}

func (c AwardCompetition) latest() (uuid.UUID, bool) {
	if len(c.Results) == 0 {
		return uuid.Nil, false
	}
	return c.Results[len(c.Results)-1], true
}

// versionOf is a published version's number, nil for no id.
func (c AwardCompetition) versionOf(id *uuid.UUID) *int {
	if id != nil {
		for i, result := range c.Results {
			if result == *id {
				return new(i + 1)
			}
		}
	}
	return nil
}

func (c AwardCompetition) has(awardID uuid.UUID) (AwardTitle, bool) {
	for _, a := range c.Awards {
		if a.ID == awardID {
			return a, true
		}
	}
	return AwardTitle{}, false
}

// AwardGrant is one Ticket's Award in a published version: the Ticket of the
// Entrant, or of each member of a team. Reachable: the Ticket is active and
// its holder has a name and an address now, so it can take a certificate.
type AwardGrant struct {
	CertificateAward
	TicketID      uuid.UUID
	RecipientName string
	Reachable     bool
}

// AwardTemplate is the published template version an Award is issued with
// and where it was found.
type AwardTemplate struct {
	VersionID uuid.UUID
	Source    string
}

// AwardSync moves a Competition's Award certificates to the published
// version ResultID.
type AwardSync struct {
	CompetitionID, EventID, ResultID uuid.UUID
	// Templates are the version's Awards'.
	Templates   map[uuid.UUID]AwardTemplate
	RequestedBy *uuid.UUID
	// Follow: a later version was published; nothing is done when the
	// certificates stand on it already. Without it someone asked, and
	// failed jobs and mails are tried again.
	Follow bool
}

// AwardIssue is what asking for the Award certificates did.
type AwardIssue struct {
	// Queued are the certificates to be issued now, a changed one's
	// replacement included; Pending those that were waiting already.
	Queued  int `json:"queued"`
	Pending int `json:"pending"`
	// Unchanged certificates stand; Revoked ones had an Award this version
	// does not give.
	Unchanged int `json:"unchanged"`
	Revoked   int `json:"revoked"`
	// WithoutRecipient have no active Ticket, name or address; RevokedByHand
	// were revoked by a person and stay so.
	WithoutRecipient int `json:"withoutRecipient"`
	RevokedByHand    int `json:"revokedByHand"`
	// MailsQueued are the failed mails that go again.
	MailsQueued int     `json:"mailsQueued"`
	Batches     []Batch `json:"batches"`
}

// AwardCertificates is the state of a Competition's Award certificates for
// the panel.
type AwardCertificates struct {
	// LatestVersion is the last published version, IssuedVersion the one the
	// certificates stand on; a later version moves them to itself.
	LatestVersion *int `json:"latestVersion,omitempty"`
	IssuedVersion *int `json:"issuedVersion,omitempty"`
	CanIssue      bool `json:"canIssue"`
	// MailOn is false while the mails wait for their switch.
	MailOn       bool                 `json:"mailOn"`
	Awards       []AwardTemplateState `json:"awards"`
	Batches      []Batch              `json:"batches"`
	Certificates []AwardedCertificate `json:"certificates"`
}

// AwardTemplateState is the template an Award's certificates print now.
type AwardTemplateState struct {
	AwardID      uuid.UUID `json:"awardId"`
	Title        string    `json:"title"`
	TemplateID   uuid.UUID `json:"templateId"`
	TemplateName string    `json:"templateName"`
	Source       string    `json:"source"`
}

// AwardedCertificate is an Award certificate in the panel's list. It carries
// no address.
type AwardedCertificate struct {
	Serial        string           `json:"serial"`
	TicketID      uuid.UUID        `json:"ticketId"`
	RecipientName string           `json:"recipientName"`
	Award         CertificateAward `json:"award"`
	Status        string           `json:"status"`
	IssuedAt      time.Time        `json:"issuedAt"`
	RevokedAt     *time.Time       `json:"revokedAt,omitempty"`
	Mail          *MailState       `json:"mail,omitempty"`
}

// AwardStore keeps the Award certificates (PostgresStore).
type AwardStore interface {
	// AwardCompetition is ErrNotFound for an archived Competition too.
	AwardCompetition(ctx context.Context, id uuid.UUID) (AwardCompetition, error)
	// CompetitionOfAward is the Competition an Award is of.
	CompetitionOfAward(ctx context.Context, awardID uuid.UUID) (uuid.UUID, error)
	// ResultAwards are the Awards a published version gives.
	ResultAwards(ctx context.Context, resultID uuid.UUID) ([]uuid.UUID, error)
	// SyncAwards is one transaction, one at a time for a Competition: it
	// cancels the older versions' jobs, revokes the certificates whose Award
	// is gone and queues the new and the changed ones. A changed certificate
	// stays valid until its replacement is ready. A ConflictError
	// (CodeResultOutdated) unless s.ResultID is the last published version.
	SyncAwards(ctx context.Context, s AwardSync) (AwardIssue, error)
	// ReissueAward queues b for one Ticket; ErrConflict while a job of the
	// same Award and Ticket waits, a ConflictError (CodeReplaced) when
	// b.Replaces is no longer the last certificate.
	ReissueAward(ctx context.Context, b Batch, ticketID uuid.UUID) (Batch, error)
	// AwardGrant is the Ticket's grant of an Award in a published version,
	// ErrNotFound for none; current is false once a later version is
	// published.
	AwardGrant(ctx context.Context, resultID, awardID, ticketID uuid.UUID) (grant AwardGrant, current bool, err error)
	// AwardJobStands reports whether a claimed job is still to issue. It
	// cancels one whose Competition was cancelled since, or, unless it is a
	// reissue, whose Award and Ticket's last certificate a person revoked.
	// ErrLeaseLost unless the job is running under its lease, and while the
	// Competition is cancelled with its Event: the job waits.
	AwardJobStands(ctx context.Context, job Job) (bool, error)
	// IssueAward ends a claimed job in one transaction: it revokes the
	// certificate c takes the place of, writes c and, with queueMail, its
	// mail, and completes the job. A job that no longer stands
	// (AwardJobStands) writes nothing.
	IssueAward(ctx context.Context, job Job, c Certificate, pdf []byte, queueMail bool) error
	AwardCertificates(ctx context.Context, competitionID uuid.UUID) ([]Certificate, error)
	AwardBatches(ctx context.Context, competitionID uuid.UUID) ([]Batch, error)
	// AwardsBehind are the Competitions whose certificates stand on an older
	// version than the last, while their Event issues certificates.
	AwardsBehind(ctx context.Context) ([]uuid.UUID, error)
	// HoldAwardMails marks the waiting Award mails as held by the switch
	// (awardMailOff), or takes the mark off.
	HoldAwardMails(ctx context.Context, held bool) error
}

// awardMailOff is a waiting Award mail's error code while the switch is off.
const awardMailOff = "award_mail_off"

// AwardCertificateMailer sends an Award certificate's mail (*mail.SkyNotify):
// as a Notification to an account, by address to a guest.
// AwardCertificateConfigured is false while it has no template to send.
type AwardCertificateMailer interface {
	AwardCertificateConfigured() bool
	AwardCertificateMail(ctx context.Context, idempotencyKey, recipientEmail, fullName string, vars map[string]string, attachments []mail.Attachment) error
	AwardCertificateNotification(ctx context.Context, idempotencyKey string, to mail.CertificateRecipient, certificate uuid.UUID, vars map[string]string, attachments []mail.Attachment) error
}

func (s *service) awardMailsGo(sender CertificateMailer) bool {
	awards, ok := sender.(AwardCertificateMailer)
	return s.awardMailOn && ok && awards.AwardCertificateConfigured()
}

func (s *service) postAwardMail(ctx context.Context, sender CertificateMailer, m Mail, key string, attachments []mail.Attachment) error {
	awards, ok := sender.(AwardCertificateMailer)
	if !ok {
		return mail.ErrTemplateUnconfigured
	}
	c := m.Certificate
	vars := s.mailVars(ctx, c)
	if m.ViaNotification && c.OwnerID != nil {
		to := mail.CertificateRecipient{Sub: *c.OwnerID, Email: c.RecipientEmail, FullName: c.RecipientName}
		return awards.AwardCertificateNotification(ctx, key, to, c.ID, vars, attachments)
	}
	return awards.AwardCertificateMail(ctx, key, c.RecipientEmail, c.RecipientName, vars, attachments)
}

// awardCompetition is the Competition id names with its Event, for who may
// see the Event.
func (s *service) awardCompetition(ctx context.Context, p authz.Principal, id uuid.UUID) (AwardCompetition, event.Event, error) {
	if s.awards == nil || s.jobs == nil {
		return AwardCompetition{}, event.Event{}, notSetUp(CodeQueueUnavailable)
	}
	c, err := s.awards.AwardCompetition(ctx, id)
	if err != nil {
		return AwardCompetition{}, event.Event{}, err
	}
	ev, err := s.visibleEvent(ctx, p, c.EventID)
	return c, ev, err
}

func (s *service) IssueAwards(ctx context.Context, p authz.Principal, competitionID uuid.UUID, version int) (AwardIssue, error) {
	c, ev, err := s.awardCompetition(ctx, p, competitionID)
	if err != nil {
		return AwardIssue{}, err
	}
	if !s.canIssue(p, ev) {
		return AwardIssue{}, ErrForbidden
	}
	if err := issuable(ev); err != nil {
		return AwardIssue{}, err
	}
	if c.Cancelled {
		return AwardIssue{}, conflict(CodeCompetitionStatus)
	}
	if version < 1 || version > len(c.Results) {
		return AwardIssue{}, ErrNotFound
	}
	return s.syncAwards(ctx, c, ev, AwardSync{ResultID: c.Results[version-1], RequestedBy: principalUUIDPtr(p)})
}

func (s *service) syncAwards(ctx context.Context, c AwardCompetition, ev event.Event, sync AwardSync) (AwardIssue, error) {
	awards, err := s.awards.ResultAwards(ctx, sync.ResultID)
	if err != nil {
		return AwardIssue{}, err
	}
	sync.CompetitionID, sync.EventID = c.ID, ev.ID
	sync.Templates = make(map[uuid.UUID]AwardTemplate, len(awards))
	for _, id := range awards {
		resolved, err := s.resolveForAward(ctx, ev, c.ID, id)
		if err != nil {
			return AwardIssue{}, err
		}
		sync.Templates[id] = AwardTemplate{VersionID: resolved.Version.ID, Source: resolved.Source}
	}
	return s.awards.SyncAwards(ctx, sync)
}

// FollowResults moves the Award certificates that were asked for to each
// Competition's last published version, and holds or lets go their mails as
// the switch says.
func (s *service) FollowResults(ctx context.Context) error {
	if s.awards == nil || s.jobs == nil {
		return nil
	}
	if _, sender, ok := s.mailQueue(); ok {
		if err := s.awards.HoldAwardMails(ctx, !s.awardMailsGo(sender)); err != nil {
			return err
		}
	}
	behind, err := s.awards.AwardsBehind(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, id := range behind {
		if err := s.followResult(ctx, id); err != nil {
			failed = append(failed, fmt.Errorf("competition %s: %w", id, err))
		}
	}
	return errors.Join(failed...)
}

func (s *service) followResult(ctx context.Context, competitionID uuid.UUID) error {
	c, err := s.awards.AwardCompetition(ctx, competitionID)
	if err != nil {
		return err
	}
	ev, err := s.events.Get(ctx, c.EventID)
	if err != nil {
		return mapEventError(err)
	}
	latest, ok := c.latest()
	if !ok {
		return nil
	}
	done, err := s.syncAwards(ctx, c, ev, AwardSync{ResultID: latest, Follow: true})
	if err == nil && done.Queued+done.Revoked > 0 {
		log.Printf("award certificates: competition %s follows its published version %d: %d queued, %d revoked", c.ID, len(c.Results), done.Queued, done.Revoked)
	}
	return err
}

func (s *service) AwardCertificates(ctx context.Context, p authz.Principal, competitionID uuid.UUID) (AwardCertificates, error) {
	c, ev, err := s.awardCompetition(ctx, p, competitionID)
	if err != nil {
		return AwardCertificates{}, err
	}
	if !s.authz.Allow(p, eventResource(ev, authz.TypeCertificate), authz.Read) {
		return AwardCertificates{}, ErrForbidden
	}
	out := AwardCertificates{
		IssuedVersion: c.versionOf(c.SyncedResult), CanIssue: s.canIssue(p, ev),
		Awards: make([]AwardTemplateState, 0, len(c.Awards)), Certificates: []AwardedCertificate{},
	}
	if _, sender, ok := s.mailQueue(); ok {
		out.MailOn = s.awardMailsGo(sender)
	}
	if latest, ok := c.latest(); ok {
		out.LatestVersion = c.versionOf(&latest)
	}
	for _, a := range c.Awards {
		resolved, err := s.resolveForAward(ctx, ev, c.ID, a.ID)
		if err != nil {
			return AwardCertificates{}, err
		}
		out.Awards = append(out.Awards, AwardTemplateState{
			AwardID: a.ID, Title: a.Title, TemplateID: resolved.Template.ID, TemplateName: resolved.Template.Name, Source: resolved.Source,
		})
	}
	if out.Batches, err = s.awards.AwardBatches(ctx, c.ID); err != nil {
		return AwardCertificates{}, err
	}
	certs, err := s.awards.AwardCertificates(ctx, c.ID)
	if err != nil {
		return AwardCertificates{}, err
	}
	states, err := s.mailStates(ctx, ev.ID)
	if err != nil {
		return AwardCertificates{}, err
	}
	for _, cert := range certs {
		row := AwardedCertificate{
			Serial: cert.Serial, TicketID: cert.TicketID, RecipientName: cert.RecipientName, Award: *cert.Award,
			Status: "valid", IssuedAt: cert.IssuedAt, RevokedAt: cert.RevokedAt,
		}
		if cert.RevokedAt != nil {
			row.Status = "revoked"
		}
		if state, ok := states[cert.Serial]; ok {
			row.Mail = &state
		}
		out.Certificates = append(out.Certificates, row)
	}
	return out, nil
}

func (s *service) PreviewAward(ctx context.Context, p authz.Principal, competitionID, awardID uuid.UUID) ([]byte, error) {
	c, ev, err := s.awardCompetition(ctx, p, competitionID)
	if err != nil {
		return nil, err
	}
	if !s.canReadEventTemplates(p, ev) {
		return nil, ErrForbidden
	}
	award, ok := c.has(awardID)
	if !ok {
		return nil, ErrNotFound
	}
	if s.render == nil {
		return nil, rendererUnavailable(nil)
	}
	resolved, err := s.resolveForAward(ctx, ev, c.ID, awardID)
	if err != nil {
		return nil, err
	}
	sample := PreviewData{
		RecipientName: "Örnek Katılımcı", EventName: ev.Name, EventDates: eventDates(ev), IssueDate: time.Now().Format("02.01.2006"),
		OwnerTeam: ev.OwnerTeam, Serial: "ÖRNEK-2026",
		AwardTitle: award.Title, CompetitionName: c.Name, Rank: 1, TeamName: sampleTeamName,
	}
	return s.renderLayoutPDF(ctx, resolved.Version.Layout, sample, s.verifyURL(sample.Serial), s.assetsForVersion(resolved.Version))
}

// The Award layers' samples in a template's preview and publication.
const (
	sampleAwardTitle      = "Birincilik"
	sampleCompetitionName = "SKY LAB Yarışması"
	sampleTeamName        = "Örnek Takım"
)

// withAwardSamples fills the Award layers a preview left empty.
func (d PreviewData) withAwardSamples() PreviewData {
	if d.AwardTitle == "" {
		d.AwardTitle = sampleAwardTitle
	}
	if d.CompetitionName == "" {
		d.CompetitionName = sampleCompetitionName
	}
	if d.Rank == 0 {
		d.Rank = 1
	}
	if d.TeamName == "" {
		d.TeamName = sampleTeamName
	}
	return d
}

// printsAward reports whether the layout names the Award, which an Award
// certificate must.
func (l Layout) printsAward() bool {
	for _, el := range l.Elements {
		if el.Kind == "awardTitle" {
			return true
		}
	}
	return false
}

// resolveForAward is the template of an Award's certificates: the Award's,
// the Competition's, the Event's, the Owner team's, the club's. One that
// does not print the Award is passed over, down to the club's own template
// for Awards.
func (s *service) resolveForAward(ctx context.Context, ev event.Event, competitionID, awardID uuid.UUID) (ResolvedTemplate, error) {
	resolved, err := s.resolve(ctx, append([]templateCandidate{
		{ScopeAward, awardID.String(), SourceAward},
		{ScopeCompetition, competitionID.String(), SourceCompetition},
	}, eventCandidates(ev)...), Layout.printsAward)
	if !errors.Is(err, ErrNotFound) {
		return resolved, err
	}
	item, err := s.templates.GetTemplate(ctx, DefaultAwardTemplateID)
	if err != nil {
		return ResolvedTemplate{}, err
	}
	version, err := s.templates.LatestVersion(ctx, item.ID)
	if err != nil {
		return ResolvedTemplate{}, err
	}
	return ResolvedTemplate{Template: item, Version: version, Source: SourceClubDefault}, nil
}

// reissueAward queues c again as the last published version gives its Award
// now; a certificate whose Award is gone is not issued again.
func (s *service) reissueAward(ctx context.Context, p authz.Principal, cert Certificate, replaces *uuid.UUID) (Batch, error) {
	c, ev, err := s.awardCompetition(ctx, p, cert.Award.CompetitionID)
	if err != nil {
		return Batch{}, err
	}
	if err := issuable(ev); err != nil {
		return Batch{}, err
	}
	if c.Cancelled {
		return Batch{}, conflict(CodeCompetitionStatus)
	}
	latest, ok := c.latest()
	if !ok {
		return Batch{}, conflict(CodeAwardNotGranted)
	}
	awardID := cert.Award.AwardID
	if _, _, err := s.awards.AwardGrant(ctx, latest, awardID, cert.TicketID); errors.Is(err, ErrNotFound) {
		return Batch{}, conflict(CodeAwardNotGranted)
	} else if err != nil {
		return Batch{}, err
	}
	resolved, err := s.resolveForAward(ctx, ev, c.ID, awardID)
	if err != nil {
		return Batch{}, err
	}
	return s.awards.ReissueAward(ctx, Batch{
		ID: uuid.New(), EventID: ev.ID, TemplateVersionID: resolved.Version.ID, TemplateSource: resolved.Source,
		Reason: "reissue", RequestedBy: principalUUIDPtr(p), CompetitionID: &c.ID, ResultID: &latest, AwardID: &awardID,
		Replaces: replaces,
	}, cert.TicketID)
}

// processAward issues one claimed job of an Award's batch.
func (s *service) processAward(ctx context.Context, job Job, batch Batch) error {
	if s.awards == nil || batch.ResultID == nil {
		return ErrInvalid
	}
	if stands, err := s.awards.AwardJobStands(ctx, job); err != nil || !stands {
		return err
	}
	grant, current, err := s.awards.AwardGrant(ctx, *batch.ResultID, *batch.AwardID, job.TicketID)
	if err != nil {
		return err
	}
	if !current {
		// A later version is published and takes this job's place
		// (FollowResults): the job is left as it is until then.
		return nil
	}
	ev, item, version, ok, err := s.jobSubject(ctx, job, batch)
	if err != nil || !ok {
		return err
	}
	cert, pdf, err := s.renderCertificate(ctx, ev, item, version, batch, job, &grant.CertificateAward)
	if err != nil {
		return err
	}
	_, _, queued := s.mailQueue()
	return s.awards.IssueAward(ctx, job, cert, pdf, queued)
}

// MaintainAwards runs FollowResults every interval until ctx is cancelled.
// The returned channel closes once the pass in flight has returned after
// that.
func MaintainAwards(ctx context.Context, svc Service, interval time.Duration, onError func(error)) <-chan struct{} {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := svc.FollowResults(ctx); err != nil && ctx.Err() == nil && onError != nil {
					onError(err)
				}
			}
		}
	}()
	return done
}
