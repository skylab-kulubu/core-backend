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

// NoOutbox keeps no job: before ticket 10 nothing is written to inscribed.
// The record's pointers and its audit rows (published, unpublished,
// expired, …) say what the publisher has to catch up with when it comes.
type NoOutbox struct{}

func (NoOutbox) Enqueue(context.Context, pgx.Tx, Publication) error { return nil }
