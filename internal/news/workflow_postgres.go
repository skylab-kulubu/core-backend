package news

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// wtx is one transition: the record locked (FOR UPDATE) with the versions
// it points at, read in the transition's transaction, and the writes that
// go with it (audit rows, notices, publication jobs). The transition's
// decisions are made on what it read here, never on an earlier read.
type wtx struct {
	ctx    context.Context
	tx     pgx.Tx
	store  *PostgresStore
	outbox Outbox
	now    time.Time
	n      News
	// correlation is the request's id for the audit rows; source their
	// source when a row names none (panel, else the import's: Import).
	correlation string
	source      string
	// warnings are what the transition's answer tells the caller (Media
	// left out of a draft).
	warnings []Warning
	// keepRevision: the transition is a site's answer or pin, no part of the
	// News: whoever edits it does not find it changed (412).
	keepRevision bool
}

// errNoSweep: the record a sweep took has nothing for it any more (it
// changed under the pick); the sweep passes over it.
var errNoSweep = errors.New("news: nothing due")

// transition runs fn on the record id, locked, and adds one to its
// revision unless fn keeps it (keepRevision); a transition that returns an
// error changes nothing. The record is read again after the commit.
func (s *PostgresStore) transition(ctx context.Context, id uuid.UUID, now time.Time, outbox Outbox, fn func(w *wtx) error) (News, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		n, err := scanNews(tx.QueryRow(ctx, `SELECT `+newsColumns+` FROM news n WHERE n.id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		return s.run(ctx, tx, n, now, outbox, fn)
	})
	if err != nil {
		return News{}, mediaLinkError(err)
	}
	return s.Get(ctx, id)
}

// sweep runs fn on one record pick selects ($1 the time, $2 the records
// to pass over), locked and skipped while another core holds it (FOR
// UPDATE OF n SKIP LOCKED): two cores sweeping at once never take the same
// record. It answers the record it took (uuid.Nil: none), and fn's error
// with it: the record's transition is undone, the next one is not
// concerned.
func (s *PostgresStore) sweep(ctx context.Context, pick string, now time.Time, skip []uuid.UUID, outbox Outbox,
	fn func(w *wtx) error) (uuid.UUID, error) {
	took := uuid.Nil
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		n, err := scanNews(tx.QueryRow(ctx, `SELECT `+newsColumns+` FROM news n `+pick+` LIMIT 1 FOR UPDATE OF n SKIP LOCKED`,
			now, uuidStrings(skip)))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		took = n.ID
		return s.run(ctx, tx, n, now, outbox, fn)
	})
	return took, mediaLinkError(err)
}

func (s *PostgresStore) run(ctx context.Context, tx pgx.Tx, n News, now time.Time, outbox Outbox, fn func(w *wtx) error) error {
	list, err := s.withVersions(ctx, tx, []News{n})
	if err != nil {
		return err
	}
	if outbox == nil {
		outbox = NoOutbox{}
	}
	w := &wtx{ctx: ctx, tx: tx, store: s, outbox: outbox, now: now, n: list[0], correlation: correlationID(ctx),
		source: sourceOf(ctx)}
	if err := fn(w); err != nil || w.keepRevision {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE news SET revision = revision + 1, updated_at = $2 WHERE id = $1`, n.ID, now)
	return err
}

// event writes an audit row for the record in the transition.
func (w *wtx) event(e Event) error {
	e.ID = uuid.New()
	e.NewsID = w.n.ID
	e.OwnerTeamID = w.n.OwnerTeamID
	e.OccurredAt = w.now
	if e.Source == "" {
		e.Source = w.source
	}
	if e.CorrelationID == "" {
		e.CorrelationID = w.correlation
	}
	return insertEvent(w.ctx, w.tx, e)
}

// versionEvent is an audit row about v.
func (w *wtx) versionEvent(kind string, v Version, e Event) error {
	e.Kind = kind
	e.VersionID, e.VersionNumber = &v.ID, &v.Number
	return w.event(e)
}

// exec runs one statement of the transition.
func (w *wtx) exec(sql string, args ...any) error {
	_, err := w.tx.Exec(w.ctx, sql, args...)
	return err
}

// setPending points the record's pending version at id (nil: none).
func (w *wtx) setPending(id *uuid.UUID) error {
	w.n.PendingVersionID = id
	return w.exec(`UPDATE news SET pending_version_id = $2 WHERE id = $1`, w.n.ID, id)
}

// nextNumberSQL is the next version number of the News $1: past every version
// it has, and every one its audit events still name after it was deleted.
const nextNumberSQL = `SELECT GREATEST(
	(SELECT COALESCE(max(number), 0) FROM news_versions WHERE news_id = $1),
	(SELECT COALESCE(max(version_number), 0) FROM news_events WHERE news_id = $1)) + 1`

// nextNumber is the record's next version number.
func (w *wtx) nextNumber() (int, error) {
	var n int
	err := w.tx.QueryRow(w.ctx, nextNumberSQL, w.n.ID).Scan(&n)
	return n, err
}

// writeDraft writes the content of the version from over the record's draft,
// or makes one.
func (w *wtx) writeDraft(c Content, from uuid.UUID, by *uuid.UUID) (Version, error) {
	args, err := contentArgs(c)
	if err != nil {
		return Version{}, err
	}
	if w.n.DraftVersionID != nil {
		// The content's placeholders first, then ours after them.
		next := len(args)
		update := `UPDATE news_versions SET (` + contentColumnNames + `, updated_by, updated_at) = (` +
			contentPlaceholders(1) + `, $` + itoa(next+1) + `, $` + itoa(next+2) + `), others_wrote = others_wrote OR ` +
			othersWrote("$"+itoa(next+1), "$"+itoa(next+4)) + ` WHERE id = $` + itoa(next+3) + ` AND state = 'draft'`
		if err := w.exec(update, append(args, by, w.now, *w.n.DraftVersionID, from)...); err != nil {
			return Version{}, err
		}
		return w.version(*w.n.DraftVersionID)
	}
	id := uuid.New()
	number, err := w.nextNumber()
	if err != nil {
		return Version{}, err
	}
	insert := `INSERT INTO news_versions (id, news_id, number, state, created_by, created_at, updated_by, updated_at, ` +
		contentColumnNames + `, others_wrote) VALUES ($1, $2, $3, 'draft', $4, $5, $4, $5, ` + contentPlaceholders(6) + `, ` +
		othersWrote("$4", "$28") + `)`
	if err := w.exec(insert, append(append([]any{id, w.n.ID, number, by, w.now}, args...), from)...); err != nil {
		return Version{}, err
	}
	if err := w.exec(`UPDATE news SET draft_version_id = $2 WHERE id = $1`, w.n.ID, id); err != nil {
		return Version{}, err
	}
	w.n.DraftVersionID = &id
	return w.version(id)
}

// copyToDraft gives a version that came back (returned, rejected,
// withdrawn, dropped) to its author as the draft, when the record has no
// draft already: what was written is never lost, but a Media gone since
// (archived, purged, rejected by the malware scan) is left out, as the
// draft could not link it.
func (w *wtx) copyToDraft(from Version, by *uuid.UUID) error {
	if w.n.DraftVersionID != nil {
		return nil
	}
	terms := from.Terms()
	content, err := w.withoutGoneMedia(terms)
	if err != nil {
		return err
	}
	d, err := w.writeDraft(content, from.ID, by)
	if err != nil {
		return err
	}
	gone := slices.DeleteFunc(mediaIDs(terms), func(id uuid.UUID) bool { return slices.Contains(mediaIDs(content), id) })
	if len(gone) == 0 {
		return nil
	}
	// The author finds the draft without them: the record says which, and
	// the transition's answer warns.
	w.warnings = append(w.warnings, Warning{Code: WarnMediaLeftOut, Field: "media", Count: len(gone),
		Detail: "Media gone since the version was written (archived, purged or rejected by the malware scan) are not in the draft"})
	note := mediaLeftOutNote(from.Number, gone)
	return w.versionEvent(EventMediaLeftOut, d, Event{ActorBasis: BasisSystem, Source: SourceSystem, Note: &note})
}

// mediaLeftOutNote names the Media a draft copied from version number
// lacks, within an audit note's length.
func mediaLeftOutNote(number int, gone []uuid.UUID) string {
	note := itoa(len(gone)) + " Media of version " + itoa(number) + " could no longer be linked and were left out:"
	for i, id := range gone {
		next := " " + id.String()
		if len(note)+len(next)+2 > MaxNote {
			return note + " …"
		}
		if i > 0 {
			next = "," + next
		}
		note += next
	}
	return note
}

// withoutGoneMedia leaves out of c the Media a new version could not link
// any more: archived, purged (the link guards of migration
// 20261203183000) or rejected by the malware scan.
func (w *wtx) withoutGoneMedia(c Content) (Content, error) {
	ids := mediaIDs(c)
	if len(ids) == 0 {
		return c, nil
	}
	rows, err := w.tx.Query(w.ctx, `SELECT id FROM media WHERE id = ANY($1::uuid[]) AND deleted_at IS NULL
		AND blob_purge_started_at IS NULL AND blob_purged_at IS NULL AND status <> 'rejected'`, uuidStrings(ids))
	if err != nil {
		return Content{}, err
	}
	ok, err := collect(rows, func(row pgx.Row) (uuid.UUID, error) {
		var id uuid.UUID
		return id, row.Scan(&id)
	})
	if err != nil {
		return Content{}, err
	}
	keep := map[uuid.UUID]bool{}
	for _, id := range ok {
		keep[id] = true
	}
	return keepMedia(c, keep), nil
}

// version reads one version of the record in the transition.
func (w *wtx) version(id uuid.UUID) (Version, error) {
	v, err := scanVersion(w.tx.QueryRow(w.ctx, `SELECT `+versionColumns+` FROM news_versions v WHERE v.id = $1 AND v.news_id = $2`, id, w.n.ID))
	if err != nil {
		return Version{}, err
	}
	w.n.removed.apply(&v)
	return v, nil
}

// goLive makes v the record's live version (spec §7.2 "Yayına al"): the
// live one before it is superseded, the record is on the readers' surfaces
// again (no longer unpublished or expired), and the publisher gets its job.
// v is approved, or inserted live as a restrictive change.
func (w *wtx) goLive(v Version, reason string, e Event) error {
	if w.n.Live != nil && w.n.Live.ID != v.ID {
		if err := w.supersede(); err != nil {
			return err
		}
	}
	if v.State != StateLive {
		if err := w.exec(`UPDATE news_versions SET state = 'live', published_at = $2, updated_at = $2 WHERE id = $1`, v.ID, w.now); err != nil {
			return err
		}
	}
	pending := w.n.PendingVersionID
	if pending != nil && *pending == v.ID {
		pending = nil
	}
	if err := w.exec(`UPDATE news SET live_version_id = $2, pending_version_id = $3, unpublished_at = NULL, unpublished_by = NULL,
		expired_at = NULL WHERE id = $1`, w.n.ID, v.ID, pending); err != nil {
		return err
	}
	w.n.LiveVersionID, w.n.PendingVersionID, w.n.UnpublishedAt, w.n.ExpiredAt = &v.ID, pending, nil, nil
	if err := w.publication(PublishUpsert, reason, &v); err != nil {
		return err
	}
	if reason == ReasonPublished {
		return w.versionEvent(EventPublished, v, e)
	}
	return nil
}

// supersede retires the record's live version (live to superseded), once.
func (w *wtx) supersede() error {
	if w.n.Live == nil || w.n.Live.State != StateLive {
		return nil
	}
	if err := w.exec(`UPDATE news_versions SET state = 'superseded', updated_at = $2 WHERE id = $1`, w.n.Live.ID, w.now); err != nil {
		return err
	}
	w.n.Live.State = StateSuperseded
	return nil
}

// publication writes a job for the publisher in the
// transition.
func (w *wtx) publication(op, reason string, v *Version) error {
	if op == PublishArchive {
		// Off the surfaces: a mail that has not gone does not go.
		if err := w.cancelMails(Event{ActorBasis: BasisSystem, Source: SourceSystem, Note: &reason}); err != nil {
			return err
		}
	}
	job := Publication{ID: uuid.New(), NewsID: w.n.ID, Op: op, Reason: reason, At: w.now}
	if v != nil {
		job.VersionID, job.VersionNumber = &v.ID, &v.Number
	}
	return w.outbox.Enqueue(w.ctx, w.tx, job)
}

// notice queues a notice in the transition (notices.go).
func (w *wtx) notice(n Notice) error {
	n.ID = uuid.New()
	n.NewsID = w.n.ID
	n.CreatedAt = w.now
	if n.DueAt.IsZero() {
		n.DueAt = w.now
	}
	return insertNotice(w.ctx, w.tx, n)
}

// fixSlug chooses the record's slug at its first approval (spec §4.1):
// Slugify of the title, made unique with -2, -3, … against every slug core
// keeps. Two first approvals at once may pick the same: the unique index
// refuses the second, which tries the next (a savepoint keeps the
// transition).
func (w *wtx) fixSlug(title string) error {
	if w.n.Slug != nil {
		return nil
	}
	base := Slugify(title)
	for i := 1; i <= 50; i++ {
		slug := base
		if i > 1 {
			suffix := "-" + itoa(i)
			cut := base
			if len(cut)+len(suffix) > MaxSlug {
				cut = strings.TrimRight(cut[:MaxSlug-len(suffix)], "-")
			}
			slug = cut + suffix
		}
		var taken bool
		if err := w.tx.QueryRow(w.ctx, `SELECT EXISTS (SELECT 1 FROM news WHERE (slug = $1 OR published_slug = $1) AND id <> $2)`,
			slug, w.n.ID).Scan(&taken); err != nil {
			return err
		}
		if taken {
			continue
		}
		err := pgx.BeginFunc(w.ctx, w.tx, func(sp pgx.Tx) error {
			_, err := sp.Exec(w.ctx, `UPDATE news SET slug = $2 WHERE id = $1`, w.n.ID, slug)
			return err
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "news_slug_idx" {
			continue
		}
		if err != nil {
			return err
		}
		w.n.Slug = &slug
		return nil
	}
	return problem(409, CodeSlugUnavailable, "no free address for this title; change the title")
}

// featuredOthers counts the other News featured now or approved to be,
// under a lock that makes two approvals count one after the other.
func (w *wtx) featuredOthers() (int, error) {
	if err := w.exec(`SELECT pg_advisory_xact_lock(hashtext('news_featured_limit'))`); err != nil {
		return 0, err
	}
	var n int
	err := w.tx.QueryRow(w.ctx, `SELECT count(DISTINCT n.id) FROM news n
		JOIN news_versions v ON v.id = n.live_version_id OR v.id = n.pending_version_id
		WHERE n.id <> $1 AND n.archived_at IS NULL AND n.trashed_at IS NULL
		  AND (v.state = 'approved' OR v.state = 'live' AND n.unpublished_at IS NULL AND n.expired_at IS NULL)
		  AND v.approved_featured_until > $2 AND v.featured_ended_at IS NULL`, w.n.ID, w.now).Scan(&n)
	return n, err
}

// insertNotice writes a notice (news_notices).
func insertNotice(ctx context.Context, q querier, n Notice) error {
	_, err := q.Exec(ctx, `INSERT INTO news_notices (id, kind, news_id, version_id, version_number, audience, team_group_id,
		person_id, decision, late, created_at, due_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), $10, $11, $12)`,
		n.ID, n.Kind, n.NewsID, n.VersionID, n.VersionNumber, n.Audience, n.TeamID, n.PersonID, n.Decision, n.Late,
		n.CreatedAt, n.DueAt)
	return err
}

// Versions are every version of a News, the latest first.
func (s *PostgresStore) Versions(ctx context.Context, newsID uuid.UUID) ([]Version, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+versionColumns+` FROM news_versions v WHERE v.news_id = $1 ORDER BY v.number DESC`, newsID)
	if err != nil {
		return nil, err
	}
	versions, err := collect(rows, scanVersion)
	if err != nil {
		return nil, err
	}
	if err := withAnswers(ctx, s.pool, versions); err != nil {
		return nil, err
	}
	return versionsWithout(ctx, s.pool, newsID, versions)
}

// VersionByNumber is the News's version number n.
func (s *PostgresStore) VersionByNumber(ctx context.Context, newsID uuid.UUID, n int) (Version, error) {
	v, err := scanVersion(s.pool.QueryRow(ctx, `SELECT `+versionColumns+` FROM news_versions v WHERE v.news_id = $1 AND v.number = $2`, newsID, n))
	if err != nil {
		return Version{}, err
	}
	versions := []Version{v}
	if err := withAnswers(ctx, s.pool, versions); err != nil {
		return Version{}, err
	}
	return versionWithout(ctx, s.pool, versions[0], nil)
}

// Version is one version by its id (the publisher reads the version a job
// names).
func (s *PostgresStore) Version(ctx context.Context, id uuid.UUID) (Version, error) {
	v, err := scanVersion(s.pool.QueryRow(ctx, `SELECT `+versionColumns+` FROM news_versions v WHERE v.id = $1`, id))
	return versionWithout(ctx, s.pool, v, err)
}

// LastDecided is the News's latest version that left the draft and is
// neither waiting nor live: the one a returned, rejected, withdrawn or
// dropped decision speaks of.
func (s *PostgresStore) LastDecided(ctx context.Context, newsID uuid.UUID) (*Version, error) {
	v, err := scanVersion(s.pool.QueryRow(ctx, `SELECT `+versionColumns+` FROM news_versions v
		WHERE v.news_id = $1 AND v.state IN ('returned', 'rejected', 'withdrawn', 'dropped')
		ORDER BY v.number DESC LIMIT 1`, newsID))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if v, err = versionWithout(ctx, s.pool, v, err); err != nil {
		return nil, err
	}
	return &v, nil
}
