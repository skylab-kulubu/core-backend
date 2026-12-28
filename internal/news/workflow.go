package news

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/optional"
)

// The workflow (spec §7, ADR 0099): who moves a version from
// one state to the next. Each transition is decided on the record as it is
// locked in its own transaction, writes its audit row there, and its
// notices and the publisher's job with it: a row that cannot be written
// undoes the transition.

// MaxNote is a decision note's length at most.
const MaxNote = 2000

// The workflow's times (spec §7.4).
const (
	// ReminderAfter: a version waiting this long is told again to its
	// Leaders or to YK.
	ReminderAfter = 48 * time.Hour
	// DropAfter: a version waiting this long without a decision goes back
	// to its author.
	DropAfter = 7 * 24 * time.Hour
)

// DigestHour is the hour (Europe/Istanbul) YK is told the day's
// restrictive changes.
const DigestHour = 9

var istanbul = mustLocation("Europe/Istanbul")

func mustLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.FixedZone("TRT", 3*60*60)
	}
	return loc
}

// nextDigest is the next DigestHour after now.
func nextDigest(now time.Time) time.Time {
	local := now.In(istanbul)
	at := time.Date(local.Year(), local.Month(), local.Day(), DigestHour, 0, 0, 0, istanbul)
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at.UTC()
}

// published reports whether n is on the readers' surfaces now: a live
// version, not unpublished, not past its end, not archived (spec §7.1).
func published(n News) bool {
	return n.LiveVersionID != nil && n.UnpublishedAt == nil && n.ExpiredAt == nil && n.ArchivedAt == nil && n.TrashedAt == nil
}

// The publication states a News answers (View.Publication).
const (
	PublicationNone        = "none"
	PublicationScheduled   = "scheduled"
	PublicationLive        = "live"
	PublicationExpired     = "expired"
	PublicationUnpublished = "unpublished"
	PublicationArchived    = "archived"
)

func publicationOf(n News) string {
	switch {
	case n.ArchivedAt != nil:
		return PublicationArchived
	case n.LiveVersionID != nil && n.UnpublishedAt != nil:
		return PublicationUnpublished
	case n.LiveVersionID != nil && n.ExpiredAt != nil:
		return PublicationExpired
	case n.LiveVersionID != nil:
		return PublicationLive
	case n.Pending != nil && n.Pending.State == StateApproved:
		return PublicationScheduled
	}
	return PublicationNone
}

// restricts: narrowing the live News, unpublishing it, taking back an
// approval waiting for its time (spec §6.1 "Kısıtlayan değişiklik", §8
// madde 2): the owner Team's Leaders and those above them, news:manage,
// news:approve. Never DK as DK; never a member author (the matrix).
func restricts(a Access) bool {
	return a.Manage || a.Approve || a.Write && a.Basis == BasisLeader
}

// actor is the audit row's who for the caller acting on a.
func actor(c *caller, a Access) Event {
	return Event{ActorID: &c.id, ActorBasis: a.Basis, ActorViaGroupID: a.Via}
}

// reviewer is the audit row's who for a Leader's review: as the Team's
// Leader when they are one, else as news:manage or news:approve.
// restrictor is the audit row's who for a narrowing or an unpublishing:
// as the Team's Leader, else as news:manage, else as news:approve.
func restrictor(c *caller, a Access) Event {
	switch {
	case a.Basis != "":
		return actor(c, a)
	case a.Manage:
		return Event{ActorID: &c.id, ActorBasis: BasisManager}
	}
	return Event{ActorID: &c.id, ActorBasis: BasisApprover}
}

func reviewer(c *caller, a Access) Event {
	switch {
	case a.Basis == BasisLeader:
		return Event{ActorID: &c.id, ActorBasis: BasisLeader, ActorViaGroupID: a.Via}
	case c.manage:
		return Event{ActorID: &c.id, ActorBasis: BasisManager}
	}
	return Event{ActorID: &c.id, ActorBasis: BasisApprover}
}

func approver(c *caller) Event { return Event{ActorID: &c.id, ActorBasis: BasisApprover} }

// note trims a decision note; required refuses an empty one.
func note(raw string, required bool) (*string, error) {
	v, err := plainText("note", raw, MaxNote, true)
	if err != nil {
		return nil, err
	}
	if v == "" {
		if required {
			return nil, fieldProblem(422, CodeNoteRequired, "note", "say why: the author reads it")
		}
		return nil, nil
	}
	return &v, nil
}

// transitionOf reads the record for the caller (404 when they may not read
// it), refuses the trash and the archive, and runs fn on it locked.
func (s *Service) transitionOf(ctx context.Context, p authz.Principal, id uuid.UUID, revision *int64,
	fn func(w *wtx, c *caller, a Access) error) (View, error) {
	c := s.callerOf(p)
	_, a, err := s.read(ctx, c, id)
	if err != nil {
		return View{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	var warnings []Warning
	saved, err := s.store.transition(ctx, id, now, s.outbox, func(w *wtx) error {
		switch {
		case revision != nil && w.n.Revision != *revision:
			return problem(412, CodeVersionConflict, "the News changed since you read it")
		case w.n.TrashedAt != nil:
			return problem(409, CodeTrashed, "the News is in the trash")
		}
		err := fn(w, c, a)
		warnings = w.warnings
		return err
	})
	if errors.Is(err, ErrMediaGone) {
		return View{}, problem(422, CodeMediaInvalid, "a Media of the version can no longer be linked")
	}
	if err != nil {
		return View{}, err
	}
	if err := s.outcomes(ctx, c, saved); err != nil {
		return View{}, err
	}
	v, err := s.view(ctx, c, saved, a)
	if err != nil {
		return View{}, err
	}
	v.Warnings = warnings
	return s.answered(ctx, c, v)
}

func notArchived(w *wtx) error {
	if w.n.ArchivedAt != nil {
		return problem(409, CodeArchived, "the News is archived: unarchive it first")
	}
	return nil
}

// SubmitInput is a submission's body (POST /v1/news/{id}/submit).
type SubmitInput struct {
	Note string `json:"note"`
}

// Submit sends the draft on (spec §7.2 "Lidere sun", "Onaya sun"): a
// member's to the owner Team's Leaders (leader_review), a Leader's, YK's or
// ADMIN's to YK (in_review). A draft of a live News that only narrows it
// (Classify) goes live at once when its author may restrict. A version
// waiting already (before a Leader or YK, or approved for later) is
// replaced: its approval drops (spec §7.4). revision is the If-Match.
func (s *Service) Submit(ctx context.Context, p authz.Principal, id uuid.UUID, revision int64, in SubmitInput) (View, error) {
	text, err := note(in.Note, false)
	if err != nil {
		return View{}, err
	}
	if err := s.submittable(ctx, p, id, revision); err != nil {
		return View{}, err
	}
	asks, err := s.submitAsks(ctx, p, id, revision)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, &revision, func(w *wtx, c *caller, a Access) error {
		if err := writable(a); err != nil {
			return err
		}
		if err := notArchived(w); err != nil {
			return err
		}
		d := w.n.Draft
		if d == nil {
			return problem(409, CodeNoDraft, "there is no draft to submit: edit the News first")
		}
		if err := complete(w.n, *d, w.now); err != nil {
			return err
		}
		ev := actor(c, a)
		ev.Note = text
		if published(w.n) && restricts(a) {
			live := *w.n.Live
			// The live version's e-mail is its own: a draft that asks for none
			// does not take it back (withdrawEmail does), one that asks needs YK.
			terms, next := live.Terms(), d.Content
			mail := terms.Email
			terms.Email = nil
			change := Classify(terms, next)
			if change.None() {
				return problem(409, CodeNoChange, "the draft says what the live News says")
			}
			if change.OnlyRestrictive() {
				next.Email = mail
				return s.restrictTo(w, live, *d, next, ev)
			}
		}
		to := StateInReview
		if a.Basis == BasisMember {
			to = StateLeaderReview
		}
		if err := s.replacePending(w, ev, d.Number); err != nil {
			return err
		}
		if err := w.exec(`UPDATE news_versions SET state = $2, submitted_by = $3, submitted_at = $4, updated_at = $4 WHERE id = $1`,
			d.ID, to, c.id, w.now); err != nil {
			return err
		}
		if err := w.exec(`UPDATE news SET draft_version_id = NULL, pending_version_id = $2 WHERE id = $1`, w.n.ID, d.ID); err != nil {
			return err
		}
		w.n.DraftVersionID, w.n.PendingVersionID = nil, &d.ID
		ev.Surfaces = d.Surfaces
		if err := w.versionEvent(EventSubmitted, *d, ev); err != nil {
			return err
		}
		if to == StateInReview {
			if err := w.askSites(*d, asks, a.Basis, ev); err != nil {
				return err
			}
		}
		if w.source == SourceImport {
			// An import's version is approved by the same person right
			// after (Import): nobody is told it waits.
			return nil
		}
		return w.queueNotice(to, *d)
	})
}

// submittable checks the draft's e-mail request and its Media again before it
// is submitted:
// a Media no longer there, or a file the malware scan
// rejected since it was written, is refused (422 news_media_invalid,
// news_media_rejected). The draft checked is the one at revision: the
// transition refuses another (412).
func (s *Service) submittable(ctx context.Context, p authz.Principal, id uuid.UUID, revision int64) error {
	c := s.callerOf(p)
	n, a, err := s.read(ctx, c, id)
	if err != nil {
		return err
	}
	if err := writable(a); err != nil {
		return err
	}
	if n.Revision != revision || n.Draft == nil {
		return nil
	}
	owner, err := s.ownerOf(ctx, c, n)
	if err != nil {
		return err
	}
	content := n.Draft.Content
	if _, _, err = (check{s: s, c: c, kind: n.Kind, owner: owner, news: &n.ID, before: content,
		now: s.now().UTC()}).media(ctx, &content); err != nil {
		return err
	}
	return s.submittableEmail(ctx, c, a, n)
}

// queueNotice tells a version's queue that it waits: the owner Team's
// Leaders for leader_review, YK for in_review, both gathered for 15
// minutes.
func (w *wtx) queueNotice(state string, v Version) error {
	if state == StateLeaderReview && w.n.OwnerTeamID != nil {
		return w.notice(Notice{Kind: NoticeReviewRequested, VersionID: &v.ID, VersionNumber: &v.Number, Audience: AudienceLeaders,
			TeamID: w.n.OwnerTeamID, DueAt: w.now.Add(NoticeBatchWindow)})
	}
	return w.notice(Notice{Kind: NoticeApprovalRequested, VersionID: &v.ID, VersionNumber: &v.Number, Audience: AudienceApprovers,
		DueAt: w.now.Add(NoticeBatchWindow)})
}

// tellSubmitter tells v's submitter of a decision, unless they made it.
func (w *wtx) tellSubmitter(kind string, v Version, decision string, by *uuid.UUID, late bool) error {
	if v.SubmittedBy == nil || by != nil && *v.SubmittedBy == *by {
		return nil
	}
	return w.notice(Notice{Kind: kind, VersionID: &v.ID, VersionNumber: &v.Number, Audience: AudiencePerson, PersonID: v.SubmittedBy,
		Decision: decision, Late: late})
}

// replacePending takes off the version waiting, if any, for a newer
// submission: withdrawn, its approval dropped when it had one.
func (s *Service) replacePending(w *wtx, ev Event, newer int) error {
	p := w.n.Pending
	if p == nil {
		return nil
	}
	text := "version " + itoa(newer) + " was submitted"
	ev.Note = &text
	kind := EventWithdrawn
	if p.State == StateApproved {
		kind = EventApprovalDropped
	}
	if err := w.exec(`UPDATE news_versions SET state = 'withdrawn', updated_at = $2 WHERE id = $1`, p.ID, w.now); err != nil {
		return err
	}
	if err := w.setPending(nil); err != nil {
		return err
	}
	return w.versionEvent(kind, *p, ev)
}

// complete refuses a version that may not be submitted yet (spec §7.2
// "zorunlu alanlar"): a title, a summary, a body, a surface, a cover's
// alternative text, a duyuru's end still ahead, and a change note when the
// News was published.
func complete(n News, d Version, now time.Time) error {
	switch {
	case strings.TrimSpace(d.Title) == "":
		return fieldProblem(422, CodeIncomplete, "title", "a News has a title")
	case strings.TrimSpace(d.Summary) == "":
		return fieldProblem(422, CodeIncomplete, "summary", "a News has a summary")
	case strings.TrimSpace(d.Body) == "":
		return fieldProblem(422, CodeIncomplete, "body", "a News has a body")
	case len(d.Surfaces) == 0:
		return fieldProblem(422, CodeIncomplete, "surfaces", "a News goes somewhere")
	case AltRequired(d.Content) != nil:
		return AltRequired(d.Content)
	case n.Kind == KindDuyuru && d.ExpiresAt == nil && !Imported(n):
		return fieldProblem(422, CodeExpiresRequired, "expiresAt", "a duyuru ends")
	case d.ExpiresAt != nil && !d.ExpiresAt.After(now) && !Imported(n):
		return fieldProblem(422, CodeScheduleInvalid, "expiresAt", "the end has passed")
	case n.LiveVersionID != nil && strings.TrimSpace(d.ChangeNote) == "":
		return fieldProblem(422, CodeChangeNoteRequired, "changeNote", "say what changed in the published News")
	}
	return nil
}

// DecisionInput is a decision's body: the version decided (a version that
// changed since is 409 news_version_changed) and the note (required to
// return or reject).
type DecisionInput struct {
	VersionID uuid.UUID `json:"versionId"`
	Note      string    `json:"note"`
}

// pendingIn is the version waiting in state, the one the decision names.
func pendingIn(w *wtx, state string, versionID uuid.UUID) (Version, error) {
	p := w.n.Pending
	if p == nil || p.State != state {
		return Version{}, problem(409, CodeNotPending, "no version waits for this decision")
	}
	if versionID == uuid.Nil || p.ID != versionID {
		return Version{}, problem(409, CodeVersionChanged, "the version waiting is another one: read the News again")
	}
	return *p, nil
}

// Forward is the Leader's "YK'ya ilet" (POST /v1/news/{id}/review/forward):
// a member's version goes on to YK.
func (s *Service) Forward(ctx context.Context, p authz.Principal, id uuid.UUID, in ForwardInput) (View, error) {
	text, err := note(in.Note, false)
	if err != nil {
		return View{}, err
	}
	if err := s.forwardable(ctx, p, id, in.Email); err != nil {
		return View{}, err
	}
	asks, err := s.forwardAsks(ctx, p, id, in.VersionID)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, nil, func(w *wtx, c *caller, a Access) error {
		if !a.LeaderReview {
			return problem(403, CodeNotReviewer, "the Team's Leaders and YK review a member's News")
		}
		v, err := pendingIn(w, StateLeaderReview, in.VersionID)
		if err != nil {
			return err
		}
		mail, err := s.passOn(w, v, in.Email)
		if err != nil {
			return err
		}
		raw, err := jsonOrNil(mail)
		if err != nil {
			return err
		}
		if err := w.exec(`UPDATE news_versions SET state = 'in_review', leader_reviewed_by = $2, leader_reviewed_at = $3,
			reminded_at = NULL, updated_at = $3, leader_email = $4::jsonb WHERE id = $1`, v.ID, c.id, w.now, raw); err != nil {
			return err
		}
		ev := reviewer(c, a)
		ev.Note = text
		if err := w.versionEvent(EventForwarded, v, ev); err != nil {
			return err
		}
		if err := w.askSites(v, asks, a.Basis, ev); err != nil {
			return err
		}
		if err := w.tellSubmitter(NoticeDecided, v, EventForwarded, &c.id, false); err != nil {
			return err
		}
		return w.queueNotice(StateInReview, v)
	})
}

// LeaderReturn and LeaderReject are the Leader's "Geri gönder" and
// "Reddet" (POST /v1/news/{id}/review/return, …/review/reject): the
// member's version goes back to its author with the note.
func (s *Service) LeaderReturn(ctx context.Context, p authz.Principal, id uuid.UUID, in DecisionInput) (View, error) {
	return s.leaderDecide(ctx, p, id, in, StateReturned, EventLeaderReturned)
}

func (s *Service) LeaderReject(ctx context.Context, p authz.Principal, id uuid.UUID, in DecisionInput) (View, error) {
	return s.leaderDecide(ctx, p, id, in, StateRejected, EventLeaderRejected)
}

func (s *Service) leaderDecide(ctx context.Context, p authz.Principal, id uuid.UUID, in DecisionInput, to, kind string) (View, error) {
	text, err := note(in.Note, true)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, nil, func(w *wtx, c *caller, a Access) error {
		if !a.LeaderReview {
			return problem(403, CodeNotReviewer, "the Team's Leaders and YK review a member's News")
		}
		v, err := pendingIn(w, StateLeaderReview, in.VersionID)
		if err != nil {
			return err
		}
		if err := w.exec(`UPDATE news_versions SET state = $2, leader_reviewed_by = $3, leader_reviewed_at = $4, decision_note = $5,
			updated_at = $4 WHERE id = $1`, v.ID, to, c.id, w.now, text); err != nil {
			return err
		}
		if err := w.setPending(nil); err != nil {
			return err
		}
		if err := w.copyToDraft(v, v.SubmittedBy); err != nil {
			return err
		}
		ev := reviewer(c, a)
		ev.Note = text
		if err := w.versionEvent(kind, v, ev); err != nil {
			return err
		}
		return w.tellSubmitter(NoticeDecided, v, kind, &c.id, false)
	})
}

// ApproveInput is YK's approval (POST /v1/news/{id}/approve): the version
// approved, and YK's terms. Surfaces and the e-mail only narrow what the
// version asks (left out: as asked); publishAt and featuredUntil replace
// the version's (left out: as written; null: at once, not featured).
type ApproveInput struct {
	VersionID     uuid.UUID                  `json:"versionId"`
	Surfaces      []string                   `json:"surfaces"`
	Email         *EmailDecision             `json:"email"`
	PublishAt     optional.Field[*time.Time] `json:"publishAt"`
	FeaturedUntil optional.Field[*time.Time] `json:"featuredUntil"`
	Note          string                     `json:"note"`
}

// EmailDecision is YK's answer to the version's e-mail request: approved
// false takes it off; it never adds one.
type EmailDecision struct {
	Approved bool `json:"approved"`
}

// The e-mail decisions an approval's audit row records.
const (
	EmailDecisionApproved = "approved"
	EmailDecisionRemoved  = "removed"
	EmailDecisionNone     = "none"
)

// MaxFeaturedAtOnce is how many News are featured at once at most (ADR
// 0099).
const MaxFeaturedAtOnce = 5

// Approve is YK's approval (spec §7.2 "Onayla"; ADR 0099): any
// news:approve holder, their own submission too (selfApproved).
// The slug is fixed at the first approval. A version whose time has come
// (or has none) goes live at once; else it waits approved for the
// scheduler. A version whose time passed while it waited goes live at once
// and its submitter is told so.
func (s *Service) Approve(ctx context.Context, p authz.Principal, id uuid.UUID, in ApproveInput) (View, error) {
	text, err := note(in.Note, false)
	if err != nil {
		return View{}, err
	}
	sites, err := s.openSites(ctx, p, id, in.VersionID)
	if err != nil {
		return View{}, err
	}
	if err := s.approvableYear(ctx, p, id, in); err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, nil, func(w *wtx, c *caller, a Access) error {
		if !a.Approve {
			return problem(403, CodeNotApprover, "YK approves News")
		}
		if err := notArchived(w); err != nil {
			return err
		}
		v, err := pendingIn(w, StateInReview, in.VersionID)
		if err != nil {
			return err
		}
		terms, err := s.approvalTerms(w, v, in)
		if err != nil {
			return err
		}
		if terms.surfaces, err = w.acceptedSurfaces(v, terms.surfaces, sites, approver(c)); err != nil {
			return err
		}
		self := v.SubmittedBy != nil && *v.SubmittedBy == c.id || v.CreatedBy != nil && *v.CreatedBy == c.id
		if err := w.fixSlug(v.Title); err != nil {
			return err
		}
		if err := w.exec(`UPDATE news_versions SET state = 'approved', approval = 'approved', decided_by = $2, decided_at = $3,
			decision_note = $4, self_approved = $5, approved_surfaces = $6, approved_email = $7::jsonb, email_due = $7::jsonb IS NOT NULL,
			approved_publish_at = $8, approved_featured_until = $9, updated_at = $3 WHERE id = $1`,
			v.ID, c.id, w.now, text, self, terms.surfaces, terms.email, terms.publishAt, terms.featuredUntil); err != nil {
			return err
		}
		v.State, v.Approval, v.ApprovedSurfaces, v.ApprovedPublishAt, v.ApprovedFeaturedUntil =
			StateApproved, ApprovalApproved, terms.surfaces, terms.publishAt, terms.featuredUntil
		ev := approver(c)
		ev.Note, ev.SelfApproved, ev.Surfaces, ev.EmailDecision = text, self, terms.surfaces, &terms.emailDecision
		if err := w.versionEvent(EventApproved, v, ev); err != nil {
			return err
		}
		// Late: the version's own time passed while it waited (an edit of a
		// published News keeps the publication's date, which is no lateness).
		late := v.PublishAt != nil && v.PublishAt.Before(w.now) &&
			!(w.n.Live != nil && sameTime(v.PublishAt, w.n.Live.Terms().PublishAt))
		if err := w.tellSubmitter(NoticeDecided, v, EventApproved, &c.id, late); err != nil {
			return err
		}
		if terms.publishAt != nil && terms.publishAt.After(w.now) {
			return nil
		}
		if err := w.goLive(v, ReasonPublished, approver(c)); err != nil {
			return err
		}
		// The decision's notice says it is live too: one notice, not two.
		s.metrics.add("published")
		return nil
	})
}

type approvalTerms struct {
	surfaces      []string
	email         []byte
	emailDecision string
	publishAt     *time.Time
	featuredUntil *time.Time
}

// approvalTerms checks YK's terms against the version (spec §7.2, §8 madde
// 4): the surfaces a non-empty part of those asked, the e-mail taken off
// or kept, the time at most 90 days ahead and before the end, the
// featuring within 30 days of the publication and at most five at once.
func (s *Service) approvalTerms(w *wtx, v Version, in ApproveInput) (approvalTerms, error) {
	out := approvalTerms{surfaces: slices.Clone(v.Surfaces), emailDecision: EmailDecisionNone, publishAt: v.PublishAt,
		featuredUntil: v.FeaturedUntil}
	if in.Surfaces != nil {
		if len(in.Surfaces) == 0 {
			return out, fieldProblem(422, CodeSurfaceNotAllowed, "surfaces", "keep at least one surface, or return the version")
		}
		out.surfaces = nil
		for _, key := range in.Surfaces {
			if !slices.Contains(v.Surfaces, key) {
				return out, fieldProblem(422, CodeSurfaceNotAllowed, "surfaces", "YK narrows the surfaces asked, never adds one: "+key)
			}
			if !slices.Contains(out.surfaces, key) {
				out.surfaces = append(out.surfaces, key)
			}
		}
	}
	mail, decision, err := s.approvedMail(w, v, in.Email)
	if err != nil {
		return out, err
	}
	if out.email, err = jsonOrNil(mail); err != nil {
		return out, err
	}
	out.emailDecision = decision
	if in.PublishAt.Set {
		out.publishAt = in.PublishAt.Value
	}
	if out.publishAt != nil {
		t := out.publishAt.UTC().Truncate(time.Second)
		out.publishAt = &t
		if t.After(w.now.Add(MaxPublishAhead)) {
			return out, fieldProblem(422, CodeScheduleInvalid, "publishAt", "at most 90 days ahead")
		}
	}
	start := w.now
	if out.publishAt != nil && out.publishAt.After(start) {
		start = *out.publishAt
	}
	if v.ExpiresAt != nil && !v.ExpiresAt.After(start) && !Imported(w.n) {
		return out, fieldProblem(422, CodeScheduleInvalid, "publishAt", "the version ends before it would be published")
	}
	if in.FeaturedUntil.Set {
		out.featuredUntil = in.FeaturedUntil.Value
	}
	if out.featuredUntil != nil {
		t := out.featuredUntil.UTC().Truncate(time.Second)
		out.featuredUntil = &t
		if !t.After(w.now) || t.After(start.Add(MaxFeatured)) {
			return out, fieldProblem(422, CodeScheduleInvalid, "featuredUntil", "within 30 days of the publication")
		}
		others, err := w.featuredOthers()
		if err != nil {
			return out, err
		}
		if others >= MaxFeaturedAtOnce {
			return out, fieldProblem(409, CodeFeaturedLimit, "featuredUntil", "five News are featured already")
		}
	}
	return out, nil
}

// Return and Reject are YK's "Geri gönder" and "Reddet" (POST
// /v1/news/{id}/return, …/reject): the version goes back to its author
// with the note, which is required.
func (s *Service) Return(ctx context.Context, p authz.Principal, id uuid.UUID, in DecisionInput) (View, error) {
	return s.decide(ctx, p, id, in, StateReturned, EventReturned)
}

func (s *Service) Reject(ctx context.Context, p authz.Principal, id uuid.UUID, in DecisionInput) (View, error) {
	return s.decide(ctx, p, id, in, StateRejected, EventRejected)
}

func (s *Service) decide(ctx context.Context, p authz.Principal, id uuid.UUID, in DecisionInput, to, kind string) (View, error) {
	text, err := note(in.Note, true)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, nil, func(w *wtx, c *caller, a Access) error {
		if !a.Approve {
			return problem(403, CodeNotApprover, "YK decides News")
		}
		v, err := pendingIn(w, StateInReview, in.VersionID)
		if err != nil {
			return err
		}
		if err := w.exec(`UPDATE news_versions SET state = $2, decided_by = $3, decided_at = $4, decision_note = $5, updated_at = $4
			WHERE id = $1`, v.ID, to, c.id, w.now, text); err != nil {
			return err
		}
		if err := w.setPending(nil); err != nil {
			return err
		}
		if err := w.copyToDraft(v, v.SubmittedBy); err != nil {
			return err
		}
		ev := approver(c)
		ev.Note = text
		if err := w.versionEvent(kind, v, ev); err != nil {
			return err
		}
		return w.tellSubmitter(NoticeDecided, v, kind, &c.id, false)
	})
}

// WithdrawInput is a withdrawal's body.
type WithdrawInput struct {
	Note string `json:"note"`
}

// Withdraw takes the version waiting back (POST /v1/news/{id}/withdraw):
// its submitter or the owner Team's Leader while it waits for a Leader or
// YK (it comes back as the draft); an approval waiting for its time, those
// who may restrict (spec §7.2 "Geri çek").
func (s *Service) Withdraw(ctx context.Context, p authz.Principal, id uuid.UUID, revision *int64, in WithdrawInput) (View, error) {
	text, err := note(in.Note, false)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, revision, func(w *wtx, c *caller, a Access) error {
		v := w.n.Pending
		if v == nil {
			return problem(409, CodeNotPending, "no version waits")
		}
		mine := v.SubmittedBy != nil && *v.SubmittedBy == c.id
		switch {
		case v.State == StateApproved && !restricts(a):
			return problem(403, CodeNotWithdrawable, "an approved version is taken back by the Team's Leaders and YK")
		case v.State != StateApproved && !mine && !(a.Write && a.Basis == BasisLeader) && !a.Manage:
			return problem(403, CodeNotWithdrawable, "its submitter or the Team's Leaders take a version back")
		}
		kind := EventWithdrawn
		if v.State == StateApproved {
			kind = EventApprovalDropped
		}
		if err := w.exec(`UPDATE news_versions SET state = 'withdrawn', updated_at = $2 WHERE id = $1`, v.ID, w.now); err != nil {
			return err
		}
		if err := w.setPending(nil); err != nil {
			return err
		}
		if err := w.copyToDraft(*v, &c.id); err != nil {
			return err
		}
		ev := actor(c, a)
		switch {
		case v.State == StateApproved:
			ev = restrictor(c, a)
		case ev.ActorBasis == "" && a.Manage:
			ev.ActorBasis = BasisManager
		case ev.ActorBasis == "":
			// Its submitter, a member, after the Team closed member writing.
			ev.ActorBasis, ev.ActorViaGroupID = BasisMember, w.n.OwnerTeamID
		}
		ev.Note = text
		return w.versionEvent(kind, *v, ev)
	})
}

// RestrictInput narrows the live News without approval (POST
// /v1/news/{id}/restrict, spec §7.3): surfaces to keep (a part of the
// live ones), an earlier end, the featuring ended, the e-mail request
// withdrawn.
type RestrictInput struct {
	Surfaces      []string   `json:"surfaces"`
	ExpiresAt     *time.Time `json:"expiresAt"`
	EndFeatured   bool       `json:"endFeatured"`
	WithdrawEmail bool       `json:"withdrawEmail"`
	Note          string     `json:"note"`
}

// Restrict narrows the live News at once: a new live version that only
// takes away (Classify), written by those who restrict, with its audit row
// and the publisher's job; YK is told in the day's digest.
func (s *Service) Restrict(ctx context.Context, p authz.Principal, id uuid.UUID, revision *int64, in RestrictInput) (View, error) {
	text, err := note(in.Note, false)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, revision, func(w *wtx, c *caller, a Access) error {
		if !restricts(a) {
			return problem(403, CodeRestrictNotAllowed, "the Team's Leaders and YK narrow a published News")
		}
		if !published(w.n) {
			return problem(409, CodeNotPublished, "the News is not published")
		}
		live := *w.n.Live
		next := live.Terms()
		if in.Surfaces != nil {
			if len(in.Surfaces) == 0 {
				return fieldProblem(422, CodeSurfaceNotAllowed, "surfaces", "keep at least one surface, or unpublish")
			}
			next.Surfaces = slices.Clone(in.Surfaces)
		}
		if in.ExpiresAt != nil {
			t := in.ExpiresAt.UTC().Truncate(time.Second)
			if !t.After(w.now) {
				return fieldProblem(422, CodeScheduleInvalid, "expiresAt", "an end that has passed: unpublish instead")
			}
			next.ExpiresAt = &t
		}
		if in.EndFeatured {
			next.FeaturedUntil = nil
		}
		withdrawn := false
		if in.WithdrawEmail {
			ev := restrictor(c, a)
			ev.Note = text
			var err error
			if withdrawn, err = w.withdrawMail(next.Email, ev); err != nil {
				return err
			}
			next.Email = nil
		}
		change := Classify(live.Terms(), next)
		switch {
		case change.None() && withdrawn:
			// An earlier version's mail, still waiting: nothing readers see changes.
			return nil
		case change.None():
			return problem(409, CodeNoChange, "nothing to narrow")
		case !change.OnlyRestrictive():
			return problem(422, CodeNotRestrictive, "this widens the News: submit it for approval")
		}
		next.ChangeNote = ""
		ev := restrictor(c, a)
		ev.Note = text
		return s.restrictTo(w, live, Version{}, next, ev)
	})
}

// restrictTo puts next live as a narrowing of live (approval restricted):
// the draft d becomes it when given, else a new version is written.
func (s *Service) restrictTo(w *wtx, live, d Version, next Content, ev Event) error {
	// An approval waiting for its time was given against the live version
	// before this narrowing: it drops (spec §7.4), or the narrowing would
	// be undone at its time without approval (a photo taken off coming
	// back).
	if err := s.dropApproved(w, ev, "the live News was narrowed"); err != nil {
		return err
	}
	if err := s.narrowTo(w, live, d, next, ev, EventRestricted, next.Surfaces); err != nil {
		return err
	}
	s.metrics.add("restricted")
	return w.notice(Notice{Kind: NoticeRestricted, VersionID: w.n.LiveVersionID, VersionNumber: &w.n.Live.Number, Audience: AudienceApprovers,
		Decision: EventRestricted, DueAt: nextDigest(w.now)})
}

// narrowTo writes the narrowed version and puts it live, with its audit row
// of kind about surfaces; an approval waiting for its time stays.
func (s *Service) narrowTo(w *wtx, live, d Version, next Content, ev Event, kind string, surfaces []string) error {
	// The live version gives way first: one live version per record.
	if err := w.supersede(); err != nil {
		return err
	}
	terms := live.Terms()
	email, err := jsonOrNil(requested(next.Email))
	if err != nil {
		return err
	}
	var v Version
	if d.ID != uuid.Nil {
		if err := w.exec(`UPDATE news_versions SET state = 'live', approval = 'restricted', restricted_from_version_id = $2,
			approved_surfaces = $3, approved_email = $4::jsonb, approved_publish_at = $5, approved_featured_until = $6,
			published_at = $7, submitted_by = $8, submitted_at = $7, updated_at = $7 WHERE id = $1`,
			d.ID, live.ID, next.Surfaces, email, terms.PublishAt, next.FeaturedUntil, w.now, ev.ActorID); err != nil {
			return err
		}
		if err := w.exec(`UPDATE news SET draft_version_id = NULL WHERE id = $1`, w.n.ID); err != nil {
			return err
		}
		w.n.DraftVersionID = nil
		v = d
	} else {
		// A Media gone since (archived, purged, rejected by the scan) is
		// left out: taking it off only narrows.
		if next, err = w.withoutGoneMedia(next); err != nil {
			return err
		}
		args, err := contentArgs(next)
		if err != nil {
			return err
		}
		number, err := w.nextNumber()
		if err != nil {
			return err
		}
		v = Version{ID: uuid.New(), Number: number}
		insert := `INSERT INTO news_versions (id, news_id, number, state, approval, restricted_from_version_id, approved_surfaces,
			approved_email, approved_publish_at, approved_featured_until, published_at, submitted_by, submitted_at, created_by,
			created_at, updated_by, updated_at, ` + contentColumnNames + `) VALUES ($1, $2, $3, 'live', 'restricted', $4, $5, $6::jsonb,
			$7, $8, $9, $10, $9, $10, $9, $10, $9, ` + contentPlaceholders(11) + `)`
		if err := w.exec(insert, append([]any{v.ID, w.n.ID, v.Number, live.ID, next.Surfaces, email, terms.PublishAt,
			next.FeaturedUntil, w.now, ev.ActorID}, args...)...); err != nil {
			return err
		}
	}
	v, err = w.version(v.ID)
	if err != nil {
		return err
	}
	if err := w.goLive(v, ReasonRestricted, ev); err != nil {
		return err
	}
	w.n.Live = &v
	ev.Surfaces = surfaces
	return w.versionEvent(kind, v, ev)
}

// OffInput is the body of unpublishing, archiving and unarchiving.
type OffInput struct {
	Note string `json:"note"`
}

// Unpublish takes the published News off the readers' surfaces without
// approval (POST /v1/news/{id}/unpublish, spec §7.2 "Yayından kaldır"):
// those who restrict. An approval waiting for its time drops with it;
// bringing it back is a new submission and YK's approval.
func (s *Service) Unpublish(ctx context.Context, p authz.Principal, id uuid.UUID, revision *int64, in OffInput) (View, error) {
	text, err := note(in.Note, false)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, revision, func(w *wtx, c *caller, a Access) error {
		if !restricts(a) {
			return problem(403, CodeRestrictNotAllowed, "the Team's Leaders and YK unpublish a News")
		}
		if !published(w.n) {
			return problem(409, CodeNotPublished, "the News is not published")
		}
		ev := restrictor(c, a)
		ev.Note = text
		if err := s.dropApproved(w, ev, "the News was unpublished"); err != nil {
			return err
		}
		if err := w.exec(`UPDATE news SET unpublished_at = $2, unpublished_by = $3 WHERE id = $1`, w.n.ID, w.now, c.id); err != nil {
			return err
		}
		live := *w.n.Live
		if err := w.publication(PublishArchive, ReasonUnpublished, &live); err != nil {
			return err
		}
		if err := w.versionEvent(EventUnpublished, live, ev); err != nil {
			return err
		}
		s.metrics.add("unpublished")
		return w.notice(Notice{Kind: NoticeRestricted, VersionID: &live.ID, VersionNumber: &live.Number, Audience: AudienceApprovers,
			Decision: EventUnpublished, DueAt: nextDigest(w.now)})
	})
}

// dropApproved takes back an approval waiting for its time.
func (s *Service) dropApproved(w *wtx, ev Event, why string) error {
	p := w.n.Pending
	if p == nil || p.State != StateApproved {
		return nil
	}
	if err := w.exec(`UPDATE news_versions SET state = 'withdrawn', updated_at = $2 WHERE id = $1`, p.ID, w.now); err != nil {
		return err
	}
	if err := w.setPending(nil); err != nil {
		return err
	}
	ev.Note = &why
	return w.versionEvent(EventApprovalDropped, *p, ev)
}

// Archive puts a News away from any state (POST /v1/news/{id}/archive):
// news:manage (YK, ADMIN). A version waiting goes back to the draft, an
// approval waiting drops, a published News leaves the readers' surfaces.
func (s *Service) Archive(ctx context.Context, p authz.Principal, id uuid.UUID, revision *int64, in OffInput) (View, error) {
	text, err := note(in.Note, false)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, revision, func(w *wtx, c *caller, a Access) error {
		if !a.Manage {
			return problem(403, CodeArchiveNotAllowed, "YK archives News")
		}
		if err := notArchived(w); err != nil {
			return err
		}
		ev := Event{ActorID: &c.id, ActorBasis: BasisManager, Note: text}
		if v := w.n.Pending; v != nil && v.State != StateApproved {
			if err := w.exec(`UPDATE news_versions SET state = 'withdrawn', updated_at = $2 WHERE id = $1`, v.ID, w.now); err != nil {
				return err
			}
			if err := w.setPending(nil); err != nil {
				return err
			}
			if err := w.copyToDraft(*v, v.SubmittedBy); err != nil {
				return err
			}
			why := "the News was archived"
			withdrawn := ev
			withdrawn.Note = &why
			if err := w.versionEvent(EventWithdrawn, *v, withdrawn); err != nil {
				return err
			}
		}
		if err := s.dropApproved(w, ev, "the News was archived"); err != nil {
			return err
		}
		wasLive := published(w.n)
		if err := w.exec(`UPDATE news SET archived_at = $2, archived_by = $3 WHERE id = $1`, w.n.ID, w.now, c.id); err != nil {
			return err
		}
		if wasLive {
			if err := w.publication(PublishArchive, ReasonArchived, w.n.Live); err != nil {
				return err
			}
		}
		ev.Kind = EventArchived
		return w.event(ev)
	})
}

// Unarchive brings an archived News back (POST /v1/news/{id}/unarchive):
// news:manage. A News that was published comes back unpublished: putting
// it on the surfaces again is a submission and YK's approval (as
// Contentful's unarchive brings back a draft).
func (s *Service) Unarchive(ctx context.Context, p authz.Principal, id uuid.UUID, revision *int64, in OffInput) (View, error) {
	text, err := note(in.Note, false)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, revision, func(w *wtx, c *caller, a Access) error {
		if !a.Manage {
			return problem(403, CodeArchiveNotAllowed, "YK unarchives News")
		}
		if w.n.ArchivedAt == nil {
			return problem(409, CodeNotArchived, "the News is not archived")
		}
		if err := w.exec(`UPDATE news SET archived_at = NULL, archived_by = NULL,
			unpublished_at = CASE WHEN live_version_id IS NOT NULL AND unpublished_at IS NULL AND expired_at IS NULL THEN $2 ELSE unpublished_at END,
			unpublished_by = CASE WHEN live_version_id IS NOT NULL AND unpublished_at IS NULL AND expired_at IS NULL THEN $3 ELSE unpublished_by END
			WHERE id = $1`, w.n.ID, w.now, c.id); err != nil {
			return err
		}
		return w.event(Event{Kind: EventUnarchived, ActorID: &c.id, ActorBasis: BasisManager, Note: text})
	})
}

// RestoreVersion makes an earlier version the draft again (POST
// /v1/news/{id}/versions/{n}/restore, spec §10.2): what it showed, as a new
// draft (over the draft there is) that goes to approval again. revision is
// the If-Match.
func (s *Service) RestoreVersion(ctx context.Context, p authz.Principal, id uuid.UUID, number int, revision int64) (View, error) {
	c := s.callerOf(p)
	n, a, err := s.read(ctx, c, id)
	if err != nil {
		return View{}, err
	}
	if err := writable(a); err != nil {
		return View{}, err
	}
	old, err := s.store.VersionByNumber(ctx, id, number)
	if errors.Is(err, ErrNotFound) {
		return View{}, problem(404, CodeVersionNotFound, "no such version")
	}
	if err != nil {
		return View{}, err
	}
	content := old.Terms()
	content.ChangeNote, content.Email = "", nil
	owner, err := s.ownerOf(ctx, c, n)
	if err != nil {
		return View{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	// What the version had passes again (YK's surfaces and featuring, a
	// time now past): the checks refuse only what changes.
	content, _, err = check{s: s, c: c, kind: n.Kind, basis: a.Basis, owner: owner, news: &n.ID, before: content, now: now,
		history: Imported(n), removed: n.removed.addresses}.validate(ctx, content)
	if err != nil {
		return View{}, err
	}
	return s.transitionOf(ctx, p, id, &revision, func(w *wtx, c *caller, a Access) error {
		if err := notArchived(w); err != nil {
			return err
		}
		d, err := w.writeDraft(content, old.ID, &c.id)
		if err != nil {
			return err
		}
		ev := actor(c, a)
		text := "from version " + itoa(old.Number)
		ev.Note = &text
		return w.versionEvent(EventVersionRestored, d, ev)
	})
}

// ownerOf is n's owner Team as Keycloak names it now (nil: the club's, or
// a Team that is no longer one).
func (s *Service) ownerOf(ctx context.Context, c *caller, n News) (*identity.WorkspaceGroup, error) {
	if n.OwnerTeamID == nil {
		return nil, nil
	}
	g, found, err := c.team(ctx, *n.OwnerTeamID)
	if err != nil || !found {
		return nil, err
	}
	return &g, nil
}

// can is what the caller may do with n now (View.Can): a hint for the
// panel's buttons; every request is decided again.
func can(c *caller, n News, a Access) map[string]bool {
	open := n.TrashedAt == nil && n.ArchivedAt == nil
	p := n.Pending
	mine := p != nil && c.person && p.SubmittedBy != nil && *p.SubmittedBy == c.id
	withdraw := false
	if open && p != nil {
		if p.State == StateApproved {
			withdraw = restricts(a)
		} else {
			withdraw = mine || a.Write && a.Basis == BasisLeader || a.Manage
		}
	}
	return map[string]bool{
		"read": a.Read, "write": a.Write && open,
		"trash":        a.Write && n.TrashedAt == nil && n.LiveVersionID == nil && n.PendingVersionID == nil && n.Inscribed.State == InscribedNone,
		"leaderReview": a.LeaderReview, "approve": a.Approve, "manage": a.Manage,
		"submit":    a.Write && open && n.Draft != nil,
		"withdraw":  withdraw,
		"forward":   a.LeaderReview && open && p != nil && p.State == StateLeaderReview,
		"decide":    a.Approve && open && p != nil && p.State == StateInReview,
		"restrict":  restricts(a) && published(n),
		"unpublish": restricts(a) && published(n),
		"archive":   a.Manage && open,
		"unarchive": a.Manage && n.ArchivedAt != nil && n.TrashedAt == nil,
		// "Görseli kaldır" (removal.go): any state but the trash.
		"removeMedia": removesMedia(a) && n.TrashedAt == nil,
	}
}
