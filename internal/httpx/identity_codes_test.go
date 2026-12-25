package httpx_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// An account, Group or assignment request that is refused with a 400 says
// what to fix (docs/problem-codes.md, "Accounts, Groups and assignments").
func TestIdentityRequestsSayWhatToFix(t *testing.T) {
	t.Parallel()
	apps := newAppsEnv(t, true)
	records := newAuditReadEnv(t, authz.RoleModeGroups)
	long := strings.Repeat("a", 200)
	weblab, arge := "/v1/groups/"+apps.ids["/UYELER/ARGE/WEBLAB"], "/v1/groups/"+apps.ids["/UYELER/ARGE"]
	leaders := "/v1/groups/" + apps.ids["/UYELER/ARGE/WEBLAB/LIDERLER"]
	person := "/v1/users/" + apps.people["member"].String()

	for _, tc := range []struct {
		env                *delegationEnv
		method, path, body string
		code               string
		fields             string
	}{
		{apps, fiber.MethodPost, "/v1/groups", `{`, "invalid_body", ``},
		{apps, fiber.MethodPost, "/v1/groups", `{"name":""}`, "field_required", `{"field":"name"}`},
		{apps, fiber.MethodPost, weblab + "/children", `{"displayNameTr":"Arka uç"}`, "field_required", `{"field":"code"}`},
		{apps, fiber.MethodPost, weblab + "/children", `{"code":"BACK"}`, "field_required", `{"field":"displayNameTr"}`},
		{apps, fiber.MethodPost, weblab + "/children", `{"code":"BACK","displayNameTr":"` + long + `"}`, "display_name_too_long", `{"field":"displayNameTr"}`},
		{apps, fiber.MethodPost, weblab + "/children", `{"code":"BACK","displayNameTr":"Arka uç","displayNameEn":"` + long + `"}`, "display_name_too_long", `{"field":"displayNameEn"}`},
		{apps, fiber.MethodPut, weblab + "/code", `{"code":" "}`, "field_required", `{"field":"code"}`},
		{apps, fiber.MethodPut, arge + "/code", `{"code":"ARGE2"}`, "not_a_team", ``},
		{apps, fiber.MethodPut, weblab + "/settings", `{}`, "team_settings_empty", ``},
		{apps, fiber.MethodPut, weblab + "/settings", `{"meetingLateMinutes":-1}`, "team_setting_invalid", `{"field":"meetingLateMinutes"}`},
		{apps, fiber.MethodPut, arge + "/settings", `{"meetingLateMinutes":5}`, "not_a_team", ``},
		{apps, fiber.MethodPost, weblab + "/leaders", `{}`, "field_required", `{"field":"userId"}`},
		{apps, fiber.MethodPost, weblab + "/leaders", `{"userId":"` + apps.people["member"].String() + `","kind":"boss"}`, "leader_kind_invalid", ``},
		{apps, fiber.MethodDelete, weblab + "/leaders/ada", ``, "invalid_id", `{"param":"userId"}`},
		{apps, fiber.MethodPost, weblab + "/move", `{"parentRef":"ARGE"}`, "parent_id_invalid", ``},
		{apps, fiber.MethodPost, leaders + "/members", `{}`, "field_required", `{"field":"userId"}`},
		{apps, fiber.MethodGet, weblab + "/member-candidates?q=a", ``, "query_too_short", `{"min":3}`},
		{apps, fiber.MethodGet, weblab + "/member-check/ada", ``, "invalid_id", `{"param":"userId"}`},
		{apps, fiber.MethodGet, "/v1/users/ada", ``, "invalid_id", `{"param":"id"}`},
		{apps, fiber.MethodPatch, person, `{`, "invalid_body", ``},
		{apps, fiber.MethodPost, "/v1/users", `{"firstName":"Ada"}`, "field_required", `{"field":"email"}`},
		{apps, fiber.MethodPost, person + "/client-roles", `{"role":"x"}`, "field_required", `{"field":"clientId"}`},
		{apps, fiber.MethodPost, person + "/client-roles", `{"clientId":"forms"}`, "field_required", `{"field":"role"}`},
		{apps, fiber.MethodGet, "/v1/users/directory?page=x", ``, "invalid_query", `{"param":"page"}`},
		{apps, fiber.MethodGet, "/v1/users/directory?filter=everyone", ``, "invalid_query", `{"param":"filter"}`},
		{apps, fiber.MethodGet, "/v1/apps/forms/assignments?type=robot", ``, "target_type_invalid", ``},
		{apps, fiber.MethodGet, "/v1/apps/forms/assignments?role=nope", ``, "app_role_unknown", ``},
		{apps, fiber.MethodPost, "/v1/apps/forms/assignments", `{`, "invalid_body", ``},
		{apps, fiber.MethodPost, "/v1/apps/forms/assignments", `{"type":"group","id":"x","role":"skyforms:access"}`, "target_id_invalid", ``},
		{apps, fiber.MethodPost, "/v1/apps/forms/assignments", `{"type":"group","id":"` + apps.ids["/UYELER/ARGE/WEBLAB"] + `"}`, "field_required", `{"field":"role"}`},
		{apps, fiber.MethodGet, "/v1/apps/forms/targets?type=robot", ``, "target_type_invalid", ``},
		{apps, fiber.MethodGet, "/v1/apps/forms/targets?type=user&q=a", ``, "query_too_short", `{"min":3}`},
		{records, fiber.MethodGet, "/v1/team-audit-records?subtree=x", ``, "invalid_query", `{"param":"subtree"}`},
		{records, fiber.MethodGet, "/v1/team-audit-records?actorId=x", ``, "invalid_query", `{"param":"actorId"}`},
		{records, fiber.MethodGet, "/v1/team-audit-records?from=x", ``, "invalid_query", `{"param":"from"}`},
		{records, fiber.MethodGet, "/v1/team-audit-records?action=x", ``, "invalid_query", `{"param":"action"}`},
		{records, fiber.MethodGet, "/v1/team-audit-records?outcome=x", ``, "invalid_query", `{"param":"outcome"}`},
		{records, fiber.MethodGet, "/v1/team-audit-records?limit=x", ``, "invalid_query", `{"param":"limit"}`},
		{records, fiber.MethodGet, "/v1/team-audit-records?cursor=x", ``, "invalid_query", `{"param":"cursor"}`},
	} {
		name := tc.method + " " + tc.path + " " + tc.body
		if len(name) > 160 {
			name = name[:160]
		}
		got := tc.env.send(tc.env.appToken("admin"), tc.method, tc.path, tc.body)
		wantStatus(t, name, got, fiber.StatusBadRequest, tc.code)
		if tc.fields == "" {
			continue
		}
		var want map[string]any
		if err := json.Unmarshal([]byte(tc.fields), &want); err != nil {
			t.Fatal(err)
		}
		for key, value := range want {
			if got.problem()[key] != value {
				t.Errorf("%s: %s = %v (%s), want %v", name, key, got.problem()[key], got.body, value)
			}
		}
	}
}
