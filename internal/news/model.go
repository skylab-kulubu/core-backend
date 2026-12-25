package news

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// The kinds of News (ADR-0067): set when the News is created, never changed.
const (
	KindHaber  = "haber"
	KindDuyuru = "duyuru"
)

// The states of a version (spec §7.1). A News is written as a draft; the
// other states are the workflow's (ticket 09): leader_review (a member's
// version before a Leader), in_review (before YK), approved, live,
// superseded (a live version replaced), returned, rejected, dropped (seven
// days without a decision) and withdrawn.
const (
	StateDraft        = "draft"
	StateLeaderReview = "leader_review"
	StateInReview     = "in_review"
	StateApproved     = "approved"
	StateLive         = "live"
	StateSuperseded   = "superseded"
	StateReturned     = "returned"
	StateRejected     = "rejected"
	StateDropped      = "dropped"
	StateWithdrawn    = "withdrawn"
)

// The states a list filters a News by (?state=): its latest version's,
// and trashed for a News in the trash.
const StateTrashed = "trashed"

// The sources of a change (news.source, news_events.source).
const (
	SourcePanel  = "panel"
	SourceSkyApp = "skyapp"
	SourceImport = "import"
	SourceSystem = "system"
)

// The kinds of audit rows: the foundation's (created, trashed) and the
// workflow's (docs/news-workflow.md "Transitions").
const (
	EventCreated = "created"
	EventTrashed = "trashed"
	// EventSubmitted: a draft went to the Team's Leader (a member's) or to
	// YK; EventWithdrawn: its submitter (or a Leader) took it back.
	EventSubmitted = "submitted"
	EventWithdrawn = "withdrawn"
	// The Leader's review of a member's version.
	EventForwarded      = "forwarded"
	EventLeaderReturned = "leader_returned"
	EventLeaderRejected = "leader_rejected"
	// YK's decision.
	EventApproved = "approved"
	EventReturned = "returned"
	EventRejected = "rejected"
	// EventApprovalDropped: an approved version waiting for its time was
	// replaced by a newer submission, or taken off with the News.
	EventApprovalDropped = "approval_dropped"
	// EventPublished: a version went live in core (the publisher writes it
	// to inscribed, ticket 10).
	EventPublished = "published"
	// EventRestricted: a narrowing of the live version went live without
	// approval (spec §7.3).
	EventRestricted    = "restricted"
	EventUnpublished   = "unpublished"
	EventExpired       = "expired"
	EventFeaturedEnded = "featured_ended"
	// EventDropped: seven days without a decision.
	EventDropped         = "dropped"
	EventArchived        = "archived"
	EventUnarchived      = "unarchived"
	EventVersionRestored = "version_restored"
	// EventMediaLeftOut: a version came back as the draft without Media
	// gone since it was written (archived, purged, rejected by the
	// malware scan): the note names them.
	EventMediaLeftOut = "media_left_out"
	// The publisher's rows (ticket 10; sync holds inscribed's version, the
	// outcome, the digest): EventSynced, inscribed has the live version;
	// EventSyncArchived, its record was taken off. The alarms:
	// EventSyncDrift, someone else had written the record and core wrote
	// its own over it; EventSyncRecreated, the record was gone and core
	// wrote it again; EventSyncMissing, it was gone when core took it off;
	// EventSyncStopped, the job stopped (credentials, an address moved).
	EventSynced        = "synced"
	EventSyncArchived  = "sync_archived"
	EventSyncDrift     = "sync_drift"
	EventSyncRecreated = "sync_recreated"
	EventSyncMissing   = "sync_missing"
	EventSyncStopped   = "sync_stopped"
	// EventReapplied: YK re-applied core's state over inscribed's (the
	// consistency check).
	EventReapplied = "reapplied"
	// The e-mail's (sync holds SkyNotify's task and its answer): it went, it
	// was given up, it was taken back before it went; a test went to the
	// person who asked.
	EventEmailSent      = "email_sent"
	EventEmailFailed    = "email_failed"
	EventEmailCancelled = "email_cancelled"
	EventEmailTest      = "email_test"
)

// The bases of a change: what the actor's right rested on (news_events).
const (
	BasisLeader   = "leader"
	BasisMember   = "member"
	BasisManager  = "manager"
	BasisApprover = "approver"
	BasisSystem   = "system"
	BasisImport   = "import"
)

// The limits of a version's fields (spec §4.1, §4.5).
const (
	MaxTitle           = 120
	MaxSummary         = 280
	MaxBody            = 100000
	MaxBodyInput       = 200000
	MaxAlt             = 250
	MaxCaption         = 300
	MaxLabel           = 80
	MaxCTALabel        = 40
	MaxGallery         = 40
	MaxBodyImages      = 40
	MaxAttachments     = 10
	MaxLinks           = 10
	MaxTags            = 8
	MaxTag             = 40
	MaxRelatedTeams    = 10
	MaxSurfaces        = 20
	MaxURL             = 2048
	MaxMetaTitle       = 60
	MaxMetaDescription = 160
	MaxCredits         = 200
	MaxChangeNote      = 500
	MaxEmailSubject    = 150
	MaxEmailPreheader  = 150
	MaxEmailTeams      = 20
	// MaxPublishAhead is how far ahead a version may be scheduled.
	MaxPublishAhead = 90 * 24 * time.Hour
	// DefaultAnnouncementLife is a duyuru's end when none is given: 30
	// days after it is published (or created).
	DefaultAnnouncementLife = 30 * 24 * time.Hour
	// MaxFeatured is how long a News stays featured at most.
	MaxFeatured = 30 * 24 * time.Hour
)

// Errors the handlers answer.
var (
	ErrNotFound    = errors.New("news: not found")
	ErrForbidden   = errors.New("news: forbidden")
	ErrInvalid     = errors.New("news: invalid")
	ErrUnavailable = errors.New("news: directory unavailable")
)

// ProblemError is a refusal with its problem code (docs/news-workflow.md
// "Problem codes").
type ProblemError struct {
	Status int
	Code   string
	Detail string
	// Field names the request field to fix, when there is one.
	Field string
}

func (e *ProblemError) Error() string { return "news: " + e.Code }

func problem(status int, code, detail string) error {
	return &ProblemError{Status: status, Code: code, Detail: detail}
}

func fieldProblem(status int, code, field, detail string) error {
	return &ProblemError{Status: status, Code: code, Detail: detail, Field: field}
}

// The problem codes (spec §11, in core's spelling: one word a client
// switches on).
const (
	CodeNotWritable        = "news_not_writable"
	CodeMemberAuthoringOff = "news_member_authoring_off"
	CodeSurfaceNotAllowed  = "news_surface_not_allowed"
	CodeAltRequired        = "news_alt_required"
	CodeExpiresRequired    = "news_expires_required"
	CodeVersionConflict    = "news_version_conflict"
	CodeIfMatchRequired    = "news_if_match_required"
	CodeEventNotPublished  = "news_event_not_published"
	CodeSeasonInvalid      = "news_season_invalid"
	CodeTeamInvalid        = "news_team_invalid"
	CodeFieldInvalid       = "news_field_invalid"
	CodeLinkInvalid        = "news_link_invalid"
	CodeMediaInvalid       = "news_media_invalid"
	CodeMediaRejected      = "news_media_rejected"
	CodeScheduleInvalid    = "news_schedule_invalid"
	CodeFeaturedNotAllowed = "news_featured_not_allowed"
	CodeKindImmutable      = "news_kind_immutable"
	CodeTrashed            = "news_trashed"
	CodeNotTrashable       = "news_not_trashable"
	CodeViewNotAllowed     = "news_view_not_allowed"
	// The workflow's (docs/news-workflow.md "Problem codes").
	CodeNotReviewer        = "news_not_reviewer"
	CodeNotApprover        = "news_not_approver"
	CodeNotPending         = "news_not_pending"
	CodeVersionChanged     = "news_version_changed"
	CodeNoDraft            = "news_no_draft"
	CodeNoChange           = "news_no_change"
	CodeIncomplete         = "news_incomplete"
	CodeChangeNoteRequired = "news_change_note_required"
	CodeNoteRequired       = "news_note_required"
	CodeFeaturedLimit      = "news_featured_limit"
	CodeNotPublished       = "news_not_published"
	CodeNotRestrictive     = "news_not_restrictive"
	CodeArchived           = "news_archived"
	CodeNotArchived        = "news_not_archived"
	CodeEmailNotRequested  = "news_email_not_requested"
	CodeVersionNotFound    = "news_version_not_found"
	CodeSlugUnavailable    = "news_slug_unavailable"
	CodeNotWithdrawable    = "news_not_withdrawable"
	CodeRestrictNotAllowed = "news_restrict_not_allowed"
	CodeArchiveNotAllowed  = "news_archive_not_allowed"
	CodeDecisionNotAllowed = "news_decision_not_allowed"
	// The short link's (docs/news-workflow.md "Short link").
	CodeNoPage              = "news_no_page"
	CodeSeasonNotFound      = "news_season_not_found"
	CodeNoShortLink         = "news_no_short_link"
	CodeShortLinkNotAllowed = "news_short_link_not_allowed"
	// The publisher's (docs/news-workflow.md "Consistency").
	CodeNotManager           = "news_not_manager"
	CodePublisherOff         = "news_publisher_off"
	CodeInscribedUnavailable = "news_inscribed_unavailable"
)

// Cover is a version's cover image: a Media of the purpose news_image
// (ticket 11) and its alternative text, which a cover cannot go without
// once submitted.
type Cover struct {
	MediaID uuid.UUID `json:"mediaId"`
	Alt     string    `json:"alt"`
	// Focus is the point a crop keeps ("50,30": percent across, down).
	Focus string `json:"focus,omitempty"`
}

// GalleryImage is one photo of a version's gallery.
type GalleryImage struct {
	MediaID uuid.UUID `json:"mediaId"`
	Alt     string    `json:"alt,omitempty"`
	Caption string    `json:"caption,omitempty"`
}

// Attachment is one file of a version (news_file, ticket 11).
type Attachment struct {
	MediaID uuid.UUID `json:"mediaId"`
	Label   string    `json:"label"`
}

// Link is a link of a version: https, http or mailto, never fetched.
type Link struct {
	URL   string `json:"url"`
	Label string `json:"label"`
}

// CTA is a version's call to action.
type CTA struct {
	Href  string `json:"href"`
	Label string `json:"label"`
}

// SEO are a version's own search and share texts; empty, the title, the
// summary and the cover stand for them.
type SEO struct {
	MetaTitle       string     `json:"metaTitle,omitempty"`
	MetaDescription string     `json:"metaDescription,omitempty"`
	OGImageMediaID  *uuid.UUID `json:"ogImageMediaId,omitempty"`
}

// EmailAudience is who a "publish and e-mail" request asks for, one of:
// everyone registered, the members of some Teams, or a membership year's
// members (mail.go says who may choose which).
type EmailAudience struct {
	All     bool        `json:"all"`
	TeamIDs []uuid.UUID `json:"teamIds,omitempty"`
	// YearMembers are the members of the year SeasonID names, as the count
	// answered it. Once that year is not today's the e-mail goes to nobody.
	YearMembers bool       `json:"yearMembers,omitempty"`
	SeasonID    *uuid.UUID `json:"seasonId,omitempty"`
}

// Email is a version's "publish and e-mail" request (spec §9.5): part of
// the version, approved with it, sent by Notify once inscribed has it.
type Email struct {
	Requested bool          `json:"requested"`
	Audience  EmailAudience `json:"audience"`
	// Format is full (the whole text, a duyuru's) or summary (the
	// summary, the cover and "read more", a haber's).
	Format                  string `json:"format"`
	Subject                 string `json:"subject,omitempty"`
	Preheader               string `json:"preheader,omitempty"`
	CommercialContentAbsent bool   `json:"commercialContentAbsent"`
}

// The e-mail formats.
const (
	EmailFormatFull    = "full"
	EmailFormatSummary = "summary"
)

// Content is what a version says: every field of spec §4.1 a person
// writes.
type Content struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Body    string `json:"body"`
	// BodyImages are the news_image Media the body shows: an
	// img stays in the body only when its address is one of the version's
	// own images, and these link those the cover and the gallery do not.
	// A write keeps only those the cleaned body still shows.
	BodyImages     []uuid.UUID    `json:"bodyImages"`
	Cover          *Cover         `json:"cover"`
	Gallery        []GalleryImage `json:"gallery"`
	Attachments    []Attachment   `json:"attachments"`
	Links          []Link         `json:"links"`
	CTA            *CTA           `json:"cta"`
	EventID        *uuid.UUID     `json:"eventId"`
	SeasonID       *uuid.UUID     `json:"seasonId"`
	FormURL        *string        `json:"formUrl"`
	RelatedTeamIDs []uuid.UUID    `json:"relatedTeamIds"`
	Tags           []string       `json:"tags"`
	Surfaces       []string       `json:"surfaces"`
	PublishAt      *time.Time     `json:"publishAt"`
	ExpiresAt      *time.Time     `json:"expiresAt"`
	FeaturedUntil  *time.Time     `json:"featuredUntil"`
	SEO            *SEO           `json:"seo"`
	Credits        string         `json:"credits"`
	Email          *Email         `json:"email"`
	ChangeNote     string         `json:"changeNote"`
}

// Workflow are a version's workflow columns (ticket 09): who submitted,
// reviewed and decided, and how. Never sent to inscribed.
type Workflow struct {
	SubmittedBy      *uuid.UUID `json:"submittedBy,omitempty"`
	SubmittedAt      *time.Time `json:"submittedAt,omitempty"`
	LeaderReviewedBy *uuid.UUID `json:"leaderReviewedBy,omitempty"`
	LeaderReviewedAt *time.Time `json:"leaderReviewedAt,omitempty"`
	DecidedBy        *uuid.UUID `json:"decidedBy,omitempty"`
	DecidedAt        *time.Time `json:"decidedAt,omitempty"`
	DecisionNote     *string    `json:"decisionNote,omitempty"`
	SelfApproved     bool       `json:"selfApproved"`
	ApprovedSurfaces []string   `json:"approvedSurfaces,omitempty"`
	ApprovedEmail    *Email     `json:"approvedEmail,omitempty"`
	// LeaderEmail is the request as the Leader passed a member's version on,
	// with the audience they chose; nil: the version's own.
	LeaderEmail *Email `json:"leaderEmail,omitempty"`
	// Approval is how the version may go out: ApprovalApproved (YK) or
	// ApprovalRestricted (a narrowing of the live version
	// RestrictedFrom); empty, it may not.
	Approval       string     `json:"approval,omitempty"`
	RestrictedFrom *uuid.UUID `json:"restrictedFromVersionId,omitempty"`
	// ApprovedPublishAt and ApprovedFeaturedUntil are YK's terms with
	// ApprovedSurfaces and ApprovedEmail: what the publisher writes, never
	// the content's own (Terms). ApprovedPublishAt nil: at the approval.
	ApprovedPublishAt     *time.Time `json:"approvedPublishAt,omitempty"`
	ApprovedFeaturedUntil *time.Time `json:"approvedFeaturedUntil,omitempty"`
	// PublishedAt is when the version went live in core.
	PublishedAt *time.Time `json:"publishedAt,omitempty"`
	// RemindedAt: the 48-hour reminder went; FeaturedEndedAt: the
	// scheduler ended its featuring.
	RemindedAt      *time.Time `json:"remindedAt,omitempty"`
	FeaturedEndedAt *time.Time `json:"featuredEndedAt,omitempty"`
}

// The ways a version may go out (news_versions.approval).
const (
	ApprovalApproved   = "approved"
	ApprovalRestricted = "restricted"
)

// Version is a News version.
type Version struct {
	ID        uuid.UUID  `json:"id"`
	NewsID    uuid.UUID  `json:"newsId"`
	Number    int        `json:"number"`
	State     string     `json:"state"`
	CreatedBy *uuid.UUID `json:"createdBy,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedBy *uuid.UUID `json:"updatedBy,omitempty"`
	UpdatedAt time.Time  `json:"updatedAt"`
	Content
	Workflow
	// SurfaceRequests are the other Teams' sites the version asks for and
	// their answers (sites.go): on the version waiting only.
	SurfaceRequests []SurfaceRequest `json:"surfaceRequests,omitempty"`
	// SurfaceOutcomes are what YK's approval would do now with each surface
	// of the version, in its order: on the version waiting for YK (in_review)
	// only, and left out when the Teams could not be read from Keycloak.
	SurfaceOutcomes []SurfaceOutcome `json:"surfaceOutcomes,omitempty"`
	// sentByManager: news:manage submitted the version waiting for YK, which
	// targets every site without asking (withRequests).
	sentByManager bool
}

// InscribedState is the record's side in inscribed (ticket 10): its slug
// there, its version and state as the publisher last wrote them, the
// digest of the data written, and since when its publication fails (the
// panel's "Yayın bekliyor").
type InscribedState struct {
	PublishedSlug *string    `json:"publishedSlug,omitempty"`
	Version       *int64     `json:"version,omitempty"`
	State         string     `json:"state"`
	SyncedAt      *time.Time `json:"syncedAt,omitempty"`
	Digest        *string    `json:"-"`
	FailingSince  *time.Time `json:"failingSince,omitempty"`
}

// The states of InscribedState.State.
const (
	InscribedNone     = "none"
	InscribedLive     = "live"
	InscribedArchived = "archived"
)

// News is a News record with the versions it points at.
type News struct {
	ID               uuid.UUID      `json:"id"`
	Kind             string         `json:"kind"`
	OwnerTeamID      *uuid.UUID     `json:"ownerTeamId"`
	Slug             *string        `json:"slug"`
	Source           string         `json:"source"`
	CreatedBy        *uuid.UUID     `json:"createdBy,omitempty"`
	CreatedAt        time.Time      `json:"createdAt"`
	UpdatedAt        time.Time      `json:"updatedAt"`
	Revision         int64          `json:"revision"`
	DraftVersionID   *uuid.UUID     `json:"draftVersionId"`
	PendingVersionID *uuid.UUID     `json:"pendingVersionId"`
	LiveVersionID    *uuid.UUID     `json:"liveVersionId"`
	Inscribed        InscribedState `json:"inscribed"`
	UnpublishedAt    *time.Time     `json:"unpublishedAt,omitempty"`
	ArchivedAt       *time.Time     `json:"archivedAt,omitempty"`
	TrashedAt        *time.Time     `json:"trashedAt,omitempty"`
	// ExpiredAt: the live version's end passed and the scheduler took the
	// News off the readers' surfaces.
	ExpiredAt *time.Time `json:"expiredAt,omitempty"`
	// Draft, Pending and Live are the versions the pointers name, read
	// with the record.
	Draft   *Version `json:"draft"`
	Pending *Version `json:"pending"`
	Live    *Version `json:"live"`
	// removed are the Media YK took off the News (removal.go): the
	// versions above are read without them.
	removed removals
}

// recordSlug is the slug of the News's record and of its page: the one its
// record has, else the one it will get; empty before the first approval.
func (n News) recordSlug() string {
	switch {
	case n.Inscribed.PublishedSlug != nil:
		return *n.Inscribed.PublishedSlug
	case n.Slug != nil:
		return *n.Slug
	}
	return ""
}

// Latest is the version a list shows: the draft, else the one waiting,
// else the live one.
func (n News) Latest() *Version {
	switch {
	case n.Draft != nil:
		return n.Draft
	case n.Pending != nil:
		return n.Pending
	default:
		return n.Live
	}
}

// Warning is something a write took out of what was sent (View.Warnings).
type Warning struct {
	Code   string `json:"code"`
	Field  string `json:"field"`
	Count  int    `json:"count,omitempty"`
	Detail string `json:"detail"`
}

// WarnBodyImagesRemoved: the body had images a News may not show (not one
// of this version's own news_image Media, or without an alternative text).
const WarnBodyImagesRemoved = "news_body_images_removed"

// WarnMediaLeftOut: a version came back as the draft without Media gone
// since it was written (count): a transition's answer.
const WarnMediaLeftOut = "news_media_left_out"

// The Media warnings of a write (ticket 11): none refuses a draft.
const (
	// WarnAltMissing: gallery photos (count) without an alternative text.
	// A cover's is required at submission (AltRequired).
	WarnAltMissing = "news_alt_missing"
	// WarnAltIsFileName: an alternative text that only repeats the file's
	// name (count).
	WarnAltIsFileName = "news_alt_is_file_name"
	// WarnFileScanning: attachments (count) still waiting for the malware
	// scan: no reader gets them until it finds them clean.
	WarnFileScanning = "news_file_scanning"
)

// Event is an audit row (news_events).
type Event struct {
	ID     uuid.UUID `json:"id"`
	NewsID uuid.UUID `json:"newsId"`
	// OwnerTeamID is the News's owner Team when the row was written: the
	// Team's record outlives the News (the trash's purge).
	OwnerTeamID     *uuid.UUID `json:"ownerTeamId,omitempty"`
	VersionID       *uuid.UUID `json:"versionId,omitempty"`
	VersionNumber   *int       `json:"versionNumber,omitempty"`
	Kind            string     `json:"kind"`
	OccurredAt      time.Time  `json:"occurredAt"`
	ActorID         *uuid.UUID `json:"actorId,omitempty"`
	ActorBasis      string     `json:"actorBasis,omitempty"`
	ActorViaGroupID *uuid.UUID `json:"actorViaGroupId,omitempty"`
	Source          string     `json:"source"`
	Surfaces        []string   `json:"surfaces,omitempty"`
	EmailDecision   *string    `json:"emailDecision,omitempty"`
	SelfApproved    bool       `json:"selfApproved"`
	Note            *string    `json:"note,omitempty"`
	// Sync is the publisher's result (ids, versions, codes): its rows
	// only.
	Sync          map[string]any `json:"sync,omitempty"`
	CorrelationID string         `json:"-"`
}
