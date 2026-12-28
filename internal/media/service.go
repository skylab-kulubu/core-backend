package media

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

type Service interface {
	// Upload stores Media uploaded without a purpose: the legacy Media
	// purpose.
	Upload(ctx context.Context, p authz.Principal, name, contentType string, data []byte) (Media, error)
	// UploadForPurpose stores a file for a Media purpose from the catalogue,
	// under that purpose's rules.
	UploadForPurpose(ctx context.Context, p authz.Principal, purpose string, file UploadedFile) (Media, error)
	// Get returns a Media's metadata to p. A private Media is shown only to
	// its owning product's service account and to privileged admins, and
	// never with an address; to anyone else it does not exist.
	Get(ctx context.Context, p authz.Principal, id uuid.UUID) (Media, error)
	List(ctx context.Context, p authz.Principal) ([]Media, error)
	ListLifecycle(ctx context.Context, p authz.Principal, visibility lifecycle.Visibility) ([]Media, error)
	Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error
	// ArchiveOwn archives an upload the caller made themselves, such as a
	// profile picture they removed. It is the self-service counterpart of
	// Delete: no media-management authority is needed, but only the uploader
	// may release it. The record follows the ordinary archive lifecycle, so
	// the blob stays recoverable until the purge window passes.
	ArchiveOwn(ctx context.Context, p authz.Principal, id uuid.UUID) error
	Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (Media, error)
	// Addresses builds public addresses from the configured base, for
	// records that keep a Media's key, such as a User's profile picture.
	Addresses() Addresses
	// Attach links the Media to a record of the calling product through the
	// service attach API. created is false when the same link already
	// exists; that Media attachment is returned.
	Attach(ctx context.Context, p authz.Principal, mediaID uuid.UUID, req AttachRequest) (a Attachment, created bool, err error)
	// Detach removes a Media attachment of the calling product; removing
	// one that is not there succeeds.
	Detach(ctx context.Context, p authz.Principal, mediaID, attachmentID uuid.UUID) error
	// LookUp answers, in the order given, which Media each stored address
	// names, to a product's service account that may attach, acting for a
	// person: the Media id only for a Media the product may link for that
	// person, otherwise nothing, the same as an address that names no
	// Media. read is called once the caller is authorized.
	LookUp(ctx context.Context, p authz.Principal, read func() (LookupRequest, error)) ([]AddressMatch, error)
	// IssueReadLink gives a five-minute read link to a private Media: to
	// the owning product's service account for one of its purposes, for
	// the person it acts for (onBehalfOf), or to a privileged admin for a
	// core purpose, the admin being the actor (the request names no one).
	// A malformed request is ErrInvalid once the caller is authorized. Every
	// link is written to the access log.
	IssueReadLink(ctx context.Context, p authz.Principal, id uuid.UUID, req ReadLinkRequest) (ReadLink, error)
	// IssueCoreReadLink gives a five-minute read link to a private core
	// Media of the purpose once core itself has decided onBehalfOf may
	// open it (a team task's submission file: the person, their
	// reviewers). Written to the access log as core's link for that
	// person.
	IssueCoreReadLink(ctx context.Context, id uuid.UUID, purpose string, onBehalfOf uuid.UUID) (ReadLink, error)
	// OpenContent opens a private Media's decrypted content for a read link
	// token, and writes the open to the access log.
	OpenContent(ctx context.Context, id uuid.UUID, token, clientIP string) (Content, error)
	// StartDirectUpload starts a Direct upload of a large file for a Media
	// purpose whose transport is Direct upload, under the same rules as a
	// single-step upload, and charges its declared size to the person's
	// Direct upload budget (DirectUploadLimits). It answers with presigned
	// addresses for every part.
	StartDirectUpload(ctx context.Context, p authz.Principal, req DirectUploadRequest) (DirectUpload, error)
	// DirectUploadParts answers the uploader of a Direct upload with the
	// parts storage holds and new addresses for the others, so an
	// interrupted upload continues where it stopped. Anyone else gets
	// ErrNotFound.
	DirectUploadParts(ctx context.Context, p authz.Principal, id uuid.UUID) (DirectUpload, error)
	// CompleteDirectUpload completes the uploader's Direct upload with the
	// parts they sent: it checks the parts, the size and the file's type,
	// copies the file to its final key and creates its Media. A file the
	// purpose refuses ends the upload and keeps its charge; core's own
	// failure after the parts are joined ends it and gives the charge back.
	// While another completion holds the upload it answers
	// ErrDirectUploadCompleting.
	CompleteDirectUpload(ctx context.Context, p authz.Principal, id uuid.UUID, parts []UploadedPart) (Media, error)
}

type service struct {
	media Store
	blobs BlobStore
	// objects deletes from whichever bucket holds an object.
	objects            Buckets
	authz              authz.Authorizer
	addresses          Addresses // and the purpose catalogue every rule is read from
	uploadStagingGrace time.Duration
	decoding           *DecodeBudget
	serviceProducts    []authz.Product
	private            *PrivateMedia
	direct             DirectUploadConfig
	// scans is the malware scan; nil while core has no scanner.
	scans ScanQueue
	// coSeats tells who holds a Co-organizer seat (CoOrganizerSeats); nil
	// is nobody.
	coSeats CoOrganizerSeats
	// newsAuthors tells who writes News now (NewsAuthors); nil is nobody.
	newsAuthors NewsAuthors
	// cmsEditors tells who edits a site in the CMS (CMSEditors); nil is not
	// knowing.
	cmsEditors          CMSEditors
	problemReportPeople ProblemReportPeople
	problemReportApps   ProblemReportApps
	problemReportImages bool
	competitionMetric   bool
}

// CMSEditors tells whether p edits some site in the CMS: holds cms:access on
// one of the configured Site clients (editablesites), read from Keycloak
// with the request's context: the upload rule authz.MediaUploaderCMSEditor.
// An error is not knowing, never a no.
type CMSEditors interface {
	CMSEditor(ctx context.Context, p authz.Principal) (bool, error)
}

// NewsAuthors tells whether p writes News now (the News service): the
// upload rule authz.MediaUploaderNewsAuthor, read from Keycloak with the
// request's context. It answers false while NEWS_WORKFLOW is off, and when
// it cannot read Keycloak.
type NewsAuthors interface {
	NewsAuthor(ctx context.Context, p authz.Principal) bool
}

// CoOrganizerSeats tells whether p holds a seat on some current Event as
// one of its Co-organizers (docs/co-organizers.md): the event store.
type CoOrganizerSeats interface {
	HasCoOrganizerSeat(ctx context.Context, p authz.Principal) bool
}

// coOrganizerRule reports whether rule is one of an Event's editor's, which
// a Co-organizer seat may meet.
func coOrganizerRule(rule authz.MediaUploader) bool {
	return rule == authz.MediaUploaderEventEditor || rule == authz.MediaUploaderCertificateTemplateEditor
}

func NewService(media Store, blobs BlobStore, az authz.Authorizer, publicBase string) Service {
	return NewServiceWithOptions(media, blobs, az, publicBase, ServiceOptions{})
}

type ServiceOptions struct {
	// ProblemReportImages is the PROBLEM_REPORT_IMAGES switch. Off, the
	// screenshot purpose reads as unknown, as before it existed. On, both
	// sources below are required for screenshot uploads.
	ProblemReportImages bool
	// CompetitionMetric is the COMPETITION_METRIC switch. Off, the answer
	// key's and the predictions' purposes read as unknown.
	CompetitionMetric   bool
	ProblemReportPeople ProblemReportPeople
	ProblemReportApps   ProblemReportApps
	UploadStagingGrace  time.Duration
	// Catalogue is the Media purpose catalogue. The zero value is the
	// reviewed catalogue carried in the binary.
	Catalogue Catalogue
	// ImageAddressMode is where image sizes are served from
	// (MEDIA_IMAGE_ADDRESS_MODE); empty is AddressStoredSizes.
	ImageAddressMode AddressMode
	// DecodeBudget is the process's decode budget, shared with the
	// backfills. Nil makes one for this service alone.
	DecodeBudget *DecodeBudget
	// ServiceProducts are the products with a service client configured
	// (authz.ServiceClients): only they can attach Media, so a service
	// purpose of any other product cannot be uploaded.
	ServiceProducts []authz.Product
	// Private turns private Media on. Nil keeps it off: private purposes
	// are refused, never stored publicly instead.
	Private *PrivateMedia
	// Direct is what Direct upload needs. Its zero value has no storage:
	// Direct upload answers ErrDirectUploadUnavailable.
	Direct DirectUploadConfig
	// Scans is the malware scan (ScanWorker; MEDIA_CLAMAV_ADDR). Nil keeps
	// the scan gate closed: a purpose that needs a scan is refused
	// (ErrPurposeNeedsScanner).
	Scans ScanQueue
	// CoOrganizerSeats lets an Event's Co-organizers meet an Event's
	// editor's upload rules (docs/co-organizers.md); nil leaves them to the
	// Owner teams' editors.
	CoOrganizerSeats CoOrganizerSeats
	// NewsAuthors decides the News purposes' upload rule
	// (authz.MediaUploaderNewsAuthor); nil refuses them to everyone.
	NewsAuthors NewsAuthors
	// CMSEditors decides a CMS image's upload rule
	// (authz.MediaUploaderCMSEditor); nil refuses it to everyone
	// (ErrCMSEditorsUnknown).
	CMSEditors CMSEditors
}

// PrivateMedia is what private Media needs (docs/media-lifecycle.md).
type PrivateMedia struct {
	// Storage encrypts into and decrypts from the private bucket.
	Storage *PrivateStorage
	// LinkKey signs read links: MEDIA_LINK_SIGNING_KEY.
	LinkKey []byte
	// LinkOrigin is core's public address, where read links point:
	// PUBLIC_API_ORIGIN.
	LinkOrigin string
	// AccessLog records every read link issued and every open.
	AccessLog AccessLog
	// Subjects ensures the core row of the person a product's read link is
	// for when core has none (a reviewer who never signed in to core). Nil
	// ensures nothing: the access log refuses a person without a row.
	Subjects ReadLinkSubjects
	// Now defaults to time.Now.
	Now func() time.Time
}

func NewServiceWithOptions(media Store, blobs BlobStore, az authz.Authorizer, publicBase string, options ServiceOptions) Service {
	grace := options.UploadStagingGrace
	if grace <= 0 {
		grace = DefaultUploadStagingGrace
	}
	catalogue := options.Catalogue
	if catalogue.purposes == nil {
		catalogue = reviewedCatalogue()
	}
	addresses := Addresses{Base: publicBase, Mode: options.ImageAddressMode, Catalogue: catalogue}
	decoding := options.DecodeBudget
	if decoding == nil {
		decoding = NewDecodeBudget(DecodeBudgetConfig{})
	}
	objects := Buckets{Public: blobs}
	if options.Private != nil {
		objects.Private = options.Private.Storage
	}
	return &service{
		media: media, blobs: blobs, objects: objects, authz: az, addresses: addresses, uploadStagingGrace: grace,
		decoding: decoding, serviceProducts: options.ServiceProducts, private: options.Private,
		direct: options.Direct, scans: options.Scans, coSeats: options.CoOrganizerSeats,
		newsAuthors: options.NewsAuthors, cmsEditors: options.CMSEditors,
		problemReportPeople: options.ProblemReportPeople, problemReportApps: options.ProblemReportApps,
		problemReportImages: options.ProblemReportImages,
		competitionMetric:   options.CompetitionMetric,
	}
}

// reviewedCatalogue is the catalogue carried in the binary, read once for
// every service and Addresses that names none. Core validates it at startup
// (LoadCatalogue) before any service exists, so a failure here is a build
// that never passed its own tests.
var reviewedCatalogue = sync.OnceValue(func() Catalogue {
	catalogue, err := LoadCatalogue()
	if err != nil {
		panic(err)
	}
	return catalogue
})

// UploadedFile is a file as its client sent it: its name, the type the client
// declared, and its bytes.
type UploadedFile struct {
	// ProblemReportApp names the application of a report screenshot.
	ProblemReportApp string
	Name             string
	ContentType      string
	Data             []byte
}

func (s *service) Upload(ctx context.Context, p authz.Principal, name, contentType string, data []byte) (Media, error) {
	legacy, _ := s.addresses.Catalogue.Lookup(PurposeLegacy) // every catalogue has it
	return s.upload(ctx, p, legacy, UploadedFile{Name: name, ContentType: contentType, Data: data})
}

// storedFile is what an uploaded file becomes once its purpose's rules
// accept it.
type storedFile struct {
	body      []byte
	ctype     string
	kind      string
	keyPrefix string
	// keySuffix ends the object key: .svg for an SVG.
	keySuffix string
	// image is set for an image core encoded or sanitized itself: its
	// size, its sizes to store beside it and its cover colours. Nil for
	// anything else, whose sizes core does not make.
	image *reencodedImage
}

// imageFile is the storedFile of an image core encoded or sanitized.
func imageFile(img reencodedImage) storedFile {
	file := storedFile{body: img.body, ctype: img.ctype, kind: KindImage, keyPrefix: "images/", image: &img}
	if img.ctype == svgType {
		file.keySuffix = ".svg"
	}
	return file
}

func (s *service) UploadForPurpose(ctx context.Context, p authz.Principal, purposeName string, file UploadedFile) (Media, error) {
	purpose, ok := s.addresses.Catalogue.Lookup(purposeName)
	if !ok || purposeName == PurposeLegacy || s.hiddenPurpose(purposeName) {
		// legacy is internal: only Upload, for Media uploaded without a
		// purpose, stores it.
		return Media{}, &PurposeRefusal{Err: ErrPurposeUnknown, Purpose: purposeName}
	}
	return s.upload(ctx, p, purpose, file)
}

// purposeRefusal is the first rule that refuses p an upload of the purpose
// by the transport, nil when none does. Single-step uploads and Direct
// upload check the same rules in the same order.
func (s *service) purposeRefusal(ctx context.Context, p authz.Principal, purpose Purpose, transport Transport, reportApp string) error {
	resource := authz.Resource{Type: authz.TypeMedia, MediaUploader: purpose.Uploader, MediaOwner: purpose.OwningProduct()}
	if purpose.Name == PurposeProblemReportImage {
		// A core that cannot take screenshots says so before it asks who
		// uploads: a person is never told they may not.
		if err := s.ProblemReportImagesReadiness(); err != nil {
			return &PurposeRefusal{Err: err, Purpose: purpose.Name}
		}
		if transport != TransportSingleStep {
			return &PurposeRefusal{Err: ErrSingleStepOnly, Purpose: purpose.Name}
		}
		id, err := s.problemReporter(ctx, p, reportApp)
		if err != nil {
			return &PurposeRefusal{Err: err, Purpose: purpose.Name}
		}
		resource.ProblemReporterID = id
	} else if reportApp != "" {
		return &PurposeRefusal{Err: ErrPurposeForbidden, Purpose: purpose.Name}
	}
	allowed := s.authz.Allow(p, resource, authz.Upload)
	// An Event's editor's rules name no Event: who may create none in their
	// own teams uploads while they hold a Co-organizer seat
	// (docs/co-organizers.md), read only then.
	if !allowed && s.coSeats != nil && coOrganizerRule(purpose.Uploader) && s.coSeats.HasCoOrganizerSeat(ctx, p) {
		resource.CoOrganizerSeat = true
		allowed = s.authz.Allow(p, resource, authz.Upload)
	}
	// Who writes News is read from Keycloak by the News service: asked
	// only for a News purpose.
	if !allowed && s.newsAuthors != nil && purpose.Uploader == authz.MediaUploaderNewsAuthor && s.newsAuthors.NewsAuthor(ctx, p) {
		resource.NewsAuthor = true
		allowed = s.authz.Allow(p, resource, authz.Upload)
	}
	// Who edits a site is read from Keycloak too: asked only of a person,
	// for a CMS purpose.
	if !allowed && purpose.Uploader == authz.MediaUploaderCMSEditor && !p.ServiceAccount && p.Product == "" {
		if s.cmsEditors == nil {
			return &PurposeRefusal{Err: ErrCMSEditorsUnknown, Purpose: purpose.Name}
		}
		editor, err := s.cmsEditors.CMSEditor(ctx, p)
		if err != nil {
			return &PurposeRefusal{Err: ErrCMSEditorsUnknown, Purpose: purpose.Name}
		}
		resource.CMSEditor = editor
		allowed = s.authz.Allow(p, resource, authz.Upload)
	}
	if !allowed {
		return &PurposeRefusal{Err: ErrPurposeForbidden, Purpose: purpose.Name}
	}
	private := purpose.Visibility == VisibilityPrivate
	if private && s.private == nil {
		// Private Media is off (MEDIA_PRIVATE_ENABLED): a private purpose is
		// refused, never stored publicly instead.
		return &PurposeRefusal{Err: ErrPrivateMediaDisabled, Purpose: purpose.Name}
	}
	if purpose.Transport != transport {
		if transport == TransportSingleStep {
			return &PurposeRefusal{Err: ErrDirectUploadOnly, Purpose: purpose.Name}
		}
		return &PurposeRefusal{Err: ErrSingleStepOnly, Purpose: purpose.Name}
	}
	if transport == TransportDirect {
		// Off unless this side switches it on (MEDIA_DIRECT_UPLOAD_PURPOSES),
		// whatever the rules below would say.
		if refusal := s.directSwitchedOff(purpose.Name); refusal != nil {
			return refusal
		}
	}
	if transport == TransportDirect && private {
		// Encrypting a large file after its Direct upload is not built yet.
		return &PurposeRefusal{Err: ErrDirectUploadPrivate, Purpose: purpose.Name}
	}
	if !s.attachable(purpose) && !purpose.KeepUntilAttachable {
		return &PurposeRefusal{Err: ErrPurposeNotAvailable, Purpose: purpose.Name}
	}
	if purpose.Scan && s.scans == nil {
		// A purpose that needs a malware scan is opened only once it is
		// clean; with no scanner, nothing of it could ever be opened.
		return &PurposeRefusal{Err: ErrPurposeNeedsScanner, Purpose: purpose.Name}
	}
	return nil
}

func (s *service) upload(ctx context.Context, p authz.Principal, purpose Purpose, file UploadedFile) (Media, error) {
	if err := s.purposeRefusal(ctx, p, purpose, TransportSingleStep, file.ProblemReportApp); err != nil {
		return Media{}, err
	}
	// Kept with the Media and shown as its name: it must read as what it
	// is, whichever way the file was uploaded.
	name, err := cleanFileName(file.Name)
	if err != nil {
		return Media{}, err
	}
	file.Name = name
	private := purpose.Visibility == VisibilityPrivate
	if len(file.Data) == 0 {
		return Media{}, ErrInvalid
	}
	uploadedBy, err := uploaderOf(p, purpose)
	if err != nil {
		return Media{}, err
	}
	stored, err := s.storedFile(ctx, purpose, file)
	if err != nil {
		return Media{}, err
	}
	if purpose.Name == PurposeProblemReportImage {
		// A device filename can itself contain identifying information.
		file.Name = "screenshot.png"
		if stored.ctype == "image/jpeg" {
			file.Name = "screenshot.jpg"
		}
	}
	key := stored.keyPrefix + uuid.NewString() + stored.keySuffix
	if private {
		key = PrivateObjectKey(key)
	}

	staging, durableStaging := s.media.(UploadStagingStore)
	if durableStaging {
		if err := staging.StageUpload(ctx, key, uploadedBy, time.Now().UTC().Add(s.uploadStagingGrace)); err != nil {
			return Media{}, err
		}
	}
	operationTimeout := s.uploadStagingGrace / 2
	if operationTimeout > 10*time.Minute {
		operationTimeout = 10 * time.Minute
	}
	operationCtx, cancelOperation := context.WithTimeout(ctx, operationTimeout)
	defer cancelOperation()
	var encryption *Encryption
	var sizes []string
	var shown ImageSize
	var sizeObjects map[string]SizeObject
	colors, colorsComputed := []string{}, false
	if private {
		sealed, err := s.private.Storage.Seal(operationCtx, key, stored.body)
		if err != nil {
			return Media{}, s.cleanupRejectedUpload(ctx, staging, durableStaging, key, nil, err)
		}
		encryption = &sealed.Encryption
		if stored.kind == KindImage {
			// A private image is stored re-encoded, as a public one is, and
			// encrypted. It gets no sizes and no cover colours: nothing
			// shows it on a page, and nothing of it reaches the public
			// bucket.
			if stored.image != nil {
				shown = stored.image.size
			}
			sizeObjects, colorsComputed = noSizes, true
		}
	} else {
		serving := ServingMetadataFor(purpose.Name, stored.ctype, file.Name)
		if err := s.blobs.Put(operationCtx, key, stored.body, serving); err != nil {
			return Media{}, s.cleanupRejectedUpload(ctx, staging, durableStaging, key, nil, err)
		}
		if stored.image != nil {
			if len(stored.image.sizes) > 0 && !canHaveSizeObjects(key) {
				return Media{}, s.cleanupRejectedUpload(ctx, staging, durableStaging, key, nil, fmt.Errorf("media: key %q cannot have sizes", key))
			}
			for _, size := range stored.image.sizes {
				sizes = append(sizes, sizeObjectKey(key, size.name, size.ctype))
				if err := s.blobs.Put(operationCtx, sizes[len(sizes)-1], size.body, ServingMetadataFor(purpose.Name, size.ctype, file.Name)); err != nil {
					return Media{}, s.cleanupRejectedUpload(ctx, staging, durableStaging, key, sizes, err)
				}
			}
			shown, sizeObjects = stored.image.size, sizeObjectsOf(stored.image.sizes)
			colors, colorsComputed = stored.image.coverColors, true
		} else if stored.kind == KindImage {
			colors, colorsComputed = s.coverColors(stored.body)
		}
	}
	item := Media{
		Name:                file.Name,
		Type:                stored.ctype,
		Size:                int64(len(stored.body)),
		UploadedBy:          uploadedBy,
		Kind:                stored.kind,
		Width:               shown.Width,
		Height:              shown.Height,
		SizeObjects:         sizeObjects,
		Purpose:             purpose.Name,
		Status:              initialStatus(purpose),
		Visibility:          purpose.Visibility,
		Encryption:          encryption,
		ExpiresAt:           s.pendingExpiry(purpose, time.Now().UTC()),
		Key:                 key,
		CoverColors:         colors,
		CoverColorsComputed: colorsComputed,

		ServingPolicyApplied: true,
	}
	var created Media
	if durableStaging {
		created, err = staging.CreateStaged(operationCtx, item)
	} else {
		created, err = s.media.Create(operationCtx, item)
	}
	if err != nil {
		if errors.Is(err, ErrPublicationUncertain) {
			// The metadata commit may have succeeded. Never delete an object that
			// may already be referenced; an uncommitted attempt retains its
			// durable staging row for the sweeper.
			return Media{}, err
		}
		return Media{}, s.cleanupRejectedUpload(ctx, staging, durableStaging, key, sizes, err)
	}
	s.scanStored(created)
	return s.withURL(created), nil
}

// uploaderOf is who a single-step upload of the purpose by p is recorded as
// uploaded by: the person, or no one (uuid.Nil) for a service-only purpose,
// which only a product's service account uploads. A service account has no
// core account, and the Media belongs to no person: account erasure never
// finds it, and it is linked for no one (Attach).
func uploaderOf(p authz.Principal, purpose Purpose) (uuid.UUID, error) {
	if purpose.Uploader == authz.MediaUploaderServiceOnly {
		return uuid.Nil, nil
	}
	uploadedBy, err := uuid.Parse(p.ID)
	if err != nil {
		return uuid.Nil, ErrInvalid
	}
	return uploadedBy, nil
}

// initialStatus is the status a new Media of the purpose starts with:
// scanning when it needs a malware scan, pending otherwise.
func initialStatus(purpose Purpose) Status {
	if purpose.Scan {
		return StatusScanning
	}
	return StatusPending
}

// scanStored nudges the malware scan for a Media stored waiting for it.
func (s *service) scanStored(m Media) {
	if m.Status == StatusScanning && s.scans != nil {
		s.scans.Wake()
	}
}

// storedFile is what the purpose's rules make of the file. An image for a
// purpose is decoded within the decode budget, and an SVG sanitized within
// its own slot too; a wait that runs out is ErrDecodeBusy. A file uploaded
// without a purpose is never decoded here.
func (s *service) storedFile(ctx context.Context, purpose Purpose, file UploadedFile) (storedFile, error) {
	if purpose.LegacyRules {
		if detectContentType(file.Data) == svgType && len(file.Data) <= maxImageBytes {
			return s.legacySVG(ctx, file.Data)
		}
		return legacyFile(file)
	}
	if isImage(file.Data) {
		acquire := s.decoding.Acquire
		if isSVG(file.Data) && purpose.accepts(svgType) {
			acquire = s.decoding.AcquireSVG
		}
		release, err := acquire(ctx)
		if err != nil {
			return storedFile{}, err
		}
		defer release()
	}
	return purposeFile(purpose, file.Data)
}

// legacySVG stores an SVG uploaded without a purpose the way a purpose
// stores one: sanitized, under a .svg key, within the SVG decoding slot.
// Media uploaded without a purpose keep accepting what they accepted, so
// an SVG the sanitizer refuses is stored anyway, as an opaque download
// (application/octet-stream, attachment) that never renders.
func (s *service) legacySVG(ctx context.Context, data []byte) (storedFile, error) {
	release, err := s.decoding.AcquireSVG(ctx)
	if err != nil {
		return storedFile{}, err
	}
	defer release()
	clean, err := sanitizeSVG(data, MaxImageDimension)
	if err != nil {
		return storedFile{body: data, ctype: "application/octet-stream", kind: KindFile, keyPrefix: "files/"}, nil
	}
	return imageFile(reencodedImage{body: clean, ctype: svgType, coverColors: []string{}}), nil
}

// coverColors picks the cover colours of an image stored as uploaded,
// within the decode budget. They are decoration: when no decoding slot is
// free the upload does not wait; the image is stored without them
// (computed false), and the cover colour backfill picks them later.
func (s *service) coverColors(data []byte) ([]string, bool) {
	release, ok := s.decoding.TryAcquire()
	if !ok {
		return []string{}, false
	}
	defer release()
	return ExtractCoverColors(data), true
}

// attachable reports whether something can attach Media of the purpose
// today: core, or the purpose's product once it has a service client. A
// Media nothing can attach would only wait for its expiry.
func (s *service) attachable(purpose Purpose) bool {
	return purpose.Attach == AttachCore || (purpose.Service != "" && slices.Contains(s.serviceProducts, purpose.Service))
}

// pendingExpiry is pendingExpiry of the purpose on this side: none while
// nothing can attach a purpose core keeps until then
// (Purpose.KeepUntilAttachable).
func (s *service) pendingExpiry(purpose Purpose, now time.Time) *time.Time {
	if purpose.KeepUntilAttachable && !s.attachable(purpose) {
		return nil
	}
	return pendingExpiry(purpose, now)
}

// pendingExpiry is when a Media of the purpose uploaded at now is purged if
// no Media attachment links it by then. A purpose without a pending TTL
// (legacy) keeps it.
func pendingExpiry(purpose Purpose, now time.Time) *time.Time {
	if purpose.PendingTTL <= 0 {
		return nil
	}
	expires := now.Add(purpose.PendingTTL)
	return &expires
}

// legacyFile applies the rules Media uploaded without a purpose had before
// Media purpose: a raster image up to 10 MiB, a PDF named .pdf up to 20
// MiB, or any other named file up to 20 MiB, served as a download. A raster
// image keeps its own bytes, stripped of metadata (sanitizeImage), and gets
// no sizes. An SVG up to 10 MiB is stored by legacySVG.
func legacyFile(file UploadedFile) (storedFile, error) {
	name, contentType, data := file.Name, file.ContentType, file.Data
	if strings.HasPrefix(contentType, "image/") || isImage(data) {
		if len(data) > maxImageBytes {
			return storedFile{}, ErrInvalid
		}
		clean, detected, err := sanitizeImage(data)
		if err != nil {
			return storedFile{}, err
		}
		return storedFile{body: clean, ctype: detected, kind: KindImage, keyPrefix: "images/"}, nil
	}
	if strings.EqualFold(strings.TrimSpace(contentType), pdfType) || isPDF(data) {
		if len(data) > maxFileBytes || !isPDF(data) {
			return storedFile{}, ErrInvalid
		}
		if ext, err := fileExtension(name); err != nil || ext != "pdf" {
			return storedFile{}, ErrInvalid
		}
		return storedFile{body: data, ctype: pdfType, kind: KindFile, keyPrefix: "files/"}, nil
	}
	if len(data) > maxFileBytes {
		return storedFile{}, ErrInvalid
	}
	if _, err := fileExtension(name); err != nil {
		return storedFile{}, err
	}
	return storedFile{body: data, ctype: contentType, kind: KindFile, keyPrefix: "files/"}, nil
}

// purposeFile accepts a file by its content under its purpose's rules. The
// name and the declared type play no part. The caller holds a decoding
// slot for an image.
func purposeFile(purpose Purpose, data []byte) (storedFile, error) {
	if int64(len(data)) > purpose.MaxBytes {
		return storedFile{}, &PurposeRefusal{Err: ErrTooLarge, Purpose: purpose.Name, MaxBytes: purpose.MaxBytes}
	}
	detected := detectContentType(data)
	if detected == "" && purpose.accepts(csvType) && isText(data) {
		detected = csvType
	}
	if detected == pptxType && !purpose.accepts(pptxType) {
		// A purpose that names no presentation takes one as the ZIP it is.
		detected = zipType
	}
	if detected == "" || !purpose.accepts(detected) {
		return storedFile{}, purpose.typeRefusal()
	}
	if detected == pdfType || detected == docxType || detected == pptxType || detected == zipType || detected == csvType || isFontType(detected) {
		// PDF, DOCX, PPTX, ZIP, CSV and a font are kept as they came (a font
		// is checked by pdf-tools before core uses it:
		// docs/certificate-fonts.md; a ZIP is private and scanned; a CSV is
		// private and read by core alone).
		return storedFile{body: data, ctype: detected, kind: KindFile, keyPrefix: "files/"}, nil
	}
	var img reencodedImage
	var err error
	switch {
	case detected == svgType:
		var clean []byte
		clean, err = sanitizeSVG(data, purpose.Image.maxDimension())
		if errors.Is(err, errSVGTooLarge) {
			return storedFile{}, &PurposeRefusal{Err: ErrTooLarge, Purpose: purpose.Name, MaxBytes: maxSVGBytes}
		}
		// Stored as SVG, sanitized; no sizes (every size is the SVG itself)
		// and no cover colours.
		img = reencodedImage{body: clean, ctype: svgType, coverColors: []string{}}
	case purpose.Image.Reencode && detected == "image/gif":
		img, err = reencodeGIF(data, purpose.Image)
	case purpose.Image.Reencode && isAnimatedWebP(data):
		// Go has no WebP encoder: an animated WebP is kept as uploaded
		// once its structure is checked, without metadata and sizes.
		var clean []byte
		var canvas ImageSize
		clean, canvas, err = cleanAnimatedWebP(data, purpose.Image.maxDimension())
		img = reencodedImage{body: clean, ctype: "image/webp", size: canvas, coverColors: []string{}}
	case purpose.Image.Reencode:
		img, err = reencodeRaster(data, purpose.Image)
	default:
		clean, ctype, err := sanitizeImage(data)
		if err != nil {
			return storedFile{}, err
		}
		return storedFile{body: clean, ctype: ctype, kind: KindImage, keyPrefix: "images/"}, nil
	}
	var tooLarge errImageTooLarge
	switch {
	case errors.As(err, &tooLarge):
		return storedFile{}, &PurposeRefusal{Err: ErrImageTooLarge, Purpose: purpose.Name, MaxPixels: tooLarge.maxPixels}
	case errors.Is(err, ErrInvalid), errors.Is(err, errSVGRefused):
		// The content starts like an accepted type but is not a valid
		// image of it, or an SVG core does not sanitize.
		return storedFile{}, purpose.typeRefusal()
	case err != nil:
		return storedFile{}, err
	}
	// A screenshot may grow during re-encoding. Binding checks the size
	// of the stored image too, so refuse it before staging any object.
	if purpose.Name == PurposeProblemReportImage && int64(len(img.body)) > purpose.MaxBytes {
		return storedFile{}, &PurposeRefusal{Err: ErrTooLarge, Purpose: purpose.Name, MaxBytes: purpose.MaxBytes}
	}
	return imageFile(img), nil
}

// cleanupRejectedUpload deletes what a refused upload wrote: the stored
// sizes written so far (sizes), then the object at key. The staging sweeper
// finds any of them a failure here leaves.
func (s *service) cleanupRejectedUpload(ctx context.Context, staging UploadStagingStore, durableStaging bool, key string, sizes []string, cause error) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if durableStaging {
		if err := staging.ReadyStagedUploadForCleanup(cleanupCtx, key, time.Now().UTC()); err != nil {
			cause = errors.Join(cause, fmt.Errorf("schedule rejected upload cleanup: %w", err))
		}
	}
	for _, size := range sizes {
		if err := s.blobs.Delete(cleanupCtx, size); err != nil {
			return errors.Join(cause, fmt.Errorf("cleanup rejected upload size: %w", err))
		}
	}
	if err := s.objects.Delete(cleanupCtx, key); err != nil {
		// A durable staging row is deliberately retained for the sweeper.
		return errors.Join(cause, fmt.Errorf("cleanup rejected upload blob: %w", err))
	}
	if durableStaging {
		if err := staging.CancelStagedUpload(cleanupCtx, key); err != nil {
			// The object is already absent; retaining the intent is safe and the
			// idempotent sweeper will remove it later.
			return errors.Join(cause, fmt.Errorf("complete rejected upload cleanup: %w", err))
		}
	}
	return cause
}

func (s *service) Get(ctx context.Context, p authz.Principal, id uuid.UUID) (Media, error) {
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeMedia}, authz.Read) {
		return Media{}, ErrForbidden
	}
	m, err := s.media.Get(ctx, id)
	if err != nil {
		return Media{}, err
	}
	if m.Purpose == PurposeProblemReportImage || (m.Visibility == VisibilityPrivate && !s.mayReadPrivate(p, m)) {
		return Media{}, ErrNotFound
	}
	return s.withURL(m), nil
}

// DetailReader decides who sees a Media record whole on GET
// /v1/media/{id}: who uploaded it and the file's name are personal data,
// shown only to who needs them (data minimisation). Every other signed-in
// caller gets the record without them.
type DetailReader interface {
	ShowsDetails(p authz.Principal, m Media) bool
}

// ShowsDetails reports whether p sees m's uploader and name: a Media
// manager (who may list every Media), its uploader, or the service account
// of the product that owns its purpose.
func (s *service) ShowsDetails(p authz.Principal, m Media) bool {
	if s.authz.Allow(p, authz.Resource{Type: authz.TypeMedia}, authz.List) {
		return true
	}
	if uploader, err := uuid.Parse(p.ID); err == nil && uploader != uuid.Nil && uploader == m.UploadedBy && p.Product == "" {
		return true
	}
	purpose, known := s.addresses.Catalogue.Lookup(m.Purpose)
	return known && p.Product != "" && p.Product == purpose.OwningProduct()
}

// mayReadPrivate reports whether p may see a private Media's metadata: a
// privileged admin (who may list all Media), the service account of the
// product whose records use the Media's purpose, or its uploader while it is
// pending, scanning or rejected, so they learn how its scan ended (ADR 0052:
// the uploader is told). Skyforms attaches an Answer file only once it is
// clean, so for Answer files that ends when a record holds it; a Media
// attached while scanning stays readable to its uploader until its scan
// ends, which shows them only their own upload. Attached or detached, the
// owning product decides. A certificate asset's uploader is covered too.
func (s *service) mayReadPrivate(p authz.Principal, m Media) bool {
	if !ownRecordOnly(m.Purpose) && s.authz.Allow(p, authz.Resource{Type: authz.TypeMedia}, authz.List) {
		return true
	}
	if uploader, err := uuid.Parse(p.ID); err == nil && uploader != uuid.Nil && uploader == m.UploadedBy &&
		(m.Status == StatusPending || m.Status == StatusScanning || m.Status == StatusRejected) {
		return true
	}
	purpose, known := s.addresses.Catalogue.Lookup(m.Purpose)
	return known && p.Product != "" && p.Product == purpose.OwningProduct()
}

func (s *service) List(ctx context.Context, p authz.Principal) ([]Media, error) {
	return s.ListLifecycle(ctx, p, lifecycle.CurrentOnly)
}

func (s *service) ListLifecycle(ctx context.Context, p authz.Principal, visibility lifecycle.Visibility) ([]Media, error) {
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeMedia}, authz.List) {
		return nil, ErrForbidden
	}
	items, err := s.media.ListLifecycle(ctx, visibility)
	if err != nil {
		return nil, err
	}
	out := make([]Media, 0, len(items))
	for _, m := range items {
		if !ownRecordOnly(m.Purpose) {
			out = append(out, s.withURL(m))
		}
	}
	return out, nil
}

// ownRecordOnly reports whether a Media of the purpose follows its report or
// submission alone. General media management cannot reveal, archive or restore
// it: core decides on that record who sees it, and an admin may be the
// Entrant's rival.
func ownRecordOnly(purpose string) bool {
	return purpose == PurposeProblemReportImage || purpose == PurposeCompetitionSubmission || slices.Contains(csvPurposes, purpose)
}

func (s *service) managedMedia(ctx context.Context, id uuid.UUID) (Media, error) {
	m, err := s.media.GetIncludingDeleted(ctx, id)
	if err != nil {
		return Media{}, err
	}
	if ownRecordOnly(m.Purpose) {
		return Media{}, ErrNotFound
	}
	return m, nil
}

func (s *service) Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeMedia}, authz.Delete) {
		return ErrForbidden
	}
	if _, err := s.managedMedia(ctx, id); err != nil {
		return err
	}
	return s.media.Archive(ctx, id, lifecycle.ActorID(p.ID))
}

func (s *service) ArchiveOwn(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	uploader := lifecycle.ActorID(p.ID)
	if uploader == nil {
		return ErrInvalid
	}
	m, err := s.managedMedia(ctx, id)
	if err != nil {
		return err
	}
	if m.UploadedBy != *uploader {
		return ErrForbidden
	}
	return s.media.Archive(ctx, id, uploader)
}

func (s *service) Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (Media, error) {
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeMedia}, authz.Delete) {
		return Media{}, ErrForbidden
	}
	m, err := s.managedMedia(ctx, id)
	if err != nil {
		return Media{}, err
	}
	if err := s.media.Restore(ctx, id); err != nil {
		return Media{}, err
	}
	if m.DeletedAt != nil {
		// Restore left the Media with no expiry; its purpose's window starts
		// again now. Should this step fail, the Media is only kept longer.
		purpose, _ := s.addresses.Catalogue.Lookup(m.Purpose)
		if err := s.media.ExpireUnattachedAt(ctx, id, s.pendingExpiry(purpose, time.Now().UTC())); err != nil {
			return Media{}, err
		}
	}
	return s.Get(ctx, p, id)
}

func (s *service) Addresses() Addresses {
	return s.addresses
}

// withURL fills the Media's public address. A private Media has none: it is
// read only through a read link.
func (s *service) withURL(m Media) Media {
	m.Sizes = nil
	if !m.Servable() {
		m.URL = ""
		return m
	}
	m.URL = s.addresses.Object(m.Key)
	m.Sizes = s.addresses.sizes(m)
	return m
}

// Servable reports whether the Media is served from the CDN, so has a
// public address: a private Media never is, nor one whose object is being or
// was purged, nor one waiting for its malware scan (its file is held at a
// key only core knows) or rejected by it. ServableSQL is the same rule in
// SQL; a test keeps the two equal.
func (m Media) Servable() bool {
	return m.Visibility != VisibilityPrivate && m.BlobPurgeStartedAt == nil && m.BlobPurgedAt == nil && m.openable() == nil
}
