package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

func scheduleApp(t *testing.T, ident authn.Identity, events event.Store, seasons season.Store) *fiber.App {
	t.Helper()
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	evSvc := event.NewService(events, az)
	seSvc := season.NewService(seasons, az)
	eh := NewEventHandler(evSvc)
	sh := NewSeasonHandler(seSvc, evSvc)
	sch := NewScheduleHandler(evSvc)
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		if ident.ID != uuid.Nil || len(ident.Groups) > 0 {
			c.Locals(authn.LocalsIdentity, ident)
		}
		return c.Next()
	})
	app.Post("/v1/events", eh.Create)
	app.Get("/v1/events/:id", eh.Get)
	app.Delete("/v1/events/:id", eh.Delete)
	app.Post("/v1/events/:id/restore", eh.Restore)
	app.Patch("/v1/events/:id", eh.Update)
	app.Get("/v1/events/:id/certificate-rule", eh.CertificateRule)
	app.Put("/v1/events/:id/certificate-rule", eh.SetCertificateRule)
	app.Get("/v1/seasons", sh.List)
	app.Post("/v1/seasons", sh.Create)
	app.Get("/v1/seasons/:id", sh.Get)
	app.Put("/v1/seasons/:id", sh.Update)
	app.Patch("/v1/seasons/:id", sh.Update)
	app.Delete("/v1/seasons/:id", sh.Delete)
	app.Post("/v1/seasons/:id/restore", sh.Restore)
	app.Get("/v1/seasons/:id/events", sh.ListEvents)
	app.Post("/v1/seasons/:id/events/:eventId", sh.AssignEvent)
	app.Get("/v1/events/:eventId/days", sch.ListDays)
	app.Post("/v1/event-days", sch.CreateDay)
	app.Get("/v1/event-days/:id", sch.GetDay)
	app.Delete("/v1/event-days/:id", sch.DeleteDay)
	app.Post("/v1/event-days/:id/restore", sch.RestoreDay)
	app.Get("/v1/event-days/:id/sessions", sch.ListSessions)
	app.Get("/v1/event-days/:id/current-session", sch.CurrentSession)
	app.Post("/v1/sessions", sch.CreateSession)
	app.Get("/v1/sessions/:id", sch.GetSession)
	app.Put("/v1/sessions/:id", sch.UpdateSession)
	app.Delete("/v1/sessions/:id", sch.DeleteSession)
	app.Post("/v1/sessions/:id/restore", sch.RestoreSession)
	app.Get("/v1/sessions/:id/qr", sch.SessionQR)
	return app
}

func TestPublicSeasonListAndLeaderDaySession(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	seasons := season.NewMemoryStore()
	yk := authn.Identity{ID: uuid.MustParse("11111111-1111-1111-1111-111111111111"), Groups: []string{"/UYELER/YK"}}
	app := scheduleApp(t, yk, events, seasons)

	req := httptest.NewRequest(fiber.MethodPost, "/v1/seasons", strings.NewReader(`{"name":"2026-2027","active":true}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("season status %d body %s", resp.StatusCode, body)
	}
	var createdSeason season.Season
	if err := json.NewDecoder(resp.Body).Decode(&createdSeason); err != nil {
		t.Fatal(err)
	}

	public := scheduleApp(t, authn.Identity{}, events, seasons)
	resp, err = public.Test(httptest.NewRequest(fiber.MethodGet, "/v1/seasons", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("public seasons %d", resp.StatusCode)
	}

	leader := authn.Identity{ID: uuid.MustParse("22222222-2222-2222-2222-222222222222"), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	app = scheduleApp(t, leader, events, seasons)
	req = httptest.NewRequest(fiber.MethodPost, "/v1/events", strings.NewReader(
		`{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("event status %d body %s", resp.StatusCode, body)
	}
	var ev event.Event
	if err := json.NewDecoder(resp.Body).Decode(&ev); err != nil {
		t.Fatal(err)
	}

	req = httptest.NewRequest(fiber.MethodPost, "/v1/seasons/"+createdSeason.ID.String()+"/events/"+ev.ID.String(), nil)
	resp, err = app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("assign status %d body %s", resp.StatusCode, body)
	}

	req = httptest.NewRequest(fiber.MethodPost, "/v1/event-days", strings.NewReader(
		`{"eventId":"`+ev.ID.String()+`","name":"Day 1"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("day status %d body %s", resp.StatusCode, body)
	}
	var day event.Day
	if err := json.NewDecoder(resp.Body).Decode(&day); err != nil {
		t.Fatal(err)
	}

	req = httptest.NewRequest(fiber.MethodPost, "/v1/sessions", strings.NewReader(
		`{"eventDayId":"`+day.ID.String()+`","title":"Talk","speakerName":"Ada","sessionType":"PRESENTATION"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("session status %d body %s", resp.StatusCode, body)
	}

	resp, err = public.Test(httptest.NewRequest(fiber.MethodGet, "/v1/events/"+ev.ID.String()+"/days", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("public days %d", resp.StatusCode)
	}
}

func TestSeasonEventsHideDoorStaffExceptFromAssigners(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	events := event.NewMemoryStore()
	seasons := season.NewMemoryStore()
	createdSeason, err := seasons.Create(ctx, season.Season{Name: "2026", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	staffID := uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	if _, err := events.Create(ctx, event.Event{
		Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", SeasonID: &createdSeason.ID,
		DoorStaffIDs: []uuid.UUID{staffID},
	}); err != nil {
		t.Fatal(err)
	}
	path := "/v1/seasons/" + createdSeason.ID.String() + "/events"

	for name, ident := range map[string]authn.Identity{
		"anonymous": {},
		"member":    {ID: uuid.New(), Groups: []string{"/UYELER/ARGE/WEBLAB"}},
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := scheduleApp(t, ident, events, seasons).Test(
				httptest.NewRequest(fiber.MethodGet, path, nil),
			)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), staffID.String()) || strings.Contains(string(body), "doorStaffIds") {
				t.Fatalf("leaked door staff: %s", body)
			}
		})
	}

	resp, err := scheduleApp(t, yk(), events, seasons).Test(
		httptest.NewRequest(fiber.MethodGet, path, nil),
	)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), staffID.String()) {
		t.Fatalf("assigner missing door staff: %s", body)
	}
}

func TestCurrentSessionAndQRHTTP(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	leader := authn.Identity{ID: uuid.MustParse("22222222-2222-2222-2222-222222222222"), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	app := scheduleApp(t, leader, events, season.NewMemoryStore())
	req := httptest.NewRequest(fiber.MethodPost, "/v1/events", strings.NewReader(
		`{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("event %d %s", resp.StatusCode, body)
	}
	var ev event.Event
	if err := json.NewDecoder(resp.Body).Decode(&ev); err != nil {
		t.Fatal(err)
	}
	dayReq := httptest.NewRequest(fiber.MethodPost, "/v1/event-days", strings.NewReader(
		`{"eventId":"`+ev.ID.String()+`","name":"Day 1"}`,
	))
	dayReq.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(dayReq)
	if err != nil {
		t.Fatal(err)
	}
	var day event.Day
	if err := json.NewDecoder(resp.Body).Decode(&day); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 9, 17, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	body := `{"eventDayId":"` + day.ID.String() + `","title":"Talk","speakerName":"Ada","sessionType":"PRESENTATION","startTime":"` + start.Format(time.RFC3339) + `","endTime":"` + end.Format(time.RFC3339) + `"}`
	sessReq := httptest.NewRequest(fiber.MethodPost, "/v1/sessions", strings.NewReader(body))
	sessReq.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(sessReq)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("session %d %s", resp.StatusCode, raw)
	}
	var sess event.Session
	if err := json.NewDecoder(resp.Body).Decode(&sess); err != nil {
		t.Fatal(err)
	}

	curPath := "/v1/event-days/" + day.ID.String() + "/current-session?at=" + start.Add(20*time.Minute).Format(time.RFC3339)
	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, curPath, nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("current %d %s", resp.StatusCode, raw)
	}
	var cur event.Current
	if err := json.NewDecoder(resp.Body).Decode(&cur); err != nil {
		t.Fatal(err)
	}
	if !cur.ClockMatch || cur.Session == nil || cur.Session.ID != sess.ID {
		t.Fatalf("current %+v", cur)
	}

	qrResp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/sessions/"+sess.ID.String()+"/qr", nil))
	if err != nil {
		t.Fatal(err)
	}
	if qrResp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(qrResp.Body)
		t.Fatalf("qr %d %s", qrResp.StatusCode, raw)
	}
	if ct := qrResp.Header.Get("Content-Type"); !strings.Contains(ct, "image/png") {
		t.Fatalf("content-type %s", ct)
	}
}

func TestSessionQRLogoOverlaysClubMark(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	leader := authn.Identity{ID: uuid.MustParse("22222222-2222-2222-2222-222222222222"), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	app := scheduleApp(t, leader, events, season.NewMemoryStore())
	req := httptest.NewRequest(fiber.MethodPost, "/v1/events", strings.NewReader(
		`{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("event %d %s", resp.StatusCode, body)
	}
	var ev event.Event
	if err := json.NewDecoder(resp.Body).Decode(&ev); err != nil {
		t.Fatal(err)
	}
	dayReq := httptest.NewRequest(fiber.MethodPost, "/v1/event-days", strings.NewReader(
		`{"eventId":"`+ev.ID.String()+`","name":"Day 1"}`,
	))
	dayReq.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(dayReq)
	if err != nil {
		t.Fatal(err)
	}
	var day event.Day
	if err := json.NewDecoder(resp.Body).Decode(&day); err != nil {
		t.Fatal(err)
	}
	sessReq := httptest.NewRequest(fiber.MethodPost, "/v1/sessions", strings.NewReader(
		`{"eventDayId":"`+day.ID.String()+`","title":"Talk","speakerName":"Ada","sessionType":"PRESENTATION"}`,
	))
	sessReq.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(sessReq)
	if err != nil {
		t.Fatal(err)
	}
	var sess event.Session
	if err := json.NewDecoder(resp.Body).Decode(&sess); err != nil {
		t.Fatal(err)
	}

	path := "/v1/sessions/" + sess.ID.String() + "/qr"
	plainResp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(plainResp.Body)
	if err != nil {
		t.Fatal(err)
	}
	logoResp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path+"?logo=1&size=256", nil), slowRequest)
	if err != nil {
		t.Fatal(err)
	}
	if logoResp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(logoResp.Body)
		t.Fatalf("logo qr %d %s", logoResp.StatusCode, raw)
	}
	if ct := logoResp.Header.Get("Content-Type"); !strings.Contains(ct, "image/png") {
		t.Fatalf("content-type %s", ct)
	}
	withLogo, err := io.ReadAll(logoResp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if len(withLogo) < 8 || string(withLogo[:4]) != "\x89PNG" {
		t.Fatalf("not png len=%d", len(withLogo))
	}
	if bytes.Equal(plain, withLogo) {
		t.Fatal("logo overlay should change the png")
	}
}

func TestRestoreSessionWithLegacyTimingIsConflictWhileClientTimingIsBadRequest(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	leader := authn.Identity{ID: uuid.MustParse("44444444-4444-4444-4444-444444444444"), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	app := scheduleApp(t, leader, events, season.NewMemoryStore())
	ctx := context.Background()

	ev, err := events.Create(ctx, event.Event{Name: "Program", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	day, err := events.CreateDay(ctx, event.Day{EventID: ev.ID, Name: "Gün 1"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 10, 6, 14, 0, 0, 0, time.UTC)
	end := start.Add(-time.Hour)
	// Written before today's timing rule: it ends before it starts.
	legacy, err := events.CreateSession(ctx, event.Session{
		EventDayID: day.ID, Title: "Talk", SpeakerName: "Ada", SessionType: "PRESENTATION",
		StartTime: &start, EndTime: &end,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := events.ArchiveSession(ctx, legacy.ID, nil); err != nil {
		t.Fatal(err)
	}

	send := func(method, path, body string) (int, string) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, reader)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}

	if status, body := send(fiber.MethodPost, "/v1/sessions/"+legacy.ID.String()+"/restore", ""); status != fiber.StatusConflict {
		t.Fatalf("restore of a legacy session with invalid timing: status %d body %s, want 409", status, body)
	}

	badTiming := `"startTime":"` + start.Format(time.RFC3339) + `","endTime":"` + end.Format(time.RFC3339) + `"`
	if status, body := send(fiber.MethodPost, "/v1/sessions",
		`{"eventDayId":"`+day.ID.String()+`","title":"Talk","speakerName":"Ada","sessionType":"PRESENTATION",`+badTiming+`}`,
	); status != fiber.StatusBadRequest {
		t.Fatalf("create with invalid timing: status %d body %s, want 400", status, body)
	}
	current, err := events.CreateSession(ctx, event.Session{
		EventDayID: day.ID, Title: "Talk", SpeakerName: "Ada", SessionType: "PRESENTATION",
	})
	if err != nil {
		t.Fatal(err)
	}
	if status, body := send(fiber.MethodPut, "/v1/sessions/"+current.ID.String(),
		`{"title":"Talk","speakerName":"Ada","sessionType":"PRESENTATION",`+badTiming+`}`,
	); status != fiber.StatusBadRequest {
		t.Fatalf("update with invalid timing: status %d body %s, want 400", status, body)
	}
}

func TestUpdateSessionKeepsCancelledWhenBodyOmitsIt(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	leader := authn.Identity{ID: uuid.MustParse("44444444-4444-4444-4444-444444444444"), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	app := scheduleApp(t, leader, events, season.NewMemoryStore())
	ctx := context.Background()

	ev, err := events.Create(ctx, event.Event{Name: "Program", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	day, err := events.CreateDay(ctx, event.Day{EventID: ev.ID, Name: "Gün 1"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := events.CreateSession(ctx, event.Session{
		EventDayID: day.ID, Title: "Talk", SpeakerName: "Ada", SessionType: "PRESENTATION", Cancelled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	update := func(extra string) event.Session {
		t.Helper()
		req := httptest.NewRequest(fiber.MethodPut, "/v1/sessions/"+sess.ID.String(),
			strings.NewReader(`{"title":"Talk 2","speakerName":"Ada","sessionType":"PRESENTATION"`+extra+`}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("update%s: status %d body %s", extra, resp.StatusCode, raw)
		}
		var got event.Session
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		stored, err := events.GetSession(ctx, sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Cancelled != got.Cancelled {
			t.Fatalf("response cancelled=%v, stored cancelled=%v", got.Cancelled, stored.Cancelled)
		}
		return got
	}

	if got := update(""); !got.Cancelled || got.Title != "Talk 2" {
		t.Fatalf("update without cancelled: got cancelled=%v title=%q, want the cancel kept and the title changed", got.Cancelled, got.Title)
	}
	if got := update(`,"cancelled":false`); got.Cancelled {
		t.Fatal("update with cancelled=false kept the cancel")
	}
	if got := update(""); got.Cancelled {
		t.Fatal("update without cancelled cancelled an active session")
	}
	if got := update(`,"cancelled":true`); !got.Cancelled {
		t.Fatal("update with cancelled=true did not cancel")
	}
}

// POST and PUT /v1/sessions name a malformed path id and an undecodable body.
func TestSessionRequestProblems(t *testing.T) {
	t.Parallel()
	app := scheduleApp(t, weblabLeader(), event.NewMemoryStore(), season.NewMemoryStore())
	wantCode(t, "create body", callCoded(t, app, fiber.MethodPost, "/v1/sessions", `{"title":1}`), fiber.StatusBadRequest, "invalid_body")
	got := callCoded(t, app, fiber.MethodPut, "/v1/sessions/not-a-uuid", `{"title":"Açılış"}`)
	wantCode(t, "update id", got, fiber.StatusBadRequest, "invalid_id")
	if got.body["param"] != "id" {
		t.Fatalf("update id: %s", got.raw)
	}
	wantCode(t, "update body", callCoded(t, app, fiber.MethodPut, "/v1/sessions/"+uuid.NewString(), `{"title":1}`), fiber.StatusBadRequest, "invalid_body")
}
