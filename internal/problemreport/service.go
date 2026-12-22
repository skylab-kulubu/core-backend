// Package problemreport handles a person's own reports. The team's access
// policy is separate. Creating a report never grants access to the team list.
package problemreport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

var (
	ErrForbidden           = errors.New("problem report: forbidden")
	ErrAppUnknown          = errors.New("problem_report_app_unknown")
	ErrUnavailable         = errors.New("problem report: unavailable")
	ErrIdempotencyConflict = errors.New("idempotency_conflict")
)

type InvalidError struct{ Fields []string }

func (*InvalidError) Error() string { return "problem_report_invalid" }

type RateLimitError struct{ RetryAfter time.Duration }

func (*RateLimitError) Error() string { return "problem_report_rate_limited" }

// DeviceContext is the complete set of client details shown before submission.
type DeviceContext struct {
	AppVersion string `json:"appVersion" maxLength:"100" example:"0.2.0+14"`
	Platform   string `json:"platform" maxLength:"100" example:"ios"`
	OSVersion  string `json:"osVersion" maxLength:"100" example:"18.6"`
	Device     string `json:"device" maxLength:"100" example:"iPhone15,3"`
	Locale     string `json:"locale" maxLength:"100" example:"tr-TR"`
	Screen     string `json:"screen" maxLength:"100" example:"/calendar"`
}

// Input is the submission body. The description is measured after its
// surrounding whitespace is trimmed.
type Input struct {
	App         string        `json:"app" validate:"required" example:"skyapp"`
	Kind        string        `json:"kind" validate:"required" enums:"bug,suggestion,other"`
	Description string        `json:"description" validate:"required" minLength:"10" maxLength:"2000"`
	Context     DeviceContext `json:"context"`
	MediaIDs    []uuid.UUID   `json:"mediaIds"`
}

// UnmarshalJSON accepts optional fields by omission, never by null.
// Decoder errors can contain user input, so only return a fixed field name.
func (in *Input) UnmarshalJSON(data []byte) error {
	var p Input
	var device json.RawMessage
	if !utf8.Valid(data) || !readObject(data, map[string]any{
		"app": &p.App, "kind": &p.Kind, "description": &p.Description,
		"context": &device, "mediaIds": &p.MediaIDs,
	}) {
		return &InvalidError{Fields: []string{"body"}}
	}
	c := &p.Context
	if device != nil && !readObject(device, map[string]any{
		"appVersion": &c.AppVersion, "platform": &c.Platform, "osVersion": &c.OSVersion,
		"device": &c.Device, "locale": &c.Locale, "screen": &c.Screen,
	}) {
		return &InvalidError{Fields: []string{"body"}}
	}
	*in = p
	return nil
}

// Struct decoding accepts case variants and repeated keys. Consume each
// exact field name once, including when it is written with JSON escapes.
func readObject(data []byte, fields map[string]any) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		if err != nil || !ok || fields[name] == nil {
			return false
		}
		var value json.RawMessage
		if dec.Decode(&value) != nil || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, fields[name]) != nil {
			return false
		}
		delete(fields, name)
	}
	token, err := dec.Token()
	return err == nil && token == json.Delim('}') && len(bytes.TrimSpace(data[dec.InputOffset():])) == 0
}

// Report is the reporter's view. It never carries account or team IDs,
// information about the responder, or the request key.
type Report struct {
	ID          uuid.UUID     `json:"id"`
	App         string        `json:"app"`
	Kind        string        `json:"kind" enums:"bug,suggestion,other"`
	Description string        `json:"description"`
	Context     DeviceContext `json:"context"`
	Status      string        `json:"status" enums:"open,closed"`
	Answer      *string       `json:"answer"`
	CreatedAt   time.Time     `json:"createdAt" format:"date-time"`
	UpdatedAt   time.Time     `json:"updatedAt" format:"date-time"`
}

// Owners resolves the application's configured team to its stable Group ID.
// A nil UUID with no error means the application is not in the catalogue.
type Owners interface {
	ProblemReportOwner(context.Context, string) (uuid.UUID, error)
}

type Store interface {
	Create(ctx context.Context, reporter, team uuid.UUID, in Input, keyHash []byte) (Report, error)
	Mine(ctx context.Context, reporter uuid.UUID) ([]Report, error)
}

type Service struct {
	store  Store
	owners Owners
}

func NewService(store Store, owners Owners) *Service {
	return &Service{store: store, owners: owners}
}

func personID(p authz.Principal) (uuid.UUID, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil || id == uuid.Nil || p.ServiceAccount || p.Product != "" {
		return uuid.Nil, ErrForbidden
	}
	return id, nil
}

func (s *Service) Mine(ctx context.Context, p authz.Principal) ([]Report, error) {
	person, err := personID(p)
	if err != nil {
		return nil, err
	}
	return s.store.Mine(ctx, person)
}

func (s *Service) Create(ctx context.Context, p authz.Principal, in Input, key string) (Report, error) {
	person, err := personID(p)
	if err != nil {
		return Report{}, err
	}
	in.Description = strings.TrimSpace(in.Description)
	key = strings.TrimSpace(key)
	if err := validate(in, key); err != nil {
		return Report{}, err
	}
	if s.owners == nil {
		return Report{}, ErrUnavailable
	}
	team, err := s.owners.ProblemReportOwner(ctx, in.App)
	if err != nil {
		return Report{}, ErrUnavailable
	}
	if team == uuid.Nil {
		return Report{}, ErrAppUnknown
	}
	// As for ticket resends, no key means an independent request.
	var hash []byte
	if key != "" {
		digest := sha256.Sum256([]byte(key))
		hash = digest[:]
	}
	return s.store.Create(ctx, person, team, in, hash)
}

func validate(in Input, key string) error {
	var fields []string
	check := func(field, value string, min, max int) {
		n := utf8.RuneCountInString(value)
		if n < min || n > max || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			fields = append(fields, field)
		}
	}
	if in.Kind != "bug" && in.Kind != "suggestion" && in.Kind != "other" {
		fields = append(fields, "kind")
	}
	check("description", in.Description, 10, 2000)
	check("context.appVersion", in.Context.AppVersion, 0, 100)
	check("context.platform", in.Context.Platform, 0, 100)
	check("context.osVersion", in.Context.OSVersion, 0, 100)
	check("context.device", in.Context.Device, 0, 100)
	check("context.locale", in.Context.Locale, 0, 100)
	check("context.screen", in.Context.Screen, 0, 100)
	// Do not accept attachments before private media ownership is checked.
	if len(in.MediaIDs) > 0 {
		fields = append(fields, "mediaIds")
	}
	if len(key) > 128 {
		fields = append(fields, "Idempotency-Key")
	}
	if len(fields) > 0 {
		return &InvalidError{Fields: fields}
	}
	return nil
}
