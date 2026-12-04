package news

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The publisher's operations (spec §9.1): write the record whole, take it
// off the readers' surfaces (inscribed's archive), bring an archived record
// back.
const (
	PublishUpsert  = "upsert"
	PublishArchive = "archive"
	PublishRestore = "restore"
)

// Why a publication job was written: the transition that asked for it.
const (
	ReasonPublished     = "published"
	ReasonRestricted    = "restricted"
	ReasonUnpublished   = "unpublished"
	ReasonExpired       = "expired"
	ReasonFeaturedEnded = "featured_ended"
	ReasonArchived      = "archived"
)

// The publisher's own reasons (docs/news-workflow.md "Publisher"): the
// consistency check's re-apply (YK asked: core's state written over
// inscribed's whatever it holds), its refresh (inscribed holds what core
// last wrote, but core would write it otherwise now: a Team or Season
// renamed, a file's scan ended), a Team renamed or moved, and a file that
// was still being scanned when the record was written.
const (
	ReasonReapplied   = "reapplied"
	ReasonRefreshed   = "refreshed"
	ReasonTeamChanged = "team_changed"
	ReasonMediaReady  = "media_ready"
)

// Publication is a job for the publisher (ticket 10): what inscribed's
// record of the News should become after this transition. It is written in
// the transition's own transaction, so a transition and its job commit or
// roll back together (spec §9.1 "Giden kutusu").
//
// Only a version that may go out is ever named: approved by YK, or a
// narrowing of one (news_version_publishable(version_id) holds in the same
// transaction). The job names the version, never its content: the
// publisher reads the version (Store.Version, Version.Terms, Projection)
// and writes the whole record.
type Publication struct {
	ID     uuid.UUID
	NewsID uuid.UUID
	// Op is PublishUpsert, PublishArchive or PublishRestore.
	Op string
	// VersionID and VersionNumber name the live version an upsert writes
	// (and the one an archive takes off).
	VersionID     *uuid.UUID
	VersionNumber *int
	// Reason is the transition (ReasonPublished, …).
	Reason string
	At     time.Time
}

// Outbox takes the publication jobs (ticket 10 implements it with its
// news_publications table). Enqueue runs inside the transition's
// transaction: an error rolls the transition back.
type Outbox interface {
	Enqueue(ctx context.Context, tx pgx.Tx, job Publication) error
}

// NoOutbox keeps no job: nothing is written to inscribed. The record's
// pointers and its audit rows (published, unpublished, expired, …) say what
// a publisher would have to catch up with (the consistency check finds it).
type NoOutbox struct{}

func (NoOutbox) Enqueue(context.Context, pgx.Tx, Publication) error { return nil }

// PostgresOutbox is core's Outbox: a news_publications row (migration
// 20261205130000) in the transition's transaction, due at once. The
// database refuses a job naming a version that may not go out
// (news_publications_publishable).
type PostgresOutbox struct{}

func (PostgresOutbox) Enqueue(ctx context.Context, tx pgx.Tx, job Publication) error {
	return insertPublication(ctx, tx, job, job.At)
}

// insertPublication writes job, due at due.
func insertPublication(ctx context.Context, q querier, job Publication, due time.Time) error {
	if job.ID == uuid.Nil {
		job.ID = uuid.New()
	}
	_, err := q.Exec(ctx, `INSERT INTO news_publications (id, news_id, op, reason, version_id, version_number, created_at,
		next_attempt_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		job.ID, job.NewsID, job.Op, job.Reason, job.VersionID, job.VersionNumber, job.At, due)
	return err
}
