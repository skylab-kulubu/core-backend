package httpx_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/openapi"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// largerBodies are the routes whose body limit is above SmallBody, the
// limit of every other route that takes a body (server.go names each).
var largerBodies = map[string]int{
	// Lists of up to 1000 ids, texts of up to 10 000 characters.
	"POST " + handlers.TrackingResolvePath:                                  handlers.MediumBody,
	"POST /v1/consents/renewal-requests":                                    handlers.MediumBody,
	"POST /v1/problem-reports":                                              handlers.MediumBody,
	"PUT /v1/access-reviews/:reviewId/decisions":                            handlers.MediumBody,
	"PUT /v1/users/me/communication-preferences":                            handlers.MediumBody,
	"PATCH /v1/groups/:groupId":                                             handlers.MediumBody,
	"POST /v1/workspaces/:groupId/meetings":                                 handlers.MediumBody,
	"PATCH /v1/workspaces/:groupId/meetings/:meetingId":                     handlers.MediumBody,
	"PUT /v1/workspaces/:groupId/meetings/:meetingId/minutes":               handlers.MediumBody,
	"POST /v1/workspaces/:groupId/meetings/:meetingId/minutes/action-items": handlers.MediumBody,
	"POST /v1/workspaces/:groupId/polls":                                    handlers.MediumBody,
	"PATCH /v1/workspaces/:groupId/polls/:pollId":                           handlers.MediumBody,
	"POST /v1/workspaces/:groupId/polls/:pollId/close":                      handlers.MediumBody,
	"POST /v1/workspaces/:groupId/courses":                                  handlers.MediumBody,
	"PATCH /v1/workspaces/:groupId/courses/:courseId":                       handlers.MediumBody,
	"POST /v1/workspaces/:groupId/courses/:courseId/modules":                handlers.MediumBody,
	"PATCH /v1/workspaces/:groupId/modules/:moduleId":                       handlers.MediumBody,
	"POST /v1/workspaces/:groupId/resources":                                handlers.MediumBody,
	"PATCH /v1/workspaces/:groupId/resources/:resourceId":                   handlers.MediumBody,
	"POST /v1/workspaces/:groupId/tasks":                                    handlers.MediumBody,
	"PATCH /v1/workspaces/:groupId/tasks/:taskId":                           handlers.MediumBody,
	"POST /v1/workspaces/:groupId/tasks/:taskId/submission":                 handlers.MediumBody,
	"POST /v1/events/:id/raffles/preview":                                   handlers.MediumBody,
	"POST /v1/events/:id/raffles":                                           handlers.MediumBody,
	"POST /v1/events/:id/respondents/tickets/preview":                       handlers.MediumBody,
	"POST /v1/events/:id/respondents/tickets":                               handlers.MediumBody,
	"POST /v1/events/:id/images":                                            handlers.MediumBody,
	"DELETE /v1/events/:id/images":                                          handlers.MediumBody,
	"POST /v1/events/:id/files":                                             handlers.MediumBody,
	"DELETE /v1/events/:id/files":                                           handlers.MediumBody,
	"PUT /v1/events/:id/files/order":                                        handlers.MediumBody,
	"POST /v1/events/:id/videos":                                            handlers.MediumBody,
	"DELETE /v1/events/:id/videos":                                          handlers.MediumBody,
	"PUT /v1/events/:id/videos/order":                                       handlers.MediumBody,
	"POST /v1/events/:eventId/mail-list":                                    handlers.MediumBody,
	"POST /v1/events/:eventId/competitions":                                 handlers.MediumBody,
	"PATCH /v1/competitions/:id":                                            handlers.MediumBody,
	"PUT /v1/series/:id/periods":                                            handlers.MediumBody,
	"POST /v1/competitions/:id/entrants":                                    handlers.MediumBody,
	"POST /v1/competitions/:id/entrants/import":                             handlers.ListBody,
	"PATCH /v1/competitions/:id/entrants/:entrantId":                        handlers.MediumBody,
	"POST /v1/competitions/:id/scores/bulk":                                 handlers.MediumBody,
	"PUT /v1/competitions/:id/stages/:stageId/items/:itemId/flags":          handlers.MediumBody,
	"PUT /v1/competitions/:id/stages/:stageId/items/:itemId/hints":          handlers.MediumBody,
	"POST /v1/uploads/:id/complete":                                         handlers.MediumBody,
	"POST /v1/certificate-assets/:id/text-conversion":                       handlers.MediumBody,
	// Texts without a length limit, certificate layouts, lists of up to
	// 1000 addresses, and handlers with a finer limit of their own.
	"POST " + handlers.RecipientsResolvePath:        handlers.LargeBody,
	"POST /v1/consents/lookup":                      handlers.LargeBody,
	"POST /v1/media/lookup":                         handlers.LargeBody,
	"PATCH /v1/problem-reports/:id":                 handlers.LargeBody,
	"POST /v1/events":                               handlers.LargeBody,
	"PUT /v1/events/:id":                            handlers.LargeBody,
	"PATCH /v1/events/:id":                          handlers.LargeBody,
	"POST /v1/sessions":                             handlers.LargeBody,
	"PUT /v1/sessions/:id":                          handlers.LargeBody,
	"POST /v1/events/:eventId/certificate-template": handlers.LargeBody,
	"POST /v1/certificate-templates":                handlers.LargeBody,
	"PUT /v1/certificate-templates/:id":             handlers.LargeBody,
	"POST /v1/news":                                 handlers.LargeBody,
	"POST /v1/news/consistency-check":               handlers.LargeBody,
	"PATCH /v1/news/:id/draft":                      handlers.LargeBody,
	"POST /v1/news/:id/trash":                       handlers.LargeBody,
	"POST /v1/news/:id/submit":                      handlers.LargeBody,
	"POST /v1/news/:id/withdraw":                    handlers.LargeBody,
	"POST /v1/news/:id/review/forward":              handlers.LargeBody,
	"POST /v1/news/:id/review/return":               handlers.LargeBody,
	"POST /v1/news/:id/review/reject":               handlers.LargeBody,
	"POST /v1/news/:id/approve":                     handlers.LargeBody,
	"POST /v1/news/:id/return":                      handlers.LargeBody,
	"POST /v1/news/:id/reject":                      handlers.LargeBody,
	"POST /v1/news/:id/restrict":                    handlers.LargeBody,
	"POST /v1/news/:id/unpublish":                   handlers.LargeBody,
	"POST /v1/news/:id/archive":                     handlers.LargeBody,
	"POST /v1/news/:id/unarchive":                   handlers.LargeBody,
	"POST /v1/news/:id/versions/:n/restore":         handlers.LargeBody,
	"POST /v1/news/:id/media/:mediaId/remove":       handlers.LargeBody,
	// An attendee list, an export's Tickets.
	"POST /v1/events/:eventId/attendee-imports/preview": handlers.ListBody,
	"POST /v1/events/:eventId/attendee-imports":         handlers.ListBody,
	"POST /v1/events/:eventId/exports":                  handlers.ListBody,
	// External results.
	"POST /v1/competitions/:id/imports":         handlers.ImportBody,
	"POST /v1/competitions/:id/imports/preview": handlers.ImportBody,
	// Uploads keep the server's limit; Forms' old report is never read.
	"POST /v1/media":                    handlers.UploadBody,
	"POST /v1/users/me/profile-picture": handlers.UploadBody,
	"POST /v1/forms/:formId/responses":  handlers.UploadBody,
}

// bodyRoute is a route that takes a body and its limit.
type bodyRoute struct {
	method, path string
	limit        int
}

// bodyRoutes lists every route of openAPIApp that takes a body, with the
// limit largerBodies (or SmallBody) gives it.
func bodyRoutes(t *testing.T, app *fiber.App) []bodyRoute {
	t.Helper()
	var routes []bodyRoute
	seen := map[string]bool{}
	for _, r := range app.GetRoutes(true) {
		switch r.Method {
		case fiber.MethodPost, fiber.MethodPut, fiber.MethodPatch, fiber.MethodDelete:
		default:
			continue
		}
		key := r.Method + " " + r.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		limit, ok := largerBodies[key]
		if !ok {
			limit = handlers.SmallBody
		}
		routes = append(routes, bodyRoute{r.Method, r.Path, limit})
	}
	for key := range largerBodies {
		if !seen[key] {
			t.Errorf("%s has a larger body limit listed but is not served", key)
		}
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].method+routes[i].path < routes[j].method+routes[j].path })
	return routes
}

// sendBody sends n bytes (not JSON) with a person's token and answers the
// status and the problem's code and max.
func sendBody(t *testing.T, app *fiber.App, method, path string, n int) (int, string, int) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(bytes.Repeat([]byte("a"), n)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer person")
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var problem struct {
		Code string `json:"code"`
		Max  int    `json:"max"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&problem)
	return resp.StatusCode, problem.Code, problem.Max
}

// Every route that takes a body refuses one past its limit 413
// body_too_large (with max), before its budgets and its handler, and lets
// one of exactly its limit through to them. A route added without a limit
// fails here: it would read a body up to the server's upload limit. The
// upload routes keep the server's limit.
func TestEveryBodyRouteHasItsLimit(t *testing.T) {
	deps := openAPIDeps(t)
	person := uuid.New()
	deps.ParseToken = func(string) (authn.Identity, error) {
		return authn.Identity{ID: person, Profile: user.Profile{Email: "ada@example.com", FirstName: "Ada", LastName: "Lovelace"}}, nil
	}
	app := httpx.New(deps)
	for _, r := range bodyRoutes(t, app) {
		path := strings.ReplaceAll(fiberParam.ReplaceAllString(r.path, uuid.NewString()), `\:`, ":")
		if r.limit == handlers.UploadBody {
			if status, code, _ := sendBody(t, app, r.method, path, handlers.ListBody+1); code == "body_too_large" {
				t.Errorf("%s %s: a %d-byte body answered %d %s; an upload route keeps the server's limit", r.method, r.path, handlers.ListBody+1, status, code)
			}
			continue
		}
		if status, code, max := sendBody(t, app, r.method, path, r.limit+1); status != fiber.StatusRequestEntityTooLarge || code != "body_too_large" || max != r.limit {
			t.Errorf("%s %s: a body of %d bytes answered %d %q max %d, want 413 body_too_large max %d", r.method, r.path, r.limit+1, status, code, max, r.limit)
		}
		if status, code, _ := sendBody(t, app, r.method, path, r.limit); code == "body_too_large" {
			t.Errorf("%s %s: a body of exactly %d bytes answered %d %s", r.method, r.path, r.limit, status, code)
		}
	}
}

// bodyLimitLabels name each limit as the document writes it.
var bodyLimitLabels = map[int]string{
	handlers.SmallBody:  "16 KiB",
	handlers.MediumBody: "256 KiB",
	handlers.LargeBody:  "1 MiB",
	handlers.ListBody:   "4 MiB",
	handlers.ImportBody: "6 MiB",
}

// The document answers every body route's limit: a 413 that names
// body_too_large and the route's size. The upload routes' 413 is the
// server's and the file's.
func TestEveryBodyLimitIsDocumented(t *testing.T) {
	type operation struct {
		Responses map[string]struct {
			Description string `json:"description"`
		} `json:"responses"`
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(openapi.Document(""), &doc); err != nil {
		t.Fatal(err)
	}
	for _, r := range bodyRoutes(t, openAPIApp(t)) {
		if r.limit == handlers.UploadBody {
			continue
		}
		path := strings.ReplaceAll(fiberParam.ReplaceAllString(r.path, "{$1}"), `\:`, ":")
		path = strings.TrimPrefix(path, openapi.Server)
		raw, ok := doc.Paths[path][strings.ToLower(r.method)]
		if !ok {
			t.Errorf("%s %s is not in the document", r.method, path)
			continue
		}
		var op operation
		if err := json.Unmarshal(raw, &op); err != nil {
			t.Fatalf("%s %s: %v", r.method, path, err)
		}
		label := bodyLimitLabels[r.limit]
		description := op.Responses[strconv.Itoa(fiber.StatusRequestEntityTooLarge)].Description
		if !strings.Contains(description, "body_too_large") || !strings.Contains(description, label) {
			t.Errorf("%s %s: 413 %q, want body_too_large and %s", r.method, path, description, label)
		}
	}
}
