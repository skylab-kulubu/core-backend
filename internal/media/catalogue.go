package media

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/skylab-kulubu/core-backend/config"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// The Media purposes core itself uploads as or links. The catalogue must
// define every one of them (requiredPurposes).
const (
	// PurposeLegacy is the Media purpose of Media uploaded without a purpose
	// and of every Media stored before Media purpose existed. It is internal:
	// a client cannot name it.
	PurposeLegacy = "legacy"
	// PurposeProfilePicture is a person's own profile picture.
	PurposeProfilePicture = "profile_picture"
	// PurposeEventCover is an Event's cover image.
	PurposeEventCover = "event_cover"
	// PurposeEventGallery is a photo in an Event's gallery.
	PurposeEventGallery = "event_gallery"
	// PurposeCertificateAsset is a certificate template's background or
	// image.
	PurposeCertificateAsset = "certificate_asset"
	// PurposeCMSImage is an image on a CMS page.
	PurposeCMSImage = "cms_image"
	// PurposeCMSFile is a document a CMS page offers.
	PurposeCMSFile = "cms_file"
	// PurposeAnswerFile is an Answer file.
	PurposeAnswerFile = "answer_file"
	// PurposeAnswerFileLarge is a large Answer file, sent by Direct upload.
	PurposeAnswerFileLarge = "answer_file_large"
	// PurposeAnswerFileGuest is an Answer file sent to a Skyforms form that
	// takes answers without sign-in. Skyforms' service account uploads it
	// (service_only): it has no uploader, and belongs to no person.
	PurposeAnswerFileGuest = "answer_file_guest"
	// PurposeClubFile is a large club download, sent by Direct upload: the
	// one public purpose that may accept ZIP (zipPurposes). An Event offers
	// it as one of its files (RoleEventFile).
	PurposeClubFile = "club_file"
	// PurposeVideo is an event recording, sent by Direct upload. An Event
	// offers it as one of its videos (RoleEventVideo).
	PurposeVideo = "video"
	// PurposeVideoFrame is a frame of an Event video that core takes itself
	// (FrameWorker) when the video has no uploaded poster: no person uploads
	// one (framePurposes). The video's link shows it (RoleEventVideoFrame).
	PurposeVideoFrame = "video_frame"
	// PurposeEventMap is the map of an Event's place that core draws itself
	// (MapWorker) when the place gets a point: no person uploads one. The
	// Event links it (RoleEventMap).
	PurposeEventMap = "event_map"
	// PurposeCertificateFont is a font a team (or the club) uploads for its
	// certificate templates: the upload as it came, then the copy core
	// keeps once pdf-tools has checked it (docs/certificate-fonts.md). A
	// certificate font links the checked copy (RoleCertificateFont).
	PurposeCertificateFont = "certificate_font"
	// PurposeTeamSubmission is a file a person sends for a team task
	// (docs/team-workspace.md "Tasks"): private, encrypted and scanned.
	// Core links it to the person's submission (RoleTeamSubmission) once it
	// has checked the person uploaded it for that assignment, and gives a
	// read link only to the person and those who review it.
	PurposeTeamSubmission = "team_submission"
	// PurposeTeamResource is a file of a Team's resource library
	// (docs/team-workspace.md "Resources"): private, encrypted and scanned.
	// Core links it to one resource (RoleTeamResource) once it has checked
	// that its uploader may add to the library, and gives a read link only
	// to those who read the resource.
	PurposeTeamResource = "team_resource"
	// PurposeCompetitionSubmission is a file handed in for a Competition's
	// Stage (docs/competition-submissions.md): private, encrypted and
	// scanned. Core links it to a version of the Entrant's submission
	// (RoleCompetitionSubmission) once it has checked who uploaded it, and
	// gives a read link only to the Entrant's people and the organizers.
	PurposeCompetitionSubmission = "competition_submission"
	// PurposeCompetitionAnswerKey is the answer key of a Competition's Stage
	// and PurposeCompetitionPrediction a file of predictions sent for it
	// (docs/competition-predictions.md): a private, encrypted CSV core alone
	// reads. There is no read link to either, so they need no malware scan.
	// Core links a key to its Stage (RoleCompetitionAnswerKey) and a file of
	// predictions to the row it is scored in (RoleCompetitionPrediction), once
	// it has checked who uploaded it.
	PurposeCompetitionAnswerKey  = "competition_answer_key"
	PurposeCompetitionPrediction = "competition_prediction"
	// PurposeProblemReportImage is a private screenshot, linked by core
	// after a clean scan and opened only through its report.
	PurposeProblemReportImage = "problem_report_image"
	// PurposeNewsImage is a News image (docs/news-workflow.md): a version's
	// cover, gallery photo, body image or share image. Public and
	// re-encoded, so its metadata (EXIF, GPS) never reaches the CDN.
	PurposeNewsImage = "news_image"
	// PurposeNewsFile is a News attachment: a PDF, sent by Direct upload
	// and served only once the malware scan finds it clean
	// (ErrCeilingNewsFile).
	PurposeNewsFile = "news_file"
	// PurposeTeamLogo is a Team's logo: public and square, PNG or WebP.
	// Anyone signed in uploads one; core links it to a Team the uploader
	// manages (docs/team-delegation.md "Team profile").
	PurposeTeamLogo = "team_logo"
)

// requiredPurposes are the purposes core refers to in code. A catalogue that
// lacks one stops core at startup.
var requiredPurposes = []string{
	PurposeLegacy, PurposeProfilePicture, PurposeEventCover, PurposeEventGallery, PurposeCertificateAsset,
	PurposeCMSImage, PurposeCMSFile, PurposeAnswerFile, PurposeAnswerFileLarge, PurposeAnswerFileGuest, PurposeClubFile,
	PurposeVideo, PurposeVideoFrame, PurposeEventMap, PurposeCertificateFont, PurposeTeamSubmission, PurposeTeamResource, PurposeCompetitionSubmission, PurposeCompetitionAnswerKey, PurposeCompetitionPrediction, PurposeProblemReportImage,
	PurposeNewsImage, PurposeNewsFile, PurposeTeamLogo,
}

// ErrCatalogueInvalid is a catalogue file core cannot read as one: a field it
// does not know, a value outside the vocabulary, or a missing purpose that
// core refers to.
var ErrCatalogueInvalid = errors.New("media purpose catalogue: invalid")

// Catalogue is the Media purpose catalogue: every Media purpose core accepts
// and the rules each one fixes. The reviewed file is
// config/media-purposes.json.
type Catalogue struct {
	purposes map[string]Purpose
}

// Visibility is where a purpose's Media are served from.
type Visibility string

const (
	// VisibilityPublic Media are served from the CDN.
	VisibilityPublic Visibility = "public"
	// VisibilityPrivate Media are encrypted and never get a public address.
	VisibilityPrivate Visibility = "private"
)

// Attacher is who attaches the Media of a purpose to the records that use
// them.
type Attacher string

const (
	// AttachCore: a core record links the Media, and the database writes its
	// Media attachment.
	AttachCore Attacher = "core"
	// AttachService: another product attaches the Media through the service
	// attach API.
	AttachService Attacher = "service"
)

// OwningProduct is the product whose records use the purpose's Media: core
// for a core purpose, the named service for a service purpose, and empty for
// a service purpose that names none yet. Only the owning product may link
// the purpose's Media.
func (p Purpose) OwningProduct() authz.Product {
	if p.Attach == AttachCore {
		return authz.ProductCore
	}
	return p.Service
}

// Transport is how a purpose's files reach storage.
type Transport string

const (
	// TransportSingleStep files come through core (POST /v1/media).
	TransportSingleStep Transport = "single_step"
	// TransportDirect files go straight to storage by Direct upload.
	TransportDirect Transport = "direct"
)

// Purpose is one Media purpose from the catalogue.
type Purpose struct {
	Name string
	// Uploader is who may upload Media of this purpose.
	Uploader authz.MediaUploader
	// Types are the content types the purpose accepts, detected from the
	// file's content, never from its name or declared type. SVG among them
	// is stored sanitized (sanitizeSVG), as a download.
	Types      []string
	MaxBytes   int64
	Visibility Visibility
	Encrypted  bool
	Scan       bool
	// PendingTTL is how long a Media with no Media attachment is kept. Zero
	// keeps it: only the legacy purpose may, until Media uploaded without a
	// purpose fall to the strict rule.
	PendingTTL time.Duration
	// KeepUntilAttachable opens a service purpose while its product has no
	// service client: its Media are then kept, without an expiry, as Media
	// uploaded without a purpose are. Once the product has a client, new
	// Media follow PendingTTL.
	KeepUntilAttachable bool
	Transport           Transport
	// Attach is who attaches the purpose's Media.
	Attach Attacher
	// Service is the product that attaches the Media of a service purpose
	// through the service attach API: authz.ProductForms or
	// authz.ProductCMS.
	Service authz.Product
	Image   ImageHandling
	// LegacyRules makes the purpose accept what Media uploaded without a
	// purpose were accepted as before Media purpose: see
	// docs/media-lifecycle.md.
	LegacyRules bool
}

// ImageHandling is what core does with a raster image of a purpose:
// re-encode it (Reencode) within MaxDimension (MaxImageDimension when 0)
// and store its Sizes beside it (size name, SizeCard or SizePage, to its
// longer side in pixels).
type ImageHandling struct {
	Reencode     bool           `json:"reencode"`
	MaxDimension int            `json:"max_dimension"`
	Sizes        map[string]int `json:"sizes"`
}

// maxDimension is the longer side a re-encoded image is scaled down to.
func (h ImageHandling) maxDimension() int {
	if h.MaxDimension > 0 {
		return h.MaxDimension
	}
	return MaxImageDimension
}

type catalogueFile struct {
	Purposes map[string]purposeEntry `json:"purposes"`
}

type purposeEntry struct {
	Description string              `json:"description"`
	Upload      authz.MediaUploader `json:"upload"`
	Types       []string            `json:"types"`
	MaxMiB      int64               `json:"max_mib"`
	Visibility  Visibility          `json:"visibility"`
	Encrypted   bool                `json:"encrypted"`
	Scan        bool                `json:"scan"`
	PendingTTL  string              `json:"pending_ttl"`
	KeepUntil   bool                `json:"keep_until_attachable"`
	Transport   Transport           `json:"transport"`
	Attach      Attacher            `json:"attach"`
	Service     authz.Product       `json:"service"`
	Image       *ImageHandling      `json:"image"`
	LegacyRules bool                `json:"legacy_rules"`
}

var purposeName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// catalogueTypes are the content types a purpose may name: the raster
// formats, from the one table the sanitizer and the serving policy share,
// and the other types core knows.
var catalogueTypes = append(rasterContentTypes(), svgType, pdfType, docxType, pptxType, zipType, mp4Type, ttfType, otfType, woff2Type, csvType)

func rasterContentTypes() []string {
	out := make([]string, 0, len(rasterFormats))
	for _, format := range rasterFormats {
		out = append(out, format.contentType)
	}
	return out
}

// LoadCatalogue reads and validates the reviewed catalogue carried in the
// binary. Core refuses to start when it returns an error.
func LoadCatalogue() (Catalogue, error) {
	return ParseCatalogue(config.MediaPurposes)
}

// ParseCatalogue reads a catalogue file and validates it against the hard
// ceilings. A ceiling violation is one of the ErrCeiling errors; anything
// else wrong with the file is ErrCatalogueInvalid.
func ParseCatalogue(data []byte) (Catalogue, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file catalogueFile
	if err := decoder.Decode(&file); err != nil {
		return Catalogue{}, fmt.Errorf("%w: %v", ErrCatalogueInvalid, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Catalogue{}, fmt.Errorf("%w: content after the catalogue", ErrCatalogueInvalid)
	}
	purposes := make(map[string]Purpose, len(file.Purposes))
	for _, name := range slices.Sorted(maps.Keys(file.Purposes)) {
		entry := file.Purposes[name]
		// Validate the declared size before shifting MiB into bytes, where
		// an out-of-range value could wrap to the permitted size.
		if name == PurposeProblemReportImage && entry.MaxMiB != problemReportImageMiB {
			return Catalogue{}, fmt.Errorf("%s: %w", name, ErrCeilingProblemReportImage)
		}
		p, err := entry.purpose(name)
		if err != nil {
			return Catalogue{}, fmt.Errorf("%w: %s: %v", ErrCatalogueInvalid, name, err)
		}
		if err := checkCeilings(p); err != nil {
			return Catalogue{}, err
		}
		purposes[name] = p
	}
	for _, name := range requiredPurposes {
		if _, ok := purposes[name]; !ok {
			return Catalogue{}, fmt.Errorf("%w: no %s purpose, which core refers to", ErrCatalogueInvalid, name)
		}
	}
	for service, roles := range rolePurposes {
		for role, accepted := range roles {
			for _, name := range accepted {
				if purposes[name].OwningProduct() != service {
					return Catalogue{}, fmt.Errorf("%w: %s, which the %s role %s accepts, is not attached by %s",
						ErrCatalogueInvalid, name, service, role, service)
				}
			}
		}
	}
	return Catalogue{purposes: purposes}, nil
}

func (e purposeEntry) purpose(name string) (Purpose, error) {
	p := Purpose{
		Name: name, Uploader: e.Upload, Types: e.Types, MaxBytes: e.MaxMiB << 20,
		Visibility: e.Visibility, Encrypted: e.Encrypted, Scan: e.Scan,
		Transport: e.Transport, Attach: e.Attach, Service: e.Service, LegacyRules: e.LegacyRules,
		KeepUntilAttachable: e.KeepUntil,
	}
	if e.Image != nil {
		p.Image = *e.Image
	}
	if !purposeName.MatchString(name) {
		return Purpose{}, errors.New("a purpose name is lowercase letters, digits and underscores")
	}
	if !e.Upload.Known() {
		return Purpose{}, fmt.Errorf("unknown upload rule %q", e.Upload)
	}
	switch e.Visibility {
	case VisibilityPublic:
		if e.Encrypted {
			return Purpose{}, errors.New("a public purpose is served from the CDN and cannot be encrypted")
		}
	case VisibilityPrivate:
	default:
		return Purpose{}, fmt.Errorf("unknown visibility %q", e.Visibility)
	}
	if e.Transport != TransportSingleStep && e.Transport != TransportDirect {
		return Purpose{}, fmt.Errorf("unknown transport %q", e.Transport)
	}
	if e.Attach != AttachCore && e.Attach != AttachService {
		return Purpose{}, fmt.Errorf("unknown attach %q", e.Attach)
	}
	if e.Service != "" {
		if e.Attach != AttachService {
			return Purpose{}, errors.New("only a service purpose names the service that attaches it")
		}
		if _, known := rolePurposes[e.Service]; !known || e.Service == authz.ProductCore {
			return Purpose{}, fmt.Errorf("unknown service %q", e.Service)
		}
	}
	if e.KeepUntil && (e.Service == "" || e.Visibility != VisibilityPublic || e.Scan) {
		return Purpose{}, errors.New("only a public purpose a product attaches, with no scan, is kept until the product can attach it")
	}
	if e.PendingTTL == "none" {
		if !e.LegacyRules {
			return Purpose{}, errors.New("only the legacy rules keep a pending Media forever")
		}
	} else {
		ttl, err := time.ParseDuration(e.PendingTTL)
		if err != nil || ttl <= 0 {
			return Purpose{}, fmt.Errorf("pending_ttl %q is not a positive duration", e.PendingTTL)
		}
		p.PendingTTL = ttl
	}
	if e.LegacyRules {
		if name != PurposeLegacy {
			return Purpose{}, fmt.Errorf("only the %s purpose follows the legacy rules", PurposeLegacy)
		}
		if len(e.Types) > 0 || e.MaxMiB != 0 || e.Visibility != VisibilityPublic || e.Transport != TransportSingleStep {
			return Purpose{}, errors.New("the legacy rules fix types and size; the purpose is public and single_step")
		}
	} else {
		if len(e.Types) == 0 {
			return Purpose{}, errors.New("no types")
		}
		for i, t := range e.Types {
			if !slices.Contains(catalogueTypes, t) {
				return Purpose{}, fmt.Errorf("unknown type %q", t)
			}
			if slices.Contains(e.Types[:i], t) {
				return Purpose{}, fmt.Errorf("type %q named twice", t)
			}
		}
		if e.MaxMiB <= 0 {
			return Purpose{}, errors.New("max_mib is not positive")
		}
	}
	if p.Image.MaxDimension < 0 {
		return Purpose{}, errors.New("max_dimension is negative")
	}
	largest := p.Image.MaxDimension
	if largest == 0 {
		largest = MaxImageDimension
	}
	for name, size := range p.Image.Sizes {
		if !slices.Contains(imageSizes, name) {
			return Purpose{}, fmt.Errorf("size %q is not one clients can ask for (%v)", name, imageSizes)
		}
		if size <= 0 || size > largest {
			return Purpose{}, fmt.Errorf("size %q is %d px, outside 1..%d", name, size, largest)
		}
	}
	return p, nil
}

// purposesWithSizes are the purposes whose images get sizes, in name
// order.
func (c Catalogue) purposesWithSizes() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(c.purposes)) {
		if len(c.purposes[name].Image.Sizes) > 0 {
			out = append(out, name)
		}
	}
	return out
}

// accepts reports whether the purpose accepts content of the type.
func (p Purpose) accepts(contentType string) bool {
	return slices.Contains(p.Types, contentType)
}

// typeRefusal refuses content the purpose does not accept.
func (p Purpose) typeRefusal() error {
	return &PurposeRefusal{Err: ErrTypeNotAllowed, Purpose: p.Name, AllowedTypes: p.Types}
}

// Lookup returns the Media purpose with this name.
func (c Catalogue) Lookup(name string) (Purpose, bool) {
	p, ok := c.purposes[name]
	return p, ok
}
