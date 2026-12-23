package certificate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func (s *service) Summary(ctx context.Context, p authz.Principal, eventID uuid.UUID) (EventSummary, error) {
	ev, err := s.visibleEvent(ctx, p, eventID)
	if err != nil {
		return EventSummary{}, err
	}
	if !s.canReadWorkspace(p, ev) {
		return EventSummary{}, ErrForbidden
	}
	resolution, err := s.resolveForEvent(ctx, ev)
	if err != nil {
		return EventSummary{}, err
	}
	attendance, err := s.attendance.EventAttendance(ctx, eventID)
	if err != nil {
		return EventSummary{}, err
	}
	eligibleCount, belowCount := 0, 0
	for _, item := range attendance.Tickets {
		eligible := ticketEligible(ev, attendance, item)
		if eligible {
			eligibleCount++
		}
		if attendanceStatus(eligible, item) == StatusBelow {
			belowCount++
		}
	}
	certs, err := s.store.ListByEvent(ctx, eventID)
	if err != nil {
		return EventSummary{}, err
	}
	states, err := s.mailStates(ctx, eventID)
	if err != nil {
		return EventSummary{}, err
	}
	issued, revoked, mailQueued, mailFailed := 0, 0, 0, 0
	for _, item := range certs {
		if item.RevokedAt != nil {
			revoked++
			continue
		}
		issued++
		switch states[item.Serial].Status {
		case MailQueued:
			mailQueued++
		case MailFailed:
			mailFailed++
		}
	}
	var finalization *Finalization
	queued, failed := 0, 0
	if s.jobs != nil {
		finalization, err = s.jobs.AttendanceFinalization(ctx, eventID)
		if err != nil {
			return EventSummary{}, err
		}
		queued, failed, err = s.jobs.JobCounts(ctx, eventID)
		if err != nil {
			return EventSummary{}, err
		}
	}
	out := EventSummary{
		EventID: eventID, EligibleCount: eligibleCount, IssuedCount: issued, RevokedCount: revoked,
		QueuedCount: queued, FailedCount: failed, Resolution: s.projectResolution(p, ev, resolution),
		CountedTotal: attendance.CountedTotal, EffectiveMin: event.RuleMin(ev, attendance.CountedTotal), BelowCount: belowCount,
		Sessionless:     attendance.Sessionless,
		AutoFinalizeAt:  autoFinalizeAt(ev, attendance, finalization != nil, time.Now()),
		MailQueuedCount: mailQueued, MailFailedCount: mailFailed,
	}
	if finalization != nil {
		out.AttendanceFinalizedAt, out.FinalizedSource = &finalization.At, finalization.Source
	}
	return out, nil
}

// Attendance is the certificate workspace's list of who attended how much,
// for whoever may read the Summary: each Ticket's counted check-ins, missing
// required Sessions and status (issued > queued > failed > revoked >
// eligible > below), in order of name. It carries no e-mail.
func (s *service) Attendance(ctx context.Context, p authz.Principal, eventID uuid.UUID) (AttendanceList, error) {
	ev, err := s.visibleEvent(ctx, p, eventID)
	if err != nil {
		return AttendanceList{}, err
	}
	if !s.canReadWorkspace(p, ev) {
		return AttendanceList{}, ErrForbidden
	}
	attendance, err := s.attendance.EventAttendance(ctx, eventID)
	if err != nil {
		return AttendanceList{}, err
	}
	titles := make(map[uuid.UUID]string, len(attendance.Required))
	for _, required := range attendance.Required {
		titles[required.ID] = required.Title
	}
	states, err := s.mailStates(ctx, eventID)
	if err != nil {
		return AttendanceList{}, err
	}
	out := AttendanceList{
		CountedTotal: attendance.CountedTotal, EffectiveMin: event.RuleMin(ev, attendance.CountedTotal), Rule: ev.AttendanceRule,
		Sessionless: attendance.Sessionless, Required: attendance.Required, Rows: make([]AttendanceRow, 0, len(attendance.Tickets)),
	}
	for _, item := range attendance.Tickets {
		eligible := ticketEligible(ev, attendance, item)
		row := AttendanceRow{
			TicketID: item.TicketID, Name: item.Name, TicketType: item.TicketType, Attended: item.Attended,
			MissingRequired: make([]RequiredSession, 0, len(item.MissingRequired)), Status: attendanceStatus(eligible, item),
		}
		missing := make(map[uuid.UUID]bool, len(item.MissingRequired))
		for _, id := range item.MissingRequired {
			missing[id] = true
		}
		// In the program's order, as Required lists them.
		for _, required := range attendance.Required {
			if missing[required.ID] {
				row.MissingRequired = append(row.MissingRequired, RequiredSession{ID: required.ID, Title: titles[required.ID]})
			}
		}
		switch {
		case item.Active != nil:
			ref := *item.Active
			if state, ok := states[ref.Serial]; ok {
				ref.Mail = &state
			}
			row.Certificate = &ref
		case item.Revoked != nil:
			row.Certificate = item.Revoked
		}
		out.Rows = append(out.Rows, row)
	}
	sortAttendanceRows(out.Rows)
	return out, nil
}

func (s *service) Finalize(ctx context.Context, p authz.Principal, eventID uuid.UUID) (Batch, error) {
	if s.jobs == nil {
		return Batch{}, notSetUp(CodeQueueUnavailable)
	}
	if s.templates == nil {
		return Batch{}, notSetUp(CodeTemplatesUnavailable)
	}
	ev, err := s.visibleEvent(ctx, p, eventID)
	if err != nil {
		return Batch{}, err
	}
	if !s.canIssue(p, ev) {
		return Batch{}, ErrForbidden
	}
	// Attendance finalization opens when the Event is published and has
	// ended, or is undated (ADR 0066), or its last live Session has ended
	// (the organizer need not wait for the automatic one); a draft and
	// a cancelled Event refuse it with their reason.
	if err := ev.StatusError(); err != nil {
		return Batch{}, fmt.Errorf("%w: %w", ErrConflict, err)
	}
	attendance, err := s.attendance.EventAttendance(ctx, eventID)
	if err != nil {
		return Batch{}, err
	}
	if !finalizeOpen(ev, attendance, time.Now()) {
		return Batch{}, ErrConflict
	}
	if ev.AttendanceRule == RuleNone {
		return Batch{}, invalid(CodeAttendanceRuleRequired)
	}
	if previous, err := s.jobs.AttendanceFinalizedAt(ctx, eventID); err != nil {
		return Batch{}, err
	} else if previous != nil {
		return Batch{}, ErrConflict
	}
	return s.queueResolved(ctx, p, ev, finalizationTickets(ev, attendance), "finalization", nil)
}

// QueueManual queues one Ticket's certificate by hand. A Ticket the rule
// does not make eligible needs a justification (ErrJustificationRequired);
// an eligible one may carry one. The batch keeps it with who asked and when:
// the manual issue's audit record.
func (s *service) QueueManual(ctx context.Context, p authz.Principal, eventID, ticketID uuid.UUID, justification string) (Batch, error) {
	ev, err := s.visibleEvent(ctx, p, eventID)
	if err != nil {
		return Batch{}, err
	}
	if !s.canIssue(p, ev) {
		return Batch{}, ErrForbidden
	}
	reason, err := normalizeJustification(justification)
	if err != nil {
		return Batch{}, err
	}
	item, err := s.tickets.Get(ctx, ticketID)
	if err != nil {
		return Batch{}, mapTicketError(err)
	}
	if item.EventID != eventID {
		return Batch{}, invalid(CodeTicketInvalid)
	}
	// A cancelled (or waitlisted) Ticket gets no certificate, with a
	// justification neither (docs/ticket-cancellation.md).
	if !item.Active() {
		return Batch{}, ErrNotFound
	}
	if err := issuable(ev); err != nil {
		return Batch{}, err
	}
	if _, err := s.store.GetActive(ctx, eventID, ticketID); err == nil {
		return Batch{}, ErrConflict
	} else if !errors.Is(err, ErrNotFound) {
		return Batch{}, err
	}
	if reason == nil {
		eligible, err := s.eligible(ctx, ev, item)
		if err != nil {
			return Batch{}, err
		}
		if !eligible {
			return Batch{}, ErrJustificationRequired
		}
	}
	return s.queueResolved(ctx, p, ev, []uuid.UUID{ticketID}, "manual", reason)
}

func (s *service) Reissue(ctx context.Context, p authz.Principal, serial string, in ReissueInput) (Batch, error) {
	cert, _, err := s.store.GetBySerial(ctx, serial)
	if err != nil {
		return Batch{}, err
	}
	resource := s.certificateResource(ctx, cert)
	if !s.authz.Allow(p, resource, authz.Issue) ||
		(cert.RevokedAt == nil && !s.authz.Allow(p, resource, authz.Revoke)) {
		return Batch{}, ErrForbidden
	}
	ev, err := s.visibleEvent(ctx, p, cert.EventID)
	if err != nil {
		return Batch{}, err
	}
	var replaces *uuid.UUID
	if in.UnlessReplaced {
		replaces = &cert.ID
	}
	if cert.Award != nil {
		return s.reissueAward(ctx, p, cert, replaces)
	}
	batch, err := s.resolvedBatch(ctx, p, ev, "reissue")
	if err != nil {
		return Batch{}, err
	}
	batch.Replaces = replaces
	return s.jobs.CreateBatch(ctx, batch, []uuid.UUID{cert.TicketID})
}

func (s *service) queueResolved(ctx context.Context, p authz.Principal, ev event.Event, ticketIDs []uuid.UUID, reason string, justification *string) (Batch, error) {
	batch, err := s.resolvedBatch(ctx, p, ev, reason)
	if err != nil {
		return Batch{}, err
	}
	batch.Justification = justification
	return s.jobs.CreateBatch(ctx, batch, ticketIDs)
}

// resolvedBatch is a batch of the Event's template now, not written yet.
func (s *service) resolvedBatch(ctx context.Context, p authz.Principal, ev event.Event, reason string) (Batch, error) {
	if s.jobs == nil || s.templates == nil {
		return Batch{}, ErrInvalid
	}
	resolved, err := s.resolveForEvent(ctx, ev)
	if err != nil {
		return Batch{}, err
	}
	return Batch{ID: uuid.New(), EventID: ev.ID, TemplateVersionID: resolved.Version.ID, TemplateSource: resolved.Source, Reason: reason, Status: "queued", RequestedBy: principalUUIDPtr(p)}, nil
}

func (s *service) GetBatch(ctx context.Context, p authz.Principal, id uuid.UUID) (Batch, error) {
	if s.jobs == nil {
		return Batch{}, notSetUp(CodeQueueUnavailable)
	}
	batch, err := s.jobs.GetBatch(ctx, id)
	if err != nil {
		return Batch{}, err
	}
	ev, err := s.visibleEvent(ctx, p, batch.EventID)
	if err != nil {
		return Batch{}, err
	}
	if !s.authz.Allow(p, eventResource(ev, authz.TypeCertificate), authz.Read) {
		return Batch{}, ErrForbidden
	}
	return batch, nil
}

func (s *service) ListBatches(ctx context.Context, p authz.Principal, eventID uuid.UUID) ([]Batch, error) {
	if s.jobs == nil {
		return nil, notSetUp(CodeQueueUnavailable)
	}
	ev, err := s.visibleEvent(ctx, p, eventID)
	if err != nil {
		return nil, err
	}
	if !s.authz.Allow(p, eventResource(ev, authz.TypeCertificate), authz.Read) {
		return nil, ErrForbidden
	}
	return s.jobs.ListBatches(ctx, eventID)
}

func (s *service) RetryBatch(ctx context.Context, p authz.Principal, id uuid.UUID) (Batch, error) {
	batch, err := s.GetBatch(ctx, p, id)
	if err != nil {
		return Batch{}, err
	}
	ev, err := s.visibleEvent(ctx, p, batch.EventID)
	if err != nil {
		return Batch{}, err
	}
	if !s.canIssue(p, ev) {
		return Batch{}, ErrForbidden
	}
	if err := s.jobs.RetryBatch(ctx, id); err != nil {
		return Batch{}, err
	}
	return s.jobs.GetBatch(ctx, id)
}

// jobLease is how long one claimed certificate job is held. Past it another
// claim may take the job; the holder then may not finish it.
const jobLease = 2 * time.Minute

func (s *service) ProcessNext(ctx context.Context, limit int) (int, error) {
	if s.jobs == nil || s.templates == nil {
		return 0, ErrInvalid
	}
	claimed, err := s.jobs.ClaimJobs(ctx, limit, jobLease)
	if err != nil {
		return 0, err
	}
	for _, job := range claimed {
		// The claim's one lease covers the whole batch; each job starts with a
		// fresh one. A job whose lease already ran out belongs to another claim.
		if err := s.jobs.RenewJobLease(ctx, job.ID, job.LeaseToken, jobLease); err != nil {
			if !errors.Is(err, ErrLeaseLost) {
				log.Printf("ERROR certificate job %s: lease not renewed, the job waits for its lease to run out (%s)", job.ID, databaseErrorClass(err))
			}
			continue
		}
		if err := s.processJob(ctx, job); err != nil {
			if errors.Is(err, ErrLeaseLost) {
				continue
			}
			terminal := job.AttemptCount >= 5 || errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound)
			delay := time.Duration(1<<min(job.AttemptCount, 6)) * time.Minute
			if err := s.jobs.FailJob(ctx, job.ID, job.LeaseToken, safeErrorCode(err), time.Now().UTC().Add(delay), terminal); err != nil && !errors.Is(err, ErrLeaseLost) {
				log.Printf("ERROR certificate job %s: not put back, the job waits for its lease to run out (%s)", job.ID, databaseErrorClass(err))
			}
		}
	}
	return len(claimed), nil
}

func (s *service) processJob(ctx context.Context, job Job) error {
	batch, err := s.jobs.GetBatch(ctx, job.BatchID)
	if err != nil {
		return err
	}
	if batch.AwardID != nil {
		return s.processAward(ctx, job, batch)
	}
	replaceSerial := ""
	if active, err := s.store.GetActive(ctx, job.EventID, job.TicketID); err == nil {
		// An earlier claim of this job wrote the certificate and lost its
		// lease before it could complete the job: complete it now and send the
		// e-mail it never sent, issuing nothing again.
		if active.JobID != nil && *active.JobID == job.ID {
			if err := s.queueMail(ctx, active); err != nil {
				return err
			}
			if err := s.jobs.CompleteJob(ctx, job.ID, job.LeaseToken, active.ID); err != nil {
				return err
			}
			s.sendMail(ctx, active)
			return nil
		}
		if batch.Reason != "reissue" {
			return s.jobs.CompleteJob(ctx, job.ID, job.LeaseToken, active.ID)
		}
		replaceSerial = active.Serial
	} else if !errors.Is(err, ErrNotFound) {
		return err
	} else if batch.Reason == "reissue" {
		// Revoked before the reissue was asked for, or since the job started.
		// The revocation cancels the job with the certificate, so a job still
		// held is the former.
		if err := s.jobs.RenewJobLease(ctx, job.ID, job.LeaseToken, jobLease); err != nil {
			return err
		}
	}
	ev, item, version, ok, err := s.jobSubject(ctx, job, batch)
	if err != nil || !ok {
		return err
	}
	created, err := s.materializeVersion(ctx, ev, item, version, batch, job, replaceSerial)
	if err != nil {
		return err
	}
	// The mail is queued before the job completes (queueMail); the queue
	// keeps one per certificate, so a later claim of this job queues none.
	if err := s.queueMail(ctx, created); err != nil {
		return err
	}
	// Only the lease holder's completion sends the e-mail: a holder whose lease
	// ran out may have rendered a certificate, but another claim owns the job.
	if err := s.jobs.CompleteJob(ctx, job.ID, job.LeaseToken, created.ID); err != nil {
		return err
	}
	s.sendMail(ctx, created)
	return nil
}

// jobSubject reads what a claimed job issues: its Event, its active Ticket
// and the template version its batch chose. ok is false for an Event
// cancelled since the claim: nothing is issued and the job is left as it is.
// Its lease runs out, and the claim takes it again once the cancellation is
// undone.
func (s *service) jobSubject(ctx context.Context, job Job, batch Batch) (ev event.Event, item ticket.Ticket, version TemplateVersion, ok bool, err error) {
	if version, err = s.templates.GetVersion(ctx, batch.TemplateVersionID); err != nil {
		return ev, item, version, false, err
	}
	if ev, err = s.events.Get(ctx, job.EventID); err != nil {
		return ev, item, version, false, mapEventError(err)
	}
	if ev.Status == event.StatusCancelled {
		return ev, item, version, false, nil
	}
	if item, err = s.tickets.Get(ctx, job.TicketID); err != nil {
		return ev, item, version, false, mapTicketError(err)
	}
	// Cancelled since it was queued: as a Ticket that is gone.
	if !item.Active() {
		return ev, item, version, false, ErrNotFound
	}
	return ev, item, version, true, nil
}

func (s *service) materializeVersion(ctx context.Context, ev event.Event, item ticket.Ticket, version TemplateVersion, batch Batch, job Job, replaceSerial string) (Certificate, error) {
	cert, legacyPDF, err := s.renderCertificate(ctx, ev, item, version, batch, job, nil)
	if err != nil {
		return Certificate{}, err
	}
	// A reissue keeps the previous credential valid until the replacement PDF is ready,
	// then swaps both records atomically so an insert failure cannot leave no active credential.
	if replaceSerial != "" {
		return s.store.Replace(ctx, replaceSerial, cert, legacyPDF)
	}
	return s.store.Create(ctx, cert, legacyPDF)
}

// renderCertificate prints a job's certificate, award's or, for nil, the
// Ticket's participation one, and stores its PDF. The certificate is not
// written; legacyPDF is what its row keeps of the PDF, nil once it is
// stored.
func (s *service) renderCertificate(ctx context.Context, ev event.Event, item ticket.Ticket, version TemplateVersion, batch Batch, job Job, award *CertificateAward) (cert Certificate, legacyPDF []byte, err error) {
	if s.render == nil {
		return Certificate{}, nil, ErrInvalid
	}
	name, email, err := s.recipient(ctx, item)
	if err != nil {
		return Certificate{}, nil, err
	}
	var attendance *AttendanceSnapshot
	if award == nil {
		if attendance, err = s.attendanceSnapshot(ctx, ev.ID, item.ID); err != nil {
			return Certificate{}, nil, err
		}
	}
	serial, err := newSerial()
	if err != nil {
		return Certificate{}, nil, err
	}
	verifyURL := s.verifyURL(serial)
	data := PreviewData{RecipientName: name, EventName: ev.Name, OwnerTeam: ev.OwnerTeam, Serial: serial, IssueDate: time.Now().Format("02.01.2006"), EventDates: eventDates(ev)}
	if award != nil {
		data.AwardTitle, data.CompetitionName, data.Rank, data.TeamName = award.Title, award.CompetitionName, award.Rank, award.TeamName
	}
	pdf, err := s.renderLayoutPDF(ctx, version.Layout, data, verifyURL, s.assetsForVersion(version))
	if err != nil {
		return Certificate{}, nil, err
	}
	sum := sha256.Sum256(pdf)
	cert = Certificate{
		ID: uuid.New(), EventID: ev.ID, TicketID: item.ID, OwnerID: item.OwnerID, Serial: serial,
		RecipientName: name, RecipientEmail: email, EventName: ev.Name, OwnerTeam: ev.OwnerTeam,
		VerifyURL: verifyURL, TemplateVersionID: &version.ID, TemplateSource: batch.TemplateSource,
		PDFSHA256: hex.EncodeToString(sum[:]), BatchID: &batch.ID, JobID: &job.ID, Attendance: attendance,
		CoOrganizerTeams: coOrganizerSnapshot(ev), Award: award,
	}
	legacyPDF = pdf
	if s.artifacts != nil {
		cert.PDFKey = "certificates/" + serial + ".pdf"
		if err := s.artifacts.Put(ctx, cert.PDFKey, pdf, media.ServingMetadata("application/pdf", "")); err != nil {
			return Certificate{}, nil, err
		}
		legacyPDF = nil
	}
	return cert, legacyPDF, nil
}

func eventDates(ev event.Event) string {
	if ev.StartDate == nil && ev.EndDate == nil {
		return ""
	}
	if ev.StartDate == nil {
		return ev.EndDate.Format("02.01.2006")
	}
	if ev.EndDate == nil || ev.StartDate.Equal(*ev.EndDate) {
		return ev.StartDate.Format("02.01.2006")
	}
	return ev.StartDate.Format("02.01.2006") + " – " + ev.EndDate.Format("02.01.2006")
}

func safeErrorCode(err error) string {
	var unavailable *UnavailableError
	switch {
	case errors.As(err, &unavailable):
		return unavailable.Code
	case errors.Is(err, ErrInvalid):
		return "invalid_input"
	case errors.Is(err, ErrNotFound):
		return "dependency_not_found"
	case errors.Is(err, ErrConflict):
		return "certificate_conflict"
	default:
		return "processing_failed"
	}
}

// databaseErrorClass names a store error for the log without its text: pgx's
// connection errors name the user, the database and the address.
func databaseErrorClass(err error) string {
	var pgErr *pgconn.PgError
	var connectErr *pgconn.ConnectError
	switch {
	case errors.As(err, &pgErr):
		return "postgres error " + pgErr.Code
	case errors.As(err, &connectErr):
		return "could not connect"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	default:
		return "database error"
	}
}

// MaintainIssuance issues claimed certificate jobs in the background until
// ctx is cancelled. The returned channel closes once the batch in flight
// has returned after that; shutdown waits on it. A batch cut short leaves
// its jobs claimed until their lease runs out (two minutes), when a task
// claims them again.
func MaintainIssuance(ctx context.Context, svc Service, interval time.Duration, limit int, onError func(error)) <-chan struct{} {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	if limit <= 0 {
		limit = 10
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
				for {
					processed, err := svc.ProcessNext(ctx, limit)
					if err != nil {
						if onError != nil {
							onError(err)
						}
						break
					}
					if processed < limit {
						break
					}
				}
			}
		}
	}()
	return done
}
