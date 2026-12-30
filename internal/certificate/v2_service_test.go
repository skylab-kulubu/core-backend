package certificate_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func versionedLayout(label string) certificate.Layout {
	return certificate.Layout{
		Width: 1123, Height: 794, Orientation: "landscape", BackgroundColor: "#ffffff",
		Elements: []certificate.Element{
			{ID: "label", Kind: "staticText", Text: label, X: 10, Y: 10, Width: 400, Height: 40, FontSize: 20, FontWeight: 500, Color: "#111111", Align: "left"},
			{ID: "name", Kind: "recipientName", X: 100, Y: 200, Width: 800, Height: 80, FontSize: 48, FontWeight: 700, Color: "#111111", Align: "center"},
			{ID: "event", Kind: "eventName", X: 100, Y: 320, Width: 800, Height: 60, FontSize: 28, FontWeight: 500, Color: "#111111", Align: "center"},
			{ID: "qr", Kind: "verificationQr", X: 900, Y: 600, Width: 130, Height: 130},
		},
	}
}

func TestQueuedIssuancePinsVersionAndKeepsPublicDTOPrivate(t *testing.T) {
	ctx := context.Background()
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	store := certificate.NewMemoryStore()
	authorizer := authz.NewAuthorizer(authz.DefaultPolicy())
	ticketService := ticket.NewService(tickets, events, authorizer, users)
	render := &recRender{}
	service := certificate.NewServiceWithOptions(store, tickets, events, users, authorizer, render, &recMail{}, certificate.Options{
		PublicAPIOrigin: "https://api.example.test", VerifyOrigin: "https://skyl.app/c", Templates: store, Jobs: store,
	})

	// Still running: it ends tomorrow.
	start, end := time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	ev, err := events.Create(ctx, event.Event{Name: "Gelecek Zirvesi", Location: "YTÜ", OwnerTeam: "ARTLAB", AttendanceRule: certificate.RuleOnce, StartDate: &start, EndDate: &end})
	if err != nil {
		t.Fatal(err)
	}
	day, _ := events.CreateDay(ctx, event.Day{EventID: ev.ID, Name: "Gün"})
	session, _ := events.CreateSession(ctx, event.Session{EventDayID: day.ID, Title: "Oturum", CertificateCounted: true, SpeakerName: "Ada", SessionType: "PRESENTATION"})
	ownerID := uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	if _, _, err := users.Upsert(ctx, user.User{ID: ownerID, Email: "private@example.com", FirstName: "Ada", LastName: "Lovelace"}); err != nil {
		t.Fatal(err)
	}
	item, err := ticketService.Apply(ctx, authz.Principal{ID: ownerID.String()}, ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	leader := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/ARTLAB/LIDERLER"}}
	if _, err := ticketService.CheckIn(ctx, leader, item.ID, session.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := service.RecomputeTicket(ctx, item.ID); err != nil || got != nil {
		t.Fatalf("check-in must not issue: %v %+v", err, got)
	}

	template, err := store.CreateTemplate(ctx, certificate.Template{ID: uuid.New(), Name: "ARTLAB", OwnerTeam: "ARTLAB", SourceKind: "figma", DraftLayout: versionedLayout("VERSION ONE")})
	if err != nil {
		t.Fatal(err)
	}
	versionOne, err := store.CreateVersion(ctx, certificate.TemplateVersion{ID: uuid.New(), TemplateID: template.ID, Layout: template.DraftLayout, Checksum: "one"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetBinding(ctx, certificate.Binding{ID: uuid.New(), Scope: certificate.ScopeOwnerTeam, ScopeKey: "ARTLAB", TemplateID: template.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Finalize(ctx, leader, ev.ID); !errors.Is(err, certificate.ErrConflict) {
		t.Fatalf("active event finalization: %v", err)
	}
	// The Event ends: Attendance finalization opens (no Pasif step).
	ended := time.Now().Add(-time.Minute)
	ev.EndDate = &ended
	ev, err = events.Update(ctx, ev)
	if err != nil {
		t.Fatal(err)
	}

	batch, err := service.Finalize(ctx, leader, ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if batch.TotalCount != 1 || batch.TemplateVersionID != versionOne.ID || render.html != "" {
		t.Fatalf("queued batch %+v render=%q", batch, render.html)
	}

	template.DraftLayout = versionedLayout("VERSION TWO")
	if _, err := store.UpdateTemplate(ctx, template); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateVersion(ctx, certificate.TemplateVersion{ID: uuid.New(), TemplateID: template.ID, Layout: template.DraftLayout, Checksum: "two"}); err != nil {
		t.Fatal(err)
	}
	if processed, err := service.ProcessNext(ctx, 10); err != nil || processed != 1 {
		t.Fatalf("processed=%d err=%v", processed, err)
	}
	if !strings.Contains(render.html, "VERSION ONE") || strings.Contains(render.html, "VERSION TWO") {
		t.Fatalf("batch did not pin version: %s", render.html)
	}

	listed, err := service.ListByEvent(ctx, leader, ev.ID)
	if err != nil || len(listed) != 1 {
		t.Fatalf("listed: %v %+v", err, listed)
	}
	issued := listed[0]
	if len(issued.Serial) != 32 || issued.VerifyURL != "https://skyl.app/c/"+issued.Serial {
		t.Fatalf("serial/verify %q %q", issued.Serial, issued.VerifyURL)
	}
	public, err := service.Verify(ctx, issued.Serial)
	if err != nil || public.Status != "valid" {
		t.Fatalf("verify: %v %+v", err, public)
	}
	raw, _ := json.Marshal(public)
	for _, forbidden := range []string{"private@example.com", "ticketId", "ownerId", "templateVersionId"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("public response leaks %q: %s", forbidden, raw)
		}
	}
	reissue, err := service.Reissue(ctx, leader, issued.Serial, certificate.ReissueInput{})
	if err != nil || reissue.Reason != "reissue" {
		t.Fatalf("queue reissue: %v %+v", err, reissue)
	}
	if processed, err := service.ProcessNext(ctx, 10); err != nil || processed != 1 {
		t.Fatalf("process reissue: processed=%d err=%v", processed, err)
	}
	listed, err = service.ListByEvent(ctx, leader, ev.ID)
	if err != nil || len(listed) != 2 {
		t.Fatalf("reissued list: %v %+v", err, listed)
	}
	activeCount := 0
	for _, candidate := range listed {
		if candidate.RevokedAt == nil {
			activeCount++
			if candidate.Serial == issued.Serial {
				t.Fatal("reissue must create a new serial")
			}
		}
	}
	if activeCount != 1 {
		t.Fatalf("want exactly one active certificate, got %d", activeCount)
	}
	if _, err := service.Finalize(ctx, leader, ev.ID); !errors.Is(err, certificate.ErrConflict) {
		t.Fatalf("second finalization: %v", err)
	}
}

// The organizer's preview and the certificate print the same single day for a
// one-day Event.
func TestOneDayEventPrintsOneDate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAttendanceFixture(t, certificate.RuleOnce)
	render := &recRender{}
	f.svc = certificate.NewServiceWithOptions(f.store, f.tickets, f.events, f.users, authz.NewAuthorizer(authz.DefaultPolicy()), render, &recMail{}, certificate.Options{
		PublicAPIOrigin: "https://api.example.test", VerifyOrigin: "https://skyl.app/c", Templates: f.store, Jobs: f.store,
	})
	start := time.Date(2026, 5, 15, 15, 0, 0, 0, time.UTC) // 18.00 in Istanbul
	end := start.Add(2 * time.Hour)
	f.ev.StartDate, f.ev.EndDate = &start, &end
	if _, err := f.events.Update(ctx, f.ev); err != nil {
		t.Fatal(err)
	}
	layout := versionedLayout("V2")
	layout.Elements = append(layout.Elements, certificate.Element{ID: "dates", Kind: "eventDates", X: 100, Y: 400, Width: 800, Height: 60, FontSize: 28, FontWeight: 500, Color: "#111111", Align: "center"})
	template, err := f.store.CreateTemplate(ctx, certificate.Template{ID: uuid.New(), Name: "Tarihli", OwnerTeam: "ARTLAB", SourceKind: "sky", DraftLayout: layout})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateVersion(ctx, certificate.TemplateVersion{ID: uuid.New(), TemplateID: template.ID, Layout: layout, Checksum: "dates"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SetBinding(ctx, certificate.Binding{ID: uuid.New(), Scope: certificate.ScopeEvent, ScopeKey: f.ev.ID.String(), TemplateID: template.ID}); err != nil {
		t.Fatal(err)
	}
	f.member(t, "Ayşe", "Yılmaz", "Talk 1")

	printed := func(label string) {
		t.Helper()
		if n := strings.Count(render.html, "15.05.2026"); n != 1 {
			t.Errorf("%s prints the date %d times, want 1", label, n)
		}
		render.html = ""
	}
	if _, err := f.svc.PreviewEvent(ctx, f.leader, f.ev.ID); err != nil {
		t.Fatal(err)
	}
	printed("preview")
	if batch, err := f.svc.Finalize(ctx, f.leader, f.ev.ID); err != nil || batch.TotalCount != 1 {
		t.Fatalf("finalize %v %+v", err, batch)
	}
	processAll(t, f)
	printed("certificate")
}

func TestLayoutValidationRejectsUnknownOrMissingRequiredElements(t *testing.T) {
	layout := versionedLayout("ok")
	layout.Elements[0].Kind = "rawHtml"
	if !errors.Is(certificate.ValidateLayout(layout), certificate.ErrInvalid) {
		t.Fatal("raw html must be rejected")
	}
	if got := problemCode(certificate.ValidateLayout(layout)); got != certificate.CodeLayoutElementKind {
		t.Fatalf("raw html code = %q", got)
	}
	layout = versionedLayout("ok")
	layout.Elements = []certificate.Element{layout.Elements[0], layout.Elements[2], layout.Elements[3]}
	if !errors.Is(certificate.ValidateLayout(layout), certificate.ErrInvalid) {
		t.Fatal("the recipient's name must be required")
	}
	if got := problemCode(certificate.ValidateLayout(layout)); got != certificate.CodeLayoutRecipientMissing {
		t.Fatalf("missing recipient code = %q", got)
	}
}

// The Event's name is optional (ADR-0040): a background
// may print it already. The recipient and the QR or the serial stay required.
func TestLayoutWithoutEventNameIsValid(t *testing.T) {
	layout := versionedLayout("ok")
	layout.Elements = []certificate.Element{layout.Elements[0], layout.Elements[1], layout.Elements[3]}
	if err := certificate.ValidateLayout(layout); err != nil {
		t.Fatalf("a layout without the Event's name: %v", err)
	}
	layout.Elements = layout.Elements[:2]
	if got := problemCode(certificate.ValidateLayout(layout)); got != certificate.CodeLayoutNotVerifiable {
		t.Fatalf("neither QR nor serial: code = %q", got)
	}
}

// problemCode is the code an InvalidError carries, "" for any other error.
func problemCode(err error) string {
	var refused *certificate.InvalidError
	if errors.As(err, &refused) {
		return refused.Code
	}
	return ""
}

// The verification QR is optional (ADR-0040): a layout
// without one is valid and renders with no image, its serial still printed.
func TestLayoutWithoutVerificationQrIsValid(t *testing.T) {
	layout := versionedLayout("ok")
	layout.Elements = append(layout.Elements[:3], certificate.Element{ID: "serial", Kind: "serial", X: 10, Y: 700, Width: 500, Height: 30, FontSize: 12})
	if err := certificate.ValidateLayout(layout); err != nil {
		t.Fatalf("a layout without the QR: %v", err)
	}
	// Neither the QR nor the serial: a paper copy could not be verified.
	noSerial := layout
	noSerial.Elements = layout.Elements[:3]
	if !errors.Is(certificate.ValidateLayout(noSerial), certificate.ErrInvalid) {
		t.Fatal("a layout with neither the QR nor the serial was valid")
	}
	html, err := certificate.LayoutHTML(context.Background(), layout, certificate.PreviewData{RecipientName: "Ada", EventName: "ARTLAB", Serial: "ABC123"}, "https://skyl.app/c/ABC123", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html, "<img") || strings.Contains(html, "data:image/png") {
		t.Fatal("a layout without the QR rendered an image")
	}
	if !strings.Contains(html, "ABC123") {
		t.Fatal("the serial is not printed")
	}
}

func TestPrivilegedUserCanEditSystemDefaultTemplate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := certificate.NewMemoryStore()
	service := certificate.NewServiceWithOptions(
		store,
		ticket.NewMemoryStore(),
		event.NewMemoryStore(),
		user.NewMemoryStore(),
		authz.NewAuthorizer(authz.DefaultPolicy()),
		nil,
		nil,
		certificate.Options{Templates: store},
	)

	systemTemplate, err := store.CreateTemplate(ctx, certificate.Template{
		ID:          uuid.New(),
		Name:        "SKY LAB Varsayılan Sertifika",
		SourceKind:  "sky",
		SourceRef:   "system-default",
		DraftLayout: versionedLayout("DEFAULT"),
		System:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	draft := certificate.TemplateDraft{
		Name:       "SKY LAB Güncel Sertifika",
		SourceKind: "sky",
		SourceRef:  "system-default",
		Layout:     versionedLayout("UPDATED DEFAULT"),
	}
	admin := authz.Principal{ID: uuid.NewString(), Groups: []string{"/ADMIN"}}

	updated, err := service.UpdateTemplate(ctx, admin, systemTemplate.ID, draft)
	if err != nil {
		t.Fatalf("privileged system template update: %v", err)
	}
	if updated.Name != draft.Name || !updated.System {
		t.Fatalf("updated template %+v", updated)
	}

	member := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB"}}
	if _, err := service.UpdateTemplate(ctx, member, systemTemplate.ID, draft); !errors.Is(err, certificate.ErrForbidden) {
		t.Fatalf("member system template update: %v", err)
	}
}
