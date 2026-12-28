package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
)

type stubMappings struct {
	err     error
	created bool
	put     formsfeed.Mapping
	// calls counts what the routes asked.
	calls int
}

func (s *stubMappings) Questions(_ context.Context, _ authz.Principal, _, formID uuid.UUID) (formsfeed.FormQuestions, error) {
	s.calls++
	return formsfeed.FormQuestions{
		Form:       formsfeed.Form{FormID: formID, Title: "Başvuru", Questions: []formsfeed.Question{{ID: "q1", Type: "short_text", Question: "E-posta", Identity: "email"}}},
		Suggestion: formsfeed.Mapping{Email: "q1"},
	}, s.err
}

func (s *stubMappings) Get(_ context.Context, _ authz.Principal, eventID, formID uuid.UUID) (formsfeed.Mapping, error) {
	s.calls++
	return formsfeed.Mapping{EventID: eventID, FormID: formID, FullName: "q2", Email: "q1", UpdatedAt: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)}, s.err
}

func (s *stubMappings) Put(_ context.Context, _ authz.Principal, m formsfeed.Mapping) (formsfeed.Mapping, bool, error) {
	s.calls++
	s.put = m
	return m, s.created, s.err
}

func (s *stubMappings) Delete(context.Context, authz.Principal, uuid.UUID, uuid.UUID) error {
	s.calls++
	return s.err
}

func mappingApp(stub *stubMappings) *fiber.App {
	return mappingAppAs(stub, &authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/YK"}})
}

// mappingAppAs serves the routes to caller; nil is a request with no identity.
func mappingAppAs(stub *stubMappings, caller *authn.Identity) *fiber.App {
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		if caller != nil {
			c.Locals(authn.LocalsIdentity, *caller)
		}
		return c.Next()
	})
	h := NewFormMappingHandler(stub, nil)
	app.Get("/v1/events/:id/forms/:formId/questions", h.Questions)
	app.Get("/v1/events/:id/forms/:formId/mapping", h.Get)
	app.Put("/v1/events/:id/forms/:formId/mapping", h.Put)
	app.Delete("/v1/events/:id/forms/:formId/mapping", h.Delete)
	return app
}

func mappingCall(t *testing.T, app *fiber.App, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// A route that refused an id or the caller stops there: the answer is that
// refusal alone, and nothing is asked of the mappings. The service here would
// answer 404, as it does for an Event that is not there.
func TestFormMappingRefusalsStop(t *testing.T) {
	event, form := uuid.NewString(), uuid.NewString()
	for _, route := range []struct{ method, suffix, body string }{
		{"GET", "/questions", ""},
		{"GET", "/mapping", ""},
		{"PUT", "/mapping", `{"fullName":"q2","email":"q1"}`},
		{"DELETE", "/mapping", ""},
	} {
		t.Run(route.method+route.suffix, func(t *testing.T) {
			stub := &stubMappings{err: formsfeed.ErrMappingEventNotFound}
			for _, bad := range []struct{ event, form, param string }{
				{"x", form, "id"}, {event, "x", "formId"}, {event, uuid.Nil.String(), "formId"},
			} {
				status, body := mappingCall(t, mappingApp(stub), route.method, "/v1/events/"+bad.event+"/forms/"+bad.form+route.suffix, route.body)
				if status != fiber.StatusBadRequest || body["status"] != float64(fiber.StatusBadRequest) || body["code"] != "invalid_id" || body["param"] != bad.param {
					t.Errorf("%s/%s: %d %v", bad.event, bad.form, status, body)
				}
			}
			status, body := mappingCall(t, mappingAppAs(stub, nil), route.method, "/v1/events/"+event+"/forms/"+form+route.suffix, route.body)
			if status != fiber.StatusUnauthorized || body["status"] != float64(fiber.StatusUnauthorized) {
				t.Errorf("no caller: %d %v", status, body)
			}
			if stub.calls != 0 {
				t.Errorf("the mappings were asked %d times", stub.calls)
			}
		})
	}
}

func TestFormMappingAnswers(t *testing.T) {
	base := "/v1/events/" + uuid.NewString() + "/forms/" + uuid.NewString()
	stub := &stubMappings{}
	app := mappingApp(stub)

	status, body := mappingCall(t, app, "GET", base+"/questions", "")
	questions, _ := body["questions"].([]any)
	suggestion, _ := body["suggestion"].(map[string]any)
	if status != 200 || body["title"] != "Başvuru" || len(questions) != 1 || suggestion["email"] != "q1" || suggestion["firstName"] != nil {
		t.Fatalf("questions: %d %v", status, body)
	}
	status, body = mappingCall(t, app, "GET", base+"/mapping", "")
	if status != 200 || body["fullName"] != "q2" || body["email"] != "q1" || body["firstName"] != nil || body["updatedAt"] != "2026-11-25T12:00:00Z" ||
		body["phone"] != nil || body["grade"] != nil {
		t.Fatalf("get: %d %v", status, body)
	}
	stub.created = true
	status, body = mappingCall(t, app, "PUT", base+"/mapping", `{"firstName":"q2","lastName":"q3","fullName":null,"email":"q1"}`)
	if status != 201 || body["firstName"] != "q2" || stub.put.LastName != "q3" || stub.put.FullName != "" {
		t.Fatalf("put: %d %v %+v", status, body, stub.put)
	}
	stub.created = false
	if status, _ := mappingCall(t, app, "PUT", base+"/mapping", `{"fullName":"q2","email":"q1"}`); status != 200 || stub.put.Phone != "" || stub.put.Grade != "" {
		t.Fatalf("replace: %d %+v", status, stub.put)
	}
	// The details' questions, each optional (docs/form-mappings.md#the-details).
	status, body = mappingCall(t, app, "PUT", base+"/mapping", `{"fullName":"q2","email":"q1","phone":"q4","university":"q5","department":null,"grade":"q7"}`)
	if status != 200 || body["phone"] != "q4" || body["university"] != "q5" || body["department"] != nil || body["grade"] != "q7" ||
		stub.put.Phone != "q4" || stub.put.University != "q5" || stub.put.Department != "" || stub.put.Grade != "q7" {
		t.Fatalf("details: %d %v %+v", status, body, stub.put)
	}
	if status, _ := mappingCall(t, app, "PUT", base+"/mapping", `{"email":`); status != 400 {
		t.Fatalf("broken body: %d", status)
	}
	if status, _ := mappingCall(t, app, "DELETE", base+"/mapping", ""); status != 204 {
		t.Fatalf("delete: %d", status)
	}
	if status, _ := mappingCall(t, app, "GET", "/v1/events/x/forms/"+uuid.NewString()+"/mapping", ""); status != 400 {
		t.Fatalf("bad id: %d", status)
	}

	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{formsfeed.ErrMappingEventNotFound, 404, ""},
		{formsfeed.ErrMappingForbidden, 403, ""},
		{formsfeed.ErrFormsAccessDenied, 403, "forms_access_denied"},
		{formsfeed.ErrMappingNotListed, 404, "form_not_listed"},
		{formsfeed.ErrMappingNotFound, 404, "mapping_not_found"},
		{formsfeed.ErrFormGone, 404, "form_not_found"},
		{formsfeed.ErrMappingInvalid, 400, "mapping_invalid"},
		{formsfeed.ErrMappingTooManyQuestions, 400, "mapping_too_many_questions"},
		{&formsfeed.MappingQuestionMissingError{Missing: []string{"q9"}}, 422, "mapping_question_missing"},
		{formsfeed.ErrFormsPullOff, 503, "forms_pull_off"},
		{errors.Join(formsfeed.ErrFormsUnavailable, formsfeed.ErrForbidden), 503, "forms_unavailable"},
		{errors.New("database"), 500, ""},
	} {
		stub.err = tc.err
		status, body := mappingCall(t, app, "PUT", base+"/mapping", `{"fullName":"q2","email":"q1"}`)
		if status != tc.status || (tc.code != "" && body["code"] != tc.code) {
			t.Fatalf("%v: %d %v", tc.err, status, body)
		}
		if tc.code == "mapping_question_missing" {
			if missing, _ := body["missing"].([]any); len(missing) != 1 || missing[0] != "q9" {
				t.Fatalf("missing: %v", body)
			}
		}
	}
}
