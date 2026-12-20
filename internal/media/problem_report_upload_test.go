package media_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// Only synthetic screenshots, kept in memory. No external storage, identity
// provider, scanner or key service is connected.
type reportSources struct {
	current authz.Principal
	team    uuid.UUID
	failure error
}

func (r *reportSources) PrincipalFor(context.Context, uuid.UUID) (authz.Principal, error) {
	return r.current, r.failure
}

func (r *reportSources) ProblemReportOwner(_ context.Context, app string) (uuid.UUID, error) {
	if app != "skyapp" && app != "future-app" {
		return uuid.Nil, nil
	}
	return r.team, nil
}

type imageTestKey struct{ key []byte }

func (k *imageTestKey) WrapKey(_ context.Context, b []byte) (string, int, error) {
	k.key = bytes.Clone(b)
	return "vault:v1:AAAA", 1, nil
}

func (k *imageTestKey) UnwrapKey(context.Context, string) ([]byte, error) {
	return bytes.Clone(k.key), nil
}

type screenshotEnv struct {
	dir             *reportSources
	person          authz.Principal
	store           *media.MemoryStore
	public, private *media.MemoryBlob
	policy          authz.Policy
	options         media.ServiceOptions
}

func newScreenshotEnv() *screenshotEnv {
	person := authz.Principal{ID: uuid.NewString()}
	dir := &reportSources{current: person, team: uuid.New()}
	store := media.NewMemoryStore()
	public, private := media.NewMemoryBlob(), media.NewMemoryBlob()
	policy := authz.DefaultPolicy()
	policy.ProblemReportImages = true
	return &screenshotEnv{dir: dir, person: person, store: store, public: public, private: private, policy: policy,
		options: media.ServiceOptions{ProblemReportImages: true, ProblemReportPeople: dir, ProblemReportApps: dir, Scans: &wakes{},
			Private: &media.PrivateMedia{Storage: media.NewPrivateStorage(private, &imageTestKey{}), LinkKey: bytes.Repeat([]byte{5}, 32), LinkOrigin: "https://example.test", AccessLog: store}}}
}

func (e *screenshotEnv) service() media.Service {
	return media.NewServiceWithOptions(e.store, e.public, authz.NewAuthorizer(e.policy), "https://cdn.example.test", e.options)
}

func TestProblemReportUploadGates(t *testing.T) {
	for label, deny := range map[string]func(*screenshotEnv){
		"switch off":         func(e *screenshotEnv) { e.options.ProblemReportImages = false },
		"authorizer off":     func(e *screenshotEnv) { e.policy.ProblemReportImages = false },
		"nil scanner":        func(e *screenshotEnv) { e.options.Scans = (*wakes)(nil) },
		"nil people":         func(e *screenshotEnv) { e.options.ProblemReportPeople = (*reportSources)(nil) },
		"nil registry":       func(e *screenshotEnv) { e.options.ProblemReportApps = (*reportSources)(nil) },
		"nil access log":     func(e *screenshotEnv) { e.options.Private.AccessLog = (*media.MemoryStore)(nil) },
		"no people":          func(e *screenshotEnv) { e.options.ProblemReportPeople = nil },
		"no registry":        func(e *screenshotEnv) { e.options.ProblemReportApps = nil },
		"inactive":           func(e *screenshotEnv) { e.dir.failure = errors.New("inactive") },
		"role mismatch":      func(e *screenshotEnv) { e.dir.current.ID = uuid.NewString() },
		"account":            func(e *screenshotEnv) { e.person.ServiceAccount = true },
		"product":            func(e *screenshotEnv) { e.person.Product = authz.ProductForms },
		"changed to service": func(e *screenshotEnv) { e.dir.current.ServiceAccount = true },
		"missing owner":      func(e *screenshotEnv) { e.dir.team = uuid.Nil },
		"no private storage": func(e *screenshotEnv) { e.options.Private = nil },
		"nil storage":        func(e *screenshotEnv) { e.options.Private.Storage = nil },
		"no private log":     func(e *screenshotEnv) { e.options.Private.AccessLog = nil },
		"no scanner":         func(e *screenshotEnv) { e.options.Scans = nil },
	} {
		e := newScreenshotEnv()
		deny(e)
		switch label {
		case "inactive", "role mismatch", "account", "product", "changed to service", "missing owner", "authorizer off":
			// These are per-request decisions, not missing infrastructure.
		default:
			if e.service().(interface{ ProblemReportImagesEnabled() bool }).ProblemReportImagesEnabled() {
				t.Fatalf("%s: incomplete gate visible", label)
			}
		}
		file := media.UploadedFile{Name: "capture.png", Data: twoTonePNG(t), ProblemReportApp: "skyapp"}
		_, err := e.service().UploadForPurpose(t.Context(), e.person, media.PurposeProblemReportImage, file)
		if err == nil {
			t.Fatalf("%s allowed", label)
		}
		if label == "switch off" && !errors.Is(err, media.ErrPurposeUnknown) {
			t.Fatalf("switch off: %v", err)
		}
		// A core that cannot take screenshots never tells a person they
		// may not upload one.
		switch label {
		case "nil people", "no people", "nil registry", "no registry":
			if !errors.Is(err, media.ErrPurposeNotAvailable) || errors.Is(err, media.ErrPurposeForbidden) {
				t.Fatalf("%s: %v", label, err)
			}
		case "nil access log", "no private log", "nil storage":
			if !errors.Is(err, media.ErrPrivateMediaDisabled) {
				t.Fatalf("%s: %v", label, err)
			}
		}
		if label == "no private storage" && !errors.Is(err, media.ErrPrivateMediaDisabled) {
			t.Fatalf("private off: %v", err)
		}
		if label == "no scanner" && !errors.Is(err, media.ErrPurposeNeedsScanner) {
			t.Fatalf("scan off: %v", err)
		}
		if got, _ := e.store.List(t.Context()); len(got) != 0 {
			t.Fatalf("%s: unexpected media", label)
		}
	}
	e := newScreenshotEnv()
	for _, app := range []string{"", "other", "future-app"} {
		file := media.UploadedFile{Name: "capture.png", Data: twoTonePNG(t), ProblemReportApp: app}
		if _, err := e.service().UploadForPurpose(t.Context(), e.person, media.PurposeProblemReportImage, file); err == nil {
			t.Fatal("unknown app")
		}
	}
	file := media.UploadedFile{Name: "x.png", Data: twoTonePNG(t), ProblemReportApp: "skyapp"}
	if _, err := e.service().UploadForPurpose(t.Context(), e.person, media.PurposeProfilePicture, file); !errors.Is(err, media.ErrPurposeForbidden) {
		t.Fatalf("app on public purpose: %v", err)
	}
	file.Data = pdfFile()
	if _, err := e.service().UploadForPurpose(t.Context(), e.person, media.PurposeProblemReportImage, file); !errors.Is(err, media.ErrTypeNotAllowed) {
		t.Fatalf("disguised non-image: %v", err)
	}
}

// Off, the screenshot purpose is as unknown as before it existed, by either
// transport, and nothing else about the person or the setup is asked.
func TestProblemReportImagePurposeHiddenWhileOff(t *testing.T) {
	e := newScreenshotEnv()
	e.options.ProblemReportImages = false
	e.dir.failure = errors.New("the directory must not be read")
	svc := e.service()
	file := media.UploadedFile{Name: "capture.png", Data: twoTonePNG(t)}
	for _, name := range []string{media.PurposeProblemReportImage, "no_such_purpose"} {
		var refusal *media.PurposeRefusal
		if _, err := svc.UploadForPurpose(t.Context(), e.person, name, file); !errors.As(err, &refusal) ||
			!errors.Is(err, media.ErrPurposeUnknown) || refusal.Purpose != name {
			t.Fatalf("single step %s: %v", name, err)
		}
		_, err := svc.StartDirectUpload(t.Context(), e.person, media.DirectUploadRequest{Purpose: name, Name: "capture.png", Size: 1024})
		if !errors.As(err, &refusal) || !errors.Is(err, media.ErrPurposeUnknown) || refusal.Purpose != name {
			t.Fatalf("direct %s: %v", name, err)
		}
	}
	if got, _ := e.store.List(t.Context()); len(got) != 0 {
		t.Fatal("stored a screenshot while off")
	}
	if svc.(interface{ ProblemReportImagesEnabled() bool }).ProblemReportImagesEnabled() {
		t.Fatal("routes visible while off")
	}
}

func TestProblemReportImagePrivate(t *testing.T) {
	ctx := t.Context()
	admin := authz.Principal{ID: uuid.NewString(), Groups: []string{"/ADMIN"}}
	for typ, data := range map[string][]byte{
		"image/png":  append(twoTonePNG(t), []byte("GPS-SECRET")...),
		"image/jpeg": withJPEGSegment(cornerJPEG(t), 0xe1, append(orientationEXIF(6), []byte("GPS-SECRET")...)),
	} {
		e := newScreenshotEnv()
		svc := e.service()
		file := media.UploadedFile{Name: "original-name.png", ContentType: "text/plain", Data: data, ProblemReportApp: "skyapp"}
		start := time.Now()
		got, err := svc.UploadForPurpose(ctx, e.person, media.PurposeProblemReportImage, file)
		if err != nil {
			t.Fatal(err)
		}
		if got.Type != typ || got.Status != media.StatusScanning || got.ScanResult != "" || got.Visibility != media.VisibilityPrivate || got.URL != "" || len(got.Sizes) > 0 || got.Name == file.Name || got.Width <= 0 || got.Height <= 0 || got.UploadedBy.String() != e.person.ID {
			t.Fatalf("%s: unexpected screenshot metadata", typ)
		}
		if got.ExpiresAt == nil || got.ExpiresAt.Before(start.Add(24*time.Hour)) || got.ExpiresAt.After(time.Now().Add(24*time.Hour)) {
			t.Fatal("wrong pending expiry")
		}
		if _, ok := e.public.Get(got.Key); ok {
			t.Fatal("public copy")
		}
		obj, ok := got.Sealed()
		if !ok {
			t.Fatal("unencrypted")
		}
		body, err := e.options.Private.Storage.Read(ctx, obj)
		if err != nil || bytes.Equal(body, data) || bytes.Contains(body, []byte("GPS-SECRET")) || bytes.Contains(body, []byte("Exif\x00\x00")) {
			t.Fatalf("metadata or original kept: %v", err)
		}
		for _, p := range []authz.Principal{e.person, admin} {
			if _, err := svc.Get(ctx, p, got.ID); !errors.Is(err, media.ErrNotFound) {
				t.Fatalf("general get: %v", err)
			}
		}
		if rows, err := svc.List(ctx, admin); err != nil || len(rows) != 0 {
			t.Fatal("visible in general list")
		}
		if err := svc.Delete(ctx, admin, got.ID); !errors.Is(err, media.ErrNotFound) {
			t.Fatalf("general deletion: %v", err)
		}
		if _, err := svc.Restore(ctx, admin, got.ID); !errors.Is(err, media.ErrNotFound) {
			t.Fatalf("general restore: %v", err)
		}
		if err := svc.ArchiveOwn(ctx, e.person, got.ID); !errors.Is(err, media.ErrNotFound) {
			t.Fatalf("archive own: %v", err)
		}
		if _, err := svc.IssueReadLink(ctx, admin, got.ID, media.ReadLinkRequest{}); !errors.Is(err, media.ErrNotFound) {
			t.Fatalf("general link: %v", err)
		}
		if _, err := svc.IssueCoreReadLink(ctx, got.ID, got.Purpose, uuid.MustParse(admin.ID)); !errors.Is(err, media.ErrNotFound) {
			t.Fatalf("core link: %v", err)
		}
	}
}

func TestProblemReportImageGrant(t *testing.T) {
	ctx := t.Context()
	e := newScreenshotEnv()
	now := time.Now().UTC().Truncate(time.Second)
	e.options.Private.Now = func() time.Time { return now }
	svc := e.service()
	images := svc.(media.ProblemReportImages)
	app := media.UploadedFile{Name: "capture.png", Data: twoTonePNG(t), ProblemReportApp: "skyapp"}
	m, err := svc.UploadForPurpose(ctx, e.person, media.PurposeProblemReportImage, app)
	if err != nil {
		t.Fatal(err)
	}
	person, report := uuid.MustParse(e.person.ID), uuid.New()
	if _, err := images.IssueProblemReportImageLink(ctx, report, m.ID, person); err == nil {
		t.Fatal("link issued before clean and attached")
	}
	linker := media.NewLinker(e.store)
	if err := linker.CheckLink(ctx, m.ID, media.RoleProblemReportImage); !errors.Is(err, media.ErrNotLinkable) {
		t.Fatal("linkable before clean scan")
	}
	m.Status, m.ScanResult = media.StatusPending, media.ScanClean
	if _, err := e.store.Create(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := linker.CheckLink(ctx, m.ID, media.RoleProblemReportImage); err != nil {
		t.Fatal(err)
	}
	attachment, _, err := e.store.Attach(ctx, media.Attachment{MediaID: m.ID, Owner: media.Owner{Service: authz.ProductCore, Type: "problem_report", ID: report.String()}, Role: media.RoleProblemReportImage})
	if err != nil {
		t.Fatal(err)
	}
	if err := media.NewLinker(e.store).CheckLink(ctx, m.ID, media.RoleProblemReportImage); !errors.Is(err, media.ErrNotLinkable) {
		t.Fatal("linked a second time")
	}
	link, err := images.IssueProblemReportImageLink(ctx, report, m.ID, person)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link.URL)
	if err != nil || u.Path != "/v1/problem-reports/"+report.String()+"/images/"+m.ID.String()+"/content" || !link.ExpiresAt.Equal(now.Add(5*time.Minute)) {
		t.Fatal("wrong link")
	}
	token := u.Query().Get("token")
	if _, err := svc.OpenContent(ctx, m.ID, token, ""); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("generic content: %v", err)
	}
	for _, bad := range [][2]uuid.UUID{{uuid.New(), person}, {report, uuid.New()}, {report, uuid.Nil}} {
		if _, err := images.OpenProblemReportImage(ctx, bad[0], m.ID, bad[1], token, ""); err == nil {
			t.Fatal("link worked for a different report or person")
		}
	}
	content, err := images.OpenProblemReportImage(ctx, report, m.ID, person, token, "")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(content.Body)
	content.Body.Close()
	if err != nil || len(body) == 0 || !strings.HasPrefix(content.Type, "image/") {
		t.Fatal("no content")
	}
	if err := e.store.Detach(ctx, m.ID, attachment.ID, authz.ProductCore); err != nil {
		t.Fatal(err)
	}
	if _, err := images.OpenProblemReportImage(ctx, report, m.ID, person, token, ""); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("detached: %v", err)
	}
	now = link.ExpiresAt
	if _, err := images.OpenProblemReportImage(ctx, report, m.ID, person, token, ""); !errors.Is(err, media.ErrLinkExpired) {
		t.Fatal("expired link")
	}
	if log := e.store.ReadLinkLog(m.ID); len(log) != 1 || len(log[0].Opens) != 1 {
		t.Fatal("wrong access log")
	}
}

func TestProblemReportImageStatus(t *testing.T) {
	ctx := t.Context()
	e := newScreenshotEnv()
	now := time.Now().UTC()
	e.options.Private.Now = func() time.Time { return now }
	svc := e.service()
	status := svc.(interface {
		ProblemReportImagesEnabled() bool
		ProblemReportImageStatus(context.Context, authz.Principal, uuid.UUID) (string, error)
	})
	if !status.ProblemReportImagesEnabled() {
		t.Fatal("complete dependencies not enabled")
	}
	m, err := svc.UploadForPurpose(ctx, e.person, media.PurposeProblemReportImage, media.UploadedFile{Name: "x.png", Data: twoTonePNG(t), ProblemReportApp: "skyapp"})
	if err != nil {
		t.Fatal(err)
	}
	check := func(p authz.Principal, want string) {
		t.Helper()
		got, err := status.ProblemReportImageStatus(ctx, p, m.ID)
		if got != want || (want != "" && err != nil) || (want == "" && !errors.Is(err, media.ErrNotFound)) {
			t.Fatalf("want %q, got %q, %v", want, got, err)
		}
	}
	check(e.person, "scanning")
	other := admin()
	e.dir.current = other
	check(other, "")
	check(e.person, "")
	e.dir.current = e.person
	e.dir.failure = errors.New("inactive")
	check(e.person, "")
	e.dir.failure = nil
	e.dir.team = uuid.Nil
	check(e.person, "")
	e.dir.team = uuid.New()
	e.store.SetScanned(m.ID, media.StatusPending, media.ScanClean)
	check(e.person, "ready")
	now = *m.ExpiresAt
	check(e.person, "")
	now = m.CreatedAt
	for _, state := range []media.Status{media.StatusAttached, media.StatusDetached} {
		e.store.SetScanned(m.ID, state, media.ScanClean)
		check(e.person, "")
	}
	m.Status, m.ScanResult, m.ExpiresAt, m.BlobPurgedAt = media.StatusRejected, media.ScanInfected, nil, &now
	rejected, err := e.store.Create(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	check(e.person, "failed")
	now = rejected.CreatedAt.Add(24 * time.Hour)
	check(e.person, "")
}
