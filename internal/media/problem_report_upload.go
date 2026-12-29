package media

import (
	"context"
	"reflect"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// ProblemReportImageApp restricts both upload and binding to one application.
// Before accepting a second app, persist the app and owning team on upload
// and compare both with the report in its binding transaction.
const ProblemReportImageApp = "skyapp"

// ProblemReportPeople reads the active person from the directory for each request.
type ProblemReportPeople interface {
	PrincipalFor(ctx context.Context, id uuid.UUID) (authz.Principal, error)
}

// ProblemReportApps resolves an application to its current, unique owner.
type ProblemReportApps interface {
	ProblemReportOwner(ctx context.Context, app string) (uuid.UUID, error)
}

func (s *service) problemReporter(ctx context.Context, p authz.Principal, app string) (uuid.UUID, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil || id == uuid.Nil || p.ServiceAccount || p.Product != "" || app != ProblemReportImageApp {
		return uuid.Nil, ErrPurposeForbidden
	}
	current, err := s.problemReportPeople.PrincipalFor(ctx, id)
	if err != nil {
		return uuid.Nil, ErrPurposeNotAvailable
	}
	if current.ID != id.String() || current.ServiceAccount || current.Product != "" {
		return uuid.Nil, ErrPurposeForbidden
	}
	team, err := s.problemReportApps.ProblemReportOwner(ctx, app)
	if err != nil {
		return uuid.Nil, ErrPurposeNotAvailable
	}
	if team == uuid.Nil {
		return uuid.Nil, ErrPurposeForbidden
	}
	return id, nil
}

func privateReportImage(m Media) bool {
	return m.Purpose == PurposeProblemReportImage && m.Kind == KindImage &&
		(m.Type == "image/png" || m.Type == "image/jpeg") &&
		m.Visibility == VisibilityPrivate && m.Encryption != nil
}

// Only a clean image can be bound or read.
func cleanReportImage(m Media) bool {
	return privateReportImage(m) && m.ScanResult == ScanClean
}

// Some optional dependencies reach ServiceOptions as typed nil pointers.
func configuredReportDependency(dep any) bool {
	if dep == nil {
		return false
	}
	value := reflect.ValueOf(dep)
	switch value.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Slice, reflect.Chan:
		return !value.IsNil()
	}
	return true
}

// hiddenPurpose is a catalogue purpose this core does not offer now: the
// screenshot purpose while PROBLEM_REPORT_IMAGES is off, and the answer key's
// and the predictions' while COMPETITION_METRIC is, read as unknown, exactly as
// before the purpose existed.
func (s *service) hiddenPurpose(name string) bool {
	return name == PurposeProblemReportImage && (s == nil || !s.problemReportImages) ||
		slices.Contains(csvPurposes, name) && (s == nil || !s.competitionMetric)
}

// ProblemReportImagesReadiness is nil when this core can take, scan and
// serve report screenshots. Otherwise it is the refusal an upload gets:
// ErrPurposeUnknown with the switch off, ErrPurposeNotAvailable without
// the directory sources, ErrPrivateMediaDisabled without private Media
// and ErrPurposeNeedsScanner without a malware scanner (the last three 422).
func (s *service) ProblemReportImagesReadiness() error {
	switch {
	case s == nil || !s.problemReportImages:
		return ErrPurposeUnknown
	case !configuredReportDependency(s.media) || !configuredReportDependency(s.problemReportPeople) ||
		!configuredReportDependency(s.problemReportApps):
		return ErrPurposeNotAvailable
	case s.private == nil || s.private.Storage == nil || len(s.private.LinkKey) != 32 || s.private.LinkOrigin == "" ||
		!configuredReportDependency(s.private.Storage.keys) || !configuredReportDependency(s.private.Storage.blobs):
		return ErrPrivateMediaDisabled
	}
	if log, ok := s.private.AccessLog.(reportLinkLog); !ok || !configuredReportDependency(log) {
		return ErrPrivateMediaDisabled
	}
	if !configuredReportDependency(s.scans) {
		return ErrPurposeNeedsScanner
	}
	return nil
}

// ProblemReportImagesEnabled lets HTTP hide the flow even when only part
// of it is configured. Each operation still performs its own checks.
func (s *service) ProblemReportImagesEnabled() bool {
	return s.ProblemReportImagesReadiness() == nil
}

// ProblemReportImageStatus answers only for the uploader, before binding.
// Neither rejection details nor a public address are part of this response.
func (s *service) ProblemReportImageStatus(ctx context.Context, p authz.Principal, mediaID uuid.UUID) (string, error) {
	if mediaID == uuid.Nil || !s.ProblemReportImagesEnabled() {
		return "", ErrNotFound
	}
	purpose, ok := s.addresses.Catalogue.Lookup(PurposeProblemReportImage)
	if !ok || s.purposeRefusal(ctx, p, purpose, TransportSingleStep, ProblemReportImageApp) != nil {
		return "", ErrNotFound
	}
	m, err := s.media.Get(ctx, mediaID)
	if err != nil {
		return "", err
	}
	now := s.private.now()
	if !privateReportImage(m) || m.UploadedBy.String() != p.ID || m.DeletedAt != nil || m.expired(now) ||
		!now.Before(m.CreatedAt.Add(purpose.PendingTTL)) {
		return "", ErrNotFound
	}
	held, err := s.media.HeldBy(ctx, mediaID, authz.ProductCore)
	if err != nil {
		return "", err
	}
	if held {
		return "", ErrNotFound
	}
	// Rejection clears expires_at and purges the blob immediately. Keep the
	// same upper visibility bound from creation even once the object is gone.
	if m.Status == StatusRejected {
		return "failed", nil
	}
	if m.ExpiresAt == nil || !m.Linkable(now) {
		return "", ErrNotFound
	}
	switch {
	case m.Status == StatusScanning && m.ScanResult == "":
		return "scanning", nil
	case m.Status == StatusPending && m.ScanResult == ScanClean:
		return "ready", nil
	default:
		return "", ErrNotFound
	}
}
