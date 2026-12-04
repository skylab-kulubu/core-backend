package formsfeed

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/events"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// Queue is the queue of Forms' events for core (ADR-0071 §2.4).
const Queue = "core.forms"

// Subscription is the core.forms subscription (CloudEvents, the default
// decoder). Forms' legacy source and types (/forms, forms.response.created)
// are read as Source and the reverse-DNS types until the migration's last
// step (ADR-0071, 2026-12-04 addendum). An event of another source, or of a data schema version other
// than SchemaVersion, goes to the DLQ: core cannot read it. A response
// created or whose status changed goes through Recorder.Response, an
// updated form through Recorder.FormState; any other type (Forms' later
// events, forms.workflow_run.* and forms.attempt.*, until core reads them)
// is unrelated, and so is an answer to a form core does not know.
func Subscription(r *Recorder) events.Subscription {
	return events.Subscription{
		Queue:  Queue,
		Decode: Decode,
		Handle: func(ctx context.Context, tx pgx.Tx, e events.Event) error { return r.handle(ctx, tx, e) },
	}
}

// Decode is the core.forms decoder: CloudEvents (events.DecodeCloudEvent),
// with an event in Forms' legacy names (its source /forms, a forms.* type or
// an urn:skylab:schema: data schema) marked Legacy, so the consumer counts
// it (ADR-0071, 2026-12-04 addendum: the migration's last step waits for
// none).
func Decode(m events.Message) (events.Event, error) {
	e, err := events.DecodeCloudEvent(m)
	if err == nil && IsLegacy(e) {
		e.Legacy = true
	}
	return e, err
}

// IsLegacy: the event carries one of Forms' legacy names.
func IsLegacy(e events.Event) bool {
	return e.Source == LegacySource || CanonicalType(e.Type) != e.Type || strings.HasPrefix(e.DataSchema, "urn:skylab:")
}

func (r *Recorder) handle(ctx context.Context, tx pgx.Tx, e events.Event) error {
	if e.Source != Source && e.Source != LegacySource {
		return events.Permanent(fmt.Errorf("formsfeed: source is not %s", Source))
	}
	typ := CanonicalType(e.Type)
	switch typ {
	case TypeResponseCreated, TypeResponseStatusChanged, TypeFormUpdated:
	default:
		return events.ErrUnrelated
	}
	if e.DataSchema != "" {
		if v, ok := e.SchemaVersion(); !ok || v != SchemaVersion {
			return events.Permanent(fmt.Errorf("formsfeed: %s data schema is not version %d", e.Type, SchemaVersion))
		}
	}
	origin := Origin{Via: ViaEvent, EventID: e.ID}
	if typ == TypeFormUpdated {
		st, err := DecodeFormState(e.Data)
		if err != nil {
			return events.Permanent(err)
		}
		return r.FormState(ctx, tx, origin, st)
	}
	in, err := DecodeResponse(e.Data)
	if err != nil {
		return events.Permanent(err)
	}
	outcome, err := r.Response(ctx, tx, origin, in, typ == TypeResponseCreated)
	if err != nil {
		return err
	}
	if outcome == string(ticket.FormResponseNotListed) {
		return events.ErrUnrelated
	}
	return nil
}
