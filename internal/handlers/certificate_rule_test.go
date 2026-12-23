package handlers

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// GET and PUT /v1/events/{id}/certificate-rule and the Session marks
// (docs/certificate-rule.md).
func TestCertificateRuleHTTP(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	seasons := season.NewMemoryStore()
	app := scheduleApp(t, weblabLeader(), events, seasons)

	status, ev := sendEventJSON(t, app, fiber.MethodPost, "/v1/events", `{"name":"ARTLAB","location":"YTÜ","ownerTeam":"WEBLAB","attendanceRule":"count"}`)
	if status != fiber.StatusCreated {
		t.Fatalf("event %d %v", status, ev)
	}
	eventID := ev["id"].(string)
	status, day := sendEventJSON(t, app, fiber.MethodPost, "/v1/event-days", `{"eventId":"`+eventID+`","name":"Cumartesi"}`)
	if status != fiber.StatusCreated {
		t.Fatalf("day %d %v", status, day)
	}
	session := func(body string) map[string]any {
		t.Helper()
		status, sess := sendEventJSON(t, app, fiber.MethodPost, "/v1/sessions", `{"eventDayId":"`+day["id"].(string)+`","speakerName":"Ada",`+body+`}`)
		if status != fiber.StatusCreated {
			t.Fatalf("session %s: %d %v", body, status, sess)
		}
		return sess
	}
	talk := session(`"title":"Açılış","sessionType":"TALK"`)
	networking := session(`"title":"Tanışma","sessionType":"NETWORKING"`)
	final := session(`"title":"Final","sessionType":"TALK","certificateRequired":true`)
	if talk["certificateCounted"] != true || talk["certificateRequired"] != false ||
		networking["certificateCounted"] != false || final["certificateCounted"] != true || final["certificateRequired"] != true {
		t.Fatalf("marks %v %v %v", talk, networking, final)
	}
	if status, out := sendEventJSON(t, app, fiber.MethodPost, "/v1/sessions", `{"eventDayId":"`+day["id"].(string)+`","speakerName":"Ada","title":"X","sessionType":"TALK","certificateCounted":false,"certificateRequired":true}`); status != fiber.StatusBadRequest || out["code"] != "certificate_flags_invalid" || out["reason"] != "required_not_counted" {
		t.Fatalf("required, not counted: %d %v", status, out)
	}
	if status, out := sendEventJSON(t, app, fiber.MethodPut, "/v1/sessions/"+final["id"].(string), `{"title":"Final","speakerName":"Can","sessionType":"TALK","certificateRequired":null}`); status != fiber.StatusBadRequest || out["code"] != "certificate_flags_invalid" || out["reason"] != "missing_flag" {
		t.Fatalf("null mark: %d %v", status, out)
	}
	// A Session update that leaves the marks out keeps them.
	status, kept := sendEventJSON(t, app, fiber.MethodPut, "/v1/sessions/"+final["id"].(string), `{"title":"Final","speakerName":"Can","sessionType":"TALK"}`)
	if status != fiber.StatusOK || kept["certificateRequired"] != true {
		t.Fatalf("kept %d %v", status, kept)
	}

	path := "/v1/events/" + eventID + "/certificate-rule"
	status, rule := sendEventJSON(t, app, fiber.MethodGet, path, "")
	if status != fiber.StatusOK || rule["rule"] != "count" || rule["minCount"] != nil || rule["countedTotal"] != float64(2) || rule["effectiveMin"] != float64(2) ||
		rule["autoFinalize"] != false {
		t.Fatalf("read %d %v", status, rule)
	}
	if _, present := rule["minCount"]; !present {
		t.Fatalf("minCount left out: %v", rule)
	}
	if sessions := rule["sessions"].([]any); len(sessions) != 3 {
		t.Fatalf("sessions %v", sessions)
	}

	body := fmt.Sprintf(`{"rule":"count","minCount":3,"sessions":[{"id":%q,"counted":true,"required":false},{"id":%q,"counted":true,"required":false}]}`,
		networking["id"], final["id"])
	status, rule = sendEventJSON(t, app, fiber.MethodPut, path, body)
	if status != fiber.StatusOK || rule["minCount"] != float64(3) || rule["countedTotal"] != float64(3) || rule["effectiveMin"] != float64(3) {
		t.Fatalf("write %d %v", status, rule)
	}
	if rule["autoFinalize"] != false {
		t.Fatalf("a write without autoFinalize changed it: %v", rule)
	}
	_, read := sendEventJSON(t, app, fiber.MethodGet, "/v1/events/"+eventID, "")
	if read["attendanceRule"] != "count" || read["attendanceMinCount"] != float64(3) {
		t.Fatalf("event %v", read)
	}
	// The automatic finalization switch ("Sertifikaları
	// otomatik gönder"): off on a new Event; on, then the Event says so;
	// off again.
	status, rule = sendEventJSON(t, app, fiber.MethodPut, path, `{"rule":"count","minCount":3,"sessions":[],"autoFinalize":true}`)
	if status != fiber.StatusOK || rule["autoFinalize"] != true || rule["minCount"] != float64(3) {
		t.Fatalf("switch on %d %v", status, rule)
	}
	if _, read := sendEventJSON(t, app, fiber.MethodGet, "/v1/events/"+eventID, ""); read["attendanceAutoFinalize"] != true {
		t.Fatalf("event after the switch %v", read)
	}
	if status, rule = sendEventJSON(t, app, fiber.MethodPut, path, `{"rule":"count","minCount":3,"sessions":[],"autoFinalize":false}`); status != fiber.StatusOK || rule["autoFinalize"] != false {
		t.Fatalf("switch off %d %v", status, rule)
	}
	// An Event created with the switch on keeps it.
	if status, on := sendEventJSON(t, app, fiber.MethodPost, "/v1/events", `{"name":"ARTLAB 2","location":"YTÜ","ownerTeam":"WEBLAB","attendanceRule":"once","attendanceAutoFinalize":true}`); status != fiber.StatusCreated || on["attendanceAutoFinalize"] != true {
		t.Fatalf("created on %d %v", status, on)
	}

	for _, method := range []string{fiber.MethodGet, fiber.MethodPut} {
		got := callCoded(t, app, method, "/v1/events/bad/certificate-rule", "")
		wantCode(t, method, got, fiber.StatusBadRequest, "invalid_id")
		if got.body["param"] != "id" {
			t.Fatalf("%s: %s", method, got.raw)
		}
	}
	wantCode(t, "malformed", callCoded(t, app, fiber.MethodPut, path, `{"rule":1}`), fiber.StatusBadRequest, "invalid_body")
	mark := fmt.Sprintf(`{"id":%q,"counted":true,"required":false}`, talk["id"])
	for _, tc := range []struct{ body, code, reason string }{
		{`{"rule":"ratio"}`, "certificate_rule_invalid", "ratio_read_only"},
		{`{"rule":"private-value"}`, "certificate_rule_invalid", "unknown_rule"},
		{`{"rule":"count","minCount":0}`, "certificate_rule_invalid", "min_count_too_low"},
		{fmt.Sprintf(`{"rule":"count","sessions":[{"id":%q,"counted":false,"required":true}]}`, talk["id"]), "certificate_flags_invalid", "required_not_counted"},
		{fmt.Sprintf(`{"rule":"count","sessions":[{"id":%q,"counted":false}]}`, talk["id"]), "certificate_flags_invalid", "missing_flag"},
		{`{"rule":"count","sessions":[{"counted":true,"required":false}]}`, "session_list_invalid", "id_required"},
		{`{"rule":"count","sessions":[` + mark + `,` + mark + `]}`, "session_list_invalid", "duplicate_id"},
		{`{"rule":"count","sessions":[{"id":"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa","counted":true,"required":false}]}`, "session_list_invalid", "invalid_session"},
	} {
		got := callCoded(t, app, fiber.MethodPut, path, tc.body)
		wantCode(t, tc.body, got, fiber.StatusBadRequest, tc.code)
		if got.body["title"] != "Bad Request" || got.body["detail"] != "Bad Request" || got.body["reason"] != tc.reason ||
			strings.Contains(got.raw, "private-value") || strings.Contains(got.raw, "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa") {
			t.Fatalf("%s: %s", tc.body, got.raw)
		}
	}
	// A refused write wrote nothing.
	if _, after := sendEventJSON(t, app, fiber.MethodGet, path, ""); after["minCount"] != float64(3) || after["countedTotal"] != float64(3) {
		t.Fatalf("after refusals %v", after)
	}

	// The ratio rule is refused on PATCH; another team's leader may not
	// read or write the rule.
	for _, tc := range []struct{ field, reason string }{
		{`"attendanceRule":"ratio","attendanceRatio":0.75`, "ratio_read_only"},
		{`"attendanceRule":"unknown"`, "unknown_rule"},
		{`"attendanceRule":"count","attendanceMinCount":-1`, "min_count_too_low"},
	} {
		for _, got := range []codedAnswer{
			callCoded(t, app, fiber.MethodPost, "/v1/events", `{"name":"X","ownerTeam":"WEBLAB","location":"YTÜ",`+tc.field+`}`),
			callCoded(t, app, fiber.MethodPatch, "/v1/events/"+eventID, `{`+tc.field+`}`),
		} {
			wantCode(t, tc.field, got, fiber.StatusBadRequest, "certificate_rule_invalid")
			if got.body["reason"] != tc.reason {
				t.Fatalf("%s: %s", tc.field, got.raw)
			}
		}
	}
	other := scheduleApp(t, authn.Identity{ID: uuid.MustParse("33333333-3333-3333-3333-333333333333"), Groups: []string{"/UYELER/ARGE/AIRLAB/LIDERLER"}}, events, seasons)
	if status, out := sendEventJSON(t, other, fiber.MethodPut, path, `{"rule":"once","sessions":[]}`); status != fiber.StatusForbidden {
		t.Fatalf("another team writes %d %v", status, out)
	}
	if status, out := sendEventJSON(t, other, fiber.MethodPut, path, `{"rule":"unknown"}`); status != fiber.StatusForbidden || out["reason"] != nil {
		t.Fatalf("another team validates the rule %d %v", status, out)
	}
	if status, out := sendEventJSON(t, other, fiber.MethodGet, path, ""); status != fiber.StatusForbidden {
		t.Fatalf("another team reads %d %v", status, out)
	}
}

// A ratio rule kept from before the rule became read-only must still be a
// share of the Sessions: an edit of such an Event names the broken ratio.
func TestRetainedRatioOutOfRangeHTTP(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	app := scheduleApp(t, weblabLeader(), events, season.NewMemoryStore())
	for _, value := range []float64{0, 1.5} {
		broken, err := events.Create(t.Context(), event.Event{Name: "Eski", Location: "YTÜ", OwnerTeam: "WEBLAB", AttendanceRule: "ratio", AttendanceRatio: &value})
		if err != nil {
			t.Fatal(err)
		}
		got := callCoded(t, app, fiber.MethodPatch, "/v1/events/"+broken.ID.String(), `{"name":"Eski etkinlik"}`)
		wantCode(t, fmt.Sprint(value), got, fiber.StatusBadRequest, "certificate_rule_invalid")
		if got.body["reason"] != "ratio_out_of_range" || got.body["detail"] != "Bad Request" {
			t.Fatalf("%v: %s", value, got.raw)
		}
		if after, err := events.Get(t.Context(), broken.ID); err != nil || after.Name != "Eski" {
			t.Fatalf("refused edit wrote %+v %v", after, err)
		}
	}
}
