// Package coreevents is core's own Integration events (ADR-0071,
// docs/core-events.md): what core writes to its outbox in the
// transaction of the change an event reports, and the relay that publishes
// the outbox on core.events with publisher confirms and deletes a row only
// once the broker has confirmed it. The relay never gives up on a row: it
// tries again with a growing wait, and the age of the oldest row is a
// metric.
package coreevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skykit-go/obs"
)

const (
	// Exchange is core's topic exchange (ADR-0071); ops declares it.
	Exchange = "core.events"
	// Source is the CloudEvents source of every event core publishes: core's
	// fixed, absolute URI, the same in every environment (ADR-0071,
	// following CloudEvents' MUST and SHOULD).
	Source = "https://api.yildizskylab.com"
	// TypePrefix makes a routing key the CloudEvents type (reverse DNS):
	// core.member.joined goes out as com.yildizskylab.core.member.joined.
	TypePrefix = "com.yildizskylab."
	// SchemaVersion is the data's schema version, the last part of
	// dataschema (tag:yildizskylab.com,2026:schema:<routing key>:1).
	SchemaVersion = 1
)

// The event types (ADR-0071's 2026-12-04 addenda), as routing keys: the
// CloudEvents type is TypePrefix and the key (CloudType).
const (
	// TypeMemberJoined: the person became a Member (a Group in /UYELER's
	// tree).
	TypeMemberJoined = "core.member.joined"
	// TypeMemberLeft: the person is no Member any more (no Group left in
	// the tree, or the account gone outside an erasure).
	TypeMemberLeft = "core.member.left"
	// TypeYKJoined: the person entered a YK root's tree.
	TypeYKJoined = "core.yk.joined"
	// TypeYKLeft: the person is in no YK root's tree any more.
	TypeYKLeft = "core.yk.left"
	// TypeErasureStarted: core started erasing the person's account
	// (ADR-0051); the request is never withdrawn.
	TypeErasureStarted = "core.account.erasure_started"
	// TypeErasureRequested: the services are to erase the person now: the
	// identity is closed and core's own first steps are done
	// (docs/account-erasure-command.md §13). Its data is ErasureRequested.
	TypeErasureRequested = "core.account.erasure_requested"
	// TypeAccountDisabled: the person's account was turned off in Keycloak
	// (its enabled flag), while core records a relation of theirs.
	TypeAccountDisabled = "core.account.disabled"
	// TypeAccountEnabled: the account of a person core recorded as turned
	// off is on again.
	TypeAccountEnabled = "core.account.enabled"
)

// MemberTypes are the types core's record of people's relations writes
// (internal/memberstate), in a stable order.
var MemberTypes = []string{TypeMemberJoined, TypeMemberLeft, TypeYKJoined, TypeYKLeft, TypeErasureStarted,
	TypeAccountDisabled, TypeAccountEnabled}

// Types are every type core publishes, in a stable order.
var Types = append(slices.Clone(MemberTypes), TypeErasureRequested)

// ErasureRequested is TypeErasureRequested's data: the deletion request and
// the person's Keycloak subject. It carries no address, which a service that
// needs them reads back from core (GET /v1/account-erasures/{request_id}),
// and no version: a request is never withdrawn, so the order does not matter.
type ErasureRequested struct {
	RequestID uuid.UUID `json:"request_id"`
	Sub       uuid.UUID `json:"sub"`
}

// typeFormat is a type core may publish: core.<noun>.<verb>, the routing key
// core's RabbitMQ user may write (^core\.).
var typeFormat = regexp.MustCompile(`^core\.[a-z]+(_[a-z]+)*\.[a-z]+(_[a-z]+)*$`)

// Event is one event to write to the outbox.
type Event struct {
	// Type is one of Types: the routing key (CloudType is the envelope's).
	Type string
	// Time is when the change was recorded.
	Time time.Time
	// Data is the event's data, marshalled as JSON: ids and the fields a
	// consumer decides with, never a name, an address or free text.
	Data any
	// TraceParent is the W3C traceparent of the request that caused the
	// change, empty in background work.
	TraceParent string
}

// envelope is CloudEvents 1.0 in structured JSON mode (ADR-0071).
type envelope struct {
	SpecVersion     string          `json:"specversion"`
	ID              string          `json:"id"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Time            string          `json:"time"`
	DataContentType string          `json:"datacontenttype"`
	DataSchema      string          `json:"dataschema"`
	TraceParent     string          `json:"traceparent,omitempty"`
	Data            json.RawMessage `json:"data"`
}

// DataSchema is the dataschema of an event whose routing key is t: an RFC
// 4151 tag URI whose last part is the schema version.
func DataSchema(t string) string {
	return fmt.Sprintf("tag:yildizskylab.com,2026:schema:%s:%d", t, SchemaVersion)
}

// CloudType is the CloudEvents type of an event whose routing key is t.
func CloudType(t string) string { return TypePrefix + t }

// Envelope is e as the CloudEvents body published under id.
func Envelope(id uuid.UUID, e Event) ([]byte, error) {
	if !typeFormat.MatchString(e.Type) {
		return nil, fmt.Errorf("coreevents: %q is not a core event type", e.Type)
	}
	data, err := json.Marshal(e.Data)
	if err != nil {
		return nil, fmt.Errorf("coreevents: %s data: %w", e.Type, err)
	}
	body, err := json.Marshal(envelope{
		SpecVersion: "1.0", ID: id.String(), Source: Source, Type: CloudType(e.Type),
		Time: e.Time.UTC().Format(time.RFC3339Nano), DataContentType: "application/json",
		DataSchema: DataSchema(e.Type), TraceParent: e.TraceParent, Data: data,
	})
	if err != nil {
		return nil, err
	}
	if len(body) > events.MaxBody {
		return nil, fmt.Errorf("coreevents: %s body of %d bytes is over %d", e.Type, len(body), events.MaxBody)
	}
	return body, nil
}

// ErrNoEvents is Insert with nothing to insert.
var ErrNoEvents = errors.New("coreevents: no events")

// Insert writes each event to the outbox in tx, under a new id, and returns
// the ids. The relay publishes them once tx commits. An event without a
// TraceParent gets ctx's span's (the writer's, docs/observability.md), so the
// trace goes on past the outbox; work without a span writes none.
func Insert(ctx context.Context, tx pgx.Tx, list ...Event) ([]uuid.UUID, error) {
	if len(list) == 0 {
		return nil, ErrNoEvents
	}
	writer := obs.TraceParent(ctx)
	ids := make([]uuid.UUID, 0, len(list))
	for _, e := range list {
		if e.TraceParent == "" {
			e.TraceParent = writer
		}
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		body, err := Envelope(id, e)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO core_event_outbox (id, type, body) VALUES ($1, $2, $3)`, id, e.Type, body); err != nil {
			return nil, fmt.Errorf("coreevents: outbox: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}
