package news

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// The version history and the audit record (spec §10.1, §10.2): whoever
// reads the News reads them (its Leaders, its author, YK, ADMIN, DK).

// VersionSummary is a version in the history list: no body.
type VersionSummary struct {
	ID               uuid.UUID  `json:"id"`
	Number           int        `json:"number"`
	State            string     `json:"state"`
	Approval         string     `json:"approval,omitempty"`
	Title            string     `json:"title"`
	ChangeNote       string     `json:"changeNote"`
	Surfaces         []string   `json:"surfaces"`
	SubmittedBy      *uuid.UUID `json:"submittedBy,omitempty"`
	SubmittedAt      *time.Time `json:"submittedAt,omitempty"`
	DecidedBy        *uuid.UUID `json:"decidedBy,omitempty"`
	DecidedAt        *time.Time `json:"decidedAt,omitempty"`
	SelfApproved     bool       `json:"selfApproved"`
	PublishedAt      *time.Time `json:"publishedAt,omitempty"`
	CreatedBy        *uuid.UUID `json:"createdBy,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
	DecisionNote     *string    `json:"decisionNote,omitempty"`
	RestrictedFrom   *uuid.UUID `json:"restrictedFromVersionId,omitempty"`
	LeaderReviewedBy *uuid.UUID `json:"leaderReviewedBy,omitempty"`
	LeaderReviewedAt *time.Time `json:"leaderReviewedAt,omitempty"`
}

// Versions answers GET /v1/news/{id}/versions: every version, the latest
// first, and the names of the people they name (their createdBy,
// submittedBy, leaderReviewedBy and decidedBy).
func (s *Service) Versions(ctx context.Context, p authz.Principal, id uuid.UUID) ([]VersionSummary, People, error) {
	c := s.callerOf(p)
	if _, _, err := s.read(ctx, c, id); err != nil {
		return nil, nil, err
	}
	list, err := s.store.Versions(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	out := make([]VersionSummary, 0, len(list))
	ids := make([]*uuid.UUID, 0, 4*len(list))
	for _, v := range list {
		ids = append(ids, v.CreatedBy, v.SubmittedBy, v.LeaderReviewedBy, v.DecidedBy)
		surfaces := v.Surfaces
		if v.Approval != "" {
			surfaces = v.Terms().Surfaces
		}
		out = append(out, VersionSummary{ID: v.ID, Number: v.Number, State: v.State, Approval: v.Approval, Title: v.Title,
			ChangeNote: v.ChangeNote, Surfaces: surfaces, SubmittedBy: v.SubmittedBy, SubmittedAt: v.SubmittedAt,
			DecidedBy: v.DecidedBy, DecidedAt: v.DecidedAt, SelfApproved: v.SelfApproved, PublishedAt: v.PublishedAt,
			CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, DecisionNote: v.DecisionNote,
			RestrictedFrom: v.RestrictedFrom, LeaderReviewedBy: v.LeaderReviewedBy, LeaderReviewedAt: v.LeaderReviewedAt})
	}
	people, err := s.people(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	return out, people, nil
}

// VersionView is one version with the terms it went out with.
type VersionView struct {
	Version
	// Terms are what it shows readers (YK's surfaces, e-mail, time and
	// featuring in place of the content's own).
	Terms Content `json:"terms"`
}

// Version answers GET /v1/news/{id}/versions/{n}.
func (s *Service) Version(ctx context.Context, p authz.Principal, id uuid.UUID, number int) (VersionView, error) {
	c := s.callerOf(p)
	n, _, err := s.read(ctx, c, id)
	if err != nil {
		return VersionView{}, err
	}
	v, err := s.store.VersionByNumber(ctx, id, number)
	if errors.Is(err, ErrNotFound) {
		return VersionView{}, problem(404, CodeVersionNotFound, "no such version")
	}
	if err != nil {
		return VersionView{}, err
	}
	v = *n.removed.shown(&v)
	terms := v.Terms()
	// The answers are the waiting version's, on the News.
	v.SurfaceRequests = nil
	return VersionView{Version: v, Terms: terms}, nil
}

// FieldChange is one field that differs between two versions: its JSON
// name and both values.
type FieldChange struct {
	Field string          `json:"field"`
	From  json.RawMessage `json:"from"`
	To    json.RawMessage `json:"to"`
}

// Diff is GET /v1/news/{id}/diff's answer: what changed from one version
// to the other, field by field (their terms), and how a change between
// them would be classified (spec §7.3).
type Diff struct {
	From    int           `json:"from"`
	To      int           `json:"to"`
	Changes []FieldChange `json:"changes"`
	Change  Change        `json:"classification"`
}

// Diff answers GET /v1/news/{id}/diff?from=&to=.
func (s *Service) Diff(ctx context.Context, p authz.Principal, id uuid.UUID, from, to int) (Diff, error) {
	a, err := s.Version(ctx, p, id, from)
	if err != nil {
		return Diff{}, err
	}
	b, err := s.Version(ctx, p, id, to)
	if err != nil {
		return Diff{}, err
	}
	changes, err := fieldChanges(a.Terms, b.Terms)
	if err != nil {
		return Diff{}, err
	}
	change := Classify(a.Terms, b.Terms)
	if change.Restrictive == nil {
		change.Restrictive = []string{}
	}
	if change.Expansive == nil {
		change.Expansive = []string{}
	}
	return Diff{From: from, To: to, Changes: changes, Change: change}, nil
}

// fieldChanges lists the JSON fields of two contents that differ, in the
// content's order.
func fieldChanges(a, b Content) ([]FieldChange, error) {
	x, err := fieldsOf(a)
	if err != nil {
		return nil, err
	}
	y, err := fieldsOf(b)
	if err != nil {
		return nil, err
	}
	out := []FieldChange{}
	for _, f := range contentFields {
		if !bytes.Equal(x[f], y[f]) {
			out = append(out, FieldChange{Field: f, From: orNull(x[f]), To: orNull(y[f])})
		}
	}
	return out, nil
}

// contentFields are Content's JSON names, in its order.
var contentFields = []string{"title", "summary", "body", "bodyImages", "cover", "gallery", "attachments", "links", "cta", "eventId",
	"seasonId", "formUrl", "relatedTeamIds", "tags", "surfaces", "publishAt", "expiresAt", "featuredUntil", "seo", "credits", "email",
	"changeNote"}

func fieldsOf(c Content) (map[string]json.RawMessage, error) {
	raw, err := json.Marshal(c.normalized())
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	return out, json.Unmarshal(raw, &out)
}

func orNull(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

// Events answers GET /v1/news/{id}/events: the News's audit rows, oldest
// first, and the names of their actors.
func (s *Service) Events(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Event, People, error) {
	c := s.callerOf(p)
	if _, _, err := s.read(ctx, c, id); err != nil {
		return nil, nil, err
	}
	list, err := s.store.Events(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]*uuid.UUID, 0, len(list))
	for _, e := range list {
		ids = append(ids, e.ActorID)
	}
	people, err := s.people(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	return list, people, nil
}
