package problemreport

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

var ErrChanged = errors.New("problem_report_changed")

// Patch leaves omitted fields untouched. A null answer cannot erase a reply.
// Changing a closed report's answer requires explicitly reopening it.
type Patch struct {
	UpdatedAt time.Time `json:"updatedAt"`
	Answer    *string   `json:"answer,omitempty"`
	Status    *string   `json:"status,omitempty"`
}

func (in *Patch) UnmarshalJSON(data []byte) error {
	var p Patch
	if !utf8.Valid(data) || !readObject(data, map[string]any{
		"updatedAt": &p.UpdatedAt, "answer": &p.Answer, "status": &p.Status,
	}) {
		return &InvalidError{Fields: []string{"body"}}
	}
	*in = p
	return nil
}

func (p Patch) validate() error {
	var fields []string
	if p.UpdatedAt.IsZero() {
		fields = append(fields, "updatedAt")
	}
	if p.Answer == nil && p.Status == nil {
		fields = append(fields, "body")
	}
	if p.Status != nil && *p.Status != "open" && *p.Status != "closed" {
		fields = append(fields, "status")
	}
	if p.Answer != nil && (strings.TrimSpace(*p.Answer) == "" || !utf8.ValidString(*p.Answer) || strings.ContainsRune(*p.Answer, 0)) {
		fields = append(fields, "answer")
	}
	if len(fields) > 0 {
		return &InvalidError{Fields: fields}
	}
	return nil
}

// teamUpdateStore must lock both subjects in stable order, verify active
// accounts, then lock the report matching id and every field of ref. Run
// changes on that row, including on retries. An empty change returns the
// current detail without writing. Otherwise advance updated_at strictly.
//
// A changed answer, its author and the app.problem-answered intent for
// ref.reporter commit together or all roll back. The intent replaces the
// one an earlier answer still has waiting, so every notice carries the text
// it was queued for. A status change alone queues nothing and must not write
// answered_by. No external calls belong in this transaction.
type teamUpdateStore interface {
	teamUpdate(context.Context, teamUpdate) (TeamDetail, error)
}

type teamUpdate struct {
	id, actor uuid.UUID
	ref       reportRef
	expected  time.Time
	status    string
	answer    string
}

type teamChange struct {
	status string // empty when the status is unchanged
	answer *answerChange
}

type answerChange struct {
	text string
	by   uuid.UUID
}

func (u teamUpdate) changes(current Report) (teamChange, error) {
	if !current.UpdatedAt.Equal(u.expected) {
		return teamChange{}, ErrChanged
	}
	// Compare both sides without edge whitespace. Keep the original row
	// and its author when only formatting around the reply changed.
	answer := strings.TrimSpace(u.answer)
	different := answer != "" && (current.Answer == nil || strings.TrimSpace(*current.Answer) != answer)
	if different && current.Status == "closed" && u.status != "open" {
		return teamChange{}, &InvalidError{Fields: []string{"status"}}
	}
	var change teamChange
	if u.status != "" && u.status != current.Status {
		change.status = u.status
	}
	if different {
		change.answer = &answerChange{text: answer, by: u.actor}
	}
	return change, nil
}

func (s *TeamService) Patch(ctx context.Context, p authz.Principal, id uuid.UUID, in Patch) (TeamDetail, error) {
	actor, err := personID(p)
	if err != nil {
		return TeamDetail{}, err
	}
	if id == uuid.Nil {
		return TeamDetail{}, &InvalidError{Fields: []string{"id"}}
	}
	if err := in.validate(); err != nil {
		return TeamDetail{}, err
	}
	if s.auth == nil || s.store == nil {
		return TeamDetail{}, ErrUnavailable
	}
	ref, err := s.store.teamReference(ctx, id)
	if err != nil {
		return TeamDetail{}, err
	}
	access, err := s.auth.RecordAccess(ctx, p, ref.app, ref.team, ref.reporter)
	if errors.Is(err, ErrAppUnknown) {
		return TeamDetail{}, ErrForbidden
	}
	if err != nil {
		return TeamDetail{}, err
	}
	if !access.Manage {
		return TeamDetail{}, ErrForbidden
	}
	writer, ok := s.store.(teamUpdateStore)
	if !ok {
		return TeamDetail{}, ErrUnavailable
	}
	update := teamUpdate{id: id, actor: actor, ref: ref, expected: in.UpdatedAt}
	if in.Status != nil {
		update.status = *in.Status
	}
	if in.Answer != nil {
		update.answer = *in.Answer
	}
	detail, err := writer.teamUpdate(ctx, update)
	if err != nil {
		return TeamDetail{}, err
	}
	if actor == ref.reporter {
		detail.Reporter = nil
	}
	return detail, nil
}
