package news

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// The import of reviewed past News (docs/instagram-import.md, the content
// platform's ticket 19): the club's own posts, reviewed by YK, written
// through the same Create, Submit and Approve as the panel's, by one
// person who holds news:manage and news:approve. Its rows say so: source
// import, the created row's basis import, the plan's digest in the notes.
//
// An imported News is history: it went out on the day of its post
// (publishAt in the past, news:manage's alone), and a duyuru's end is what
// the post said, or none. Its end may have passed: it is written to
// inscribed (a reader shows "the date passed") and the scheduler never
// takes it off for it (Imported). YK unpublishes or archives it as any
// other.

// Imported reports whether n came from an import (source import).
func Imported(n News) bool { return n.Source == SourceImport }

type sourceKey struct{}

// withSource makes the audit rows written under ctx name source when they
// name none.
func withSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, sourceKey{}, source)
}

// sourceOf is the source withSource set, else panel.
func sourceOf(ctx context.Context) string {
	if v, ok := ctx.Value(sourceKey{}).(string); ok && v != "" {
		return v
	}
	return SourcePanel
}

// ImportInput is one News of a reviewed import plan: its id (the plan's,
// so the same plan imported again finds it), its kind and content (the
// owner Team is the club's; publishAt the post's date; a duyuru's
// expiresAt the post's end or nil), and the plan's SHA-256, which the
// audit rows name.
type ImportInput struct {
	ID      uuid.UUID
	Kind    string
	Content Content
	Plan    string
}

// ErrImportRights refuses an import by a person without news:manage and
// news:approve: the import is YK's (ADMIN's) decision.
var ErrImportRights = errors.New("news: an import needs news:manage and news:approve")

// ErrNotImported refuses an id that names a News written otherwise.
var ErrNotImported = errors.New("news: the id names a News that was not imported")

// CanImport reports whether p may import: news:manage and news:approve,
// as the authorizer reads them now.
func (s *Service) CanImport(p authz.Principal) bool {
	c := s.callerOf(p)
	return c.person && c.manage && c.approve
}

// Import writes in as p: Create (the plan's id, source import), Submit and
// Approve, each its own transition with its checks and audit row, as the
// panel would; no notice and no e-mail. A News already there goes on from
// where it stands (a run cut off after its creation): a draft is
// submitted, a version waiting for YK approved; one live, archived or in
// the trash is left as it is. The approval puts the version live at once
// (its time passed) and the publisher's job in the outbox.
func (s *Service) Import(ctx context.Context, p authz.Principal, in ImportInput) (View, error) {
	if !s.CanImport(p) {
		return View{}, ErrImportRights
	}
	ctx = withSource(ctx, SourceImport)
	note := "import, plan " + in.Plan
	n, err := s.store.Get(ctx, in.ID)
	switch {
	case errors.Is(err, ErrNotFound):
		if _, err := s.create(ctx, p, CreateInput{Kind: in.Kind, Content: in.Content},
			createOptions{id: in.ID, source: SourceImport, basis: BasisImport, note: &note}); err != nil {
			return View{}, err
		}
		if n, err = s.store.Get(ctx, in.ID); err != nil {
			return View{}, err
		}
	case err != nil:
		return View{}, err
	}
	if !Imported(n) {
		return View{}, ErrNotImported
	}
	if n.TrashedAt == nil && n.ArchivedAt == nil && n.LiveVersionID == nil {
		if n.Draft != nil && n.Pending == nil {
			v, err := s.Submit(ctx, p, n.ID, n.Revision, SubmitInput{Note: note})
			if err != nil {
				return View{}, err
			}
			n = v.News
		}
		if n.Pending != nil && n.Pending.State == StateInReview {
			if _, err := s.Approve(ctx, p, n.ID, ApproveInput{VersionID: n.Pending.ID, Note: note}); err != nil {
				return View{}, err
			}
		}
	}
	return s.Get(ctx, p, in.ID)
}

// CheckImport runs on in what Import's Create and Submit would check, and
// writes nothing: a dry run's. Its Media are left out (none is uploaded
// yet); a cover's alternative text is checked all the same.
func (s *Service) CheckImport(ctx context.Context, p authz.Principal, in ImportInput) error {
	if !s.CanImport(p) {
		return ErrImportRights
	}
	if in.Kind != KindHaber && in.Kind != KindDuyuru {
		return fieldProblem(422, CodeFieldInvalid, "kind", "kind is haber or duyuru")
	}
	c := s.callerOf(p)
	now := s.now().UTC().Truncate(time.Microsecond)
	content := in.Content
	cover := content.Cover
	content.Cover, content.Gallery, content.BodyImages, content.Attachments = nil, nil, nil, nil
	checked, _, err := check{s: s, c: c, kind: in.Kind, now: now, history: true}.validate(ctx, content)
	if err != nil {
		return err
	}
	checked.Cover = cover
	return complete(News{Kind: in.Kind, Source: SourceImport}, Version{Content: checked}, now)
}

// ImportState is where a News of an import plan stands: in core, and with
// the publisher (inscribed, ticket 10).
type ImportState struct {
	// Found: core has a News with the id; Imported: it came from an
	// import.
	Found, Imported bool
	// Archived or Trashed: left as it is.
	Archived, Trashed bool
	// Live: on the readers' surfaces in core (published). Off: it was
	// live and is off them now (unpublished, or ended before the import
	// kept imported News on): left as it is, never waited for. Waiting:
	// never live, a draft or a version waiting for YK (a run cut off).
	Live, Off, Waiting bool
	// InscribedLive: the publisher wrote it to inscribed (its record is
	// live there).
	InscribedLive bool
	// Job is the News's newest publication job: its state (pending, done,
	// superseded, stopped; "" for none), attempts and the class of its
	// last failure.
	JobState    string
	JobAttempts int
	JobError    string
}

// ImportState reads where the News id stands.
func (s *Service) ImportState(ctx context.Context, id uuid.UUID) (ImportState, error) {
	n, err := s.store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return ImportState{}, nil
	}
	if err != nil {
		return ImportState{}, err
	}
	st := ImportState{Found: true, Imported: Imported(n), Archived: n.ArchivedAt != nil, Trashed: n.TrashedAt != nil,
		Live: published(n), InscribedLive: n.Inscribed.State == InscribedLive}
	open := !st.Archived && !st.Trashed
	st.Off = open && n.LiveVersionID != nil && !st.Live
	st.Waiting = open && n.LiveVersionID == nil && (n.DraftVersionID != nil || n.PendingVersionID != nil)
	var lastError *string
	err = s.store.pool.QueryRow(ctx, `SELECT state, attempts, last_error FROM news_publications WHERE news_id = $1
		ORDER BY seq DESC LIMIT 1`, id).Scan(&st.JobState, &st.JobAttempts, &lastError)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return ImportState{}, err
	}
	if lastError != nil {
		st.JobError = *lastError
	}
	return st, nil
}
